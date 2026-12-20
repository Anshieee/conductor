package session

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session/sessiontest"
)

// freshSession is openingSession with a launch that could start a fresh
// chat (Options.FreshChat), changed by edit before it starts.
func freshSession(t *testing.T, edit func(*Info, *Options)) (*Local, *fakeProc) {
	t.Helper()
	p := newFakeProc()
	info := Info{ID: "fresh", Kind: KindServer, Cwd: realDir(t, t.TempDir()), Cols: 80, Rows: 24,
		AgentSession: &AgentSession{ID: "11111111-2222-4333-8444-555555555555", Source: AgentSessionSet}}
	opts := Options{ScrollbackBytes: 4096, PromptShape: builtInShape(t, "claude"),
		TrustPattern: memberTrust, TrustAnswers: memberTrustAnswers, FreshChat: true}
	if edit != nil {
		edit(&info, &opts)
	}
	s := NewLocal(info, p, quiet(opts))
	t.Cleanup(func() {
		_ = s.Stop(context.Background())
		p.exit()
	})
	return s, p
}

// waysOf is every way message sink holds now, in order.
func waysOf(sink *chanSink) []proto.Way {
	var ways []proto.Way
	for i := 0; i < sink.count(); i++ {
		f, err := proto.Decode(sink.frame(i))
		if err != nil || f.Type != proto.TypeControl {
			continue
		}
		var w proto.Way
		if json.Unmarshal(f.Payload, &w) == nil && w.T == proto.CtlWay {
			ways = append(ways, w)
		}
	}
	return ways
}

// freshesOf is every fresh message sink holds now, in order: the fact
// each says.
func freshesOf(t *testing.T, sink *chanSink) []bool {
	t.Helper()
	var said []bool
	for i := 0; i < sink.count(); i++ {
		f, err := proto.Decode(sink.frame(i))
		if err != nil || f.Type != proto.TypeControl {
			continue
		}
		var m struct {
			T     string `json:"t"`
			Fresh *bool  `json:"fresh"`
		}
		if json.Unmarshal(f.Payload, &m) == nil && m.T == proto.CtlFresh {
			if m.Fresh == nil {
				t.Fatalf("a fresh message without its fact: %s", f.Payload)
			}
			said = append(said, *m.Fresh)
		}
	}
	return said
}

// welcomedFresh is the welcome's fresh, of the welcome sink was sent.
func welcomedFresh(t *testing.T, sink *chanSink) bool {
	t.Helper()
	var w proto.Welcome
	if err := json.Unmarshal(welcomeOf(t, sink), &w); err != nil || w.T != proto.CtlWelcome {
		t.Fatalf("the welcome: %v", err)
	}
	return w.Fresh
}

// toldNotFresh waits for a fresh message on sink saying the session is no
// longer fresh, and fails unless it is the one fresh message sink was
// sent and no way message came with it: the telling says the fact alone.
func toldNotFresh(t *testing.T, sub *Subscription, sink *chanSink) {
	t.Helper()
	moveWaitFor(t, "a fresh message", func() bool { return len(freshesOf(t, sink)) > 0 })
	drainedSub(t, sub)
	if said, ways := freshesOf(t, sink), waysOf(sink); len(said) != 1 || said[0] || len(ways) != 0 {
		t.Fatalf("the fresh messages %v, the way messages %+v", said, ways)
	}
}

// The fact at launch: a server session whose launch could start a fresh
// chat is fresh, as its welcome says; the Shell, an agent without a chat
// and a launch with an added folder (FreshChat false: api.freshCapable),
// a crew's member, a resumed conversation, a launch with a first message
// and a hosted session are not.
func TestTheFreshFactAtLaunch(t *testing.T) {
	for _, c := range []struct {
		name  string
		edit  func(*Info, *Options)
		fresh bool
	}{
		{"a server session of an agent that opens in Chat", nil, true},
		{"a Shell, an agent without a chat, an added folder", func(_ *Info, o *Options) { o.FreshChat = false }, false},
		{"a crew's member", func(i *Info, _ *Options) { i.Crew = &CrewRef{RunID: "run-1", Member: "lead"} }, false},
		{"a resumed conversation", func(i *Info, _ *Options) {
			i.AgentSession = &AgentSession{ID: "conv-1", Resumable: true, Source: AgentSessionResumed}
		}, false},
		{"a launch with a first message", func(_ *Info, o *Options) { o.LaunchMessage = true }, false},
		{"a hosted session", func(i *Info, _ *Options) { i.Kind = KindHosted }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := freshSession(t, c.edit)
			_, sink := openController(t, s)
			if got := welcomedFresh(t, sink); got != c.fresh || s.Fresh() != c.fresh {
				t.Fatalf("welcome fresh %v, Fresh %v, want %v", got, s.Fresh(), c.fresh)
			}
		})
	}
}

// The first write of every kind ends the fact, once, told to every viewer
// by one fresh message, and no way message: a key, a paste, a click's report, a move's report
// from a page that sends one, a submitted line. An answer the exemption
// takes and the terminal's own report are no write, and say nothing.
func TestTheFirstWriteEndsTheFreshFact(t *testing.T) {
	for _, c := range []struct {
		name string
		keys string
	}{
		{"a key", "x"},
		{"a paste", "\x1b[200~fix it\x1b[201~"},
		{"a click's report", "\x1b[<0;10;5M"},
		{"a move's report from a page that sends one", "\x1b[<35;10;5M"},
		{"a legacy move's report", "\x1b[MC*%"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, p := freshSession(t, nil)
			draw(t, s, p, claudePromptRow(""))
			sub, _ := openController(t, s)
			other, sink := openController(t, s)
			if !welcomedFresh(t, sink) {
				t.Fatal("not fresh before the write")
			}
			if err := s.Input(sub, []byte(c.keys)); err != nil {
				t.Fatal(err)
			}
			toldNotFresh(t, other, sink)
			if s.Fresh() {
				t.Fatal("still fresh")
			}
			// Another write says nothing more.
			if err := s.Input(sub, []byte("y")); err != nil {
				t.Fatal(err)
			}
			untilIdle(t, s)
			toldNotFresh(t, other, sink)
		})
	}
	t.Run("a submitted line", func(t *testing.T) {
		s, p := freshSession(t, nil)
		draw(t, s, p, claudePromptRow(""))
		other, sink := openController(t, s)
		if _, err := s.Submit(context.Background(), Submission{Text: "a line", ByName: "crew"}); err != nil && !errors.Is(err, ErrSubmitPending) {
			t.Fatal(err)
		}
		toldNotFresh(t, other, sink)
	})
	for _, c := range []struct {
		name  string
		keys  string
		trust bool
	}{
		{"an answer the exemption takes", "2", true},
		{"the terminal's own report", "\x1b[12;40R", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, p := freshSession(t, nil)
			if c.trust {
				draw(t, s, p, memberTrustFrame)
				trustShown(t, s)
			} else {
				draw(t, s, p, claudePromptRow(""))
			}
			sub, sink := openController(t, s)
			if err := s.Input(sub, []byte(c.keys)); err != nil {
				t.Fatal(err)
			}
			untilIdle(t, s)
			if s.Written() || !s.Fresh() {
				t.Fatalf("written %v, fresh %v", s.Written(), s.Fresh())
			}
			drainedSub(t, sub)
			if said, ways := freshesOf(t, sink), waysOf(sink); len(said) != 0 || len(ways) != 0 {
				t.Fatalf("told %v, ways %+v", said, ways)
			}
		})
	}
}

// The first write is never held for the telling: with the telling held
// before its lock, the write is done and the fact ended, and the viewers
// are told once it goes on.
func TestTheFirstWriteIsNotHeldForItsTelling(t *testing.T) {
	s, p := freshSession(t, nil)
	draw(t, s, p, claudePromptRow(""))
	sub, _ := openController(t, s)
	other, sink := openController(t, s)
	reached, release := make(chan struct{}), make(chan struct{})
	hold := func() {
		close(reached)
		<-release
	}
	s.beforeFreshTell.Store(&hold)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	if err := s.Input(sub, []byte("x")); err != nil {
		t.Fatal(err)
	}
	untilIdle(t, s)
	<-reached
	if !s.Written() || s.Fresh() {
		t.Fatalf("written %v, fresh %v while the telling is held", s.Written(), s.Fresh())
	}
	drainedSub(t, other)
	if said := freshesOf(t, sink); len(said) != 0 {
		t.Fatalf("told before the telling: %v", said)
	}
	close(release)
	toldNotFresh(t, other, sink)
}

// A turn begun ends the fact for the terminal: once the conversation is
// one a turn has begun in, the viewers are told, and a conversation the
// agent takes up afterwards that no turn has begun in leaves it ended
// (latched), telling nothing more.
func TestATurnBegunEndsTheFreshFactForItsTerminal(t *testing.T) {
	s, _ := freshSession(t, nil)
	other, sink := openController(t, s)
	s.ReportAgentSession("22222222-2222-4333-8444-555555555555", PolicyLatest, true)
	toldNotFresh(t, other, sink)
	s.ReportAgentSession("33333333-2222-4333-8444-555555555555", PolicyLatest, false)
	if s.turnBegunNow() || s.Fresh() {
		t.Fatalf("turn begun %v, fresh %v after another conversation", s.turnBegunNow(), s.Fresh())
	}
	toldNotFresh(t, other, sink)
}

// turnBegunNow is turnBegunLocked under the lock.
func (s *Local) turnBegunNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turnBegunLocked()
}

// A crew formed around the session ends the fact, told; a reservation of
// the session for one that fails leaves it.
func TestACrewEndsTheFreshFactAndAFailedAdoptionDoesNot(t *testing.T) {
	s, _ := freshSession(t, nil)
	other, sink := openController(t, s)
	release, err := s.ReserveAdoption()
	if err != nil {
		t.Fatal(err)
	}
	release()
	drainedSub(t, other)
	if !s.Fresh() || len(freshesOf(t, sink)) != 0 || len(waysOf(sink)) != 0 {
		t.Fatalf("after a failed adoption: fresh %v, told %v, ways %+v", s.Fresh(), freshesOf(t, sink), waysOf(sink))
	}
	if !s.SetCrew(CrewRef{RunID: "run-1", Member: "lead"}) {
		t.Fatal("SetCrew refused")
	}
	toldNotFresh(t, other, sink)
}

// A move ends the fact as it is committed (its way message, moving, says
// it), and a fresh move whose chat does not start goes back to a terminal
// started anew on the fresh conversation, fresh again: told by the way message at the move's end,
// and not before, while the new terminal's output already reaches the
// viewer (the way message that began the move holds every window's keys
// meanwhile).
func TestAMoveEndsTheFreshFactAndAFreshTerminalBringsItBack(t *testing.T) {
	s, p := freshSession(t, nil)
	draw(t, s, p, claudePromptRow(""))
	other, sink := openController(t, s)
	f, ts, fresh := sessiontest.NewFakeProtocol(), &terminals{}, &terminals{}
	ts.cleanup(t)
	fresh.cleanup(t)
	f.BeginErr = errors.New("the chat does not start")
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
	starts := freshStarts(f, ts, fresh)
	st, err := s.SwapWay(WayProtocol, MoveStarts{Protocol: f.Start(), Terminal: ts.start, Gone: GroupGone, Fresh: &starts})
	if err != nil || !st.Moving {
		t.Fatalf("the press: %+v %v", st, err)
	}
	<-reached
	if s.Fresh() {
		t.Fatal("fresh while the move runs")
	}
	var np *fakeProc
	moveWaitFor(t, "the terminal started anew", func() bool {
		ts.mu.Lock()
		defer ts.mu.Unlock()
		if len(ts.procs) == 1 {
			np = ts.procs[0]
		}
		return np != nil
	})
	np.outW.Write([]byte("the new terminal's output"))
	moveWaitFor(t, "the new output", func() bool {
		for i := 0; i < sink.count(); i++ {
			if f, err := proto.Decode(sink.frame(i)); err == nil && f.Type == proto.TypeOutput && string(f.Payload) == "the new terminal's output" {
				return true
			}
		}
		return false
	})
	drainedSub(t, other)
	ways := waysOf(sink)
	if len(ways) == 0 || ways[0].Fresh || !ways[0].Moving {
		t.Fatalf("the move's first way message: %+v", ways)
	}
	for _, w := range ways {
		if w.Fresh {
			t.Fatalf("told fresh before the move's end: %+v", ways)
		}
	}
	close(release)
	settled(t, s)
	drainedSub(t, other)
	last := waysOf(sink)
	if w := last[len(last)-1]; !w.Fresh || w.Moving || w.Way != WayTerminal || !s.Fresh() {
		t.Fatalf("after the move: %+v, fresh %v", last, s.Fresh())
	}
}

// A way message says the fresh fact it stores as told, the written fact
// read once, wherever a first write lands as it is made. At the end of a
// fresh move that fell back to a terminal started anew (finishMove), the
// one place the fact turns true again while every viewer holds it false,
// a first write is noted (markWritten, without the lock, as the writer
// notes one) before the fact is stored as told, or after, before the
// written fact is read: either way the move's last way message says the
// session is no longer fresh, nothing else is told, and the fact stored as
// told is false. A way message made from a read before its store would say
// fresh over the written terminal; one that reads the fact again after its
// store tells it twice.
func TestAWayMessageSaysTheFreshFactItStores(t *testing.T) {
	for _, c := range []struct {
		name string
		at   func(*Local) *atomic.Pointer[func()]
		told uint64
	}{
		{"before the fact is stored as told", func(s *Local) *atomic.Pointer[func()] { return &s.beforeFreshStored }, 0},
		{"after it, before the written fact is read", func(s *Local) *atomic.Pointer[func()] { return &s.beforeWrittenRead }, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, p := freshSession(t, nil)
			draw(t, s, p, claudePromptRow(""))
			other, sink := openController(t, s)
			f, ts, fresh := sessiontest.NewFakeProtocol(), &terminals{}, &terminals{}
			ts.cleanup(t)
			fresh.cleanup(t)
			f.BeginErr = errors.New("the chat does not start")
			at := c.at(s)
			write := func() {
				at.Store(nil)
				s.markWritten()
			}
			// Armed as the move's end begins: the next way message is the
			// end's.
			arm := func() { at.Store(&write) }
			s.beforeMoveEnd.Store(&arm)
			starts := freshStarts(f, ts, fresh)
			st, err := s.SwapWay(WayProtocol, MoveStarts{Protocol: f.Start(), Terminal: ts.start, Gone: GroupGone, Fresh: &starts})
			if err != nil || !st.Moving {
				t.Fatalf("the press: %+v %v", st, err)
			}
			settled(t, s)
			// The write was made inside the move's end, before settled
			// returned: the tellings it started are counted, and the case
			// is judged once every one of them is done.
			begun := s.freshTellsBegun.Load()
			moveWaitFor(t, "the write's tellings done", func() bool { return s.freshTells.Load() == begun })
			if begun != c.told {
				t.Fatalf("tellings started %d, want %d", begun, c.told)
			}
			drainedSub(t, other)
			ways := waysOf(sink)
			last := ways[len(ways)-1]
			if said := freshesOf(t, sink); last.Way != WayTerminal || last.Moving || last.Fresh || len(said) != 0 || s.freshTold.Load() || !s.Written() || s.Fresh() {
				t.Fatalf("the move's end %+v, the fresh messages %v, told %v as stored, written %v, fresh %v", last, said, s.freshTold.Load(), s.Written(), s.Fresh())
			}
		})
	}
}

// An ended session takes no fresh move: its viewers are told as it ends,
// by a fresh message alone.
func TestTheEndEndsTheFreshFact(t *testing.T) {
	s, _ := freshSession(t, nil)
	other, sink := openController(t, s)
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	moveWaitFor(t, "a fresh message", func() bool { return len(freshesOf(t, sink)) > 0 })
	drainedSub(t, other)
	if said, ways := freshesOf(t, sink), waysOf(sink); len(said) != 1 || said[0] || len(ways) != 0 || s.Fresh() {
		t.Fatalf("at the end: told %v, ways %+v", said, ways)
	}
}

// A fresh move whose chat did not start went back to a terminal started
// anew, its way message saying why: a window attached after it is welcomed
// fresh, and its first key tells it and the first window the fact alone.
// Neither is handed the move's sentence again, nor any way message: what
// each shows of the failed move stays as it was.
func TestAFirstWriteAfterAFailedMoveTellsTheFactAlone(t *testing.T) {
	s, p := freshSession(t, nil)
	draw(t, s, p, claudePromptRow(""))
	first, sink := openController(t, s)
	f, ts, fresh := sessiontest.NewFakeProtocol(), &terminals{}, &terminals{}
	ts.cleanup(t)
	fresh.cleanup(t)
	f.BeginErr = errors.New("the chat does not start")
	starts := freshStarts(f, ts, fresh)
	st, err := s.SwapWay(WayProtocol, MoveStarts{Protocol: f.Start(), Terminal: ts.start, Gone: GroupGone, Fresh: &starts})
	if err != nil || !st.Moving {
		t.Fatalf("the press: %+v %v", st, err)
	}
	settled(t, s)
	drainedSub(t, first)
	ways := waysOf(sink)
	last := ways[len(ways)-1]
	if last.Why == "" || !last.Fresh || last.Way != WayTerminal || !s.Fresh() {
		t.Fatalf("the move's end: %+v, fresh %v", ways, s.Fresh())
	}
	second, later := openController(t, s)
	if !welcomedFresh(t, later) {
		t.Fatal("the later window is not welcomed fresh")
	}
	if err := s.Input(second, []byte("x")); err != nil {
		t.Fatal(err)
	}
	toldNotFresh(t, second, later)
	moveWaitFor(t, "the first window's fresh message", func() bool { return len(freshesOf(t, sink)) > 0 })
	drainedSub(t, first)
	if said, now := freshesOf(t, sink), waysOf(sink); len(said) != 1 || said[0] || len(now) != len(ways) {
		t.Fatalf("the first window after the key: told %v, ways %+v (had %d)", said, now, len(ways))
	}
}

// Every place a turn's beginning is noted latches it for the terminal and
// ends the fact, told to every viewer once by a fresh message alone: a
// first turn's end reported by a source that reports turns
// (setAttentionLooked), a launch's conversation recorded as one a turn has
// begun in (SetAgentSession), and a conversation put back that one has
// (setConversation, a move's way back).
func TestEachPlaceATurnBeginsEndsTheFreshFact(t *testing.T) {
	resumed := AgentSession{ID: "22222222-2222-4333-8444-555555555555", Resumable: true, Source: AgentSessionResumed}
	for _, c := range []struct {
		name  string
		begin func(*Local)
	}{
		{"a first turn's end", func(s *Local) {
			s.SetAttention(AttentionWorking, "", SourceAPI)
			s.SetAttention(AttentionDone, "a turn", SourceAPI)
		}},
		{"a launch's conversation, resumed", func(s *Local) { s.SetAgentSession(resumed) }},
		{"a conversation put back, resumed", func(s *Local) {
			as := resumed
			s.setConversation(&as)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := freshSession(t, nil)
			other, sink := openController(t, s)
			if !s.Fresh() {
				t.Fatal("not fresh before the turn")
			}
			c.begin(s)
			toldNotFresh(t, other, sink)
			if s.Fresh() {
				t.Fatal("still fresh after the turn")
			}
		})
	}
}

// A terminal started anew takes its latch from its own conversation
// (renewTerminalLocked): a session whose turn had begun, and whose agent
// then took up a conversation no turn has begun in (the fact stays ended:
// the latch), is admitted a fresh move; its chat does not start and it
// goes back to a terminal started anew on the fresh conversation, which
// is fresh, as the move's last way message says.
func TestATerminalStartedAnewTakesItsLatchAnew(t *testing.T) {
	s, p := freshSession(t, nil)
	draw(t, s, p, claudePromptRow(""))
	other, sink := openController(t, s)
	s.ReportAgentSession("22222222-2222-4333-8444-555555555555", PolicyLatest, true)
	toldNotFresh(t, other, sink)
	s.ReportAgentSession("33333333-2222-4333-8444-555555555555", PolicyLatest, false)
	if s.turnBegunNow() || s.Fresh() {
		t.Fatalf("turn begun %v, fresh %v after another conversation", s.turnBegunNow(), s.Fresh())
	}
	f, ts, fresh := sessiontest.NewFakeProtocol(), &terminals{}, &terminals{}
	ts.cleanup(t)
	fresh.cleanup(t)
	f.BeginErr = errors.New("the chat does not start")
	starts := freshStarts(f, ts, fresh)
	st, err := s.SwapWay(WayProtocol, MoveStarts{Protocol: f.Start(), Terminal: ts.start, Gone: GroupGone, Fresh: &starts})
	if err != nil || !st.Moving {
		t.Fatalf("the press: %+v %v", st, err)
	}
	settled(t, s)
	drainedSub(t, other)
	ways := waysOf(sink)
	if last := ways[len(ways)-1]; !last.Fresh || last.Moving || last.Way != WayTerminal || !s.Fresh() {
		t.Fatalf("after the move: %+v, fresh %v", ways, s.Fresh())
	}
}

// The fact and the admission of a fresh move (admitFreshLocked) read the
// same standing conditions: at rest at the prompt the fact holds and the
// admission passes every standing condition (it goes on to the moment's
// screen: a reading whose feed count is not the screen's is looked at
// again), and in each state that ends the fact, alone, the admission
// refuses on its standing conditions too, on a reading taken at the
// prompt before the state was set, so that the refusal is the state's. FreshChat (judged at the move)
// and a reservation for a crew (the fact holds through a failed one) are
// the two the fact and the admission take apart, by design.
func TestTheFreshFactBesideTheAdmission(t *testing.T) {
	// moving holds a fresh move whose chat does not start at its end
	// (beforeMoveEnd): a move under way in its terminal; done lets it end.
	moving := func(t *testing.T, s *Local) (done func()) {
		f, ts, fresh := sessiontest.NewFakeProtocol(), &terminals{}, &terminals{}
		ts.cleanup(t)
		fresh.cleanup(t)
		f.BeginErr = errors.New("the chat does not start")
		reached, release := make(chan struct{}), make(chan struct{})
		hold := func() {
			close(reached)
			<-release
		}
		s.beforeMoveEnd.Store(&hold)
		var once sync.Once
		done = func() { once.Do(func() { close(release) }) }
		t.Cleanup(done)
		starts := freshStarts(f, ts, fresh)
		if st, err := s.SwapWay(WayProtocol, MoveStarts{Protocol: f.Start(), Terminal: ts.start, Gone: GroupGone, Fresh: &starts}); err != nil || !st.Moving {
			t.Fatalf("the press: %+v %v", st, err)
		}
		<-reached
		return done
	}
	for _, c := range []struct {
		name  string
		edit  func(*Info, *Options)
		state func(*testing.T, *Local)
		fresh bool
		want  admitVerdict
	}{
		{name: "at rest at the prompt", fresh: true, want: admitLookAgain},
		{name: "ended", state: func(t *testing.T, s *Local) {
			if err := s.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
		}, want: admitNot},
		{name: "a move under way", state: func(t *testing.T, s *Local) { moving(t, s) }, want: admitNot},
		{name: "in Chat", state: func(t *testing.T, s *Local) {
			f, ts := sessiontest.NewFakeProtocol(), &terminals{}
			ts.cleanup(t)
			starts := freshStarts(f, ts, nil)
			if st, err := s.SwapWay(WayProtocol, MoveStarts{Protocol: f.Start(), Terminal: ts.start, Gone: GroupGone, Fresh: &starts}); err != nil || !st.Moving {
				t.Fatalf("the press: %+v %v", st, err)
			}
			settled(t, s)
			if s.Info().Way != WayProtocol {
				t.Fatalf("not in Chat: %+v", s.Info())
			}
		}, want: admitNot},
		{name: "a crew", state: func(t *testing.T, s *Local) {
			if !s.SetCrew(CrewRef{RunID: "run-1", Member: "lead"}) {
				t.Fatal("SetCrew refused")
			}
		}, want: admitNot},
		{name: "hosted", edit: func(i *Info, _ *Options) { i.Kind = KindHosted }, want: admitNot},
		{name: "a launch with a first message", edit: func(_ *Info, o *Options) { o.LaunchMessage = true }, want: admitNot},
		{name: "written", state: func(t *testing.T, s *Local) {
			sub, _ := openController(t, s)
			writeKeys(t, s, sub, "x")
		}, want: admitWritten},
		{name: "a turn begun", state: func(t *testing.T, s *Local) {
			s.ReportAgentSession("22222222-2222-4333-8444-555555555555", PolicyLatest, true)
		}, want: admitWritten},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, p := freshSession(t, c.edit)
			draw(t, s, p, claudePromptRow(""))
			// The reading is the terminal's at its prompt, taken before the
			// state is set, valid but for its feed count, which the screen
			// has not reached: a reading that passes every standing
			// condition is looked at again, never admitted, and a row's
			// verdict is its own condition's, never the reading's.
			r := s.ReadPrompt()
			if !r.ok || !r.prompt {
				t.Fatalf("the reading at the prompt: %+v", r)
			}
			r.fed++
			if c.state != nil {
				c.state(t, s)
			}
			s.mu.Lock()
			fact, v := s.freshLocked(), s.admitFreshLocked(r)
			s.mu.Unlock()
			if fact != c.fresh || v != c.want {
				t.Fatalf("the fact %v (want %v), the admission %v (want %v)", fact, c.fresh, v, c.want)
			}
		})
	}
}
