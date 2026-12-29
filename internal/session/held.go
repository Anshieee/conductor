package session

import (
	"cmp"
	"errors"
	"slices"

	"github.com/rocksolidlabs/conductor/internal/proto"
)

// A chat's held lines (issue 1382): a message that waited for the turn's
// end as a Stop was accepted waits for a person instead. Nothing the
// session does by itself sends one: not a turn's end, not a child started
// again. A person sends it (Send it now) or takes it back.

// The held lines' words.
const (
	NotHeldWords   = "That message is no longer held."
	TakenBackWords = "Taken back: it was never sent."
)

var (
	// ErrNotHeld refuses an act on a line that is not held: sent, taken
	// back or ended meanwhile, or never held.
	ErrNotHeld error = &wayWords{NotHeldWords}
	// ErrTakenBack is a held message's word once a person took it back
	// (Submission.Finished): it was never written.
	ErrTakenBack error = &wayWords{TakenBackWords}
)

// holdLocked holds those of waiting that still wait to be written. The
// caller holds s.mu.
func (s *Local) holdLocked(p *protocolWay, waiting []*queuedMessage, out *applied) {
	for _, q := range waiting {
		i := slices.Index(p.queue, q)
		if i < 0 {
			continue
		}
		p.queue = slices.Delete(p.queue, i, i+1)
		p.held = append(p.held, q)
		q.state, q.sentNow = PromptHeld, false
		s.reviseLocked(q.seq, func(e *TranscriptEntry) { e.State = PromptHeld }, out)
	}
	slices.SortFunc(p.held, func(a, b *queuedMessage) int { return cmp.Compare(a.seq, b.seq) })
}

// HeldLine does what sub asks of the held line m.Seq: sends it (written at
// once, or at the end of the turn under way, before a later line sent so
// and after every other that waits), or takes it back, never written. For
// whoever may write to the session: ErrReadOnly for a view role, a link's
// refusal, ErrOperatorOnly where the chat takes the operator's lines alone.
// ErrNotHeld once the line is not held, ErrMoving while the session moves,
// ErrNotProtocol in its terminal, ErrSessionEnded.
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
	case s.refusesAsNotOwnLocked(p, sub, false):
		s.mu.Unlock()
		return ErrOperatorOnly
	}
	i := slices.IndexFunc(p.held, func(q *queuedMessage) bool { return q.seq == m.Seq })
	if i < 0 {
		s.mu.Unlock()
		return ErrNotHeld
	}
	q := p.held[i]
	p.held = slices.Delete(p.held, i, i+1)
	if m.Act == proto.HeldTakeBack {
		s.reviseLocked(q.seq, func(e *TranscriptEntry) { e.State = PromptWithdrawn }, &out)
		s.transcript.pin(q.seq, false)
		out.release = append(out.release, questionClaim{id: q.sub.Question, token: q.claim})
		out.finish(q, SubmitResult{}, ErrTakenBack)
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
