package api

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/catalog"
	"github.com/rocksolidlabs/conductor/internal/crew"
	"github.com/rocksolidlabs/conductor/internal/session"
)

// A member's agent is given its first prompt by its catalog entry's recipe
// (#1302): right after its command, before every other argument, in the
// process it starts and never in what a clone or a resume starts it with
// again; a resume carries none, nor does an agent with no recipe.
func TestAMembersAgentIsGivenItsPromptByItsRecipe(t *testing.T) {
	script := []string{"/bin/sh", "-c", `printf 'given [%s]\n' "$@"; exec cat`, "sh"}
	recipe := &catalog.SessionRecipe{IDFrom: "hook", ResumeArgs: []string{"--resume", catalog.IDArg}, IDPattern: "^[0-9a-f-]+$"}
	e := newTestEnvAgents(t, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), []catalog.Agent{
		{ID: "asks", Name: "asks", Command: script, AllowArgs: true, Session: recipe, Prompt: &catalog.PromptRecipe{Args: []string{"-i", catalog.PromptArg}, Mark: ">"}},
		{ID: "typed", Name: "typed", Command: script, AllowArgs: true, Session: recipe},
	})
	launch := func(agent, resume string) *session.Local {
		t.Helper()
		l, err := e.srv.Launch(t.Context(), crew.LaunchSpec{AgentID: agent, Name: "lead", Cwd: e.root, Args: []string{"--tools", "read"}, Prompt: "Read the brief", Resume: resume,
			Ref: session.CrewRef{RunID: "names-00000001", CrewID: "names", Member: "lead"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Stop(context.Background()) })
		return l
	}
	for _, tc := range []struct {
		agent, resume string
		args          []string
		given         string
	}{
		{"asks", "", []string{"-i", "Read the brief", "--tools", "read"}, "Read the brief"},
		{"asks", "abc-1", []string{"--resume", "abc-1", "--tools", "read"}, ""},
		{"typed", "", []string{"--tools", "read"}, ""},
	} {
		l := launch(tc.agent, tc.resume)
		if got := l.Info().Command; !slices.Equal(got, append(slices.Clone(script), tc.args...)) || l.GivenPrompt() != tc.given || !slices.Equal(l.Launched().Args, []string{"--tools", "read"}) {
			t.Errorf("%s, resuming %q: %q, given %q", tc.agent, tc.resume, got, l.GivenPrompt())
		}
	}
	if !e.srv.TakesPrompt("asks") || e.srv.TakesPrompt("typed") || e.srv.TakesPrompt("nobody") {
		t.Error("which agents take their prompt at launch")
	}
	c := dialViewer(t, e, launch("asks", "").Info().ID, adminToken)
	c.hello(80, 24)
	c.expectOutput("given [Read the brief]")
}

// A crew launched through the API gives such a member its brief as a file in
// its folder and says so in the run's log; its agent, which draws no prompt's
// row, is typed nothing.
func TestALaunchedCrewGivesItsMembersTheirBriefs(t *testing.T) {
	e := newTestEnvAgents(t, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), []catalog.Agent{
		{ID: "asks", Name: "asks", Command: []string{"/bin/sh", "-c", `f=$(echo "$1" | sed 's/^Read \(.*\): it is.*/\1/'); cat "$f"; exec cat`, "sh"}, Prompt: &catalog.PromptRecipe{Args: []string{catalog.PromptArg}, Mark: "❯"}},
	})
	e.stopEverything(t)
	e.sendCrew("POST", "/api/crews", map[string]any{"name": "Relay", "goal": "ship it", "cwd": e.root, "where": "server", "isolation": "none",
		"members": []any{map[string]any{"name": "lead", "agentId": "asks", "prompt": "Plan $GOAL.\nThen say so.", "start": map[string]any{"when": "immediately"}}}}, 201)
	_, out := e.do("POST", "/api/crews/relay/launch", adminToken, nil)
	run := out["run"].(map[string]any)
	id := e.waitRunning(t, run["id"].(string), "lead")
	d, _ := e.srv.registry.Get(id)
	l := d.(*session.Local)
	file, _, _ := strings.Cut(strings.TrimPrefix(l.GivenPrompt(), "Read "), ":")
	if dir, name := filepath.Split(file); !strings.HasPrefix(dir, e.root+"/.conductor/") || name != "brief-lead.md" {
		t.Fatalf("given %q", l.GivenPrompt())
	}
	c := dialViewer(t, e, id, adminToken)
	c.hello(80, 24)
	c.expectOutput("Plan ship it.\r\nThen say so.")
}
