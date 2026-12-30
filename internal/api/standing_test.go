package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/brakeman"
	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session"
	"github.com/rocksolidlabs/conductor/internal/session/sessiontest"
)

// A question Codex goes on beside, covered by a request it waits for, is not
// gone to whoever follows it: its item says it is set aside, and the router is
// told of nothing, nor asked twice as the question is back.
func TestACoveredQuestionIsNotGone(t *testing.T) {
	seams := watchRouter(t)
	router := &fakeRouter{}
	e := routerEnv(t, router)
	const id = "c0fe5ed000000001"
	l := newFakeSession(t, e, id, session.Options{}).l
	f := sessiontest.NewFakeProtocol()
	if err := sessiontest.EnterProtocol(l, f.Start()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Stop(context.Background()) })
	op := operatorChat(t, l)
	f.TurnStarted("")
	f.Asked(session.Asked{Ref: "q1", Text: "Which drink?", Questions: []session.AskedPart{{Title: "Which drink?", Options: []string{"Tea", "Coffee"}}}})
	asked := l.Info().Attention.ID
	seams.wait(t, "routed", asked)
	item := func() *inboxItem {
		t.Helper()
		ref, err := brakeman.ParseRef(questionRef(id, asked))
		if err != nil {
			t.Fatal(err)
		}
		it, err := e.srv.inboxItemOf(context.Background(), ref)
		if err != nil {
			t.Fatalf("the question's item: %v", err)
		}
		return it
	}

	f.ToolStarted(session.ToolStep{Ref: "c-1", Name: "Bash", Input: []byte(`{"command":"make"}`)})
	f.Permission(session.PermissionRequest{Ref: "r-1", Call: "c-1", Tool: "Bash", Input: []byte(`{"command":"make"}`)})
	over := openEntry(t, l, "c-1")
	if l.Info().Attention.ID != over.Question {
		t.Fatalf("the command is not shown: %+v", l.Info().Attention)
	}
	if it := item(); !strings.HasPrefix(it.Now, "not open now: set aside: ") || len(it.Actions) != 0 {
		t.Fatalf("covered: %+v", it)
	}
	seams.wait(t, "routed", over.Question)
	seams.settle(t, e, id)
	if got := router.resolvedIDs(); len(got) != 0 {
		t.Fatalf("resolved while it is covered: %q", got)
	}

	if err := l.AnswerPermission(context.Background(), op, proto.PermissionAnswer{T: proto.CtlPermissionAnswer, ReqID: "a1", Question: over.Question, Call: over.Call, Sha256: over.InputSha256, CardSha256: over.CardSha256, Choice: proto.PermissionAllowOnce}); err != nil {
		t.Fatal(err)
	}
	if it := item(); it.Now != "" || it.Question != session.AsksWords {
		t.Fatalf("back: %+v", it)
	}
	until(t, "the command resolved", func() bool { _, n := router.resolution(over.Question); return n == 1 })
	seams.settle(t, e, id)
	if got := router.routedIDs(); !slices.Equal(got, []string{asked, over.Question}) {
		t.Fatalf("routed %q", got)
	}
	if got := router.resolvedIDs(); !slices.Equal(got, []string{over.Question}) {
		t.Fatalf("resolved %q", got)
	}
}
