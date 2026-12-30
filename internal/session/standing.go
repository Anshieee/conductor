package session

import (
	"slices"
	"time"
)

// A question the agent asks without stopping its turn to wait (issue 1373,
// docs/protocol.md, Chat sessions: Codex's request_user_input_async). No
// request waits for the answer: it is the next message, written into the turn
// under way, or as a new one. Nothing says when the agent has stopped waiting,
// so nothing is read from its steps: the question stands, the session's as an
// open request is, from the moment it comes until a person sends something, a
// newer one comes or its turn is stopped; a turn that ends by itself leaves
// it. And from the moment it comes until that turn ends, and for as long as it
// stands, no line a person sends waits for a turn's end.

// QuestionOverWords are a standing question's end where nobody answered it: a
// newer one took its place, the session moved to its terminal, or its agent
// was started again.
const QuestionOverWords = "Closed before it was answered."

// standingLocked is the question that stands, nil for none. The caller holds
// s.mu.
func (p *protocolWay) standingLocked() *openPermission {
	if i := slices.IndexFunc(p.perms, func(r *openPermission) bool { return r.standing }); i >= 0 {
		return p.perms[i]
	}
	return nil
}

// requestsOpenLocked says a request of the agent's waits for a word: any that
// is open but a question that stands. The caller holds s.mu.
func (p *protocolWay) requestsOpenLocked() bool {
	return slices.ContainsFunc(p.perms, func(r *openPermission) bool { return !r.standing })
}

// goesNowLocked says a line sent now goes into the turn under way: the agent
// asked in it, or a question stands. The caller holds s.mu.
func (p *protocolWay) goesNowLocked() bool { return p.turnAsked || p.standingLocked() != nil }

// turnOfLocked is the turn a line sent now is of: the one under way for one
// that goes into it (now), else the next. The caller holds s.mu.
func (p *protocolWay) turnOfLocked(now bool) uint32 {
	if now && p.inTurn {
		return p.turns
	}
	return p.turns + 1
}

// Asked is a question of the agent's that waits for nobody: its text as the
// agent wrote it, and the session's question from here (needs you). It takes
// the place of one that still stands.
func (e protocolEvents) Asked(q Asked) {
	if q.Text != "" {
		e.Text(q.Ref, q.Text, true)
	}
	if !e.begin() {
		return
	}
	s, p := e.s, e.p
	out := applied{event: "asked"}
	if !p.stopping && s.moveDone == nil {
		s.endStandingLocked(p, &out)
		p.turnAsked = p.busyLocked()
		p.perms = append(p.perms, &openPermission{question: NewID(), ref: q.Ref, plain: plainQuestion, standing: true})
		s.showPermissionsLocked(p, &out)
	}
	s.mu.Unlock()
	s.sendApplied(out)
}

// endStandingLocked closes the question that stands, unanswered. The caller
// holds s.mu.
func (s *Local) endStandingLocked(p *protocolWay, out *applied) {
	if r := p.standingLocked(); r != nil {
		s.closePermissionLocked(p, r, PermissionWithdrawn, QuestionOverWords, nil, out)
	}
}

// answerStandingLocked ends the question that stands with what by sent: the
// first thing a person sends after it came is its answer, whatever it says.
// Who may send is the caller's to have looked at. The caller holds s.mu.
func (s *Local) answerStandingLocked(p *protocolWay, by *Subscription, reqID string, out *applied) {
	r := p.standingLocked()
	if r == nil {
		return
	}
	name := by.answerer()
	s.keepResultLocked(r.question, &Answer{By: by.ID, ByName: name, At: time.Now().UTC(), Message: permissionWords(r.plain), ReqID: reqID})
	s.closePermissionLocked(p, r, PermissionAllowed, "", nil, out)
	if r.seq != 0 {
		s.reviseLocked(r.seq, func(e *TranscriptEntry) { e.ByName = oneLine(name, maxPromptName) }, out)
	}
	out.server = append(out.server, ActivityEntry{Type: ActivityInput, By: by.ID, ByName: name, Message: answeredQuestionWords})
}

// answeredQuestionWords is the activity line of a question answered: never
// what the answer said.
const answeredQuestionWords = "Answered the agent's question."

// NotTaken is a message the agent's turn refused (Codex steers no review, and
// no turn that has ended): never lost, it goes as a turn of its own.
func (e protocolEvents) NotTaken(ref string, over bool) {
	if !e.begin() {
		return
	}
	s, p := e.s, e.p
	out := applied{event: "not_taken"}
	q := p.inflight
	if q == nil || q.msg.Ref != ref {
		q = nil
		// Refused after AcceptWait: not taken all the same.
		if i := slices.IndexFunc(p.unconfirmed, func(u *queuedMessage) bool { return u.msg.Ref == ref }); i >= 0 {
			q = p.unconfirmed[i]
			p.unconfirmed = slices.Delete(p.unconfirmed, i, i+1)
		}
	}
	if q != nil && q.now {
		s.notTakenLocked(p, q, over, &out)
	}
	s.mu.Unlock()
	s.sendApplied(out)
}

// notTakenLocked has q, which the turn under way did not take, wait behind
// every line that waits, to be written as any of them: at once where that
// turn has ended (over) and none waits. Only one that does wait is shown
// waiting. The caller holds s.mu.
func (s *Local) notTakenLocked(p *protocolWay, q *queuedMessage, over bool, out *applied) {
	if q.timer != nil {
		q.timer.Stop()
	}
	if p.inflight == q {
		p.inflight = nil
	}
	shown := PromptWritten
	if !over || len(p.queue) > 0 {
		shown = PromptQueued
	}
	// Its claim on another question, if it had one, was settled as it was
	// first written.
	q.now, q.claim, q.state = false, 0, PromptQueued
	p.queue = append(p.queue, q)
	s.transcript.pin(q.seq, true)
	turn := p.turns + 1
	s.reviseLocked(q.seq, func(e *TranscriptEntry) { e.State, e.Turn = shown, turn }, out)
	out.kick = true
}
