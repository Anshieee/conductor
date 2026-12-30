package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session/sessiontest"
)

// A question the agent asks without stopping its turn (standing.go).

// drink is such a question, of three choices.
func drink(ref string) Asked {
	return Asked{Ref: ref, Text: "Which drink?\n- Tea\n- Coffee\n- Water", Questions: []AskedPart{{Title: "Which drink?", Options: []string{"Tea", "Coffee", "Water"}}}}
}

// twoAsked is one of two parts, which no card shows.
func twoAsked(ref string) Asked {
	q := drink(ref)
	q.Text += "\n\nWhich size?\n- Small\n- Large"
	q.Questions = append(q.Questions, AskedPart{Title: "Which size?", Options: []string{"Small", "Large"}})
	return q
}

// standingSession is a chat of an agent that takes the operator's own lines
// alone, its turn under way, with the operator's own chat connection.
func standingSession(t *testing.T) (*Local, *sessiontest.FakeProtocol, *Subscription) {
	t.Helper()
	s, _ := newLocalWith(t, Options{ScrollbackBytes: 4096, AcceptWait: time.Hour})
	f := sessiontest.NewFakeProtocol()
	f.IsOperatorOnly = true
	if err := s.enterProtocol(context.Background(), f.Start()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	op, _ := attachAs(t, s, operatorChat)
	f.TurnStarted("")
	return s, f, op
}

func say(t *testing.T, s *Local, by *Subscription, text string) TranscriptEntry {
	t.Helper()
	var seq uint64
	_, err := s.Submit(context.Background(), Submission{Text: text, By: by, Entry: func(n uint64) { seq = n }})
	mustPending(t, err)
	return entryOf(t, s, seq)
}

// awaitSent waits for the nth message and says it was the text, sent into the
// turn (now) or as one of its own; the agent then takes it.
func awaitSent(t *testing.T, f *sessiontest.FakeProtocol, n int, text string, now bool) Message {
	t.Helper()
	waitCalls(t, f, fmt.Sprintf("message %d", n), sends(n))
	m := f.Sent()[n-1]
	if m.Text != text || m.Now != now {
		t.Fatalf("message %d is %+v, want %q, now %v", n, m, text, now)
	}
	return m
}

func needsYou(s *Local) bool {
	att := s.Info().Attention
	return att.State == AttentionNeedsInput && att.Source == SourceProtocol && att.Kind == KindPermission && att.Message == AsksWords
}

// The four steps of the owner's walk: a question, a line that is no answer,
// the agent's plain reply, the answer itself: neither line waits, whatever
// runs meanwhile, and the first of them ended the question.
func TestNoLineWaitsOnceTheAgentAskedInItsTurn(t *testing.T) {
	s, f, op := standingSession(t)
	if needsYou(s) {
		t.Fatal("needs you before anything was asked")
	}
	f.Asked(twoAsked("q1"))
	if !needsYou(s) {
		t.Fatalf("the row says %+v", s.Info().Attention)
	}
	f.ToolStarted(ToolStep{Ref: "c1", Name: "Bash", Input: []byte(`{"command":"ls"}`)})
	f.ToolEnded("c1", ToolResult{Status: ToolOK})
	f.Text("t1", "Still working.", true)
	if !needsYou(s) {
		t.Fatalf("a step took the question away: %+v", s.Info().Attention)
	}
	first := say(t, s, op, "what sizes are there?")
	if first.State != PromptWritten || first.Turn != 1 {
		t.Fatalf("the first line %+v", first)
	}
	if s.Info().Attention.State != AttentionWorking {
		t.Fatalf("still asking after a line: %+v", s.Info().Attention)
	}
	f.Accepted(awaitSent(t, f, 1, "what sizes are there?", true).Ref)
	f.Text("t2", "Small and large.", true)
	second := say(t, s, op, "Tea, large")
	if second.State != PromptWritten || second.Turn != 1 {
		t.Fatalf("the second line %+v", second)
	}
	f.Accepted(awaitSent(t, f, 2, "Tea, large", true).Ref)
	if e := entryOf(t, s, second.Seq); e.State != PromptAccepted {
		t.Fatalf("the second line taken %+v", e)
	}
	f.TurnEnded("done", Usage{})
	if att := s.Info().Attention; att.State != AttentionDone {
		t.Fatalf("after the turn %+v", att)
	}
}

// A turn's end leaves the question standing: the row keeps saying so, the
// next line is its answer and a turn of its own, and in a later turn that a
// waiting line began the answer goes at once as well.
func TestAQuestionOutlivesItsTurn(t *testing.T) {
	s, f, op := standingSession(t)
	f.Asked(twoAsked("q1"))
	f.TurnEnded("done", Usage{})
	if !needsYou(s) {
		t.Fatalf("the turn's end took it: %+v", s.Info().Attention)
	}
	f.TurnStarted("")
	f.TurnEnded("error", Usage{})
	if !needsYou(s) {
		t.Fatalf("a later turn's end took it: %+v", s.Info().Attention)
	}
	line := say(t, s, op, "Tea")
	if line.State != PromptWritten || line.Turn != 3 {
		t.Fatalf("the answer %+v", line)
	}
	if s.Info().Attention.State == AttentionNeedsInput {
		t.Fatal("still asking once answered")
	}
	f.Accepted(awaitSent(t, f, 1, "Tea", false).Ref)
	// Taken, its turn not yet begun: under way all the same. Nothing was
	// asked in it: today's rule.
	s.mu.Lock()
	busy := s.way.Load().busyLocked()
	s.mu.Unlock()
	if !busy {
		t.Fatal("at rest between the answer taken and its turn")
	}
	if e := say(t, s, op, "later"); e.State != PromptQueued {
		t.Fatalf("a line of a turn that asked nothing %+v", e)
	}
	f.TurnStarted("")
	if len(f.Sent()) != 1 {
		t.Fatalf("sent %+v", f.Sent())
	}
}

// In a later turn than the question's the answer goes in at once.
func TestAnAnswerGoesIntoALaterTurn(t *testing.T) {
	s, f, op := standingSession(t)
	f.Asked(twoAsked("q1"))
	f.TurnEnded("done", Usage{})
	f.TurnStarted("")
	if e := say(t, s, op, "Tea"); e.State != PromptWritten || e.Turn != 2 {
		t.Fatalf("the answer %+v", e)
	}
	awaitSent(t, f, 1, "Tea", true)
}

// A line that waited from before the question goes on waiting, ends nothing
// and is not the answer; the answer goes before it.
func TestALineFromBeforeTheQuestionWaitsAndEndsNothing(t *testing.T) {
	s, f, op := standingSession(t)
	old := say(t, s, op, "from before")
	f.Asked(twoAsked("q1"))
	if e := entryOf(t, s, old.Seq); e.State != PromptQueued || !needsYou(s) || len(f.Sent()) != 0 {
		t.Fatalf("the old line %+v, the row %+v, sent %+v", e, s.Info().Attention, f.Sent())
	}
	f.TurnEnded("done", Usage{})
	f.Accepted(awaitSent(t, f, 1, "from before", false).Ref)
	if !needsYou(s) {
		t.Fatal("a line from before the question ended it")
	}
	f.TurnStarted("")
	say(t, s, op, "Tea")
	awaitSent(t, f, 2, "Tea", true)
	if needsYou(s) {
		t.Fatal("the answer left it standing")
	}
}

// A line refused because its turn ended goes once more as a turn of its own,
// behind those that wait and never shown as waiting where none does; one
// refused for another reason waits for its turn's end; neither is lost or
// sent twice.
func TestARefusedLineGoesAsATurnOfItsOwn(t *testing.T) {
	s, f, op := standingSession(t)
	old := say(t, s, op, "from before")
	f.Asked(twoAsked("q1"))
	late := say(t, s, op, "Tea")
	m := awaitSent(t, f, 1, "Tea", true)
	f.TurnEnded("done", Usage{})
	f.NotTaken(m.Ref, true)
	if e := entryOf(t, s, late.Seq); e.State != PromptQueued {
		t.Fatalf("behind a line that waits it is %+v", e)
	}
	f.Accepted(awaitSent(t, f, 2, "from before", false).Ref)
	f.TurnStarted("")
	if e := entryOf(t, s, old.Seq); e.State != PromptAccepted {
		t.Fatalf("the old line %+v", e)
	}
	f.TurnEnded("done", Usage{})
	f.Accepted(awaitSent(t, f, 3, "Tea", false).Ref)
	f.TurnStarted("")

	// Alone: shown as sent throughout, whatever the driver finds.
	f.Asked(twoAsked("q2"))
	next := say(t, s, op, "Water")
	m = awaitSent(t, f, 4, "Water", true)
	f.TurnEnded("done", Usage{})
	f.NotTaken(m.Ref, true)
	awaitSent(t, f, 5, "Water", false)
	if e := entryOf(t, s, next.Seq); e.State != PromptWritten {
		t.Fatalf("the refused line %+v", e)
	}
	f.Accepted(f.Sent()[4].Ref)
	f.TurnStarted("")

	// Refused by a turn that runs on: it waits for its end.
	f.Asked(twoAsked("q3"))
	kept := say(t, s, op, "Milk")
	m = awaitSent(t, f, 6, "Milk", true)
	f.NotTaken(m.Ref, false)
	if e := entryOf(t, s, kept.Seq); e.State != PromptQueued || len(f.Sent()) != 6 {
		t.Fatalf("refused by a turn that runs on %+v, sent %d", e, len(f.Sent()))
	}
	f.TurnEnded("done", Usage{})
	awaitSent(t, f, 7, "Milk", false)
	if len(f.Sent()) != 7 {
		t.Fatalf("sent %+v", f.Sent())
	}
}

// A driver that finds no turn to write into sends nothing, and the line is a
// turn of its own.
func TestALineThatFindsNoTurnStartsOne(t *testing.T) {
	s, f, op := standingSession(t)
	f.NowErr = ErrNotRunning
	var ended bool
	f.BeforeSend = func(m Message) {
		if m.Now && !ended {
			// The turn ends as the line is on its way.
			ended = true
			go f.TurnEnded("done", Usage{})
			for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				s.mu.Lock()
				in := s.way.Load().inTurn
				s.mu.Unlock()
				if !in {
					return
				}
			}
		}
	}
	f.Asked(twoAsked("q1"))
	line := say(t, s, op, "Tea")
	awaitSent(t, f, 2, "Tea", false)
	if e := entryOf(t, s, line.Seq); e.State != PromptWritten {
		t.Fatalf("the line %+v", e)
	}
}

// Stop ends the question at once, and what is sent then waits for the end of
// the turn it stopped.
func TestStopEndsAStandingQuestion(t *testing.T) {
	s, f, op := standingSession(t)
	f.Asked(twoAsked("q1"))
	if err := s.Interrupt(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	if needsYou(s) {
		t.Fatal("Stop left the question")
	}
	if e := say(t, s, op, "something else"); e.State != PromptQueued {
		t.Fatalf("a line after Stop %+v", e)
	}
	f.TurnEnded("interrupted", Usage{})
	awaitSent(t, f, 1, "something else", false)
	// A question whose turn the agent says was stopped goes with it.
	f.TurnStarted("")
	f.Asked(twoAsked("q2"))
	f.TurnEnded("interrupted", Usage{})
	if needsYou(s) {
		t.Fatal("a stopped turn left the question")
	}
}

// A second question takes the first's place, under an id of its own; one
// answer ends it.
func TestASecondQuestionTakesTheFirstsPlace(t *testing.T) {
	s, f, op := standingSession(t)
	f.Asked(twoAsked("q1"))
	one := s.Info().Attention.ID
	f.Asked(twoAsked("q2"))
	if two := s.Info().Attention.ID; !needsYou(s) || two == one {
		t.Fatalf("the second question %+v", s.Info().Attention)
	}
	say(t, s, op, "Tea")
	if needsYou(s) {
		t.Fatal("one answer left a question standing")
	}
}

// Nobody but the operator's own chat connection answers: every other line is
// refused as on any chat of Codex's, nothing written, the question standing.
func TestOnlyTheOperatorsLineAnswersAStandingQuestion(t *testing.T) {
	s, f, op := standingSession(t)
	f.Asked(twoAsked("q1"))
	id := s.Info().Attention.ID
	for name, o := range map[string]AttachOptions{
		"a control link": {Role: RoleControl, LinkID: "l1", Name: "Guest", ViewerSocket: true},
		"a host's owner": {Role: RoleControl, Name: "Ada", Owner: true},
		"a quiet one":    {Role: RoleControl, Name: "Ada", Owner: true, ViewerSocket: true, ChatOnly: true},
		"another person": {Role: RoleControl, Name: "Bo", ViewerSocket: true},
	} {
		by, _ := attachAs(t, s, o)
		if _, err := s.Submit(context.Background(), Submission{Text: "Tea", By: by}); !errors.Is(err, ErrOperatorOnly) {
			t.Errorf("%s: Submit = %v", name, err)
		}
	}
	if _, err := s.Submit(context.Background(), Submission{Text: "Tea", ByName: "Conductor"}); !errors.Is(err, ErrOperatorOnly) {
		t.Errorf("Conductor's own line = %v", err)
	}
	// Nothing answers it by its id but its card.
	if _, err := s.Submit(context.Background(), Submission{Text: "Tea", By: op, Question: id}); !errors.Is(err, ErrPermissionCard) {
		t.Errorf("a line naming it = %v", err)
	}
	if len(f.Sent()) != 0 || !needsYou(s) {
		t.Fatalf("sent %+v, the row %+v", f.Sent(), s.Info().Attention)
	}
}

// A question holds no move to the terminal, and goes with the chat; an agent
// started again has none either.
func TestAQuestionGoesWithItsChat(t *testing.T) {
	s, f, _ := standingSession(t)
	f.Asked(twoAsked("q1"))
	f.TurnEnded("done", Usage{})
	if why, ok := s.atRestWhy(); !ok {
		t.Fatalf("a question holds the move: %q", why)
	}
	if _, err := s.leaveProtocol(context.Background()); err != nil {
		t.Fatal(err)
	}
	if needsYou(s) {
		t.Fatal("the question outlived its chat")
	}

	s2, _ := newLocalWith(t, Options{ScrollbackBytes: 4096, AcceptWait: time.Hour})
	g, next := sessiontest.NewFakeProtocol(), sessiontest.NewFakeProtocol()
	g.InterruptErr = ErrNoInterrupt
	if err := s2.enterProtocol(context.Background(), g.Start(next)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Stop(context.Background()) })
	g.TurnStarted("")
	g.Asked(twoAsked("q1"))
	if err := s2.Interrupt(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if needsYou(s2) {
		t.Fatal("the question outlived its agent")
	}
}

// Lines sent as the question stands have places beside those that wait, and
// a bound of their own.
func TestLinesSentIntoATurnAreBounded(t *testing.T) {
	s, f, op := standingSession(t)
	for i := range MaxQueuedMessages {
		say(t, s, op, fmt.Sprintf("m%d", i))
	}
	f.Asked(twoAsked("q1"))
	say(t, s, op, "Tea")
	awaitSent(t, f, 1, "Tea", true)
	// The agent answers nothing: what is sent now waits for its word.
	for i := range MaxQueuedMessages {
		say(t, s, op, fmt.Sprintf("n%d", i))
	}
	if _, err := s.Submit(context.Background(), Submission{Text: "one too many", By: op}); !errors.Is(err, ErrTooManyQueued) {
		t.Fatalf("past the bound = %v", err)
	}
	if n := len(f.Sent()); n != 1 {
		t.Fatalf("%d written before the first was taken", n)
	}
}

// A held line sent on as the question stands is its answer, sent at once.
func TestAHeldLineSentOnAnswersAStandingQuestion(t *testing.T) {
	s, f, op := standingSession(t)
	line := say(t, s, op, "Tea")
	if err := s.Interrupt(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	f.TurnEnded("interrupted", Usage{})
	held := entryOf(t, s, line.Seq)
	if held.State != PromptHeld {
		t.Fatalf("held %+v", held)
	}
	f.TurnStarted("")
	f.Asked(twoAsked("q1"))
	if err := s.HeldLine(op, proto.HeldLine{ReqID: "r1", Seq: held.Seq, Rev: held.Rev, Act: proto.HeldSend}); err != nil {
		t.Fatal(err)
	}
	awaitSent(t, f, 1, "Tea", true)
	if needsYou(s) || !slices.Contains([]string{PromptWritten, PromptAccepted}, entryOf(t, s, line.Seq).State) {
		t.Fatalf("the row %+v, the line %+v", s.Info().Attention, entryOf(t, s, line.Seq))
	}
}
