package session

import (
	"cmp"
	"errors"
	"slices"

	"github.com/rocksolidlabs/conductor/internal/proto"
)

// A chat's held lines (issue 1382): a person's message that waited for the
// turn's end as a Stop was given to the agent waits for a person instead.
// Nothing the session does by itself sends one: not a turn's end, not a
// child started again. The connection that wrote it, or the operator's own,
// sends it (Send it now) or takes it back.

// The held lines' words.
const (
	NotHeldWords   = "That message is no longer held."
	NotYoursWords  = "Only who wrote it, or the operator, can send it or take it back."
	TakenBackWords = "Taken back: it was never sent."
	StoppedWords   = "Not sent: the agent was stopped."
)

var (
	// ErrNotHeld refuses an act on a line that is not held, or not as the
	// press saw it: sent, taken back or ended meanwhile, held again since,
	// or never held.
	ErrNotHeld error = &wayWords{NotHeldWords}
	// ErrNotYours refuses an act on a held line by a connection that
	// neither wrote it nor is the operator's own.
	ErrNotYours error = &wayWords{NotYoursWords}
	// ErrStopped is the word of a person's answer that waited as a Stop was
	// given to the agent (Submission.Finished): it was never written.
	ErrStopped error = &wayWords{StoppedWords}
	// ErrTakenBack is a held message's word once a person took it back
	// (Submission.Finished): it was never written.
	ErrTakenBack error = &wayWords{TakenBackWords}
)

// holdLocked holds those of waiting that a person wrote and that still wait
// to be written. A line Conductor writes itself, with no person's
// connection (a run's prompt), stays queued: no one else would send it. A
// person's answer to a question or a decision is not held either: it ends
// as never sent, its sender told so (ErrStopped) and its question waiting
// again. The caller holds s.mu.
func (s *Local) holdLocked(p *protocolWay, waiting []*queuedMessage, out *applied) {
	for _, q := range waiting {
		i := slices.Index(p.queue, q)
		if i < 0 || submissionFrom(q.sub) == nil {
			continue
		}
		p.queue = slices.Delete(p.queue, i, i+1)
		if q.sub.Question != "" || q.sub.Decision != "" {
			s.neverSentLocked(q, ErrStopped, out)
			continue
		}
		p.held = append(p.held, q)
		q.state, q.sentNow = PromptHeld, false
		s.reviseLocked(q.seq, func(e *TranscriptEntry) { e.State = PromptHeld }, out)
	}
	slices.SortFunc(p.held, func(a, b *queuedMessage) int { return cmp.Compare(a.seq, b.seq) })
}

// neverSentLocked ends q, which was never written, with err as its sender's
// word. The caller holds s.mu.
func (s *Local) neverSentLocked(q *queuedMessage, err error, out *applied) {
	s.transcript.pin(q.seq, false)
	s.reviseLocked(q.seq, func(e *TranscriptEntry) { e.State = PromptWithdrawn }, out)
	out.release = append(out.release, questionClaim{id: q.sub.Question, token: q.claim})
	out.finish(q, SubmitResult{}, err)
}

// HeldLine does what sub asks of the held line m.Seq: sends it (written at
// once, or at the end of the turn under way, before a later line sent so
// and after every other that waits), or takes it back, never written. For
// the connection that wrote it and the operator's own (ErrNotYours for any
// other, ErrReadOnly for a view role, a link's refusal), and sent only by
// one that could submit that very message now, by Submit's own checks
// (ErrOperatorOnly, ErrNoExpand). The line keeps its writer's name and
// standing, which its write looks at again (sendNext). ErrNotHeld unless
// the line is held and its entry's revision is the m.Rev the press saw,
// ErrMoving while the session moves, ErrNotProtocol in its terminal,
// ErrSessionEnded.
func (s *Local) HeldLine(sub *Subscription, m proto.HeldLine) error {
	if sub.Role != RoleControl {
		return ErrReadOnly
	}
	if err := revoked(sub); err != nil {
		return err
	}
	var out applied
	out.event = "held_line"
	s.mu.Lock()
	p := s.way.Load()
	switch {
	case s.info.Status.Ended():
		s.mu.Unlock()
		return ErrSessionEnded
	case s.moveDone != nil:
		s.mu.Unlock()
		return ErrMoving
	case p == nil:
		s.mu.Unlock()
		return ErrNotProtocol
	}
	i := slices.IndexFunc(p.held, func(q *queuedMessage) bool { return q.seq == m.Seq })
	if i < 0 {
		s.mu.Unlock()
		return ErrNotHeld
	}
	q := p.held[i]
	var err error
	switch re := s.transcript.find(q.seq); {
	case re == nil || re.e.Rev != m.Rev:
		err = ErrNotHeld
	case submissionFrom(q.sub) != sub && !operatorAnswers(sub):
		err = ErrNotYours
	case m.Act == proto.HeldTakeBack:
	case s.refusesAsNotOwnLocked(p, sub, q.sub.From != nil):
		err = ErrOperatorOnly
	case q.sub.Expand && !s.mayExpandLocked(p, sub, q.sub):
		err = ErrNoExpand
	}
	if err != nil {
		s.mu.Unlock()
		return err
	}
	p.held = slices.Delete(p.held, i, i+1)
	if m.Act == proto.HeldTakeBack {
		s.neverSentLocked(q, ErrTakenBack, &out)
	} else {
		q.state, q.sentNow = PromptQueued, true
		at := slices.IndexFunc(p.queue, func(o *queuedMessage) bool { return o.sentNow && o.seq > q.seq })
		if at < 0 {
			at = len(p.queue)
		}
		p.queue = slices.Insert(p.queue, at, q)
		turn := p.turns + 1
		s.reviseLocked(q.seq, func(e *TranscriptEntry) { e.State, e.Turn = PromptQueued, turn }, &out)
		out.kick = true
	}
	s.mu.Unlock()
	s.sendApplied(out)
	return nil
}

// HeldLineWord answers the held_line reqID: held_ok when err is nil, else
// the error naming it.
func HeldLineWord(reqID string, err error) []byte {
	if err == nil {
		return proto.MustControl(proto.HeldOK{T: proto.CtlHeldOK, RequestID: reqID})
	}
	return chatWord(reqID, err)
}

// ErrBadHeldLine refuses a held_line past its bounds.
var ErrBadHeldLine = errors.New("session: a bad held_line message")
