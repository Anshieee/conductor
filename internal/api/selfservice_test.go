package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/config"
	"github.com/rocksolidlabs/conductor/internal/session"
)

// agentOf gives the session a known agent token and returns it.
func agentOf(t *testing.T, e *testEnv, id string) string {
	t.Helper()
	d, ok := e.srv.Registry().Get(id)
	if !ok {
		t.Fatal("no session")
	}
	tok := "agent-token-" + id
	d.(*session.Local).SetAgentToken(tok)
	return tok
}

func itoa(n int) string { return strconv.Itoa(n) }

func memberDef(name, agent, when string) map[string]any {
	return map[string]any{"name": name, "agentId": agent, "prompt": "", "start": map[string]any{"when": when}}
}

// launchedCrew saves a crew of members and launches it as its owner does: a
// run of members without tasks. It answers the run as launched and the
// first member's session, running.
func launchedCrew(t *testing.T, e *testEnv, yolo bool, members ...map[string]any) (map[string]any, string) {
	t.Helper()
	saved := e.sendCrew("POST", "/api/crews", map[string]any{"name": "review team", "goal": "review the change", "cwd": e.root, "where": "server", "isolation": "none", "yolo": yolo, "members": members}, http.StatusCreated)
	run := e.expect(t, "POST", "/api/crews/"+saved["id"].(string)+"/launch", nil, http.StatusCreated, "")["run"].(map[string]any)
	id := run["id"].(string)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_ = e.srv.runs.Stop(ctx, id)
	})
	return run, e.waitRunning(t, id, members[0]["name"].(string))
}

// A member of a run without tasks reads its run with its session's token and
// adds a member; it forms no crew of its own.
func TestAMemberReadsItsRunAndAddsAMember(t *testing.T) {
	e := newTestEnv(t, nil)
	run, id := launchedCrew(t, e, false, memberDef("lead", "cat", "immediately"), memberDef("reviewer", "cat", "manual"))
	tok := agentOf(t, e, id)
	out := e.expectAs(t, tok, "GET", "/api/sessions/"+id+"/run", nil, http.StatusOK, "")
	if out["member"] != "lead" || out["run"].(map[string]any)["id"] != run["id"] {
		t.Fatalf("run: %v", out)
	}
	out = e.expectAs(t, tok, "POST", "/api/sessions/"+id+"/run/members", memberDef("docs", "cat", "manual"), http.StatusCreated, "")
	if len(out["run"].(map[string]any)["members"].([]any)) != 3 {
		t.Fatalf("add: %v", out)
	}
	e.expectAs(t, tok, "POST", "/api/sessions/"+id+"/crew", work(nil), http.StatusConflict, "in_a_run")
}

// A session forms at most two crews an hour and mints at most five links a
// day: the counters, with a clock of their own.
func TestAgentCrewIsRateLimited(t *testing.T) {
	c := newSelfCounters()
	now := time.Now()
	c.now = func() time.Time { return now }
	for i := range selfCrewsPerHour {
		if !c.take(c.crews, "s1", selfCrewsPerHour, time.Hour) {
			t.Fatalf("crew %d refused", i)
		}
	}
	if c.take(c.crews, "s1", selfCrewsPerHour, time.Hour) {
		t.Fatal("a third crew in the hour")
	}
	if !c.take(c.crews, "s2", selfCrewsPerHour, time.Hour) {
		t.Fatal("another session is its own count")
	}
	now = now.Add(61 * time.Minute)
	if !c.take(c.crews, "s1", selfCrewsPerHour, time.Hour) {
		t.Fatal("an hour later")
	}
	for range selfLinksPerDay {
		c.take(c.links, "s1", selfLinksPerDay, 24*time.Hour)
	}
	if c.take(c.links, "s1", selfLinksPerDay, 24*time.Hour) {
		t.Fatal("a sixth link in the day")
	}
}

func TestSelfServiceRefusesOtherCallers(t *testing.T) {
	e := newTestEnv(t, nil)
	id := e.createSession("cat")
	other := e.createSession("cat")
	otherTok := agentOf(t, e, other)
	_, lo := e.do("POST", "/api/sessions/"+id+"/links", adminToken, map[string]any{"role": "control"})
	shareTok := lo["token"].(string)
	for name, tok := range map[string]string{"no token": "", "another session's agent": otherTok, "a share token": shareTok, "a host token": "test-host-token"} {
		resp, _ := e.do("POST", "/api/sessions/"+id+"/crew", tok, work(nil))
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
		resp, _ = e.do("GET", "/api/sessions/"+id+"/run", tok, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s run: %d", name, resp.StatusCode)
		}
		resp, _ = e.do("POST", "/api/sessions/"+id+"/links/agent", tok, map[string]any{})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s link: %d", name, resp.StatusCode)
		}
	}
	// The admin may act for the session.
	if resp, _ := e.do("GET", "/api/sessions/"+id+"/run", adminToken, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("admin, no run: %d", resp.StatusCode)
	}
}

func TestSelfServiceOffReturns403(t *testing.T) {
	off := false
	e := newTestEnv(t, func(c *config.Config) { c.Agents.SelfService = &off })
	id := e.createSession("cat")
	tok := agentOf(t, e, id)
	resp, out := e.do("POST", "/api/sessions/"+id+"/crew", tok, work(nil))
	if resp.StatusCode != http.StatusForbidden || out["error"].(map[string]any)["code"] != "self_service_off" {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
}

func TestAgentLinkIsViewOnlyAndBounded(t *testing.T) {
	e := newTestEnv(t, nil)
	id := e.createSession("cat")
	tok := agentOf(t, e, id)
	resp, out := e.do("POST", "/api/sessions/"+id+"/links/agent", tok, map[string]any{"label": "for the PR"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
	link := out["link"].(map[string]any)
	if link["role"] != "view" || link["label"] != "for the PR" || !strings.Contains(out["url"].(string), "/join/") {
		t.Fatalf("link %v", out)
	}
	exp, _ := time.Parse(time.RFC3339Nano, link["expiresAt"].(string))
	if d := time.Until(exp); d < 110*time.Minute || d > 130*time.Minute {
		t.Fatalf("default ttl: %s", d)
	}
	if resp, out := e.do("POST", "/api/sessions/"+id+"/links/agent", tok, map[string]any{"ttlSeconds": 90000}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a day and more: %d %v", resp.StatusCode, out)
	}
	if resp, _ := e.do("POST", "/api/sessions/"+id+"/links/agent", tok, map[string]any{"role": "control"}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a role in the body: %d", resp.StatusCode)
	}
	for range selfLinksPerDay - 1 {
		if resp, _ := e.do("POST", "/api/sessions/"+id+"/links/agent", tok, map[string]any{}); resp.StatusCode != http.StatusCreated {
			t.Fatalf("within the day's five: %d", resp.StatusCode)
		}
	}
	if resp, _ := e.do("POST", "/api/sessions/"+id+"/links/agent", tok, map[string]any{}); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("the sixth: %d", resp.StatusCode)
	}
}
