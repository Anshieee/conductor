package session

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/rocksolidlabs/conductor/internal/proto"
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
// asked in it, or a question stands, and it refused none. The caller holds s.mu.
func (p *protocolWay) goesNowLocked() bool {
	return !p.turnRefused && (p.turnAsked || p.standingLocked() != nil)
}

// queueLocked queues q, which is sent now, at the place at. The caller holds
// s.mu.
func (p *protocolWay) queueLocked(q *queuedMessage, at int) {
	p.sends++
	q.order = p.sends
	p.queue = slices.Insert(p.queue, at, q)
}

// turnOfLocked is the turn a line sent now is of: the one under way for one
// that goes into it (now), else the next. The caller holds s.mu.
func (p *protocolWay) turnOfLocked(now bool) uint32 {
	if now && p.inTurn {
		return p.turns
	}
	return p.turns + 1
}

// cardOf is the question q asks, as its card draws it (askedQuestion): nil
// for one that stays the agent's text: of no part or several, of fewer than
// two choices or more than proto.MaxPermissionChoices, or with words or a
// choice the question tool's card would refuse (askedOf).
func cardOf(q Asked) *askedQuestion {
	if len(q.Questions) != 1 || q.Ref == "" || len(q.Ref) > MaxEntryRef {
		return nil
	}
	one := q.Questions[0]
	if strings.TrimSpace(one.Title) == "" || wireText(one.Title) != one.Title || len(one.Options) < 2 || len(one.Options) > proto.MaxPermissionChoices {
		return nil
	}
	a := &askedQuestion{words: one.Title}
	for i, o := range one.Options {
		if wireText(o) != o || !proto.ValidPermissionText(o) || slices.Contains(one.Options[:i], o) {
			return nil
		}
		a.choices = append(a.choices, askedChoice{label: o})
	}
	if !a.draw() {
		return nil
	}
	return a
}

// Asked is a question of the agent's that waits for nobody, the session's
// question from here (needs you): its card, or its text as the agent wrote it
// where no card shows it. It takes the place of one that still stands.
func (e protocolEvents) Asked(q Asked) {
	asked := cardOf(q)
	if asked == nil && q.Text != "" {
		e.Text(q.Ref, q.Text, true)
	}
	if !e.begin() {
		return
	}
	s, p := e.s, e.p
	out := applied{event: "asked"}
	unshown := false
	if !p.stopping && s.moveDone == nil {
		s.endStandingLocked(p, &out)
		p.turnAsked = p.busyLocked()
		r := s.cardLocked(p, q, asked, &out)
		if r == nil {
			unshown = asked != nil
			r = &openPermission{question: NewID(), ref: q.Ref, plain: plainQuestion}
			p.perms = append(p.perms, r)
		}
		r.standing = true
		s.showPermissionsLocked(p, &out)
	}
	s.mu.Unlock()
	if unshown && q.Text != "" {
		// Its card had no room in the chat's budget (shownFitsLocked).
		e.Text(q.Ref, q.Text, true)
	}
	s.sendApplied(out)
}

// cardLocked opens the card of q, which asks asked, nil where none shows it: a
// request's entry, its one answer "answer" (there is no call to deny), its
// input the question as JSON, which its digest is of. The caller holds s.mu.
func (s *Local) cardLocked(p *protocolWay, q Asked, asked *askedQuestion, out *applied) *openPermission {
	if asked == nil || !s.shownFitsLocked(cardTexts{ask: asked.text}) {
		return nil
	}
	texts := cardTexts{ask: asked.text}
	input, err := json.Marshal(map[string]any{"question": asked.words, "options": q.Questions[0].Options})
	if err != nil {
		return nil
	}
	e := s.permissionEntryLocked(p, "", "", input, inputDigest("", input), "")
	e.Choices, e.Ask = []string{proto.PermissionAnswerQuestion}, asked.text
	r := s.openLocked(p, e, q.Ref, input, texts, nil, out)
	r.ask = asked
	return r
}

// answerCardLocked is a's answer to the standing question r, on its card: the
// next message, as a line in the box is, and taken from the same connection
// alone (ErrOperatorOnly for any other). It goes at once; its words are kept
// nowhere but on their way (a pick as its place). The caller holds s.mu.
func (s *Local) answerCardLocked(p *protocolWay, r *openPermission, by *Subscription, a proto.PermissionAnswer, out *applied) error {
	switch {
	case s.info.Status.Ended():
		return ErrSessionEnded
	case s.moveDone != nil || s.way.Load() != p:
		return ErrMoving
	case s.refusesAsNotOwnLocked(p, by, false):
		return ErrOperatorOnly
	case a.Choice != proto.PermissionAnswerQuestion || a.Pick > len(r.ask.choices):
		return ErrBadAnswer
	case len(p.queue) >= 2*MaxQueuedMessages:
		return ErrTooManyQueued
	}
	answer := a.Text
	if a.Pick > 0 {
		answer = r.ask.choices[a.Pick-1].label
	}
	s.answerStandingLocked(p, by, a.ReqID, out)
	if a.Pick > 0 {
		s.reviseLocked(r.seq, func(e *TranscriptEntry) { e.Picked = a.Pick }, out)
	}
	p.queueLocked(&queuedMessage{
		sub: Submission{By: by}, by: "person", byName: by.answerer(), seq: r.seq, card: true, now: !p.turnRefused, state: PromptQueued,
		msg: Message{Ref: NewID(), Reply: &Reply{Ref: r.ref, Question: r.ask.words, Answer: answer}},
	}, len(p.queue))
	s.transcript.pin(r.seq, true)
	out.kick = p
	return nil
}

// promptLocked writes q's state on its entry, and the turn it goes into (0
// leaves it): the one place a message's state is shown. An answer given on a
// card has no line of its own: its card says it was given, and only that it
// was lost once it can no longer go. The caller holds s.mu.
func (s *Local) promptLocked(q *queuedMessage, state string, turn uint32, out *applied) {
	if q.card {
		if state == PromptWithdrawn {
			s.lostLocked(q, out)
		}
		return
	}
	s.reviseLocked(q.seq, func(e *TranscriptEntry) {
		e.State = state
		if turn != 0 {
			e.Turn = turn
		}
	}, out)
}

// lostLocked says on q's card that its answer did not reach the agent. The
// caller holds s.mu.
func (s *Local) lostLocked(q *queuedMessage, out *applied) {
	s.reviseLocked(q.seq, func(e *TranscriptEntry) { e.State, e.Why, e.Picked = PermissionWithdrawn, RequestLostWords, 0 }, out)
	out.server = append(out.server, ActivityEntry{Type: ActivityStatus, Message: NotDeliveredWords})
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

// notTakenLocked has q, which the turn under way did not take, wait again
// where it was sent: behind every line that waited before it, before any sent
// after it. It is written as any of them, at once where that turn has ended
// (over) and none waits before it. Where it has to wait, those behind it wait
// with it, or they would overtake it; only one that does wait is shown
// waiting. The caller holds s.mu.
func (s *Local) notTakenLocked(p *protocolWay, q *queuedMessage, over bool, out *applied) {
	if q.timer != nil {
		q.timer.Stop()
	}
	if p.inflight == q {
		p.inflight = nil
	}
	// Behind the last that was sent before it: a held line sent on may stand
	// ahead of one sent earlier.
	at := len(p.queue)
	for at > 0 && p.queue[at-1].order > q.order {
		at--
	}
	if p.inTurn && (!over || at > 0) {
		// It waits past this turn's end: no line sent until then goes before.
		p.turnRefused = true
	}
	shown, turn := PromptWritten, p.turns+1
	if p.turnRefused || at > 0 {
		shown = PromptQueued
		for _, o := range p.queue[at:] {
			if o.now {
				o.now = false
				s.promptLocked(o, PromptQueued, turn, out)
			}
		}
	}
	// Its claim on another question, if it had one, was settled as it was
	// first written.
	q.now, q.claim, q.state = false, 0, PromptQueued
	p.queue = slices.Insert(p.queue, at, q)
	s.transcript.pin(q.seq, true)
	s.promptLocked(q, shown, turn, out)
	out.kick = p
}
