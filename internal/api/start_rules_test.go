package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (p *planTest) offersRules(t *testing.T) bool {
	t.Helper()
	return entityOf(t, p.expect(t, "GET", "/api/dispatch/tickets/CND-1/start", nil, http.StatusOK, ""), "start")["offerRules"].(bool)
}

// Start offers to write the rules of a project that has none at its top, or
// at its repository's, until a person answers; the answer is the project's
// and is kept.
func TestStartOffersToWriteTheRulesOnce(t *testing.T) {
	p := newPlanTest(t, nil, made("one", "Acme"))
	if !p.offersRules(t) {
		t.Fatal("no offer in a project with no rules")
	}
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		f := filepath.Join(p.repo, name)
		if err := os.WriteFile(f, []byte("rules\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if p.offersRules(t) {
			t.Fatalf("an offer beside %s", name)
		}
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	// A project in a folder of a repository whose top has them.
	sub := filepath.Join(p.repo, "app")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	p.newDispatchProject(t, "SUB", map[string]any{"cwd": sub})
	p.newDispatchTicket(t, "SUB", "x", nil)
	of := func(key string) bool {
		return entityOf(t, p.expect(t, "GET", "/api/dispatch/tickets/"+key+"/start", nil, http.StatusOK, ""), "start")["offerRules"].(bool)
	}
	if !of("SUB-1") {
		t.Fatal("no offer in a folder of a repository with no rules")
	}
	top := filepath.Join(p.repo, "AGENTS.md")
	if err := os.WriteFile(top, []byte("rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if of("SUB-1") {
		t.Fatal("an offer under a repository's rules")
	}
	if err := os.Remove(top); err != nil {
		t.Fatal(err)
	}

	answer := func(body any, status int, code string) {
		t.Helper()
		p.expect(t, "POST", "/api/launch/rules-answered", body, status, code)
	}
	answer(map[string]any{"project": "NONE"}, http.StatusNotFound, "not_found")
	answer(map[string]any{"project": "CND", "x": 1}, http.StatusBadRequest, "invalid_request")
	answer(map[string]any{"project": strings.Repeat("A", maxRulesBody)}, http.StatusBadRequest, "invalid_request")
	if !p.offersRules(t) {
		t.Fatal("a refused answer was kept")
	}
	answer(map[string]any{"project": "CND"}, http.StatusNoContent, "")
	answer(map[string]any{"project": "CND"}, http.StatusNoContent, "")
	if p.offersRules(t) || !of("SUB-1") {
		t.Fatal("the answer is not the project's alone")
	}
	if _, err := os.Stat(filepath.Join(p.srv.store.Dir(), "launch", rulesDoc)); err != nil {
		t.Fatal(err)
	}
}

// The answers kept are bounded: the oldest goes.
func TestTheRulesAnswersAreBounded(t *testing.T) {
	p := newPlanTest(t, nil)
	st, err := p.srv.store.Sub("launch")
	if err != nil {
		t.Fatal(err)
	}
	full := rulesOffers{V: 1}
	for range maxRulesProjects {
		full.Answered = append(full.Answered, strings.Repeat("f", 16))
	}
	if err := st.Save(rulesDoc, full); err != nil {
		t.Fatal(err)
	}
	if err := p.srv.keepRulesAnswer("0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	d, err := p.srv.readRulesOffers()
	if err != nil || len(d.Answered) != maxRulesProjects || d.Answered[maxRulesProjects-1] != "0123456789abcdef" {
		t.Fatalf("%d kept, %v", len(d.Answered), err)
	}
}
