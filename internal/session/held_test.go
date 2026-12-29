package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session/sessiontest"
)

// waitLine submits text and answers its entry's seq and its later word.
func waitLine(t *testing.T, s *Local, text string) (uint64, chan finishWord) {
	t.Helper()
	var seq uint64
	words := make(chan finishWord, 1)
	_, err := s.Submit(context.Background(), Submission{Text: text, Finished: finishedInto(words), Entry: func(n uint64) { seq = n }})
	mustPending(t, err)
	return seq, words
}

// stopTurn presses Stop and ends the turn as the agent does.
func stopTurn(t *testing.T, s *Local, f *sessiontest.FakeProtocol) {
	t.Helper()
	if err := s.Interrupt(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	f.TurnEnded("interrupted", Usage{})
}

func sentTexts(f *sessiontest.FakeProtocol) []string {
	var out []string
	for _, m := range f.Sent() {
		out = append(out, m.Text)
	}
	return out
}

// runTurn is the agent's turn on the n-th message written.
func runTurn(t *testing.T, f *sessiontest.FakeProtocol, n int) {
	t.Helper()
	waitCalls(t, f, fmt.Sprintf("write %d", n), sends(n))
	f.Accepted(f.Sent()[n-1].Ref)
	f.TurnStarted("")
	f.TurnEnded("done", Usage{})
}

func heldAct(s *Local, sub *Subscription, seq uint64, act string) error {
	return s.HeldLine(sub, proto.HeldLine{T: proto.CtlHeldLine, ReqID: "h", Seq: seq, Act: act})
}

// A line that waited as the person pressed Stop is held: the stopped turn's
// end sends it no more, and a line written after goes at once, alone.
func TestStopHoldsWhatWaited(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.TurnStarted("")
	seq, words := waitLine(t, s, "waited")
	stopTurn(t, s, f)
	waitLine(t, s, "after")
	runTurn(t, f, 1)
	waitLine(t, s, "after that")
	runTurn(t, f, 2)
	if got := sentTexts(f); !slices.Equal(got, []string{"after", "after that"}) {
		t.Fatalf("written after the Stop: %q", got)
	}
	if e := entryOf(t, s, seq); e.State != PromptHeld {
		t.Fatalf("the line that waited is %q", e.State)
	}
	if len(words) != 0 {
		t.Fatal("a held line was told something")
	}
}

// The turn may end before the agent's word on the Stop comes: nothing is
// written between the two, and the word decides. A Stop that fails holds
// nothing: the line goes as it would have.
func TestTheStopsWordDecides(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{{"taken", nil, "after"}, {"failed", errors.New("the pipe is closed"), "waited"}} {
		t.Run(c.name, func(t *testing.T) {
			s, _, f := protocolSession(t, Options{})
			f.InterruptErr = c.err
			f.BeforeInterrupt = func() { f.TurnEnded("interrupted", Usage{}) }
			f.TurnStarted("")
			waitLine(t, s, "waited")
			if err := s.Interrupt(context.Background(), nil); !errors.Is(err, c.err) {
				t.Fatalf("Interrupt = %v", err)
			}
			waitLine(t, s, "after")
			waitCalls(t, f, "a write", sends(1))
			if got := f.Sent()[0].Text; got != c.want {
				t.Fatalf("written first: %q, want %q", got, c.want)
			}
		})
	}
	t.Run("failed while the turn goes on", func(t *testing.T) {
		s, _, f := protocolSession(t, Options{})
		f.InterruptErr = errors.New("the pipe is closed")
		f.TurnStarted("")
		seq, _ := waitLine(t, s, "waited")
		if err := s.Interrupt(context.Background(), nil); err == nil {
			t.Fatal("the failed Stop was not said")
		}
		if e := entryOf(t, s, seq); e.State != PromptQueued {
			t.Fatalf("after a failed Stop the line is %q", e.State)
		}
		f.TurnEnded("done", Usage{})
		waitCalls(t, f, "the line's write", sends(1))
	})
}

// A line written after Stop was pressed, before the turn has ended, is not
// held with what waited before it.
func TestALineWrittenDuringTheStopGoes(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.BeforeInterrupt = func() { waitLine(t, s, "during") }
	f.TurnStarted("")
	waitLine(t, s, "waited")
	stopTurn(t, s, f)
	waitCalls(t, f, "a write", sends(1))
	if got := f.Sent()[0].Text; got != "during" {
		t.Fatalf("written: %q", got)
	}
}

// An agent that offers no interrupt is started again: the line is held over
// the restart, and the new child is sent the next one alone.
func TestARestartSendsNoHeldLine(t *testing.T) {
	s, _ := newLocalWith(t, Options{ScrollbackBytes: 4096})
	f, again := sessiontest.NewFakeProtocol(), sessiontest.NewFakeProtocol()
	f.InterruptErr = ErrNoInterrupt
	if err := s.enterProtocol(context.Background(), f.Start(again)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	f.TurnStarted("")
	seq, _ := waitLine(t, s, "waited")
	if err := s.Interrupt(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	waitLine(t, s, "after")
	runTurn(t, again, 1)
	if got := sentTexts(again); !slices.Equal(got, []string{"after"}) || len(f.Sent()) != 0 {
		t.Fatalf("written to the new child %q, to the old %q", got, sentTexts(f))
	}
	if err := heldAct(s, attachRole(t, s, RoleControl), seq, proto.HeldSend); err != nil {
		t.Fatal(err)
	}
	waitCalls(t, again, "Send it now", sends(2))
}

// Lines sent now go in the order they were written, after the lines that
// already wait, whichever was pressed first; and a second Stop holds them
// again.
func TestSendItNowKeepsTheOrder(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.TurnStarted("")
	a, aWord := waitLine(t, s, "a")
	b, _ := waitLine(t, s, "b")
	stopTurn(t, s, f)
	sub := attachRole(t, s, RoleControl)
	f.TurnStarted("")
	waitLine(t, s, "new")
	for _, seq := range []uint64{b, a} {
		if err := heldAct(s, sub, seq, proto.HeldSend); err != nil {
			t.Fatal(err)
		}
		if e := entryOf(t, s, seq); e.State != PromptQueued {
			t.Fatalf("sent now during a turn, the line is %q", e.State)
		}
	}
	f.TurnEnded("done", Usage{})
	runTurn(t, f, 1)
	waitCalls(t, f, "a's write", sends(2))
	f.Accepted(f.Sent()[1].Ref)
	if w := takeWord(t, aWord); w.err != nil || !w.res.Entered {
		t.Fatalf("a's word %+v", w)
	}
	f.TurnStarted("")
	stopTurn(t, s, f)
	if e := entryOf(t, s, b); e.State != PromptHeld {
		t.Fatalf("after a second Stop b is %q", e.State)
	}
	if err := heldAct(s, sub, b, proto.HeldSend); err != nil {
		t.Fatal(err)
	}
	runTurn(t, f, 3)
	if got := sentTexts(f); !slices.Equal(got, []string{"new", "a", "b"}) {
		t.Fatalf("written %q", got)
	}
}

// A line taken back was never written, its sender told so; nothing acts on
// it again.
func TestTakeItBack(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.TurnStarted("")
	seq, words := waitLine(t, s, "waited")
	sub := attachRole(t, s, RoleControl)
	if err := heldAct(s, sub, seq, proto.HeldTakeBack); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("a line that only waits taken back: %v", err)
	}
	stopTurn(t, s, f)
	if err := heldAct(s, sub, seq, proto.HeldTakeBack); err != nil {
		t.Fatal(err)
	}
	if w := takeWord(t, words); !errors.Is(w.err, ErrTakenBack) {
		t.Fatalf("its word %+v", w)
	}
	if e := entryOf(t, s, seq); e.State != PromptWithdrawn {
		t.Fatalf("its entry is %q", e.State)
	}
	if err := heldAct(s, sub, seq, proto.HeldSend); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("sent once taken back: %v", err)
	}
	waitLine(t, s, "after")
	runTurn(t, f, 1)
	if got := sentTexts(f); !slices.Equal(got, []string{"after"}) {
		t.Fatalf("written %q", got)
	}
}

// Who may write may act on a held line, and nobody else: a view role never,
// and on a chat that takes the operator's own lines alone, no other.
func TestWhoActsOnAHeldLine(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.TurnStarted("")
	seq, _ := waitLine(t, s, "waited")
	stopTurn(t, s, f)
	if err := heldAct(s, attachRole(t, s, RoleView), seq, proto.HeldTakeBack); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("a view role: %v", err)
	}
	s.mu.Lock()
	s.way.Load().operatorOnly = true
	s.mu.Unlock()
	if err := heldAct(s, attachRole(t, s, RoleControl), seq, proto.HeldSend); !errors.Is(err, ErrOperatorOnly) {
		t.Fatalf("a controller whose lines cannot reach the chat: %v", err)
	}
	if e := entryOf(t, s, seq); e.State != PromptHeld || len(f.Sent()) != 0 {
		t.Fatalf("a refused act changed the line: %q, written %q", e.State, sentTexts(f))
	}
}

// A move to the terminal does not wait for a held line: it is made at the
// press, the line ends never sent, and nothing of it reaches the terminal.
func TestAMoveEndsTheHeldLine(t *testing.T) {
	s, _ := movable(t, 0)
	ts := &terminals{}
	ts.cleanup(t)
	f := sessiontest.NewFakeProtocol()
	toChat(t, s, f, ts)
	f.TurnStarted("")
	seq, words := waitLine(t, s, "waited")
	stopTurn(t, s, f)
	st, err := s.SwapWay(WayTerminal, MoveStarts{Terminal: ts.start})
	if err != nil || !st.Moving {
		t.Fatalf("SwapWay with a line held = %+v, %v", st, err)
	}
	if w := takeWord(t, words); !errors.Is(w.err, ErrMoving) || w.res.Written {
		t.Fatalf("the held line's word %+v", w)
	}
	settled(t, s)
	if s.Way() != WayTerminal {
		t.Fatalf("way %q", s.Way())
	}
	if e := entryOf(t, s, seq); e.State != PromptWithdrawn {
		t.Fatalf("its entry is %q", e.State)
	}
	if n := len(ts.procs[0].input); n != 0 || len(f.Sent()) != 0 {
		t.Fatalf("%d writes to the terminal, written to the chat %q", n, sentTexts(f))
	}
}

// A session that ends tells a held line's sender so, as a waiting one's.
func TestTheEndEndsAHeldLine(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.TurnStarted("")
	_, words := waitLine(t, s, "waited")
	stopTurn(t, s, f)
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := takeWord(t, words); !errors.Is(w.err, ErrSessionEnded) {
		t.Fatalf("its word %+v", w)
	}
}

// Held lines take places of those that wait, never of one that goes at
// once.
func TestHeldLinesBound(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.TurnStarted("")
	for i := range MaxQueuedMessages {
		waitLine(t, s, fmt.Sprintf("m%d", i))
	}
	stopTurn(t, s, f)
	waitLine(t, s, "at once")
	waitCalls(t, f, "the write", sends(1))
	f.Accepted(f.Sent()[0].Ref)
	f.TurnStarted("")
	if _, err := s.Submit(context.Background(), Submission{Text: "one more to wait"}); !errors.Is(err, ErrTooManyQueued) {
		t.Fatalf("one more to wait beside sixteen held: %v", err)
	}
}

// A held line's entry is never dropped for newer ones, and every viewer that
// attaches is sent it.
func TestAHeldLineStaysShown(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.TurnStarted("")
	seq, _ := waitLine(t, s, "waited")
	stopTurn(t, s, f)
	s.mu.Lock()
	var out applied
	for range MaxTranscriptEntries + 5 {
		s.addEntryLocked(TranscriptEntry{Kind: EntryNotice, Code: "test", Words: "newer"}, &out)
	}
	mark := s.transcript.mark
	frames := s.transcriptReplayLocked(mark)
	s.mu.Unlock()
	if e := entryOf(t, s, seq); e.State != PromptHeld {
		t.Fatalf("the held line is %q", e.State)
	}
	if len(frames) != 1 || !strings.Contains(string(frames[0]), `"state":"held"`) {
		t.Fatalf("a viewer holding every mark is sent %d frames, not the held line", len(frames))
	}
	if err := heldAct(s, attachRole(t, s, RoleControl), seq, proto.HeldTakeBack); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if re := s.transcript.find(seq); re != nil && re.pinned {
		t.Fatal("a line taken back is still kept past the bounds")
	}
}
