package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/brakeman"
	"github.com/rocksolidlabs/conductor/internal/catalog"
	"github.com/rocksolidlabs/conductor/internal/session"
)

// Brakeman's draft crew is an agent's bytes too, decoded by the one
// decoder of an agent's members: a member that names an account or a
// binding, in each spelling of the key the decoder takes (the last of two
// keys deciding), is refused at the draft's check (the brief's) and at its
// making, and no crew is saved.
func TestBrakemanDraftNamesNoAccount(t *testing.T) {
	f := newObsFixture(t)
	for i, member := range []string{
		`"account":"a-aaaaaaaaaaaa"`, `"Account":"a-aaaaaaaaaaaa"`, `"ACCOUNT":"default"`, `"account":"","ACCOUNT":"a-aaaaaaaaaaaa"`,
		`"bound":{"id":"default","source":"own"}`, `"BOUND":{"id":"default","source":"own"}`,
	} {
		body := json.RawMessage(`{"name":"Fixers","goal":"fix the build","cwd":` + strconv.Quote(f.root) + `,"where":"server","isolation":"none",` +
			`"members":[{"name":"lead","agentId":"cat","start":{"when":"immediately"},` + member + `}]}`)
		if err := (brakemanFacts{s: f.srv}).CheckCrew(body); err == nil {
			t.Errorf("the check of a draft member with %s: accepted", member)
		}
		req := f.drafts(t, brakeman.Item{Kind: brakeman.ItemDraftCrew, DraftCrew: &brakeman.DraftCrew{Crew: body}})
		if status, out := f.make(t, req, 0, "crew-"+itoa(i), nil); status != http.StatusBadRequest || errorCode(out) != "invalid_draft" {
			t.Errorf("the making of a draft member with %s: %d %v", member, status, out)
		}
	}
	if _, total, _ := f.srv.crews.List(0, 100); total != 0 {
		t.Fatalf("%d crews saved", total)
	}
}

// The member an agent adds names no account, in every spelling of the key
// the decoder takes; the body is refused before anything is added.
func TestSelfMemberNamesNoAccount(t *testing.T) {
	e := newBindEnv(t, nil)
	a, _ := e.account(t, "claude", "Work")
	run, sid := launchedCrew(t, e.testEnv, false, memberDef("me", "claude-p", "immediately"))
	tok := e.agentToken(sid)
	for _, key := range []string{"account", "Account", "ACCOUNT"} {
		m := memberDef("x", "codex-p", "manual")
		m[key] = a
		e.expectAs(t, tok, "POST", "/api/sessions/"+sid+"/run/members", m, http.StatusBadRequest, "invalid_account")
	}
	if got, _ := e.srv.runs.Get(run["id"].(string)); len(got.Members) != 1 {
		t.Fatalf("a member was added: %+v", got.Members)
	}
}

// A member of the calling session's tool takes the session's login, read
// from what the session was started as: its catalog entry deleted or moved
// to another adapter since changes nothing, and the adapter's default is
// never taken in its place.
func TestAgentMemberTakesItsSessionsLogin(t *testing.T) {
	for _, change := range []string{"deleted", "another adapter"} {
		t.Run(change, func(t *testing.T) {
			e := newBindEnv(t, nil)
			a, _ := e.account(t, "claude", "Work")
			r, first := launchedCrew(t, e.testEnv, false, memberDef("me", "claude-yolo", "immediately"))
			run, ftok := r["id"].(string), e.agentToken(first)
			e.setDefault(t, "claude", a)
			cat := e.srv.Catalog()
			list := cat.List()
			if change == "deleted" {
				var kept []catalog.Agent
				for _, ag := range list {
					if ag.ID != "claude-yolo" {
						kept = append(kept, ag)
					}
				}
				list = kept
			} else {
				y, _ := cat.Get("claude-yolo")
				y.Adapter, y.Yolo = "codex", nil
				list = replaceAgent(list, y)
			}
			changed, err := catalog.Load(catalog.File{DisableDefaults: true, Agents: list})
			if err != nil {
				t.Fatal(err)
			}
			e.setCatalog(changed)
			// add_member: bound to the session's own login, or refused.
			status, data, added := e.callAs(t, ftok, "POST", "/api/sessions/"+first+"/run/members", memberDef("twin", "claude-p", "manual"))
			if status == http.StatusCreated {
				if got := acct(runMember(t, added["run"].(map[string]any), "twin")["account"]); got == a+"/account" {
					t.Fatalf("add_member: the twin took the adapter's default: %s", data)
				}
				e.expect(t, "POST", "/api/runs/"+run+"/members/twin/start", nil, http.StatusOK, "")
				twin := e.waitRunning(t, run, "twin")
				t.Cleanup(func() { e.stopAndWait(twin) })
				if got := e.probe(t, twin); got != login("") {
					t.Fatalf("add_member: the twin's login: %s", got)
				}
			} else if status != http.StatusBadRequest {
				t.Fatalf("add_member: %d %s", status, data)
			}
		})
	}
}

// A clone is a new launch that starts from the source's account and model
// for an entry of the adapter the source was started as (its Launched),
// whatever became of the source's entry: removed from the catalog, or
// moved to another adapter, before the clone, the clone onto another entry
// of the source's adapter is started on the source's account (or the
// tool's own login, the source's) with its model, never on the adapter's
// default of the moment; onto another adapter it takes that adapter's
// default.
func TestCloneKeepsTheSourcesLogin(t *testing.T) {
	for _, change := range []string{"removed", "another adapter"} {
		t.Run(change, func(t *testing.T) {
			e := newBindEnv(t, nil)
			a, folderA := e.account(t, "claude", "Work")
			b, _ := e.account(t, "claude", "Other")
			e.addAgents(t, map[string]map[string]string{"claude-q": nil})
			sid := e.launch(t, "claude-p", map[string]any{"account": a, "model": "opus"})
			e.probe(t, sid)
			e.setDefault(t, "claude", b)
			cat := e.srv.Catalog()
			list := cat.List()
			if change == "removed" {
				var kept []catalog.Agent
				for _, ag := range list {
					if ag.ID != "claude-p" {
						kept = append(kept, ag)
					}
				}
				list = kept
			} else {
				p, _ := cat.Get("claude-p")
				p.Adapter = "codex"
				list = replaceAgent(list, p)
			}
			changed, err := catalog.Load(catalog.File{DisableDefaults: true, Agents: list})
			if err != nil {
				t.Fatal(err)
			}
			e.setCatalog(changed)
			cid := e.expect(t, "POST", "/api/sessions/"+sid+"/clone", map[string]any{"name": "copy", "agentId": "claude-q"}, http.StatusCreated, "")["id"].(string)
			t.Cleanup(func() { e.stopAndWait(cid) })
			if got := e.probe(t, cid); got != login(folderA) {
				t.Fatalf("the clone's login: %s", got)
			}
			if l, _ := e.srv.lookupLocal(cid); l.Launched().Account.ID != a || l.Launched().Model != "opus" {
				t.Fatalf("the clone's binding and model: %+v %q", l.Launched().Account, l.Launched().Model)
			}
		})
	}
	// removeEntry takes the agent id out of e's catalog.
	removeEntry := func(t *testing.T, e *bindEnv, id string) {
		t.Helper()
		var kept []catalog.Agent
		for _, ag := range e.srv.Catalog().List() {
			if ag.ID != id {
				kept = append(kept, ag)
			}
		}
		changed, err := catalog.Load(catalog.File{DisableDefaults: true, Agents: kept})
		if err != nil {
			t.Fatal(err)
		}
		e.setCatalog(changed)
	}
	// A source on the tool's own login, its entry removed: the clone onto an
	// entry of its adapter starts on the tool's own login with its model,
	// never on the adapter's default of the moment.
	t.Run("own login", func(t *testing.T) {
		e := newBindEnv(t, nil)
		b, _ := e.account(t, "claude", "Other")
		e.addAgents(t, map[string]map[string]string{"claude-q": nil})
		sid := e.launch(t, "claude-p", map[string]any{"account": "default", "model": "opus"})
		e.probe(t, sid)
		e.setDefault(t, "claude", b)
		removeEntry(t, e, "claude-p")
		cid := e.expect(t, "POST", "/api/sessions/"+sid+"/clone", map[string]any{"name": "copy", "agentId": "claude-q"}, http.StatusCreated, "")["id"].(string)
		t.Cleanup(func() { e.stopAndWait(cid) })
		if got := e.probe(t, cid); got != login("") {
			t.Fatalf("the clone's login: %s", got)
		}
		if l, _ := e.srv.lookupLocal(cid); l.Launched().Account.Source != session.SourceOwn || l.Launched().Model != "opus" {
			t.Fatalf("the clone's binding and model: %+v %q", l.Launched().Account, l.Launched().Model)
		}
	})
	// Onto an entry of another adapter, the source's entry removed: that
	// adapter's default and its agent's default model, never the source's
	// account or model.
	t.Run("onto another adapter, the source's entry removed", func(t *testing.T) {
		e := newBindEnv(t, nil)
		a, _ := e.account(t, "claude", "Work")
		c, folderC := e.account(t, "codex", "Codex work")
		e.setDefault(t, "codex", c)
		sid := e.launch(t, "claude-p", map[string]any{"account": a, "model": "opus"})
		e.probe(t, sid)
		removeEntry(t, e, "claude-p")
		cid := e.expect(t, "POST", "/api/sessions/"+sid+"/clone", map[string]any{"name": "copy", "agentId": "codex-p"}, http.StatusCreated, "")["id"].(string)
		t.Cleanup(func() { e.stopAndWait(cid) })
		if got := e.probe(t, cid); got != "D=[] K=[] H=["+folderC+"]" {
			t.Fatalf("the clone's login: %s", got)
		}
		if l, _ := e.srv.lookupLocal(cid); l.Launched().Account.ID != c || l.Launched().Model != "" {
			t.Fatalf("the clone's binding and model: %+v %q", l.Launched().Account, l.Launched().Model)
		}
	})
}
