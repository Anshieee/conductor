package session

import (
	"bytes"
	"runtime"
	"sync"
	"sync/atomic"
)

// The written fact (docs/plans/chat-or-terminal.md, the opening in Chat):
// every terminal session keeps whether something other than the
// terminal's own automatic replies was written to its terminal since the
// terminal started. It is noted where the one writer commits a write
// (procWriter.run: made, or last under the session's lock for a session
// that opens in Chat), from the write's own bytes and an account of
// reports of its own, never the connection's carry: bytes that complete
// an automatic report are automatic, a prefix of one is unresolved until
// the next committed write says what it was, and anything else is a write,
// from its first byte. A refused write is never committed and notes
// nothing. A pointer's move with no button held is not a write when the
// program asks for every move (any-motion tracking, 1003, as an agent's
// prompt may: it is then sent one whenever the pointer crosses its pane,
// where the person has neither typed nor clicked), the session's screen
// says so as the write is committed (the screen takes the program's output
// before any viewer has it), the report comes in the encoding the program
// asked for, and it lies whole in the one write: a report begun at a
// write's end, or completed from bytes carried, is a write, so that keys
// typed one by one after an Escape never make one. Every other mouse
// report (a press, a release, the wheel, a drag, a urxvt one) is a write,
// and so is one not read with certainty. The one exemption:
// while a startup question the session recognises is drawn, a reply naming
// it whose bytes are exactly one of its own choices, or a write that is
// exactly one key of a dialog (a digit, Enter, one arrow), with nothing
// unresolved before it, unless a key has answered a startup question since
// one was last asked anew (the barrier after an answer,
// startupKeyAnswered).

// account notes what the write data, committed to the terminal now, is
// to the written fact (o: a submission's line, the exemption). It runs on
// the writer's goroutine, one write at a time, and takes no lock of its
// own: a session that opens in Chat calls it under the session's lock.
func (s *Local) account(data []byte, o writeWait) {
	var carry []byte
	if c := s.reportCarry.Load(); c != nil {
		carry = *c
	}
	if o.named {
		// A key the page named (InputKey): a whole key by declaration,
		// never a report's prefix. Exempt with nothing unresolved before
		// it, and then it answers the question it was taken for; else a
		// write, and whatever was unresolved before it goes with it.
		if len(carry) == 0 && o.exempt != nil && o.exempt() {
			s.exempted.Add(1)
			if o.answer != nil {
				o.answer()
			}
			return
		}
		s.written.Store(true)
		if carry != nil {
			s.reportCarry.Store(nil)
			s.carryGen.Add(1)
		}
		return
	}
	if !o.line && len(carry) == 0 && o.exempt != nil && o.exempt() {
		// The one exemption: nothing unresolved before it, so nothing it
		// could hide.
		s.exempted.Add(1)
		return
	}
	auto, rest := false, []byte(nil)
	if !o.line {
		auto, rest = automaticReports(carry, data, s.pointerModes())
	}
	if !auto {
		s.written.Store(true)
		rest = nil
	}
	switch {
	case rest != nil:
		s.reportCarry.Store(&rest)
		s.carryGen.Add(1)
	case carry != nil:
		s.reportCarry.Store(nil)
		s.carryGen.Add(1)
	}
}

// Written says something other than the terminal's own automatic replies
// was written to the session's terminal since it started (account).
func (s *Local) Written() bool { return s.written.Load() }

// Exempted counts the writes the one exemption took (account): what an
// opening's look reads to tell a startup question answered from one gone
// with nothing written to it.
func (s *Local) Exempted() uint64 { return s.exempted.Load() }

// unresolved says the last committed write ended in a prefix of an
// automatic report that nothing has completed yet: until a write says what
// it was, no fresh move is admitted.
func (s *Local) unresolved() bool {
	c := s.reportCarry.Load()
	return c != nil && len(*c) > 0
}

// renewWritten forgets the written fact and its account: a terminal
// started anew has had nothing written to it.
func (s *Local) renewWritten() {
	s.written.Store(false)
	s.reportCarry.Store(nil)
	s.carryGen.Add(1)
}

// UnresolvedGen says whether a report's prefix waits unresolved, and which
// one by identity (carryGen: every change of the carry moves it, so a
// prefix completed and another begun with the same bytes is another), read
// under the session's lock, which a session that opens in Chat accounts
// its writes under: an opening's look counts how long the same one waits.
func (s *Local) UnresolvedGen() (gen uint64, unresolved bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.carryGen.Load(), s.unresolved()
}

// pointerModes is what the program asked of the pointer as a write is
// committed, read off the session's screen (PatternWatcher.MouseMoves):
// anyMove that every move is reported (1003), sgr in SGR's encoding.
type pointerModes struct{ anyMove, sgr bool }

// pointerModes reads the program's pointer modes now, with no lock.
func (s *Local) pointerModes() pointerModes {
	if s.shot == nil {
		return pointerModes{}
	}
	anyMove, sgr := s.shot.MouseMoves()
	return pointerModes{anyMove: anyMove, sgr: sgr}
}

// automaticReports reports whether data, committed after carry (the
// prefix the last committed write left unresolved), is only the terminal's
// own automatic replies (terminalReport's), and pointer moves with no
// button held that the program asked for (a move counts only whole in
// data, none of its bytes carried, and only while modes says every move is
// reported, in the encoding the program asked for: movesAsked), whole, or
// begun at its end: rest is that prefix, nil for none. Bytes of carry that
// turn out to begin no report, or to begin a mouse report, make the whole
// a write. It reads no more than the two.
func automaticReports(carry, data []byte, modes pointerModes) (auto bool, rest []byte) {
	buf := data
	if len(carry) > 0 {
		buf = append(append(make([]byte, 0, len(carry)+len(data)), carry...), data...)
	}
	if len(buf) == 0 {
		return true, nil
	}
	for pos := 0; pos < len(buf); {
		if buf[pos] != 0x1b {
			return false, nil
		}
		if n := reportLen(buf[pos:]); n > 0 {
			r := buf[pos : pos+n]
			if isMouseReport(r) && (pos < len(carry) || !movesAsked(r, modes)) {
				return false, nil
			}
			pos += n
			continue
		}
		if len(buf)-pos <= maxReportCarry && reportBegun.Match(buf[pos:]) {
			return true, bytes.Clone(buf[pos:])
		}
		return false, nil
	}
	return true, nil
}

// isMouseReport reports whether r, one whole report as reportLen reads it,
// is a mouse report: legacy (ESC [ M and three bytes), SGR (ESC [ < ... M
// or m) or urxvt (ESC [ ... M).
func isMouseReport(r []byte) bool {
	n := len(r)
	return bytes.HasPrefix(r, legacyMouse) || n > 2 && r[1] == '[' && (r[n-1] == 'M' || r[n-1] == 'm')
}

// movesAsked reports whether r, one whole mouse report, is the pointer's
// move with no button held (noButtonMove) while the program asks for every
// move (modes.anyMove), in the encoding it asked for: SGR's (code as is,
// ending M; m is a release) with modes.sgr, the legacy one (code plus 32,
// one byte) without. A urxvt report is never one: the screen keeps no mode
// that asks for it.
func movesAsked(r []byte, modes pointerModes) bool {
	n := len(r)
	switch {
	case !modes.anyMove:
		return false
	case bytes.HasPrefix(r, legacyMouse):
		return !modes.sgr && n == 6 && noButtonMove(int(r[3])-32)
	case r[2] == '<':
		if !modes.sgr || r[n-1] != 'M' {
			return false
		}
		code, ok := leadingNumber(r[3 : n-1])
		return ok && noButtonMove(code)
	}
	return false
}

// noButtonMove reports whether a mouse report's code (the button byte as
// xterm defines it, without the 32 the legacy form adds) says the pointer
// moved with no button held: the motion bit (32) and the button bits
// saying none (3), the shift, meta and control bits (4, 8, 16) whatever
// they are, and nothing else (no wheel's 64, no more buttons' 128).
func noButtonMove(code int) bool {
	return code >= 0 && code&^(4|8|16) == 32|3
}

// leadingNumber is the decimal number params starts with, up to its first
// semicolon: false for one with no digits or another byte before it.
func leadingNumber(params []byte) (int, bool) {
	v, digits := 0, 0
	for _, c := range params {
		if c == ';' {
			break
		}
		if c < '0' || c > '9' || digits == 4 {
			return 0, false
		}
		v = v*10 + int(c-'0')
		digits++
	}
	return v, digits > 0
}

// oneDialogKey reports whether data is exactly one key of a dialog: one
// digit, Enter, or one arrow.
func oneDialogKey(data []byte) bool {
	if len(data) == 1 && (data[0] >= '0' && data[0] <= '9' || data[0] == '\r') {
		return true
	}
	switch string(data) {
	case "\x1b[A", "\x1b[B", "\x1b[C", "\x1b[D", "\x1bOA", "\x1bOB", "\x1bOC", "\x1bOD":
		return true
	}
	return false
}

// exemptWrite is the one exemption, judged as the writer takes the write
// (input's before), on present evidence, the readings the input path makes
// already: drawn whether the startup watcher's output shows a startup
// question the session recognises drawn now (asked yet or not: it is drawn
// before it is asked); shown the attention the session shows, and
// shownDrawn whether that output shows its question drawn now, by its
// words; question the question a reply names ("" for a person's keys) and
// own whether the reply is to the question shown, its still-on-screen
// check and its claim passed by its guard; barrier the barrier after an
// answer (startupKeyAnswered), read with shown; routed that a person's keys
// to a session that opens in Chat are judged by obs, the observation of a
// startup question's form (observeForm), alone; named that the keys are a
// standalone Escape the page named (InputKey). A person's keys are exempt,
// routed, only while there is an observation, as exactly one dialog key or
// one key of its own the form offers (Space, a named Escape); a named
// Escape never otherwise; otherwise only as exactly one
// dialog key while such a question is drawn and no key has answered one
// since a startup question was last asked anew; a reply only as exactly one
// of the shown startup question's own choices while that question is the
// one drawn. Anything uncertain is a write.
func exemptWrite(shown Attention, shownDrawn, drawn, barrier, routed bool, obs *formSeen, named bool, question string, own bool, data []byte) bool {
	if question == "" {
		if routed {
			switch {
			case obs == nil:
				return false
			case named:
				return obs.form.Escape
			case len(data) == 1 && data[0] == ' ':
				return obs.form.Space
			}
			return oneDialogKey(data)
		}
		return !named && !barrier && drawn && oneDialogKey(data)
	}
	return own && shownDrawn && shown.State == AttentionNeedsInput && shown.Source == SourceTrust && isChoice(shown, data)
}

// writeGate orders the terminal's writes with a fresh move's admission,
// in atomic state alone: a write registers as the last thing before it is
// committed (enter) and leaves once it is accounted (leave); the admission
// closes the gate, waits until no registered write is left, and only then
// reads the written fact (close). A write that finds the gate closed is
// refused. Sequentially consistent atomics make the two sides meet: either
// the write sees the gate closed, or the admission sees the write
// registered and waits for its account.
type writeGate struct {
	in     atomic.Int64
	closed atomic.Bool
}

// enter registers a write, false when the gate is closed (and nothing
// registered).
func (g *writeGate) enter() bool {
	g.in.Add(1)
	if g.closed.Load() {
		g.in.Add(-1)
		return false
	}
	return true
}

// leave lets a registered write go, accounted.
func (g *writeGate) leave() { g.in.Add(-1) }

// close closes the gate and waits until every registered write has left:
// each is between its last check and its account, on the writer's
// goroutine, taking no lock, so the wait is a few instructions long.
func (g *writeGate) close() {
	g.closed.Store(true)
	for g.in.Load() > 0 {
		runtime.Gosched()
	}
}

// open opens the gate again: a fresh move not admitted, or one that has
// ended.
func (g *writeGate) open() { g.closed.Store(false) }

// countedMutex is the session's lock, counting its holds (Locks): a test
// proves by it what a path takes.
type countedMutex struct {
	sync.Mutex
	n atomic.Uint64
}

// Lock takes the lock, and counts it.
func (m *countedMutex) Lock() {
	m.Mutex.Lock()
	m.n.Add(1)
}

// Locks is how many times the lock has been taken.
func (m *countedMutex) Locks() uint64 { return m.n.Load() }

// PromptReadsForTest is how many readings a fresh move's look has taken
// (ReadPrompt): a test proves by it how many a look makes.
func (s *Local) PromptReadsForTest() uint64 { return s.promptReads.Load() }

// ScreenReadsForTest is how many readings of the terminal's screen model
// have been taken (the screen a prompt is read on): a test proves by it
// how many readings a look makes.
func (s *Local) ScreenReadsForTest() uint64 {
	if s.shot == nil {
		return 0
	}
	return s.shot.Reads()
}
