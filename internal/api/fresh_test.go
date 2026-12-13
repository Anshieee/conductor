package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/agents"
)

// Whether a launch could ever take a fresh move to Chat is judged once,
// from its own copy of its agent, before the session is published
// (freshCapable): an agent that opens in Chat, launched in its terminal,
// is fresh; one launched with an added folder never is; and a version not
// yet known is not part of it, so a probe that answers late finds the
// session fresh all along. An agent with no chat is never fresh.
func TestTheLaunchSaysWhetherASessionIsFresh(t *testing.T) {
	t.Run("an agent that opens in Chat", func(t *testing.T) {
		c := newMoveEnv(t, nil, nil)
		if l := c.local(c.createSession("claude")); !l.Fresh() {
			t.Fatal("not fresh")
		}
	})
	t.Run("an added folder", func(t *testing.T) {
		c := newMoveEnv(t, nil, nil)
		resp, out := c.do("POST", "/api/sessions", adminToken, map[string]any{"agentId": "claude", "args": []string{"--add-dir=" + t.TempDir()}})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("the launch: %d %v", resp.StatusCode, out)
		}
		id, _ := out["id"].(string)
		t.Cleanup(func() {
			if d, ok := c.srv.registry.Get(id); ok {
				_ = d.Stop(t.Context())
			}
		})
		if c.local(id).Fresh() {
			t.Fatal("a launch with an added folder is fresh")
		}
	})
	t.Run("a version known only after the launch", func(t *testing.T) {
		c := newMoveEnv(t, nil, nil)
		var known atomic.Bool
		c.srv.probes.mu.Lock()
		run := c.srv.probes.run
		c.srv.probes.run = func(ctx context.Context, r *agents.ProbeProcess, command []string, p agents.Probe, env map[string]string) agents.ProbeResult {
			if !known.Load() {
				return agents.ProbeResult{Ran: true, Output: "a version this probe does not read"}
			}
			return run(ctx, r, command, p, env)
		}
		clear(c.srv.probes.entries)
		c.srv.probes.mu.Unlock()
		l := c.local(c.createSession("claude"))
		if !l.Fresh() {
			t.Fatal("not fresh while its version is not known")
		}
		known.Store(true)
		c.srv.probes.mu.Lock()
		clear(c.srv.probes.entries)
		c.srv.probes.mu.Unlock()
		if v := c.srv.versionNow(context.Background(), c.chatLaunchOf(t, l).agent); v == "" {
			t.Fatal("the version is still not known")
		}
		if !l.Fresh() {
			t.Fatal("not fresh once its version is known")
		}
	})
	t.Run("an agent with no chat", func(t *testing.T) {
		e := newTestEnv(t, nil)
		if e.local(e.createSession("cat")).Fresh() {
			t.Fatal("a program with no chat is fresh")
		}
	})
}
