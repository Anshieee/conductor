package proto

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// A chat's permission request (docs/protocol.md, Chat sessions;
// docs/plans/chat-or-terminal.md, design 7): a call the agent puts to
// Conductor's prompt tool is a permission entry in the transcript, shown as
// the session's question, and the operator alone answers it with
// permission_answer, bound to the request by its call and its input's
// digest. Every other answer path refuses it (ErrCodePermission).

// CtlPermissionAnswer is the operator's answer to a permission request
// (client -> owner).
const CtlPermissionAnswer = "permission_answer"

// The choices of a permission_answer.
const (
	PermissionAllowOnce = "allow_once"
	PermissionDeny      = "deny"
	// PermissionAllowSession allows for the rest of the agent's child's
	// session: valid only for a request whose entry offers it
	// (offersSession), refused bad_frame for any other.
	PermissionAllowSession = "allow_session"
	// PermissionAnswerQuestion answers a question the agent asks with its
	// own question tool: valid only for a request whose entry carries it
	// (ask), refused bad_frame for any other.
	PermissionAnswerQuestion = "answer"
)

// The permission request's error codes (ErrorMsg.Code).
const (
	// ErrCodeStaleRequest answers a permission_answer whose call, digest or
	// claim no longer matches the open request, or whose call has a result:
	// the request stays open.
	ErrCodeStaleRequest = "stale_request"
	// ErrCodeNotAnswerer answers a permission_answer from anyone but the
	// operator: a link's viewer of any role, a decision link, a relayed
	// viewer.
	ErrCodeNotAnswerer = "not_answerer"
)

// The permission_answer's bounds, in bytes.
const (
	// MaxPermissionQuestion bounds its question, a session question's id.
	MaxPermissionQuestion = 32
	// MaxPermissionCall bounds its call, the agent's id of the tool call.
	MaxPermissionCall = 128
	// PermissionSha256Len is its digest's length: 64 lowercase hex digits.
	PermissionSha256Len = 64
	// MaxPermissionMessage bounds the message a deny tells the agent.
	MaxPermissionMessage = 500
	// MaxPermissionChoices bounds a question's choices, and so an answer's
	// pick.
	MaxPermissionChoices = 4
	// MaxPermissionText bounds the person's own words that answer a
	// question.
	MaxPermissionText = 1000
	// MaxPermissionRevise bounds what a person writes that a plan should do
	// differently: as much as any message to the agent.
	MaxPermissionRevise = MaxSubmit
)

// PermissionAnswer answers an open permission request (client -> owner, the
// operator alone): Question is the request's question id, Call the agent's
// id of the call and Sha256 the input's digest, as the request's entry gave
// them; CardSha256, where the page read the request's card, the digest of
// the card's bytes it drew (the entry's cardSha256); Choice allow_once or
// deny; Message, with a deny, what the agent is told. With answer, Pick is
// the place of the question's choice, from 1, or Text the person's own
// words, one of the two. With a deny of a plan (the entry's plan) and no
// Message, Revise is what should be different, line breaks and all, told to
// the agent as it is. Answered answer_ok naming ReqID once the verdict was delivered, or
// an ErrorMsg naming it (question_answered, stale_request, not_answerer,
// read_only, moving, not_protocol, bad_frame).
type PermissionAnswer struct {
	T        string `json:"t"`
	ReqID    string `json:"reqId"`
	Question string `json:"question"`
	Call     string `json:"call"`
	Sha256   string `json:"sha256"`
	// CardSha256 is absent, or 64 lowercase hex digits.
	CardSha256 string `json:"cardSha256,omitempty"`
	Choice     string `json:"choice"`
	Message    string `json:"message,omitempty"`
	Pick       int    `json:"pick,omitempty"`
	Text       string `json:"text,omitempty"`
	Revise     string `json:"revise,omitempty"`
}

// Valid reports whether m is within its bounds: a reqId of 1 to
// MaxTranscriptReqID printable ASCII, a question of 1 to
// MaxPermissionQuestion printable ASCII, a call of at most
// MaxPermissionCall printable ASCII, a digest of 64 lowercase hex digits, a
// card's digest absent or of 64 lowercase hex digits, a choice of the
// closed set, a message of at most MaxPermissionMessage
// bytes of valid UTF-8 with no control character, with a deny alone, and
// with an answer alone either a pick of 1 to MaxPermissionChoices or a text
// (ValidPermissionText); a revise (ValidPermissionRevise) with a deny alone,
// and then no message.
func (m PermissionAnswer) Valid() bool {
	if m.T != CtlPermissionAnswer || !validReqID(m.ReqID) {
		return false
	}
	if m.Question == "" || len(m.Question) > MaxPermissionQuestion || !printable(m.Question) {
		return false
	}
	if len(m.Call) > MaxPermissionCall || !printable(m.Call) || !lowerHex(m.Sha256, PermissionSha256Len) {
		return false
	}
	if m.CardSha256 != "" && !lowerHex(m.CardSha256, PermissionSha256Len) {
		return false
	}
	if m.Choice != PermissionAnswerQuestion && (m.Pick != 0 || m.Text != "") {
		return false
	}
	if m.Revise != "" && (m.Choice != PermissionDeny || m.Message != "" || !ValidPermissionRevise(m.Revise)) {
		return false
	}
	switch m.Choice {
	case PermissionAnswerQuestion:
		picks, writes := m.Pick >= 1 && m.Pick <= MaxPermissionChoices, ValidPermissionText(m.Text)
		if m.Message != "" || !(picks && m.Text == "" || writes && m.Pick == 0) {
			return false
		}
	case PermissionAllowOnce, PermissionAllowSession:
		if m.Message != "" {
			return false
		}
	case PermissionDeny:
	default:
		return false
	}
	return len(m.Message) <= MaxPermissionMessage && utf8.ValidString(m.Message) && noControl(m.Message)
}

// ValidPermissionText reports whether s answers a question: not blank, at
// most MaxPermissionText bytes of valid UTF-8, no control character.
func ValidPermissionText(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= MaxPermissionText && utf8.ValidString(s) && noControl(s)
}

// ValidPermissionRevise reports whether s says what a plan should do
// differently: not blank, at most MaxPermissionRevise bytes of valid UTF-8,
// no control character but a line feed and a tab.
func ValidPermissionRevise(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= MaxPermissionRevise && utf8.ValidString(s) &&
		noControl(strings.NewReplacer("\n", "", "\t", "").Replace(s))
}

// lowerHex reports whether s is n lowercase hex digits.
func lowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// DecodePermissionAnswer reads a permission_answer strictly (no field it
// does not know), within its bounds.
func DecodePermissionAnswer(payload []byte) (PermissionAnswer, error) {
	var m PermissionAnswer
	if err := decodeStrict(payload, &m); err != nil {
		return m, fmt.Errorf("proto: bad permission_answer: %w", err)
	}
	if !m.Valid() {
		return m, fmt.Errorf("proto: permission_answer past its bounds")
	}
	return m, nil
}
