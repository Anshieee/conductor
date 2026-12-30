package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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

// openCard is the last entry, a standing question's card.
func openCard(t *testing.T, s *Local) TranscriptEntry {
	t.Helper()
	e := lastEntry(t, s)
	if e.Kind != EntryPermission || e.State != PermissionOpen || e.Ask == nil || e.Question != s.Info().Attention.ID {
		t.Fatalf("the card %+v, the row %+v", e, s.Info().Attention)
	}
	return e
}

// One question of two to four choices is a card, in place of its words: its
// one answer is "answer", and a pick or the person's own words reach the
// driver at once as its reply, in the turn or, with none, as one of its own.
func TestAStandingQuestionIsAnsweredOnItsCard(t *testing.T) {
	s, f, op := standingSession(t)
	n := 0
	for _, c := range []struct {
		pick         int
		text, answer string
		ended        bool
	}{{2, "", "Coffee", false}, {0, `Milk, "warm"`, `Milk, "warm"`, false}, {3, "", "Water", true}} {
		n++
		f.Asked(drink(fmt.Sprintf("q%d", n)))
		if !needsYou(s) {
			t.Fatalf("the row %+v", s.Info().Attention)
		}
		e := openCard(t, s)
		if e.Ask.Text != "Which drink?\nTea\nCoffee\nWater" || !slices.Equal(e.Choices, []string{proto.PermissionAnswerQuestion}) || e.Call != "" || e.Turn != uint32(1) {
			t.Fatalf("the card %+v", e)
		}
		if c.ended {
			f.TurnEnded("done", Usage{})
			if e := entryOf(t, s, e.Seq); e.State != PermissionOpen {
				t.Fatalf("the turn's end closed it: %+v", e)
			}
		}
		if err := s.AnswerPermission(context.Background(), op, pickOf(e, c.pick, c.text)); err != nil {
			t.Fatal(err)
		}
		m := awaitSent(t, f, n, "", !c.ended)
		if m.Reply == nil || *m.Reply != (Reply{Ref: fmt.Sprintf("q%d", n), Question: "Which drink?", Answer: c.answer}) {
			t.Fatalf("the reply %+v", m.Reply)
		}
		f.Accepted(m.Ref)
		if e := entryOf(t, s, e.Seq); e.State != PermissionAllowed || e.Picked != c.pick || e.ByName != "Ada" {
			t.Fatalf("the card once answered %+v", e)
		}
		if needsYou(s) {
			t.Fatal("still asking once answered")
		}
		if err := s.AnswerPermission(context.Background(), op, pickOf(e, 1, "")); !errors.Is(err, ErrQuestionAnswered) {
			t.Fatalf("a second answer = %v", err)
		}
	}
	for _, e := range allEntries(t, s) {
		if e.Kind == EntryText || e.Kind == EntryPrompt {
			t.Fatalf("the question's words or the answer stand beside the card: %+v", e)
		}
		if strings.Contains(e.Summary+e.Text, "Milk") {
			t.Fatalf("a typed answer in the transcript: %+v", e)
		}
	}
	if len(f.Replies()) != 0 {
		t.Fatalf("a verdict was sent: %+v", f.Replies())
	}
}

// What no card shows stays the agent's text, whole, and needs you as well.
func TestAStandingQuestionWithNoCardStaysText(t *testing.T) {
	one := func(title string, options ...string) []AskedPart {
		return []AskedPart{{Title: title, Options: options}}
	}
	for name, parts := range map[string][]AskedPart{
		"two at once":       twoAsked("q").Questions,
		"one choice":        one("Which?", "a"),
		"five choices":      one("Which?", "a", "b", "c", "d", "e"),
		"no choice":         one("Which?"),
		"no words":          one(" ", "a", "b"),
		"none known":        nil,
		"two alike":         one("Which?", "a", "a"),
		"a blank choice":    one("Which?", "a", " "),
		"a control":         one("Which?\x1b[2J", "a", "b"),
		"a control in one":  one("Which?", "a", "b\x07"),
		"past the card's":   one(strings.Repeat("w", MaxAsked), "a", "b"),
		"a choice too long": one("Which?", "a", strings.Repeat("b", proto.MaxPermissionText+1)),
	} {
		t.Run(name, func(t *testing.T) {
			s, f, op := standingSession(t)
			f.Asked(Asked{Ref: "q1", Text: "the words", Questions: parts})
			if e := lastEntry(t, s); e.Kind != EntryText || e.Text != "the words" || !e.Final || !needsYou(s) {
				t.Fatalf("the entry %+v, the row %+v", e, s.Info().Attention)
			}
			say(t, s, op, "a")
			awaitSent(t, f, 1, "a", true)
			if needsYou(s) {
				t.Fatal("still asking")
			}
		})
	}
	// A card with no room in the chat's budget is text too.
	s, _ := newLocalWith(t, Options{ScrollbackBytes: 4096, MaxShownKept: 1})
	f := sessiontest.NewFakeProtocol()
	if err := s.enterProtocol(context.Background(), f.Start()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	f.TurnStarted("")
	f.Asked(drink("q1"))
	if e := lastEntry(t, s); e.Kind != EntryText || !needsYou(s) {
		t.Fatalf("with no room %+v", e)
	}
}

// How a card ends with no pick: answered by a line in the box, stopped,
// replaced, or its chat over; a turn that ends leaves it.
func TestHowAStandingCardEnds(t *testing.T) {
	for name, c := range map[string]struct {
		end        func(s *Local, f *sessiontest.FakeProtocol, op *Subscription)
		state, why string
		by         string
	}{
		"a line in the box": {func(s *Local, _ *sessiontest.FakeProtocol, op *Subscription) {
			_, _ = s.Submit(context.Background(), Submission{Text: "Tea", By: op})
		}, PermissionAllowed, "", "Ada"},
		"Stop": {func(s *Local, _ *sessiontest.FakeProtocol, op *Subscription) {
			_ = s.Interrupt(context.Background(), op)
		}, PermissionWithdrawn, TurnStoppedWords, ""},
		"another": {func(_ *Local, f *sessiontest.FakeProtocol, _ *Subscription) { f.Asked(drink("q2")) }, PermissionWithdrawn, QuestionOverWords, ""},
		"a move": {func(s *Local, _ *sessiontest.FakeProtocol, _ *Subscription) {
			_, _ = s.leaveProtocol(context.Background())
		}, PermissionWithdrawn, QuestionOverWords, ""},
		"the session's end": {func(s *Local, _ *sessiontest.FakeProtocol, _ *Subscription) { _ = s.Stop(context.Background()) }, PermissionDenied, EndedBeforeAnswerWords, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, op := standingSession(t)
			f.Asked(drink("q1"))
			card := openCard(t, s)
			c.end(s, f, op)
			if e := entryOf(t, s, card.Seq); e.State != c.state || e.Why != c.why || e.Picked != 0 || e.ByName != c.by {
				t.Fatalf("the card %+v", e)
			}
			if len(f.Replies()) != 0 {
				t.Fatalf("a verdict for a question no request waits on: %+v", f.Replies())
			}
		})
	}
}

// Who answers the card is who may send the chat a line, and only as it
// stands: any other connection, a deny, an allow, a choice it has not and
// another digest are refused, nothing written, the question open.
func TestWhatDoesNotAnswerAStandingCard(t *testing.T) {
	s, f, op := standingSession(t)
	f.Asked(drink("q1"))
	e := openCard(t, s)
	link, _ := attachAs(t, s, AttachOptions{Role: RoleControl, LinkID: "l1", Name: "Guest", ViewerSocket: true})
	host, _ := attachAs(t, s, AttachOptions{Role: RoleControl, Name: "Ada", Owner: true})
	quiet, _ := attachAs(t, s, AttachOptions{Role: RoleControl, Name: "Ada", Owner: true, ViewerSocket: true, ChatOnly: true})
	other := pickOf(e, 1, "")
	other.Sha256 = strings.Repeat("a", 64)
	deny := answerOf(e, proto.PermissionDeny)
	deny.CardSha256 = ""
	for name, c := range map[string]struct {
		by   *Subscription
		a    proto.PermissionAnswer
		want error
	}{
		"a link":           {link, pickOf(e, 1, ""), ErrNotAnswerer},
		"through a host":   {host, pickOf(e, 1, ""), ErrOperatorOnly},
		"a quiet one":      {quiet, pickOf(e, 1, ""), ErrOperatorOnly},
		"a deny":           {op, deny, ErrBadAnswer},
		"a fourth choice":  {op, pickOf(e, 4, ""), ErrBadAnswer},
		"another question": {op, other, ErrStaleRequest},
	} {
		if err := s.AnswerPermission(context.Background(), c.by, c.a); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if e := entryOf(t, s, e.Seq); e.State != PermissionOpen || len(f.Sent()) != 0 || !needsYou(s) {
		t.Fatalf("the card %+v, sent %+v", e, f.Sent())
	}
}

// An answer on the card its turn refuses is a turn of its own, the card as it
// was; one that never reached the agent is said lost.
func TestACardsAnswerIsNeverSilentlyLost(t *testing.T) {
	s, f, op := standingSession(t)
	f.Asked(drink("q1"))
	e := openCard(t, s)
	if err := s.AnswerPermission(context.Background(), op, pickOf(e, 1, "")); err != nil {
		t.Fatal(err)
	}
	m := awaitSent(t, f, 1, "", true)
	f.TurnEnded("done", Usage{})
	f.NotTaken(m.Ref, true)
	again := awaitSent(t, f, 2, "", false)
	if again.Reply == nil || *again.Reply != *m.Reply {
		t.Fatalf("sent again as %+v", again)
	}
	f.Accepted(again.Ref)
	f.TurnStarted("")
	if e := entryOf(t, s, e.Seq); e.State != PermissionAllowed || e.Picked != 1 || e.Turn != 1 {
		t.Fatalf("the card %+v", e)
	}
	f.Asked(drink("q2"))
	e = openCard(t, s)
	s.mu.Lock()
	f.SendErr = errors.New("a broken pipe")
	s.mu.Unlock()
	if err := s.AnswerPermission(context.Background(), op, pickOf(e, 1, "")); err != nil {
		t.Fatal(err)
	}
	waitCalls(t, f, "the failed write", sends(3))
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		got := entryOf(t, s, e.Seq)
		if got.State == PermissionWithdrawn && got.Why == RequestLostWords && got.Picked == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a lost answer's card %+v", got)
		}
	}
}

// pickNow answers the card that stands with its choice pick, and returns once
// the answer was sent as the nth message.
func pickNow(t *testing.T, s *Local, f *sessiontest.FakeProtocol, op *Subscription, pick, n int) Message {
	t.Helper()
	if err := s.AnswerPermission(context.Background(), op, pickOf(openCard(t, s), pick, "")); err != nil {
		t.Fatal(err)
	}
	waitCalls(t, f, fmt.Sprintf("message %d", n), sends(n))
	return f.Sent()[n-1]
}

// idleSender returns once the sender has looked at the queue as it is now and
// waits, with no wake left over: what comes next must wake it itself.
func idleSender(t *testing.T, s *Local) {
	t.Helper()
	p := s.way.Load()
	rests, goOn := make(chan struct{}), make(chan struct{})
	hook := func() {
		rests <- struct{}{}
		<-goOn
	}
	atRest := func() {
		t.Helper()
		select {
		case <-rests:
		case <-time.After(10 * time.Second):
			t.Fatal("the sender never rests")
		}
		select {
		case <-p.kick:
		default:
		}
	}
	s.senderRests.Store(&hook)
	p.wake()
	// This rest may end a look begun before; the next ends a whole one.
	atRest()
	p.wake()
	goOn <- struct{}{}
	atRest()
	s.senderRests.Store(nil)
	goOn <- struct{}{}
}

// A pick changes no entry when the turn refuses it or takes it: the sender is
// woken all the same, for the pick itself and for a line sent behind it.
func TestThePickWakesTheSender(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		s, f, op := standingSession(t)
		f.Asked(drink("q1"))
		m := pickNow(t, s, f, op, 1, 1)
		f.TurnEnded("done", Usage{})
		idleSender(t, s)
		f.NotTaken(m.Ref, true)
		waitCalls(t, f, "the refused pick again", sends(2))
		if again := f.Sent()[1]; again.Ref != m.Ref || again.Now {
			t.Fatalf("again %+v", again)
		}
	})
	t.Run("taken", func(t *testing.T) {
		s, f, op := standingSession(t)
		f.Asked(drink("q1"))
		m := pickNow(t, s, f, op, 1, 1)
		line := say(t, s, op, "and a biscuit")
		idleSender(t, s)
		f.Accepted(m.Ref)
		awaitSent(t, f, 2, "and a biscuit", true)
		if e := entryOf(t, s, line.Seq); e.State != PromptWritten {
			t.Fatalf("the line behind the pick %+v", e)
		}
	})
}

// Lines the turn refuses keep the order they were sent in: behind one that
// waited from before the question, before any sent later.
func TestRefusedLinesKeepTheirOrder(t *testing.T) {
	texts := func(f *sessiontest.FakeProtocol) []string {
		var out []string
		for _, m := range f.Sent() {
			out = append(out, m.Text)
		}
		return out
	}
	t.Run("the turn has ended", func(t *testing.T) {
		s, f, op := standingSession(t)
		f.Asked(twoAsked("q1"))
		say(t, s, op, "Tea")
		m := awaitSent(t, f, 1, "Tea", true)
		second := say(t, s, op, "no sugar")
		f.TurnEnded("done", Usage{})
		f.NotTaken(m.Ref, true)
		f.Accepted(awaitSent(t, f, 2, "Tea", false).Ref)
		// Never shown as waiting: it goes into the turn the first began.
		awaitSent(t, f, 3, "no sugar", true)
		if e := entryOf(t, s, second.Seq); e.State != PromptWritten {
			t.Fatalf("the second %+v", e)
		}
	})
	t.Run("behind an older line", func(t *testing.T) {
		s, f, op := standingSession(t)
		say(t, s, op, "from before")
		f.Asked(twoAsked("q1"))
		say(t, s, op, "Tea")
		m := awaitSent(t, f, 1, "Tea", true)
		second := say(t, s, op, "no sugar")
		f.TurnEnded("done", Usage{})
		f.NotTaken(m.Ref, true)
		// They wait for the older line's turn, and say so.
		if e := entryOf(t, s, second.Seq); e.State != PromptQueued {
			t.Fatalf("the second %+v", e)
		}
		for n, text := range []string{"from before", "Tea", "no sugar"} {
			f.Accepted(awaitSent(t, f, n+2, text, false).Ref)
			f.TurnStarted("")
			idleSender(t, s)
			if got := texts(f); len(got) != n+2 {
				t.Fatalf("sent %q", got)
			}
			f.TurnEnded("done", Usage{})
		}
	})
	t.Run("told before the turn's end, behind an older line", func(t *testing.T) {
		s, f, op := standingSession(t)
		say(t, s, op, "from before")
		f.Asked(twoAsked("q1"))
		say(t, s, op, "Tea")
		m := awaitSent(t, f, 1, "Tea", true)
		f.NotTaken(m.Ref, true)
		second := say(t, s, op, "no sugar")
		idleSender(t, s)
		if e := entryOf(t, s, second.Seq); e.State != PromptQueued {
			t.Fatalf("the second %+v", e)
		}
		f.TurnEnded("done", Usage{})
		for n, text := range []string{"from before", "Tea", "no sugar"} {
			f.Accepted(awaitSent(t, f, n+2, text, false).Ref)
			f.TurnStarted("")
			idleSender(t, s)
			if got := texts(f); len(got) != n+2 {
				t.Fatalf("sent %q", got)
			}
			f.TurnEnded("done", Usage{})
		}
	})
	t.Run("behind an older line that a held one sent on stands ahead of", func(t *testing.T) {
		s, _, _ := standingSession(t)
		var out applied
		s.mu.Lock()
		defer s.mu.Unlock()
		p := s.way.Load()
		p.inTurn = false
		q := &queuedMessage{now: true, order: 2}
		held, older, later := &queuedMessage{order: 3}, &queuedMessage{order: 1}, &queuedMessage{order: 4}
		p.queue = []*queuedMessage{held, older, later}
		s.notTakenLocked(p, q, true, &out)
		if !slices.Equal(p.queue, []*queuedMessage{held, older, q, later}) {
			t.Fatalf("the order %v", p.queue)
		}
		p.queue = nil
	})
	t.Run("the turn runs on", func(t *testing.T) {
		s, f, op := standingSession(t)
		f.Asked(twoAsked("q1"))
		say(t, s, op, "Tea")
		m := awaitSent(t, f, 1, "Tea", true)
		second := say(t, s, op, "no sugar")
		f.NotTaken(m.Ref, false)
		third := say(t, s, op, "thanks")
		idleSender(t, s)
		for _, e := range []TranscriptEntry{second, third} {
			if e := entryOf(t, s, e.Seq); e.State != PromptQueued {
				t.Fatalf("a line behind the refused one %+v", e)
			}
		}
		if got := texts(f); len(got) != 1 {
			t.Fatalf("overtaken: %q", got)
		}
		for n, text := range []string{"Tea", "no sugar", "thanks"} {
			f.TurnEnded("done", Usage{})
			f.Accepted(awaitSent(t, f, n+2, text, false).Ref)
			f.TurnStarted("")
		}
		// The next turn is asked in as any other.
		f.Asked(twoAsked("q2"))
		say(t, s, op, "Water")
		awaitSent(t, f, 5, "Water", true)
	})
}

// What the agent waits for is shown before a question that waits for nobody;
// then the question again, its own time with it, told to nobody twice.
func TestARequestIsShownBeforeAStandingQuestion(t *testing.T) {
	s, f, op := standingSession(t)
	alerts := func() (n int) {
		for _, e := range s.Activity() {
			if e.Type == ActivityAttention && e.Message == AsksWords {
				n++
			}
		}
		return n
	}
	f.Asked(drink("q1"))
	first := s.Info().Attention
	announce(f, "c-1", "Bash", bash("make"))
	e, _ := inStreamAsked(t, s, f, "r-1", "c-1", "Bash", bash("make"))
	if att := s.Info().Attention; att.ID != e.Question || att.Message == AsksWords || !att.Since.After(*first.Since) {
		t.Fatalf("over the question %+v", att)
	}
	if how, left := s.QuestionLeft(first.ID); left {
		t.Fatalf("the question that stands is gone: %+v", how)
	}
	if err := s.AnswerPermission(context.Background(), op, answerOf(e, proto.PermissionAllowOnce)); err != nil {
		t.Fatal(err)
	}
	if att := s.Info().Attention; att.ID != first.ID || !att.Since.Equal(*first.Since) || !needsYou(s) {
		t.Fatalf("the question again %+v, was %+v", att, first)
	}
	if n := alerts(); n != 1 {
		t.Fatalf("told %d times", n)
	}

	// Asked behind a request, it is new when it is first shown.
	announce(f, "c-2", "Bash", bash("make test"))
	e, _ = inStreamAsked(t, s, f, "r-2", "c-2", "Bash", bash("make test"))
	f.Asked(drink("q2"))
	if att := s.Info().Attention; att.ID != e.Question || alerts() != 1 {
		t.Fatalf("a question took a request's place: %+v", att)
	}
	over := s.Info().Attention.Since
	if err := s.AnswerPermission(context.Background(), op, answerOf(e, proto.PermissionAllowOnce)); err != nil {
		t.Fatal(err)
	}
	if att := s.Info().Attention; !needsYou(s) || !att.Since.After(*over) || alerts() != 2 {
		t.Fatalf("the second question %+v, told %d times", att, alerts())
	}
}

// A question a request shows over is one the session keeps (Info.Kept).
func TestACoveredQuestionIsKept(t *testing.T) {
	s, f, op := standingSession(t)
	f.Asked(drink("q1"))
	id := s.Info().Attention.ID
	if kept := s.Info().Kept; len(kept) != 0 {
		t.Fatalf("shown, and kept %q", kept)
	}
	announce(f, "c-1", "Bash", bash("make"))
	e, _ := inStreamAsked(t, s, f, "r-1", "c-1", "Bash", bash("make"))
	if kept := s.Info().Kept; !slices.Equal(kept, []string{id}) {
		t.Fatalf("covered, kept %q, want %q", kept, id)
	}
	if err := s.AnswerPermission(context.Background(), op, answerOf(e, proto.PermissionAllowOnce)); err != nil {
		t.Fatal(err)
	}
	if info := s.Info(); info.Attention.ID != id || len(info.Kept) != 0 {
		t.Fatalf("back: %+v, kept %q", info.Attention, info.Kept)
	}
}
