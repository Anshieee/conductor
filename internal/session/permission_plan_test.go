package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session/sessiontest"
)

// A plan the agent asks approval for with its own plan tool: marked on its
// entry, its text a part of its own, answered as any other request is.

func planCall(plan string) string {
	b, _ := proto.MarshalRaw(map[string]string{"plan": plan, "planFilePath": "/home/ada/.claude/plans/a.md"})
	return string(b)
}

func revise(e TranscriptEntry, words string) proto.PermissionAnswer {
	a := answerOf(e, proto.PermissionDeny)
	a.Revise = words
	return a
}

// The plan's text is kept as the agent wrote it, its digest in the entry,
// and the row says a plan waits. An allow approves it with no input
// changed; words send it back as they are, and the next ask is a new
// request.
func TestAPlanIsApprovedOrSentBack(t *testing.T) {
	s, f, _ := permissionSession(t, Options{})
	op := operator(t, s)
	const plan = "# Plan\n\n- one\n\t- two \"<b>\"  \n"
	announce(f, "c-1", PlanTool, planCall(plan))
	held := ask(s, "c-1", PlanTool, planCall(plan))
	e := openRequest(t, s, "c-1")
	sum := sha256.Sum256([]byte(plan))
	if e.Plan == nil || *e.Plan != (EntryPlan{Bytes: len(plan), Sha256: hex.EncodeToString(sum[:])}) || strings.Join(e.Choices, " ") != "allow_once deny" || e.CardSha256 == "" {
		t.Fatalf("the plan's entry %+v, %+v", e, e.Plan)
	}
	if got, total, cut, err := s.TranscriptPart(e.Seq, PartPlan, 0); err != nil || string(got) != plan || total != len(plan) || cut {
		t.Fatalf("the plan's part %q %d %v %v", got, total, cut, err)
	}
	if att := s.Info().Attention; att.Message != PlanWords || att.Kind != KindPermission || att.Source != SourceProtocol {
		t.Fatalf("the attention %+v", att)
	}
	words := "Use tabs.\n\n\t\"Not\" spaces <please>." + strings.Repeat(" more", 200)
	if err := s.AnswerPermission(context.Background(), op, revise(e, words)); err != nil {
		t.Fatal(err)
	}
	if v := held.returned(t); v.Allow || !v.ByPerson || v.Message != words {
		t.Fatalf("the plan sent back %+v", v)
	}
	if e := entryOf(t, s, e.Seq); e.State != PermissionDenied || e.ByName != "Ada" || e.Why != "" {
		t.Fatalf("the entry sent back %+v", e)
	}
	// The call's error repeats the words: the transcript keeps none.
	f.ToolEnded("c-1", ToolResult{Status: ToolError, Output: []byte(words)})
	es, _ := s.Transcript(0, MaxTranscriptPage)
	for _, x := range es {
		if b, _ := json.Marshal(x); strings.Contains(string(b), "Use tabs") {
			t.Errorf("an entry holds the person's words: %s", b)
		}
		if x.Kind == EntryTool {
			if out, _, _, err := s.TranscriptPart(x.Seq, PartOutput, 0); err != nil || string(out) != sentBackWords {
				t.Errorf("the call's result %q %v", out, err)
			}
		}
	}

	announce(f, "c-2", PlanTool, planCall("# Plan 2"))
	held = ask(s, "c-2", PlanTool, planCall("# Plan 2"))
	e = openRequest(t, s, "c-2")
	if err := s.AnswerPermission(context.Background(), op, answerOf(e, proto.PermissionAllowOnce)); err != nil {
		t.Fatal(err)
	}
	if v := held.returned(t); !v.Allow || v.UpdatedInput != nil || v.Message != "" {
		t.Fatalf("the approval %+v", v)
	}
}

// Only a clean plan within its bound, with nothing beside it that its card
// would not say, is marked; anything else is asked about as a call is.
func TestWhatIsNoPlanKeepsTheCallsCard(t *testing.T) {
	at := strings.Repeat("p", MaxPlan)
	for name, c := range map[string]struct {
		tool, input string
		plan        bool
	}{
		"a plan alone":        {PlanTool, `{"plan":"# Plan"}`, true},
		"a plan at its bound": {PlanTool, planCall(at), true},
		"past its bound":      {PlanTool, planCall(at + "p"), false},
		"blank":               {PlanTool, planCall(" \n"), false},
		"no plan":             {PlanTool, `{"planFilePath":"/a.md"}`, false},
		"a plan no string":    {PlanTool, `{"plan":["a"]}`, false},
		"a control character": {PlanTool, `{"plan":"a\u001b[2Jb"}`, false},
		"a C1 control":        {PlanTool, `{"plan":"# Plan\u0085two"}`, false},
		"the last C1 control": {PlanTool, `{"plan":"# Plan\u009f"}`, false},
		"a byte-order mark":   {PlanTool, `{"plan":"\ufeff"}`, false},
		"the mark and a line": {PlanTool, `{"plan":"\ufeff\n"}`, false},
		"the mark first":      {PlanTool, `{"plan":"\ufeff# Plan"}`, false},
		"hidden marks alone":  {PlanTool, `{"plan":"\u200b\u2060 \n\u3164"}`, false},
		"no-break spaces":     {PlanTool, `{"plan":"\u00a0\u3000"}`, false},
		"a Hangul filler":     {PlanTool, `{"plan":"\u115f"}`, false},
		"another filler":      {PlanTool, `{"plan":"\u1160"}`, false},
		"a third filler":      {PlanTool, `{"plan":"\u3164"}`, false},
		"the half-width one":  {PlanTool, `{"plan":"\uffa0"}`, false},
		"the blank Braille":   {PlanTool, `{"plan":"\u2800"}`, false},
		"blanks and marks":    {PlanTool, `{"plan":" \u2800\n\u200b\u115f\t"}`, false},
		"a blank by words":    {PlanTool, `{"plan":"# Plan \u2800"}`, true},
		"a hidden mark in it": {PlanTool, `{"plan":"# Plan \u2764\ufe0f"}`, true},
		"a grant beside it":   {PlanTool, `{"plan":"# Plan","allowedPrompts":[{"tool":"Bash","prompt":"run anything"}]}`, false},
		"another key's case":  {PlanTool, `{"Plan":"# Plan"}`, false},
		"another tool":        {"Bash", `{"plan":"# Plan"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, _ := permissionSession(t, Options{})
			announce(f, "c-1", c.tool, c.input)
			ask(s, "c-1", c.tool, c.input)
			e := openRequest(t, s, "c-1")
			_, _, _, err := s.TranscriptPart(e.Seq, PartPlan, 0)
			want := permissionWords(e.Plain)
			if c.plan {
				want = PlanWords
			}
			if (e.Plan != nil) != c.plan || (err == nil) != c.plan || s.Info().Attention.Message != want {
				t.Fatalf("plan %+v, its part %v, the attention %q", e.Plan, err, s.Info().Attention.Message)
			}
		})
	}
}

// A plan changed between its call and its request is asked about by nobody,
// and the agent is told to ask again; any other call's difference, and a
// plan's call of no such turn, is refused as before.
func TestAPlanChangedAfterItsCallIsToAskAgain(t *testing.T) {
	s, f, _ := permissionSession(t, Options{})
	announce(f, "c-1", PlanTool, planCall("# Old"))
	if v := ask(s, "c-1", PlanTool, planCall("# New")).returned(t); v.Allow || v.Message != PlanChangedWords {
		t.Fatalf("the changed plan %+v", v)
	}
	f.ToolEnded("c-1", ToolResult{Status: ToolError})
	announce(f, "c-2", PlanTool, planCall("# New"))
	ask(s, "c-2", PlanTool, planCall("# New"))
	if e := openRequest(t, s, "c-2"); e.Plan == nil {
		t.Fatalf("the plan asked again %+v", e)
	}
	announce(f, "c-3", "Bash", bash("ls"))
	if v := ask(s, "c-3", "Bash", bash("rm")).returned(t); v.Message != NotACallWords {
		t.Fatalf("a changed command %+v", v)
	}
	if v := ask(s, "c-3", PlanTool, planCall("# New")).returned(t); v.Message != NotACallWords {
		t.Fatalf("another tool's call %+v", v)
	}
}

// Who answers a plan is who answers any request; what sends one back
// answers no other request, and an approval names the card's digest.
func TestWhatDoesNotAnswerAPlan(t *testing.T) {
	s, f, _ := permissionSession(t, Options{})
	op := operator(t, s)
	announce(f, "c-1", PlanTool, planCall("# Plan"))
	ask(s, "c-1", PlanTool, planCall("# Plan"))
	e := openRequest(t, s, "c-1")
	guest, err := s.AttachWith(AttachOptions{Role: RoleControl, Name: "Guest", LinkID: "l1"}, newChanSink(false))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Detach(guest)
	noCard := answerOf(e, proto.PermissionAllowOnce)
	noCard.CardSha256 = ""
	announce(f, "c-2", "Bash", bash("ls"))
	ask(s, "c-2", "Bash", bash("ls"))
	b := openRequest(t, s, "c-2")
	for name, c := range map[string]struct {
		by   *Subscription
		a    proto.PermissionAnswer
		want error
	}{
		"a link's approval":    {guest, answerOf(e, proto.PermissionAllowOnce), ErrNotAnswerer},
		"a link's words":       {guest, revise(e, "no"), ErrNotAnswerer},
		"for the session":      {op, answerOf(e, proto.PermissionAllowSession), ErrBadAnswer},
		"a question's answer":  {op, pickOf(e, 0, "yes"), ErrBadAnswer},
		"no card's digest":     {op, noCard, ErrStaleRequest},
		"a command sent back":  {op, revise(b, "no"), ErrBadAnswer},
		"words past the bound": {op, revise(e, strings.Repeat("w", proto.MaxPermissionRevise+1)), ErrBadAnswer},
	} {
		if err := s.AnswerPermission(context.Background(), c.by, c.a); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if a, b := entryOf(t, s, e.Seq), entryOf(t, s, b.Seq); a.State != PermissionOpen || b.State != PermissionOpen {
		t.Fatalf("the entries %+v %+v", a, b)
	}
}

// unaskedDriver is a driver that says its agent asks nobody once a plan is
// approved.
type unaskedDriver struct{ *sessiontest.FakeProtocol }

func (unaskedDriver) BuildsUnasked() bool { return true }

// What the entry says of the mode the agent goes back to is its driver's
// word: false for one that says none.
func TestAPlansEntrySaysWhatTheDriverSays(t *testing.T) {
	if f := (&sessiontest.FakeProtocol{}); buildsUnasked(f) || !buildsUnasked(unaskedDriver{f}) {
		t.Fatal("not the driver's word")
	}
}
