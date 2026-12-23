package api

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/catalog"
	"github.com/rocksolidlabs/conductor/internal/config"
	"github.com/rocksolidlabs/conductor/internal/crew"
	"github.com/rocksolidlabs/conductor/internal/dispatch"
	"github.com/rocksolidlabs/conductor/internal/session"
)

// A crew formed from a session (#1333): a ticket with a plan to approve,
// nothing started before that, and the session told how it went.

// formTest is a planTest with a session of the agent "one" in the
// repository that forms crews.
type formTest struct {
	*planTest
	sid, tok string
	local    *session.Local
}

func newFormTest(t *testing.T, mutate func(*config.Config), agents ...catalog.Agent) *formTest {
	t.Helper()
	if agents == nil {
		agents = []catalog.Agent{made("one", "Acme"), made("two", "Other")}
	}
	p := newPlanTest(t, mutate, agents...)
	srv := p.srv
	t.Cleanup(func() { stopEveryRun(srv) })
	f := &formTest{planTest: p}
	f.sid, f.tok, f.local = f.sessionIn(t, p.repo)
	return f
}

// sessionIn launches the first agent in cwd: its id, its token, itself.
func (f *formTest) sessionIn(t *testing.T, cwd string) (string, string, *session.Local) {
	t.Helper()
	resp, out := f.do("POST", "/api/sessions", adminToken, map[string]any{"agentId": "one", "cwd": cwd})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("launch: %d %v", resp.StatusCode, out)
	}
	id := out["id"].(string)
	tok := agentOf(t, f.testEnv, id)
	d, _ := f.srv.Registry().Get(id)
	return id, tok, d.(*session.Local)
}

func work(fields map[string]any) map[string]any {
	body := map[string]any{"title": "Ship /v1/users", "wanted": "The route and its tests.", "doneLines": []string{"GET /v1/users answers", "it has\na test"}}
	for k, v := range fields {
		body[k] = v
	}
	return body
}

// form asks for a crew with the session's token and wants the status and
// the error's code.
func (f *formTest) form(t *testing.T, body map[string]any, status int, code string) map[string]any {
	t.Helper()
	return f.expectAs(t, f.tok, "POST", "/api/sessions/"+f.sid+"/crew", body, status, code)
}

// told waits for the session's nth line from Conductor and answers the line
// and what the file it names says.
func (f *formTest) told(t *testing.T, n int) (line, text string) {
	t.Helper()
	waitUntil(t, "the session is told", func() bool {
		var lines []string
		for _, e := range f.local.Activity() {
			if e.Type == session.ActivityInput && strings.HasPrefix(e.Message, "Conductor: ") {
				lines = append(lines, e.Message)
			}
		}
		if len(lines) > n {
			t.Fatalf("told more than %d times: %q", n, lines)
		}
		if len(lines) == n {
			line = lines[n-1]
		}
		return len(lines) == n
	})
	_, file, ok := strings.Cut(line, ": read ")
	if !ok {
		t.Fatalf("the line names nothing to read: %q", line)
	}
	b, err := os.ReadFile(filepath.Join(f.local.Info().Cwd, file))
	if err != nil {
		t.Fatal(err)
	}
	return line, string(b)
}

func TestACrewFormedFromASessionIsATicketWithAPlanToApprove(t *testing.T) {
	f := newFormTest(t, nil)
	out := f.form(t, work(map[string]any{"builder": "two", "checker": "one"}), http.StatusCreated, "")
	if out["ticket"] != "CND-2" || !strings.HasSuffix(out["url"].(string), "/dispatch/CND/2") || out["builder"] != "two" || out["checker"] != "one" {
		t.Fatalf("the reply: %v", out)
	}
	tk, err := f.srv.dispatch.Ticket(t.Context(), "CND-2")
	if err != nil {
		t.Fatal(err)
	}
	if tk.Title != "Ship /v1/users" || tk.Description != "The route and its tests." || tk.Acceptance != "1. GET /v1/users answers\n2. it has a test" || tk.CreatedBy != "agent:one" {
		t.Fatalf("the ticket: %+v", tk.Ticket)
	}
	plans, err := f.srv.dispatch.Plans(t.Context(), "CND-2")
	if err != nil || len(plans) != 1 || plans[0].State != dispatch.PlanProposed || plans[0].ID != out["plan"] {
		t.Fatalf("the plan: %+v %v", plans, err)
	}
	b, c := f.bodyOf(t, plans[0].ID)
	if b.Base != f.head || c.Cwd != f.repo || c.Members[0].AgentID != "two" || c.Members[1].AgentID != "one" {
		t.Fatalf("the plan's crew: %+v at %s", c, b.Base)
	}
	// Nothing started, and the session is no member of anything.
	if runs := f.srv.runs.List(); len(runs) != 0 || f.local.Info().Crew != nil {
		t.Fatalf("runs %v, the session's crew %+v", runs, f.local.Info().Crew)
	}
	// The person is shown it.
	if !slices.ContainsFunc(f.local.Activity(), func(e session.ActivityEntry) bool {
		return e.Type == session.ActivityLink && e.Message == "planned CND-2 for a crew" && strings.HasSuffix(e.URL, "/dispatch/CND/2")
	}) {
		t.Fatalf("activity %+v", f.local.Activity())
	}
}

// The plan's crew never asks more than the session has: its yolo choice and,
// for an agent of its own kind, its account's.
func TestACrewFormedFromASessionKeepsItsYoloChoice(t *testing.T) {
	f := newFormTest(t, nil)
	f.srv.cfg.Yolo = true
	if f.local.Info().Yolo {
		t.Fatal("the session is yolo already")
	}
	_, c := f.bodyOf(t, f.form(t, work(nil), http.StatusCreated, "")["plan"].(string))
	if c.Yolo == nil || *c.Yolo {
		t.Fatalf("the crew's yolo: %v", c.Yolo)
	}
}

func TestACrewFormedFromASessionIsToldOfItsPlanAndItsRun(t *testing.T) {
	f := newFormTest(t, nil)
	plan := f.form(t, work(nil), http.StatusCreated, "")["plan"].(string)
	f.expect(t, "POST", "/api/dispatch/plans/"+plan+"/approve", map[string]any{"opId": opID(), "note": "Go on."}, http.StatusOK, "")
	line, text := f.told(t, 1)
	if line != "Conductor: CND-2 plan approved: read .conductor/cnd-2/1.md" || !strings.Contains(text, "Go on.") {
		t.Fatalf("approved: %q\n%s", line, text)
	}
	run := entityOf(t, f.expect(t, "POST", "/api/dispatch/tickets/CND-2/launch", map[string]any{"opId": opID(), "plan": plan}, http.StatusCreated, ""), "run")["id"].(string)
	if _, _, in := f.srv.runs.MemberOf(f.sid); in {
		t.Fatal("the session is a member of the run")
	}
	if err := f.srv.runs.Stop(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	line, text = f.told(t, 2)
	if !strings.HasPrefix(line, "Conductor: CND-2 run ") || !strings.Contains(text, run) {
		t.Fatalf("the end: %q\n%s", line, text)
	}
	if st := gitIn(t, f.repo, "status", "--porcelain"); st != "" {
		t.Fatalf("what the session is told shows in git: %s", st)
	}
}

// The line fits one row of the prompt at 80 columns (crew's maxRowLine), or
// it could not be entered there: with the longest key and each thing said.
func TestTheLineOfAFormedCrewFitsOneRow(t *testing.T) {
	const key = "ABCDEF-12345"
	if !dispatch.ValidKey("ABCDEF") || dispatch.ValidKey("ABCDEFG") {
		t.Fatal("ABCDEF is not the longest key a project may have")
	}
	for _, what := range []string{"plan approved", "plan declined", "run succeeded", "run cancelled"} {
		if line := formedLine(key, what, ".conductor/"+strings.ToLower(key)+"/99.md"); len(line) > 74 {
			t.Errorf("%d characters: %s", len(line), line)
		}
	}
}

// A plan withdrawn once its run was started declined nothing: the session is
// told of the run's end next, and of nothing before it.
func TestAPlanWithdrawnAfterItsStartIsNotToldAsDeclined(t *testing.T) {
	f := newFormTest(t, nil)
	plan := f.form(t, work(nil), http.StatusCreated, "")["plan"].(string)
	f.expect(t, "POST", "/api/dispatch/plans/"+plan+"/approve", map[string]any{"opId": opID()}, http.StatusOK, "")
	f.told(t, 1)
	run := entityOf(t, f.expect(t, "POST", "/api/dispatch/tickets/CND-2/launch", map[string]any{"opId": opID(), "plan": plan}, http.StatusCreated, ""), "run")["id"].(string)
	f.expect(t, "POST", "/api/dispatch/plans/"+plan+"/withdraw", map[string]any{"opId": opID()}, http.StatusOK, "")
	if err := f.srv.runs.Stop(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	if line, _ := f.told(t, 2); !strings.HasPrefix(line, "Conductor: CND-2 run ") {
		t.Fatalf("told after the start: %q", line)
	}
}

func TestACrewFormedFromASessionIsToldItsPlanWasDeclined(t *testing.T) {
	f := newFormTest(t, nil)
	plan := f.form(t, work(nil), http.StatusCreated, "")["plan"].(string)
	f.expect(t, "POST", "/api/dispatch/plans/"+plan+"/withdraw", map[string]any{"opId": opID()}, http.StatusOK, "")
	if line, _ := f.told(t, 1); line != "Conductor: CND-2 plan declined: read .conductor/cnd-2/1.md" {
		t.Fatalf("declined: %q", line)
	}
}

// A folder no project has gets one; the next crew from it takes the same,
// as does one from a folder within it. A repository of its own inside a
// project's folder is not that project's.
func TestACrewFormedFromASessionTakesTheFoldersProject(t *testing.T) {
	f := newFormTest(t, nil)
	sub := filepath.Join(f.repo, "web")
	nested := filepath.Join(f.repo, "my-other-app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	planRepo(t, nested)
	for _, tc := range []struct{ cwd, ticket string }{{sub, "CND-2"}, {nested, "MOA-1"}, {nested, "MOA-2"}} {
		f.sid, f.tok, f.local = f.sessionIn(t, tc.cwd)
		if out := f.form(t, work(nil), http.StatusCreated, ""); out["ticket"] != tc.ticket {
			t.Fatalf("from %s: %v", tc.cwd, out)
		}
	}
	pv, err := f.srv.dispatch.Project(t.Context(), "MOA")
	if err != nil || pv.Project.Cwd != nested || pv.Project.Name != "my-other-app" {
		t.Fatalf("the project: %+v %v", pv.Project, err)
	}
}

func TestACrewFormedFromASessionIsRefusedWithNothingMade(t *testing.T) {
	f := newFormTest(t, nil)
	member := map[string]any{"name": "lead", "prompt": "", "start": map[string]any{"when": "manual"}}
	for name, tc := range map[string]struct {
		body   map[string]any
		status int
		code   string
	}{
		"the old form":      {map[string]any{"name": "x", "goal": "g", "self": "lead", "members": []any{member}, "open": true}, http.StatusBadRequest, "old_form"},
		"no title":          {work(map[string]any{"title": " "}), http.StatusBadRequest, "invalid_request"},
		"no done lines":     {work(map[string]any{"doneLines": []string{}}), http.StatusBadRequest, "invalid_request"},
		"an empty line":     {work(map[string]any{"doneLines": []string{"\n"}}), http.StatusBadRequest, "invalid_request"},
		"too many lines":    {work(map[string]any{"doneLines": slices.Repeat([]string{"x"}, crew.MaxDoneLines+1)}), http.StatusBadRequest, "invalid_request"},
		"a title too long":  {work(map[string]any{"title": strings.Repeat("x", dispatch.MaxTicketTitle+1)}), http.StatusConflict, "bound"},
		"an unknown agent":  {work(map[string]any{"builder": "nobody"}), http.StatusBadRequest, "invalid_crew"},
		"the shell":         {work(map[string]any{"checker": "shell"}), http.StatusBadRequest, "invalid_crew"},
		"a yolo of its own": {work(map[string]any{"yolo": true}), http.StatusBadRequest, "invalid_request"},
	} {
		out := f.form(t, tc.body, tc.status, tc.code)
		words := out["error"].(map[string]any)["message"].(string)
		if tc.code == "old_form" && (!strings.Contains(words, "title") || !strings.Contains(words, "doneLines")) {
			t.Errorf("%s: the words say nothing of what to send: %q", name, words)
		}
	}
	if err := os.WriteFile(filepath.Join(f.repo, "conductor.manifest.json"), []byte(`{"schema":1,"nonsense":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, f.repo, "add", "-A")
	gitIn(t, f.repo, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "a broken manifest")
	f.form(t, work(nil), http.StatusConflict, "invalid")
	if page, err := f.srv.dispatch.Projects(t.Context(), false, 0, ""); err != nil || len(page.Projects) != 1 || page.Projects[0].Open != 1 {
		t.Fatalf("left behind: %+v %v", page.Projects, err)
	}
	// A folder in no repository.
	f.sid, f.tok, f.local = f.sessionIn(t, f.root)
	f.form(t, work(nil), http.StatusBadRequest, "invalid_crew")
}

// A session moved to a chat that takes the operator's own lines alone (a
// Codex chat) is not told by a line: its activity shows the run's end at
// once, though the line of its plan still waits, and both lines are given,
// in their order, once it is back in its terminal.
func TestASessionThatCannotTakeALineShowsItsCrewsEndAndIsToldLater(t *testing.T) {
	c, _ := newCodexChatEnvOf(t, nil, func(a *catalog.Agent) {
		a.PromptShape, a.Prompt = "", nil // the terminal here draws no prompt
	}, nil, nil)
	t.Cleanup(func() { stopEveryRun(c.srv) })
	l := c.launchCodex(t)
	id := l.Info().ID
	c.turnEnded(t, id)
	home := os.Getenv("HOME") // the stub's threads are in it
	planRepo(t, l.Info().Cwd)
	t.Setenv("HOME", home)
	resp, out := c.do("POST", "/api/sessions/"+id+"/crew", c.agentToken(id), work(map[string]any{"builder": "cat", "checker": "cat"}))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("form: %d %v", resp.StatusCode, out)
	}
	key, plan := out["ticket"].(string), out["plan"].(string)
	if code, out := c.move(t, id, session.WayProtocol); code != http.StatusOK {
		t.Fatalf("to Chat: %d %v", code, out)
	}
	moved(t, l, session.WayProtocol)

	c.expect(t, "POST", "/api/dispatch/plans/"+plan+"/approve", map[string]any{"opId": opID()}, http.StatusOK, "")
	run := entityOf(t, c.expect(t, "POST", "/api/dispatch/tickets/"+key+"/launch", map[string]any{"opId": opID(), "plan": plan}, http.StatusCreated, ""), "run")["id"].(string)
	if err := c.srv.runs.Stop(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	shown := func() (n int) {
		for _, e := range l.Activity() {
			if e.Type == session.ActivityLink && strings.HasPrefix(e.Message, key+" run ") && strings.HasSuffix(e.URL, "/runs/"+run) {
				n++
			}
		}
		return n
	}
	told := func() (lines []string) {
		for _, e := range l.Activity() {
			if e.Type == session.ActivityInput && strings.HasPrefix(e.Message, "Conductor: ") {
				lines = append(lines, e.Message)
			}
		}
		return lines
	}
	waitUntil(t, "the activity shows the run's end", func() bool { return shown() == 1 })
	if lines := told(); len(lines) != 0 {
		t.Fatalf("lines typed into the chat: %q", lines)
	}

	if code, out := c.move(t, id, session.WayTerminal); code != http.StatusOK {
		t.Fatalf("back to the terminal: %d %v", code, out)
	}
	moved(t, l, session.WayTerminal)
	waitUntil(t, "the session is told", func() bool { return len(told()) == 2 })
	if lines := told(); !strings.HasPrefix(lines[0], "Conductor: "+key+" plan approved") || !strings.HasPrefix(lines[1], "Conductor: "+key+" run ") {
		t.Fatalf("told: %q", lines)
	}
	if n := shown(); n != 1 {
		t.Fatalf("the end shown %d times", n)
	}
}
