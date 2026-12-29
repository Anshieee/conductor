package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session"
)

// A question of the agent's own question tool, as Claude Code 2.1.358 puts
// it to the prompt tool, its words marked to be found in a log.
const questionCall = `{"questions":[{"question":"Which <colour>? ` + inputMarker + `","header":"Colour","multiSelect":false,"options":[{"label":"Red","description":"Warm"},{"label":"Blue","description":"Cold & calm"}]}]}`

func questionResult(answer string) string {
	return `{"behavior":"allow","updatedInput":` + strings.TrimSuffix(questionCall, "}") + `,"answers":{"Which <colour>? ` + inputMarker + `":"` + answer + `"}}}`
}

// The operator's choice, or their own words, reach the agent through the
// tool as the question tool's answer, over the call's own questions.
func TestAQuestionsAnswerReachesTheAgent(t *testing.T) {
	rc := newRouteChat(t, true)
	for i, c := range []struct {
		pick       int
		text, want string
	}{{2, "", "Blue"}, {0, "Green <now> & then", "Green <now> & then"}} {
		ref := fmt.Sprintf("toolu_%d", i)
		rc.f.ToolStarted(session.ToolStep{Ref: ref, Name: session.QuestionTool, Input: []byte(questionCall)})
		rc.c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"permission","arguments":{"tool_name":%q,"input":%s,"tool_use_id":%q}}}`, i+1, session.QuestionTool, questionCall, ref))
		e := rc.open(t, ref)
		if err := rc.l.AnswerPermission(context.Background(), rc.op, proto.PermissionAnswer{T: proto.CtlPermissionAnswer, ReqID: "r1", Question: e.Question, Call: e.Call, Sha256: e.InputSha256, Choice: proto.PermissionAnswerQuestion, Pick: c.pick, Text: c.text}); err != nil {
			t.Fatal(err)
		}
		content, _ := rc.c.byID(i + 1)["result"].(map[string]any)["content"].([]any)
		if len(content) != 1 {
			t.Fatalf("the result's content %v", content)
		}
		if got := content[0].(map[string]any)["text"]; got != questionResult(c.want) {
			t.Fatalf("the agent got %s, want %s", got, questionResult(c.want))
		}
	}
	rc.noOpen(t)
	rc.clean(t)
}

// The tool takes an updatedInput for a question's call alone, and only the
// call's own questions with one answer to its question: any other is a deny.
func TestOnlyAQuestionsOwnAnswerIsTaken(t *testing.T) {
	good := questionResult("Blue")
	if text, ok := questionAnswer([]byte(good+"\n"), []byte(questionCall)); !ok || text != good {
		t.Fatalf("the answer: %s %v", text, ok)
	}
	for name, raw := range map[string]string{
		"other questions":  strings.Replace(good, "Warm", "Hot", 1),
		"another question": strings.Replace(good, `"answers":{"Which`, `"answers":{"What`, 1),
		"two answers":      strings.Replace(good, `"answers":{`, `"answers":{"x":"y",`, 1),
		"no answer":        questionResult(""),
		"one more key":     strings.Replace(good, `"answers":`, `"command":"ls","answers":`, 1),
		"a message":        strings.Replace(good, `"allow",`, `"allow","message":"x",`, 1),
		"a deny":           strings.Replace(good, `"allow"`, `"deny"`, 1),
		"a control":        questionResult(`a\u001bb`),
		"more after it":    good + good,
	} {
		if text, ok := questionAnswer([]byte(raw), []byte(questionCall)); ok {
			t.Errorf("%s: taken as %s", name, text)
		}
		if got := permissionAnswer([]byte(raw)); got != denied(permissionLost) {
			t.Errorf("%s: judged %s", name, got)
		}
	}
	// Another tool's call: its answer is never read as a question's.
	if got := permissionAnswer([]byte(good)); got != denied(permissionLost) {
		t.Errorf("another tool's input updated: %s", got)
	}
	if _, ok := questionAnswer([]byte(good), []byte(`{"command":"ls"}`)); ok {
		t.Error("a command's input was updated")
	}
}
