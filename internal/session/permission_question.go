package session

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/rocksolidlabs/conductor/internal/proto"
)

// A question a chat's agent asks with its own question tool (docs/protocol.md,
// Permission requests): Claude Code puts the tool's call to Conductor's
// prompt tool as any other, and takes the answer as the call's input
// updated: its own questions, and answers by the question's words. The
// server alone reads the call (askedOf) and makes that input
// (QuestionAnswer), from the call as it kept it.

// QuestionTool is Claude Code's question tool, as its calls name it: the
// one tool whose call is ever answered with an input updated.
const QuestionTool = "AskUserQuestion"

// MaxAsked bounds a question as its entry encodes it (askedQuestion.text):
// with it the rest of a request's entry is sent whole
// (proto.MaxTranscriptEntry). A question past it is asked as any other call
// is.
const MaxAsked = 5 << 10

// AsksWords are the attention's message of a question, fixed: the
// question's own words stay in the transcript.
const AsksWords = "The agent asks a question."

// plainQuestion is the plain words' kind of a question's request
// (permissionQuestions): its entry's stays its tool's.
const plainQuestion = "question"

// typedAnswerWords stand in the transcript for the question tool's result
// where the person answered in their own words, which that result repeats:
// a typed answer is shown to its sender alone.
const typedAnswerWords = "Answered in the person's own words."

// askedQuestion is a question as the session read it of its call, and its
// text as the card draws it.
type askedQuestion struct {
	words   string
	choices []askedChoice
	// text is what the entry carries and the page draws, in the card's
	// format (card.go, a head's): a leaf "ask", the question's words, then
	// for each choice a leaf "label" and, for one with a description, a
	// leaf "line". The copied-output check keeps the same text (PartAsk).
	text *CardHead
}

// askedChoice is one of a question's choices.
type askedChoice struct{ label, description string }

// draw makes q's text; false for one past MaxAsked.
func (q *askedQuestion) draw() bool {
	w := cardWriter{room: MaxAsked}
	w.leafString("ask", q.words, false, true)
	for _, c := range q.choices {
		w.leafString("label", c.label, false, true)
		if c.description != "" {
			w.leafString("line", c.description, false, true)
		}
	}
	if w.over {
		return false
	}
	q.text = &CardHead{Tree: json.RawMessage("[" + string(w.hdr) + "]"), Text: string(w.txt), Hidden: w.hidden}
	b, err := proto.MarshalRaw(q.text)
	return err == nil && len(b) <= MaxAsked
}

// askedOf is the question the question tool's input asks, nil for one that
// stays a call like any other: several questions, one that takes several
// choices, fewer than two choices or more than proto.MaxPermissionChoices,
// two labels alike, a label that is no answer (proto.ValidPermissionText),
// a control character but a tab or a line feed in its other words, or one
// past MaxAsked. Keys are read exactly as written, never in another case.
func askedOf(input []byte) *askedQuestion {
	var call, q map[string]json.RawMessage
	var qs, opts []json.RawMessage
	if json.Unmarshal(input, &call) != nil || json.Unmarshal(call["questions"], &qs) != nil || len(qs) != 1 || json.Unmarshal(qs[0], &q) != nil {
		return nil
	}
	if several, ok := q["multiSelect"]; ok && string(several) != "false" {
		return nil
	}
	a := &askedQuestion{}
	if !askedText(q["question"], &a.words) || strings.TrimSpace(a.words) == "" {
		return nil
	}
	if json.Unmarshal(q["options"], &opts) != nil || len(opts) < 2 || len(opts) > proto.MaxPermissionChoices {
		return nil
	}
	seen := map[string]bool{}
	for _, raw := range opts {
		var o map[string]json.RawMessage
		var c askedChoice
		if json.Unmarshal(raw, &o) != nil || !askedText(o["label"], &c.label) || !proto.ValidPermissionText(c.label) || seen[c.label] {
			return nil
		}
		if d, ok := o["description"]; ok && !askedText(d, &c.description) {
			return nil
		}
		seen[c.label] = true
		a.choices = append(a.choices, c)
	}
	if !a.draw() {
		return nil
	}
	return a
}

// askedText reads the JSON string raw into s, false for anything else and
// for one the wire would not carry as it is (wireText).
func askedText(raw json.RawMessage, s *string) bool {
	return bytes.HasPrefix(raw, []byte{'"'}) && json.Unmarshal(raw, s) == nil && wireText(*s) == *s
}

// QuestionAnswer is the input that answers the question tool's call whose
// input is input with answer, a choice's label or the person's own words:
// the call's own questions as they came, and answers, whose one key is the
// question's words. False for an input that is no question answered so
// (askedOf) and for an answer past its bounds.
func QuestionAnswer(input []byte, answer string) ([]byte, bool) {
	q := askedOf(input)
	if q == nil || !proto.ValidPermissionText(answer) {
		return nil, false
	}
	var call map[string]json.RawMessage
	if json.Unmarshal(input, &call) != nil {
		return nil, false
	}
	b, err := proto.MarshalRaw(struct {
		Questions json.RawMessage   `json:"questions"`
		Answers   map[string]string `json:"answers"`
	}{call["questions"], map[string]string{q.words: answer}})
	return b, err == nil
}

// answerTo is the input the agent is given for a: nil for a deny, and for
// an allow of a request that is no question. False where a's choice is not
// one r takes: only a plan is sent back with a revise, a question takes one of its own choices or the person's
// words, never an allow, and no other request takes either.
func (r *openPermission) answerTo(a proto.PermissionAnswer) (input []byte, ok bool) {
	switch {
	case a.Choice == proto.PermissionDeny:
		return nil, a.Revise == "" || r.plain == plainPlan
	case (r.ask != nil) != (a.Choice == proto.PermissionAnswerQuestion):
		return nil, false
	case r.ask == nil:
		return nil, a.Choice != proto.PermissionAllowSession || r.offersSession
	case a.Pick > len(r.ask.choices):
		return nil, false
	case a.Pick > 0:
		return QuestionAnswer(r.input, r.ask.choices[a.Pick-1].label)
	}
	return QuestionAnswer(r.input, a.Text)
}
