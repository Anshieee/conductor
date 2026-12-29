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

// MaxAsked bounds a question as its entry encodes it, its words, choices
// and descriptions together: with it, an answer at its bound and the rest
// of a request's, the entry is sent whole (proto.MaxTranscriptEntry). A
// question past it is asked as any other call is.
const MaxAsked = 5 << 10

// AsksWords begin the attention's message of a question: no other request's
// words begin so (permissionQuestions).
const AsksWords = "Asks a question: "

// AskedQuestion is a question as its entry carries it: its words and its
// choices, as the agent sent them.
type AskedQuestion struct {
	Words   string        `json:"words"`
	Choices []AskedChoice `json:"choices"`
}

// AskedChoice is one of a question's choices.
type AskedChoice struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// askedOf is the question the question tool's input asks, nil for one that
// stays a call like any other: several questions, one that takes several
// choices, fewer than two choices or more than proto.MaxPermissionChoices,
// two labels alike, a label that is no answer (proto.ValidPermissionText),
// a control character but a tab or a line feed in its other words, or one
// past MaxAsked. Keys are read exactly as written, never in another case.
func askedOf(input []byte) *AskedQuestion {
	var call, q map[string]json.RawMessage
	var qs, opts []json.RawMessage
	if json.Unmarshal(input, &call) != nil || json.Unmarshal(call["questions"], &qs) != nil || len(qs) != 1 || json.Unmarshal(qs[0], &q) != nil {
		return nil
	}
	if several, ok := q["multiSelect"]; ok && string(several) != "false" {
		return nil
	}
	a := &AskedQuestion{}
	if !askedText(q["question"], &a.Words) || strings.TrimSpace(a.Words) == "" {
		return nil
	}
	if json.Unmarshal(q["options"], &opts) != nil || len(opts) < 2 || len(opts) > proto.MaxPermissionChoices {
		return nil
	}
	seen := map[string]bool{}
	for _, raw := range opts {
		var o map[string]json.RawMessage
		var c AskedChoice
		if json.Unmarshal(raw, &o) != nil || !askedText(o["label"], &c.Label) || !proto.ValidPermissionText(c.Label) || seen[c.Label] {
			return nil
		}
		if d, ok := o["description"]; ok && !askedText(d, &c.Description) {
			return nil
		}
		seen[c.Label] = true
		a.Choices = append(a.Choices, c)
	}
	if b, err := proto.MarshalRaw(a); err != nil || len(b) > MaxAsked {
		return nil
	}
	return a
}

// askedText reads the JSON string raw into s, false for anything else and
// for one the wire would not carry as it is (wireText).
func askedText(raw json.RawMessage, s *string) bool {
	return bytes.HasPrefix(raw, []byte{'"'}) && json.Unmarshal(raw, s) == nil && wireText(*s) == *s
}

// askWords is what the attention says of a question: that one is asked, and
// its words in one line, cut to fit with SummaryCutMark.
func askWords(q *AskedQuestion) string {
	w := AsksWords + strings.Join(strings.Fields(q.Words), " ")
	if len(w) > MaxAttentionMessage {
		w = cutAt(w, MaxAttentionMessage-len(SummaryCutMark)) + SummaryCutMark
	}
	return w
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
	}{call["questions"], map[string]string{q.Words: answer}})
	return b, err == nil
}

// answerTo is what a answers r with, and the input the agent is given for
// it: "" and nil for a deny, and for an allow of a request that is no
// question. False where a's choice is not one r takes: a question takes
// one of its own choices or the person's words, never an allow, and no
// other request takes either.
func (r *openPermission) answerTo(a proto.PermissionAnswer) (answer string, input []byte, ok bool) {
	switch {
	case a.Choice == proto.PermissionDeny:
		return "", nil, true
	case (r.ask != nil) != (a.Choice == proto.PermissionAnswerQuestion):
		return "", nil, false
	case r.ask == nil:
		return "", nil, a.Choice != proto.PermissionAllowSession || r.offersSession
	case a.Pick > len(r.ask.Choices):
		return "", nil, false
	case a.Pick > 0:
		answer = r.ask.Choices[a.Pick-1].Label
	default:
		answer = a.Text
	}
	input, ok = QuestionAnswer(r.input, answer)
	return answer, input, ok
}
