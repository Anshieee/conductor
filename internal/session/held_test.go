package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session/sessiontest"
)

// waitLine submits text as a person of its own and answers its entry's seq and its later word.
func waitLine(t *testing.T, s *Local, text string) (uint64, chan finishWord) {
	t.Helper()
	return waitLineOf(t, s, Submission{Text: text, By: attachRole(t, s, RoleControl)})
}

func waitLineOf(t *testing.T, s *Local, sub Submission) (uint64, chan finishWord) {
	t.Helper()
	var seq uint64
	words := make(chan finishWord, 1)
	sub.Finished, sub.Entry = finishedInto(words), func(n uint64) { seq = n }
	_, err := s.Submit(context.Background(), sub)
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

// heldAct presses act on the line as it shows now.
func heldAct(s *Local, sub *Subscription, seq uint64, act string) error {
	s.mu.Lock()
	rev := s.transcript.find(seq).e.Rev
	s.mu.Unlock()
	return heldActAt(s, sub, seq, rev, act)
}

func heldActAt(s *Local, sub *Subscription, seq uint64, rev uint32, act string) error {
	return s.HeldLine(sub, proto.HeldLine{T: proto.CtlHeldLine, ReqID: "h", Seq: seq, Rev: rev, Act: act})
}

// operatorOf is the operator's own chat connection.
func operatorOf(t *testing.T, s *Local) *Subscription {
	t.Helper()
	sub, _ := attachAs(t, s, AttachOptions{Role: RoleControl, Name: "Ada", Owner: true, ViewerSocket: true})
	return sub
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
	if err := heldAct(s, operatorOf(t, s), seq, proto.HeldSend); err != nil {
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
	sub := operatorOf(t, s)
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
	sub := operatorOf(t, s)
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

// A held line is its writer's and the operator's to act on, and nobody
// else's: refused, the line stays held.
func TestWhoActsOnAHeldLine(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	operator := operatorOf(t, s)
	var gone atomic.Bool
	link := linkedController(t, s, newChanSink(false), &gone)
	other := linkedController(t, s, newChanSink(false), &gone)
	f.TurnStarted("")
	theirs, _ := waitLineOf(t, s, Submission{Text: "the operator's", By: operator})
	a, aWord := waitLineOf(t, s, Submission{Text: "the link's, back", By: link})
	b, _ := waitLineOf(t, s, Submission{Text: "the link's, sent", By: link})
	c, _ := waitLineOf(t, s, Submission{Text: "the link's, by the operator", By: link})
	stopTurn(t, s, f)
	for _, act := range []string{proto.HeldSend, proto.HeldTakeBack} {
		if err := heldAct(s, attachRole(t, s, RoleView), theirs, act); !errors.Is(err, ErrReadOnly) {
			t.Fatalf("a view role's %s: %v", act, err)
		}
		if err := heldAct(s, link, theirs, act); !errors.Is(err, ErrNotYours) {
			t.Fatalf("a link's %s on the operator's line: %v", act, err)
		}
		if err := heldAct(s, other, a, act); !errors.Is(err, ErrNotYours) {
			t.Fatalf("another link's %s: %v", act, err)
		}
	}
	if e := entryOf(t, s, theirs); e.State != PromptHeld || len(f.Sent()) != 0 {
		t.Fatalf("a refused act changed the line: %q, written %q", e.State, sentTexts(f))
	}
	if err := heldAct(s, link, a, proto.HeldTakeBack); err != nil {
		t.Fatal(err)
	}
	if w := takeWord(t, aWord); !errors.Is(w.err, ErrTakenBack) {
		t.Fatalf("its word %+v", w)
	}
	if err := heldAct(s, link, b, proto.HeldSend); err != nil {
		t.Fatal(err)
	}
	runTurn(t, f, 1)
	if err := heldAct(s, operator, c, proto.HeldSend); err != nil {
		t.Fatal(err)
	}
	runTurn(t, f, 2)
	if got := sentTexts(f); !slices.Equal(got, []string{"the link's, sent", "the link's, by the operator"}) {
		t.Fatalf("written %q", got)
	}
	if e := entryOf(t, s, c); e.By != "person" || e.ByName != "linked" {
		t.Fatalf("sent by the operator, the link's line is by %q %q", e.By, e.ByName)
	}
}

// A line sent now keeps its writer's standing: its link revoked before the
// turn under way ends, it is never written, whoever sent it.
func TestAHeldLineSentKeepsItsWritersStanding(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	var gone atomic.Bool
	link := linkedController(t, s, newChanSink(false), &gone)
	f.TurnStarted("")
	a, aWord := waitLineOf(t, s, Submission{Text: "sent by its writer", By: link})
	b, bWord := waitLineOf(t, s, Submission{Text: "sent by the operator", By: link})
	stopTurn(t, s, f)
	f.TurnStarted("")
	if err := heldAct(s, link, a, proto.HeldSend); err != nil {
		t.Fatal(err)
	}
	if err := heldAct(s, operatorOf(t, s), b, proto.HeldSend); err != nil {
		t.Fatal(err)
	}
	gone.Store(true)
	f.TurnEnded("done", Usage{})
	for _, words := range []chan finishWord{aWord, bWord} {
		if w := takeWord(t, words); !errors.Is(w.err, ErrRevoked) || w.res.Written {
			t.Fatalf("its word %+v", w)
		}
	}
	if n := len(f.Sent()); n != 0 {
		t.Fatalf("written %q", sentTexts(f))
	}
}

// A held line for the agent to expand is sent only by a connection that
// could submit it so; the operator's other one may still take it back.
func TestAHeldLineToExpandIsSentAsItCouldBeSubmitted(t *testing.T) {
	s, _ := newLocalWith(t, Options{ScrollbackBytes: 4096})
	f := sessiontest.NewFakeProtocol()
	f.IsVerbatim = true
	if err := s.enterProtocol(context.Background(), f.Start()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	operator := operatorOf(t, s)
	quiet, _ := attachAs(t, s, AttachOptions{Role: RoleControl, Name: "Ada", Owner: true, ViewerSocket: true, ChatOnly: true})
	f.TurnStarted("")
	a, _ := waitLineOf(t, s, Submission{Text: "/compact", By: operator, Expand: true})
	b, _ := waitLineOf(t, s, Submission{Text: "/clear", By: operator, Expand: true})
	stopTurn(t, s, f)
	if err := heldAct(s, attachRole(t, s, RoleControl), a, proto.HeldSend); !errors.Is(err, ErrNotYours) {
		t.Fatalf("another controller's: %v", err)
	}
	if err := heldAct(s, quiet, a, proto.HeldSend); !errors.Is(err, ErrNoExpand) {
		t.Fatalf("one that may not ask to expand: %v", err)
	}
	if e := entryOf(t, s, a); e.State != PromptHeld {
		t.Fatalf("a refused act changed the line: %q", e.State)
	}
	if err := heldAct(s, quiet, b, proto.HeldTakeBack); err != nil {
		t.Fatal(err)
	}
	if err := heldAct(s, operator, a, proto.HeldSend); err != nil {
		t.Fatal(err)
	}
	waitCalls(t, f, "its write", sends(1))
	if m := f.Sent()[0]; m.Text != "/compact" || !m.Expand {
		t.Fatalf("written %+v", m)
	}
}

// A Stop holds the lines of the chat's own box alone: everything else that
// waited is written as the stopped turn ends, in its order, and nobody takes
// it back.
func TestAStopHoldsOnlyTheBoxsLines(t *testing.T) {
	var gone atomic.Bool
	for _, c := range []struct {
		name string
		text string
		// waits puts the line in the queue behind the turn.
		waits func(t *testing.T, s *Local, words func(SubmitResult, error))
	}{
		{"a line its connection asks no entry of", "a comment", func(t *testing.T, s *Local, words func(SubmitResult, error)) {
			_, err := s.Submit(context.Background(), Submission{Text: "a comment", By: operatorOf(t, s), Finished: words})
			mustPending(t, err)
		}},
		{"a run's own line", "a run's prompt", func(t *testing.T, s *Local, words func(SubmitResult, error)) {
			_, err := s.Submit(context.Background(), Submission{Text: "a run's prompt", ByName: "crew", Finished: words})
			mustPending(t, err)
		}},
		{"an answer from a chat's connection", "Postgres", func(t *testing.T, s *Local, words func(SubmitResult, error)) {
			q := reported(t, s, "Which database?")
			_, err := s.Submit(context.Background(), Submission{Text: "Postgres", By: operatorOf(t, s), Question: q.ID, Finished: words, Entry: func(uint64) {}})
			mustPending(t, err)
		}},
		{"a run's answer to a decision", "Approve", func(t *testing.T, s *Local, words func(SubmitResult, error)) {
			q := askDecision(t, s, "dr-7", "Ship the schema change?")
			_, err := s.Submit(context.Background(), Submission{Text: "Approve", ByName: "Nate", ByPerson: true, Question: q.ID, Decision: "dr-7", Finished: words})
			mustPending(t, err)
		}},
		{"a message passed on from People", "from People", func(t *testing.T, s *Local, _ func(SubmitResult, error)) {
			link := linkedController(t, s, newChanSink(false), &gone)
			m, err := s.Chat(link, proto.ChatPost{Text: "from People"})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ChatSend(context.Background(), link, proto.ChatSend{Ref: m.ID}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, f := protocolSession(t, Options{})
			f.TurnStarted("")
			box, _ := waitLine(t, s, "the box's")
			words := make(chan finishWord, 1)
			c.waits(t, s, finishedInto(words))
			other := lastPrompt(t, s).Seq
			if err := s.Interrupt(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
			if e := entryOf(t, s, box); e.State != PromptHeld {
				t.Fatalf("the box's line is %q", e.State)
			}
			if e := entryOf(t, s, other); e.State != PromptQueued {
				t.Fatalf("the other line is %q", e.State)
			}
			if err := heldAct(s, operatorOf(t, s), other, proto.HeldTakeBack); !errors.Is(err, ErrNotHeld) {
				t.Fatalf("taken back: %v", err)
			}
			f.TurnEnded("interrupted", Usage{})
			waitCalls(t, f, "its write", sends(1))
			m := f.Sent()[0]
			f.Accepted(m.Ref)
			if !strings.Contains(m.Text, c.text) {
				t.Fatalf("written %q", m.Text)
			}
			if c.name != "a message passed on from People" {
				if w := takeWord(t, words); w.err != nil || !w.res.Entered {
					t.Fatalf("its word %+v", w)
				}
			}
			if e := entryOf(t, s, box); e.State != PromptHeld || len(f.Sent()) != 1 {
				t.Fatalf("the box's line is %q, written %q", e.State, sentTexts(f))
			}
		})
	}
}

// The operator is refused the sending of a line whose writer's link has
// ended, told why, the line still held; taking it back works.
func TestAHeldLineWhoseWriterIsGoneIsNotSent(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	var gone atomic.Bool
	operator := operatorOf(t, s)
	f.TurnStarted("")
	seq, words := waitLineOf(t, s, Submission{Text: "the link's", By: linkedController(t, s, newChanSink(false), &gone)})
	stopTurn(t, s, f)
	gone.Store(true)
	err := heldAct(s, operator, seq, proto.HeldSend)
	if !errors.Is(err, ErrWriterGone) {
		t.Fatalf("Send it now: %v", err)
	}
	if got := string(HeldLineWord("h", err)); !strings.Contains(got, `"code":"not_sent"`) || !strings.Contains(got, WriterGoneWords) {
		t.Fatalf("the operator is told %s", got)
	}
	if e := entryOf(t, s, seq); e.State != PromptHeld || len(words) != 0 {
		t.Fatalf("refused, the line is %q", e.State)
	}
	if err := heldAct(s, operator, seq, proto.HeldTakeBack); err != nil {
		t.Fatal(err)
	}
	if w := takeWord(t, words); !errors.Is(w.err, ErrTakenBack) || len(f.Sent()) != 0 {
		t.Fatalf("its word %+v, written %q", w, sentTexts(f))
	}
}

// With the transcript at its bound and the line its oldest entry, every
// window is still sent the line's last revision, and the entry may go after.
func TestAFullTranscriptSendsAHeldLinesEnd(t *testing.T) {
	for _, c := range []struct {
		name string
		want string
		end  func(t *testing.T, s *Local, f *sessiontest.FakeProtocol, seq uint64)
	}{
		{"taken back", PromptWithdrawn, func(t *testing.T, s *Local, _ *sessiontest.FakeProtocol, seq uint64) {
			if err := heldAct(s, operatorOf(t, s), seq, proto.HeldTakeBack); err != nil {
				t.Fatal(err)
			}
		}},
		{"the session's end", PromptWithdrawn, func(t *testing.T, s *Local, _ *sessiontest.FakeProtocol, _ uint64) {
			if err := s.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
		}},
		{"sent now", PromptWritten, func(t *testing.T, s *Local, f *sessiontest.FakeProtocol, seq uint64) {
			if err := heldAct(s, operatorOf(t, s), seq, proto.HeldSend); err != nil {
				t.Fatal(err)
			}
			waitCalls(t, f, "its write", sends(1))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, f := protocolSession(t, Options{})
			_, sink := attachAs(t, s, AttachOptions{Role: RoleView})
			f.TurnStarted("")
			seq, _ := waitLine(t, s, "waited")
			stopTurn(t, s, f)
			s.mu.Lock()
			for s.transcript.entries[0].e.Seq != seq {
				s.transcript.dropEntry(0)
			}
			// Filled to the byte: the last entry's words take what is left.
			for {
				n := min(MaxEntryText, MaxTranscriptBytes-s.transcript.bytes-200)
				if n <= 0 {
					break
				}
				s.transcript.add(TranscriptEntry{Kind: EntryText, Text: strings.Repeat("x", n)}, s.now())
			}
			last := s.transcript.entries[len(s.transcript.entries)-1].e.Seq
			s.transcript.revise(last, func(e *TranscriptEntry) { e.Text += strings.Repeat("x", MaxTranscriptBytes-s.transcript.bytes) })
			full := s.transcript.bytes
			s.mu.Unlock()
			if full < MaxTranscriptBytes-8 || full > MaxTranscriptBytes {
				t.Fatalf("the ring holds %d bytes of %d", full, MaxTranscriptBytes)
			}
			c.end(t, s, f, seq)
			if !waitFor(10*time.Second, func() bool { return strings.Contains(lastFrameOf(sink, seq), `"state":"`+c.want+`"`) }) {
				t.Fatalf("the viewer's last word of the line: %q", lastFrameOf(sink, seq))
			}
			if !waitFor(10*time.Second, func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				re := s.transcript.find(seq)
				return re == nil || !re.pinned
			}) {
				t.Fatal("the entry is still kept past the bounds")
			}
		})
	}
}

// lastFrameOf is the last frame of the entry seq a viewer was sent.
func lastFrameOf(sink *chanSink, seq uint64) string {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	for _, f := range slices.Backward(sink.frames) {
		if f[0] == proto.TypeTranscript && strings.Contains(string(f), fmt.Sprintf(`{"t":"entry","entry":{"seq":%d,`, seq)) {
			return string(f)
		}
	}
	return ""
}

// A press answers the hold it saw: once the line was sent and held again by
// another Stop, the first press repeated is refused.
func TestAPressNamesItsHold(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	operator := operatorOf(t, s)
	f.TurnStarted("")
	seq, _ := waitLine(t, s, "waited")
	stopTurn(t, s, f)
	f.TurnStarted("")
	first := entryOf(t, s, seq).Rev
	if err := heldActAt(s, operator, seq, first, proto.HeldSend); err != nil {
		t.Fatal(err)
	}
	stopTurn(t, s, f)
	for _, act := range []string{proto.HeldSend, proto.HeldTakeBack} {
		if err := heldActAt(s, operator, seq, first, act); !errors.Is(err, ErrNotHeld) {
			t.Fatalf("the first hold's %s repeated: %v", act, err)
		}
	}
	if e := entryOf(t, s, seq); e.State != PromptHeld || e.Rev == first {
		t.Fatalf("the line is %q at revision %d", e.State, e.Rev)
	}
	if err := heldAct(s, operator, seq, proto.HeldSend); err != nil {
		t.Fatal(err)
	}
	waitCalls(t, f, "its write", sends(1))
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

// A session that ends tells a held line's sender so, as a waiting one's,
// and its entry says it was never sent.
func TestTheEndEndsAHeldLine(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.TurnStarted("")
	seq, words := waitLine(t, s, "waited")
	stopTurn(t, s, f)
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := takeWord(t, words); !errors.Is(w.err, ErrSessionEnded) {
		t.Fatalf("its word %+v", w)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if re := s.transcript.find(seq); re == nil || re.e.State != PromptWithdrawn || re.pinned {
		t.Fatalf("its entry %+v", re)
	}
}

// Held lines take places of those that wait, never of one that goes at
// once.
func TestHeldLinesBound(t *testing.T) {
	s, _, f := protocolSession(t, Options{})
	f.TurnStarted("")
	by := attachRole(t, s, RoleControl)
	for i := range MaxQueuedMessages {
		waitLineOf(t, s, Submission{Text: fmt.Sprintf("m%d", i), By: by})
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
	if err := heldAct(s, operatorOf(t, s), seq, proto.HeldTakeBack); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if re := s.transcript.find(seq); re != nil && re.pinned {
		t.Fatal("a line taken back is still kept past the bounds")
	}
}
