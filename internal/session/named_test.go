package session

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session/sessiontest"
)

// A standalone Escape the page names (InputKey): on a session that opens in
// Chat its written fact's account takes it as that whole key. Exempt only
// where the form of the startup question asked now offers it, nothing
// unresolved before it, and then it answers that question; a write
// anywhere else, never the start of a longer sequence.

// inputEscape writes a named Escape and waits until it is taken.
func inputEscape(t *testing.T, s *Local, sub *Subscription) {
	t.Helper()
	if err := s.InputKey(sub, proto.KeyEscape); err != nil {
		t.Fatal(err)
	}
	untilIdle(t, s)
}

// On either form a named Escape is an answer: no write, the question
// consumed; a digit after it, the form drawn again and not asked anew, is a
// write whatever the program read the two as.
func TestANamedEscapeAnswersTheForm(t *testing.T) {
	for name, screen := range map[string]string{"one server": toolsOneFrame, "several servers": toolsSeveralFrame} {
		t.Run(name, func(t *testing.T) {
			s, p, sub := formsAsked(t, true, screen)
			att := s.Info().Attention
			inputEscape(t, s, sub)
			if s.Written() || s.unresolved() || s.Exempted() != 1 {
				t.Fatalf("the Escape: written %v, unresolved %v, exempted %d", s.Written(), s.unresolved(), s.Exempted())
			}
			s.mu.Lock()
			consumed, barrier := s.consumed == att.ID, s.startupKeyAnswered
			s.mu.Unlock()
			if !consumed || !barrier {
				t.Fatalf("the question consumed %v, the barrier %v", consumed, barrier)
			}
			if got := string(<-p.input); got != "\x1b" {
				t.Fatalf("the program read %q", got)
			}
			draw(t, s, p, screen)
			writeKeys(t, s, sub, "2")
			if !s.Written() {
				t.Fatal("a digit after the Escape was taken as an answer")
			}
		})
	}
}

// Where no form offers it a named Escape is a write at once, never left
// unresolved: at the agent's prompt, at the trust question, at the form not
// yet asked, after a report's prefix left unresolved (which goes with it,
// nothing consumed); and a report's rest after it is a write too.
func TestANamedEscapeElsewhereIsAWrite(t *testing.T) {
	t.Run("at the prompt", func(t *testing.T) {
		s, p := openingSession(t, true, false)
		sub, _ := openController(t, s)
		draw(t, s, p, claudePromptRow(""))
		inputEscape(t, s, sub)
		if !s.Written() || s.unresolved() {
			t.Fatalf("written %v, unresolved %v", s.Written(), s.unresolved())
		}
	})
	t.Run("at the trust question", func(t *testing.T) {
		s, p := openingSession(t, true, false)
		sub, _ := openController(t, s)
		draw(t, s, p, memberTrustFrame)
		trustShown(t, s)
		inputEscape(t, s, sub)
		if !s.Written() || s.Exempted() != 0 {
			t.Fatalf("written %v, exempted %d", s.Written(), s.Exempted())
		}
	})
	t.Run("at the form not yet asked", func(t *testing.T) {
		s, p := toolsSession(t, true, toolsFormsQuestion(t))
		holdTrustLooks(t, s)
		sub, _ := openController(t, s)
		draw(t, s, p, toolsSeveralFrame)
		inputEscape(t, s, sub)
		if !s.Written() {
			t.Fatal("taken as an answer before the ask")
		}
	})
	t.Run("after a report's prefix", func(t *testing.T) {
		s, _, sub := formsAsked(t, true, toolsSeveralFrame)
		att := s.Info().Attention
		writeKeys(t, s, sub, "\x1b[12;4")
		if !s.unresolved() {
			t.Fatal("the prefix is not unresolved")
		}
		gen, _ := s.UnresolvedGen()
		inputEscape(t, s, sub)
		after, unresolved := s.UnresolvedGen()
		s.mu.Lock()
		consumed := s.consumed == att.ID
		s.mu.Unlock()
		if !s.Written() || unresolved || after == gen || consumed {
			t.Fatalf("written %v, unresolved %v, generation moved %v, consumed %v", s.Written(), unresolved, after != gen, consumed)
		}
	})
	t.Run("after a byte Escape left unresolved", func(t *testing.T) {
		s, _, sub := formsAsked(t, true, toolsOneFrame)
		att := s.Info().Attention
		writeKeys(t, s, sub, "\x1b")
		if !s.unresolved() || s.Written() {
			t.Fatalf("the byte Escape: unresolved %v, written %v", s.unresolved(), s.Written())
		}
		inputEscape(t, s, sub)
		s.mu.Lock()
		consumed := s.consumed == att.ID
		s.mu.Unlock()
		if !s.Written() || s.unresolved() || consumed || s.Exempted() != 0 {
			t.Fatalf("written %v, unresolved %v, consumed %v, exempted %d", s.Written(), s.unresolved(), consumed, s.Exempted())
		}
	})
	t.Run("at a form that offers no Escape", func(t *testing.T) {
		q := toolsFormsQuestion(t)
		q.ActiveForms[0].Escape = false
		s, p := toolsSession(t, true, q)
		sub, _ := openController(t, s)
		draw(t, s, p, toolsOneFrame)
		askedWith(t, s, "New MCP")
		inputEscape(t, s, sub)
		if !s.Written() || s.Exempted() != 0 {
			t.Fatalf("written %v, exempted %d", s.Written(), s.Exempted())
		}
	})
	t.Run("then a report's rest", func(t *testing.T) {
		s, p := openingSession(t, true, false)
		sub, _ := openController(t, s)
		draw(t, s, p, claudePromptRow(""))
		inputEscape(t, s, sub)
		writeKeys(t, s, sub, "[12;40R")
		if !s.Written() {
			t.Fatal("not a write")
		}
	})
}

// On a session that does not open in Chat a named Escape is the bytes it
// writes, as before: left unresolved until the next write says what it
// was; and a key the session does not take by its name is refused,
// nothing written.
func TestANamedEscapeElsewhereThanAnOpeningIsItsBytes(t *testing.T) {
	s, p := openingSession(t, false, false)
	sub, _ := openController(t, s)
	draw(t, s, p, claudePromptRow(""))
	inputEscape(t, s, sub)
	if s.Written() || !s.unresolved() {
		t.Fatalf("written %v, unresolved %v", s.Written(), s.unresolved())
	}
	if err := s.InputKey(sub, "tab"); !errors.Is(err, ErrNotAKey) {
		t.Fatalf("a key the session does not take: %v", err)
	}
}

// The welcome says escapeKey on a session that opens in Chat, and on one
// whose launch could start a fresh chat (Options.FreshChat), to a client
// whose caller reads key messages (AttachOptions.NamedKeys), and to no
// other.
func TestTheWelcomeSaysEscapeKeyOnlyWhereItIsRead(t *testing.T) {
	for _, c := range []struct {
		opens, fresh, named, want bool
	}{{true, false, true, true}, {true, false, false, false}, {false, false, true, false},
		{false, true, true, true}, {false, true, false, false}} {
		s, _ := freshSession(t, func(_ *Info, o *Options) { o.Opens, o.FreshChat = c.opens, c.fresh })
		sink := newChanSink(false)
		if _, err := s.AttachWith(AttachOptions{Role: RoleControl, Cols: 80, Rows: 24, NamedKeys: c.named}, sink); err != nil {
			t.Fatal(err)
		}
		w := waitControl(sink, func(m map[string]any) bool { return m["t"] == proto.CtlWelcome })
		if w == nil || (w["escapeKey"] == true) != c.want {
			t.Fatalf("opens %v, fresh chat %v, named keys %v: the welcome %v", c.opens, c.fresh, c.named, w)
		}
	}
}

// On a session whose launch could start a fresh chat and that does not open
// in Chat (issue 1282), a named Escape is that whole key and a write, from
// its first byte: as a terminal's first key it ends the fresh fact, which
// every viewer is told once, by a fresh message alone, also after a
// report's prefix left unresolved (which goes with it) and at the trust
// question (exempt from nothing). On a session that opens in Chat nothing
// changes: at the form that offers it, it is an answer and no write.
func TestANamedEscapeOnAFreshTerminalIsAWrite(t *testing.T) {
	t.Run("at the prompt", func(t *testing.T) {
		s, p := freshSession(t, nil)
		draw(t, s, p, claudePromptRow(""))
		sub, _ := openController(t, s)
		other, sink := openController(t, s)
		inputEscape(t, s, sub)
		if got := string(<-p.input); got != "\x1b" {
			t.Fatalf("the program read %q", got)
		}
		if !s.Written() || s.unresolved() || s.Exempted() != 0 || s.Fresh() {
			t.Fatalf("written %v, unresolved %v, exempted %d, fresh %v", s.Written(), s.unresolved(), s.Exempted(), s.Fresh())
		}
		toldNotFresh(t, other, sink)
	})
	t.Run("after a report's prefix", func(t *testing.T) {
		s, p := freshSession(t, nil)
		draw(t, s, p, claudePromptRow(""))
		sub, _ := openController(t, s)
		other, sink := openController(t, s)
		// A colour reply begun: its end (ST, ESC \) is begun by an Escape's
		// byte, which the bytes alone would leave unresolved with it.
		writeKeys(t, s, sub, "\x1b]11;rgb:1e1e/1e1e/1e1e")
		if !s.unresolved() || s.Written() || !s.Fresh() {
			t.Fatalf("the prefix: unresolved %v, written %v, fresh %v", s.unresolved(), s.Written(), s.Fresh())
		}
		gen, _ := s.UnresolvedGen()
		inputEscape(t, s, sub)
		after, unresolved := s.UnresolvedGen()
		if !s.Written() || unresolved || after == gen || s.Fresh() {
			t.Fatalf("written %v, unresolved %v, generation moved %v, fresh %v", s.Written(), unresolved, after != gen, s.Fresh())
		}
		toldNotFresh(t, other, sink)
	})
	t.Run("at the trust question", func(t *testing.T) {
		s, p := freshSession(t, nil)
		draw(t, s, p, memberTrustFrame)
		trustShown(t, s)
		sub, _ := openController(t, s)
		other, sink := openController(t, s)
		inputEscape(t, s, sub)
		if !s.Written() || s.Exempted() != 0 || s.Fresh() {
			t.Fatalf("written %v, exempted %d, fresh %v", s.Written(), s.Exempted(), s.Fresh())
		}
		toldNotFresh(t, other, sink)
	})
	t.Run("a session that opens in Chat, at the form that offers it", func(t *testing.T) {
		s, p := freshSession(t, func(_ *Info, o *Options) {
			o.Opens, o.Questions = true, []StartupQuestion{toolsFormsQuestion(t)}
		})
		sub, _ := openController(t, s)
		other, sink := openController(t, s)
		draw(t, s, p, toolsOneFrame)
		askedWith(t, s, "New MCP")
		inputEscape(t, s, sub)
		if s.Written() || s.unresolved() || s.Exempted() != 1 || !s.Fresh() {
			t.Fatalf("written %v, unresolved %v, exempted %d, fresh %v", s.Written(), s.unresolved(), s.Exempted(), s.Fresh())
		}
		drainedSub(t, other)
		if said := freshesOf(t, sink); len(said) != 0 {
			t.Fatalf("told %v", said)
		}
	})
}

// A window welcomed while the session runs in a chat a fresh move began is
// told escapeKey all the same (issue 1282): what it may send, whatever the
// way now. Its key is refused as its bytes are while the session is in that
// chat (not_terminal, nothing sent to the agent) and during the move back
// (moving, nothing written to the terminal it starts), and once the chat,
// never used, has gone back to a terminal started anew, fresh again, its
// named Escape as that terminal's first key is a write: the fact ends, told
// once, by a fresh message alone.
func TestAWindowWelcomedInAnUnusedChatNamesEscapeInTheFreshTerminal(t *testing.T) {
	s, p := freshSession(t, nil)
	draw(t, s, p, claudePromptRow(""))
	f, ts, fresh := sessiontest.NewFakeProtocol(), &terminals{}, &terminals{}
	ts.cleanup(t)
	fresh.cleanup(t)
	starts := freshStarts(f, ts, fresh)
	if st, err := s.SwapWay(WayProtocol, MoveStarts{Protocol: f.Start(), Terminal: ts.start, Gone: GroupGone, Fresh: &starts}); err != nil || !st.Moving {
		t.Fatalf("Chat: %+v %v", st, err)
	}
	settled(t, s)
	if s.Way() != WayProtocol || !s.unusedNow() {
		t.Fatalf("way %s, unused %v", s.Way(), s.unusedNow())
	}
	sink := newChanSink(false)
	sub, err := s.AttachWith(AttachOptions{Role: RoleControl, Cols: 80, Rows: 24, NamedKeys: true}, sink)
	if err != nil {
		t.Fatal(err)
	}
	var w proto.Welcome
	if err := json.Unmarshal(welcomeOf(t, sink), &w); err != nil || w.Way != WayProtocol || !w.EscapeKey {
		t.Fatalf("the chat's welcome: way %q, escapeKey %v (%v)", w.Way, w.EscapeKey, err)
	}
	if err := s.InputKey(sub, proto.KeyEscape); !errors.Is(err, ErrNotTerminal) {
		t.Fatalf("a key in the chat: %v", err)
	}
	if sent := f.Sent(); len(sent) != 0 {
		t.Fatalf("the agent was sent %+v", sent)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	hold := func() {
		close(reached)
		<-release
	}
	s.beforeMoveEnd.Store(&hold)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	if st, err := s.SwapWay(WayTerminal, freshStarts(f, ts, fresh)); err != nil || !st.Moving {
		t.Fatalf("Terminal: %+v %v", st, err)
	}
	<-reached
	if err := s.InputKey(sub, proto.KeyEscape); !errors.Is(err, ErrMoving) {
		t.Fatalf("a key during the move: %v", err)
	}
	close(release)
	settled(t, s)
	var np *fakeProc
	fresh.mu.Lock()
	if len(fresh.procs) == 1 {
		np = fresh.procs[0]
	}
	fresh.mu.Unlock()
	if np == nil || len(ts.started()) != 0 || s.Way() != WayTerminal || s.Written() || !s.Fresh() {
		t.Fatalf("back: a terminal started anew %v, resumed %v, way %s, written %v, fresh %v", np != nil, ts.started(), s.Way(), s.Written(), s.Fresh())
	}
	drainedSub(t, sub)
	ways := waysOf(sink)
	if last := ways[len(ways)-1]; !last.Fresh || last.Way != WayTerminal || last.Moving {
		t.Fatalf("the move's last way message: %+v", last)
	}
	inputEscape(t, s, sub)
	if got := string(<-np.input); got != "\x1b" {
		t.Fatalf("the program read %q", got)
	}
	if !s.Written() || s.Exempted() != 0 || s.Fresh() {
		t.Fatalf("the Escape: written %v, exempted %d, fresh %v", s.Written(), s.Exempted(), s.Fresh())
	}
	moveWaitFor(t, "a fresh message", func() bool { return len(freshesOf(t, sink)) > 0 })
	drainedSub(t, sub)
	if said, after := freshesOf(t, sink), waysOf(sink); len(said) != 1 || said[0] || len(after) != len(ways) {
		t.Fatalf("the fresh messages %v, way messages after the key %+v", said, after[len(ways):])
	}
}

// On a session launched to open in Chat whose opening a press of Terminal
// ended while the tool servers' form shows, the terminal still fresh, a
// named Escape is judged as that form's other keys are there (routed by
// the launch's option, Options.Opens, never by the opening's life): where
// the form drawn offers it, it is exempt and answers the question, as an
// Enter does, the fact stays fresh and no fresh message is sent; once the
// form is gone the question is withdrawn and a press of Chat is admitted a
// fresh move. Its account runs under the session's lock, as every write's
// of such a session does (newWrite), which the form's check at the commit
// (formStillLocked) needs. With no form observed (the agent's prompt) it is
// a write and ends the fact, told once.
func TestANamedEscapeAfterTheOpeningIsJudgedByTheForm(t *testing.T) {
	opened := func(t *testing.T, screen string) (*Local, *fakeProc, *Subscription) {
		t.Helper()
		s, p := freshSession(t, func(_ *Info, o *Options) {
			o.Opens, o.Questions = true, []StartupQuestion{toolsFormsQuestion(t)}
		})
		sub, _ := openController(t, s)
		draw(t, s, p, screen)
		if screen == toolsOneFrame {
			askedWith(t, s, "New MCP")
		}
		if _, err := s.SwapWay(WayTerminal, MoveStarts{}); err != nil {
			t.Fatalf("Terminal: %v", err)
		}
		if opens, _ := s.Opening(); opens || !s.Fresh() {
			t.Fatalf("after Terminal: opens %v, fresh %v", opens, s.Fresh())
		}
		return s, p, sub
	}
	for _, c := range []struct {
		name string
		key  func(*testing.T, *Local, *Subscription)
	}{
		{"a named Escape", func(t *testing.T, s *Local, sub *Subscription) { inputEscape(t, s, sub) }},
		{"an Enter", func(t *testing.T, s *Local, sub *Subscription) { writeKeys(t, s, sub, "\r") }},
	} {
		t.Run(c.name+" at the form", func(t *testing.T) {
			s, p, sub := opened(t, toolsOneFrame)
			att := s.Info().Attention
			other, sink := openController(t, s)
			c.key(t, s, sub)
			s.mu.Lock()
			consumed := s.consumed == att.ID
			s.mu.Unlock()
			if s.Written() || s.unresolved() || s.Exempted() != 1 || !consumed || !s.Fresh() {
				t.Fatalf("written %v, unresolved %v, exempted %d, consumed %v, fresh %v", s.Written(), s.unresolved(), s.Exempted(), consumed, s.Fresh())
			}
			<-p.input
			draw(t, s, p, claudePromptRow(""))
			moveWaitFor(t, "the question withdrawn", func() bool { return s.Info().Attention.State != AttentionNeedsInput })
			drainedSub(t, other)
			if said := freshesOf(t, sink); len(said) != 0 {
				t.Fatalf("told %v", said)
			}
			f, ts, fresh := sessiontest.NewFakeProtocol(), &terminals{}, &terminals{}
			ts.cleanup(t)
			fresh.cleanup(t)
			starts := freshStarts(f, ts, fresh)
			if st, err := s.SwapWay(WayProtocol, MoveStarts{Protocol: f.Start(), Terminal: ts.start, Gone: GroupGone, Fresh: &starts}); err != nil || !st.Moving {
				t.Fatalf("Chat: %+v %v", st, err)
			}
			settled(t, s)
			if s.Way() != WayProtocol {
				t.Fatalf("way %s after a fresh move", s.Way())
			}
		})
	}
	t.Run("a named Escape at the prompt", func(t *testing.T) {
		s, p, sub := opened(t, claudePromptRow(""))
		other, sink := openController(t, s)
		inputEscape(t, s, sub)
		if got := string(<-p.input); got != "\x1b" {
			t.Fatalf("the program read %q", got)
		}
		if !s.Written() || s.unresolved() || s.Exempted() != 0 || s.Fresh() {
			t.Fatalf("written %v, unresolved %v, exempted %d, fresh %v", s.Written(), s.unresolved(), s.Exempted(), s.Fresh())
		}
		toldNotFresh(t, other, sink)
	})
}
