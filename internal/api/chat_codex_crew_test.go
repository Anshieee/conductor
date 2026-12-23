package api

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/session"
)

// A crew asked around a Codex chat, by its agent's token or the workbench's,
// is refused 409 chat_no_crew in the refusal's words before anything is
// made: no project, no run, no session started; its chat still takes its owner's next line, and it moves
// back to its terminal.
func TestACodexChatAskingForACrewIsRefusedAndKeepsItsChat(t *testing.T) {
	c, _ := newCodexChatEnv(t, nil, nil)
	l := c.launchCodex(t)
	id := l.Info().ID
	c.turnEnded(t, id)
	if code, out := c.move(t, id, session.WayProtocol); code != http.StatusOK {
		t.Fatalf("to Chat: %d %v", code, out)
	}
	moved(t, l, session.WayProtocol)
	terminals := len(c.rt.Asked("StartTerminal"))
	for _, tok := range []string{c.agentToken(id), adminToken} {
		resp, out := c.do("POST", "/api/sessions/"+id+"/crew", tok, work(nil))
		if code, words := refusalOf(out); resp.StatusCode != http.StatusConflict || code != "chat_no_crew" || words != session.ChatNoCrewWords {
			t.Fatalf("a crew around a Codex chat: %d %v", resp.StatusCode, out)
		}
	}
	if page, err := c.srv.dispatch.Projects(t.Context(), false, 0, ""); err != nil || len(page.Projects) != 0 {
		t.Fatalf("projects made: %+v %v", page.Projects, err)
	}
	if runs := c.srv.runs.List(); len(runs) != 0 {
		t.Fatalf("runs launched: %v", runs)
	}
	if n := len(c.rt.Asked("StartTerminal")); n != terminals {
		t.Fatalf("%d terminals started, %d before the request", n, terminals)
	}
	if n := len(c.srv.registry.List()); n != 1 {
		t.Fatalf("%d sessions listed", n)
	}
	if _, err := l.Submit(context.Background(), session.Submission{Text: "hello", By: operatorChat(t, l)}); err != nil && !errors.Is(err, session.ErrSubmitPending) {
		t.Fatal(err)
	}
	entriesWhen(t, l, "the stub's answer", func(es []session.TranscriptEntry) bool {
		return hasEntry(es, func(e session.TranscriptEntry) bool {
			return e.Kind == session.EntryText && e.Text == "stub chat: hello" && e.Final
		})
	})
	entriesWhen(t, l, "the turn's end", func(es []session.TranscriptEntry) bool {
		return hasEntry(es, func(e session.TranscriptEntry) bool { return e.Kind == session.EntryTurn && e.Phase == "end" })
	})
	if code, out := c.move(t, id, session.WayTerminal); code != http.StatusOK {
		t.Fatalf("back to the terminal: %d %v", code, out)
	}
	moved(t, l, session.WayTerminal)
}
