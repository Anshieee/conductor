package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
)

// The tests of a project's sync (dispatch_sync.go), against the fake's
// octo/app: its issues listing (ghItems.list) and its items.

// syncOf posts a sync of the project and gives its answer's sync.
func (e *testEnv) syncOf(t *testing.T, project string, body map[string]any, status int, code string) map[string]any {
	t.Helper()
	out := e.expect(t, "POST", "/api/dispatch/projects/"+project+"/sync", e.syncBody(t, project, body), status, code)
	if status != http.StatusOK {
		return out
	}
	return entityOf(t, out, "sync")
}

// syncBody is body (none: an empty one) with an op id, and the project
// as the store holds it now, as the page sends what it shows: its id
// (projectId) and its tracker address (trackerUrl), each unless body
// names it; a project the store has not is named by an id no project has.
func (e *testEnv) syncBody(t *testing.T, project string, body map[string]any) map[string]any {
	t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	if body["opId"] == nil {
		body["opId"] = opID()
	}
	pv, err := e.srv.dispatch.Project(context.Background(), project)
	switch {
	case err == nil:
	case errors.Is(err, dispatch.ErrNotFound):
		pv.Project.ID = "00000000000000000000000000000000"[:dispatch.IDLen]
	default:
		t.Fatal(err)
	}
	if _, ok := body["projectId"]; !ok {
		body["projectId"] = pv.Project.ID
	}
	if _, ok := body["trackerUrl"]; !ok {
		body["trackerUrl"] = pv.Project.TrackerURL
	}
	return body
}

// syncJSON is a press's body for the project (syncBody), as JSON.
func syncJSON(t *testing.T, e *testEnv, project string) string {
	t.Helper()
	b, err := json.Marshal(e.syncBody(t, project, nil))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// syncCall posts a sync of the project (syncBody) and gives what call does.
func (e *testEnv) syncCall(t *testing.T, project string, body map[string]any) (int, []byte, map[string]any) {
	t.Helper()
	return e.call(t, "POST", "/api/dispatch/projects/"+project+"/sync", e.syncBody(t, project, body))
}

// counts is a sync's counts as one string, to compare at once.
func counts(s map[string]any) string {
	n := func(k string) int { f, _ := s[k].(float64); return int(f) }
	return fmt.Sprintf("new %d refreshed %d unchanged %d held %d elsewhere %d left %d failed %d", n("new"), n("refreshed"), n("unchanged"), n("held"),
		n("heldElsewhere"), n("left"), n("failed"))
}

// keyOf is the key of the live ticket whose linked issue has the node.
func (e *testEnv) keyOf(t *testing.T, node string) string {
	t.Helper()
	k, err := e.srv.dispatch.LinkedTicket(context.Background(), "github", "github.com", node)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func node(n int) string { return fmt.Sprintf("I_kwDOsync%d", n) }

// projectSyncEnv is externalEnv with the project SYN, whose tracker address is
// the new-project form's own example (the repository's issues list), and
// octo/app's open issues the numbers given.
func projectSyncEnv(t *testing.T, nums ...int) (*testEnv, *ghItems) {
	t.Helper()
	return projectSyncEnvLogging(t, slog.New(slog.NewTextHandler(io.Discard, nil)), nums...)
}

// projectSyncEnvLogging is projectSyncEnv with the server logging to log.
func projectSyncEnvLogging(t *testing.T, log *slog.Logger, nums ...int) (*testEnv, *ghItems) {
	t.Helper()
	e, g := externalEnvLogging(t, log)
	for _, n := range nums {
		g.set(n, issue(node(n), fmt.Sprintf("Issue %d", n), t0))
	}
	e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/app/issues", "tracker": "external"})
	return e, g
}

// pressedHere keeps that a person here pressed Sync on the project at its
// tracker address, as a press does, so that its quiet syncs run.
func pressedHere(t *testing.T, e *testEnv, key string) {
	t.Helper()
	pv, err := e.srv.dispatch.Project(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	g := dispatch.ImportSync{ProjectID: pv.Project.ID, Key: pv.Project.Key, TrackerURL: pv.Project.TrackerURL}
	if err := e.srv.dispatch.RecordSyncPress(context.Background(), g, "4000001"); err != nil {
		t.Fatal(err)
	}
}

// A sync imports every open issue the project does not hold, pull
// requests left out, in GitHub's order (the oldest first: the keys follow
// the numbers), owned by GitHub, their images pending and not downloaded;
// nothing is written to GitHub.
func TestSyncImportsOpenIssues(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11, 12)
	g.set(13, ghItem{Node: "PR_kwDOsync13", Title: "A change", Pull: true, Updated: t0})
	s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if counts(s) != "new 3 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" || s["repository"] != "octo/app" || s["cut"] != nil {
		t.Fatalf("the sync: %v", s)
	}
	for i, n := range []int{10, 11, 12} {
		k := e.keyOf(t, node(n))
		if k != fmt.Sprintf("SYN-%d", i+1) {
			t.Fatalf("#%d is %s", n, k)
		}
		tv, err := e.srv.dispatch.Ticket(context.Background(), k)
		if err != nil {
			t.Fatal(err)
		}
		if tv.Source != "github" || tv.Owners == nil || tv.Owners.Title != "github" || tv.Title != fmt.Sprintf("Issue %d", n) {
			t.Fatalf("%s: %+v", k, tv.Ticket)
		}
		for _, im := range manifestOf(tv.Ticket) {
			if !im.Pending {
				t.Fatalf("%s: an image done by the sync: %+v", k, im)
			}
		}
	}
	if k := e.keyOf(t, "PR_kwDOsync13"); k != "" {
		t.Fatalf("the pull request was imported as %s", k)
	}
	if n := g.f.AllWrites(); n != 0 {
		t.Fatalf("%d writes to GitHub", n)
	}
	if n := g.count(imageHost, "/1/"); n != 0 {
		t.Fatalf("%d images downloaded", n)
	}
	for _, n := range []int{10, 11, 12} {
		if c := g.count("api.github.com", fmt.Sprintf("%s/issues/%d", itemsRepo, n)); c != 0 {
			t.Fatalf("#%d read by itself %d times: the listing is its read", n, c)
		}
	}
}

// A second sync imports the issue opened since, refreshes from the
// listing the one edited since, reads by itself the held one the listing
// no longer holds (closed since: its shown state closed, its status the
// ticket's own), and asks nothing of the rest.
func TestSyncAgainRefreshesAndAdds(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11, 12)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	closedKey := e.keyOf(t, node(11))
	before, err := e.srv.dispatch.Ticket(context.Background(), closedKey)
	if err != nil {
		t.Fatal(err)
	}
	g.edit(10, func(i *ghItem) { i.Title, i.Updated = "Issue 10, edited", t0.Add(time.Hour) })
	g.edit(11, func(i *ghItem) { i.State, i.Reason, i.Updated = "closed", "completed", t0.Add(time.Hour) })
	g.set(14, issue(node(14), "Issue 14", t0.Add(time.Hour)))
	s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if counts(s) != "new 1 refreshed 2 unchanged 1 held 2 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the second sync: %s", counts(s))
	}
	ctx := context.Background()
	if tv, _ := e.srv.dispatch.Ticket(ctx, e.keyOf(t, node(10))); tv.Title != "Issue 10, edited" {
		t.Fatalf("the edited issue's ticket: %q", tv.Title)
	}
	after, err := e.srv.dispatch.Ticket(ctx, closedKey)
	if err != nil {
		t.Fatal(err)
	}
	if sn, _ := dispatch.ParseSnapshot(string(after.ExternalSnapshot)); sn.State != "closed" || after.Status != before.Status {
		t.Fatalf("the closed issue's ticket: shown %q, status %q (was %q)", sn.State, after.Status, before.Status)
	}
	if e.keyOf(t, node(14)) != "SYN-4" {
		t.Fatalf("#14 is %s", e.keyOf(t, node(14)))
	}
	if g.count("api.github.com", itemsRepo+"/issues/11") != 1 || g.count("api.github.com", itemsRepo+"/issues/10") != 0 || g.count("api.github.com", itemsRepo+"/issues/12") != 0 {
		t.Fatalf("reads by item: 10 %d, 11 %d, 12 %d", g.count("api.github.com", itemsRepo+"/issues/10"), g.count("api.github.com", itemsRepo+"/issues/11"),
			g.count("api.github.com", itemsRepo+"/issues/12"))
	}
	// Nothing changed since: everything unchanged, nothing read by itself.
	reads := g.count("api.github.com", itemsRepo+"/issues/")
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 3 held 3 elsewhere 0 left 0 failed 0" ||
		g.count("api.github.com", itemsRepo+"/issues/") != reads {
		t.Fatalf("a third sync: %s, %d reads", counts(s), g.count("api.github.com", itemsRepo+"/issues/")-reads)
	}
}

// A ticket refreshed from the listing keeps no validator: the listing's
// page has an ETag of its own, so its next Refresh is a whole read with no
// If-None-Match, never a 304 against another address's tag.
func TestSyncRefreshKeepsNoValidator(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.Title, i.Updated = "Edited", t0.Add(time.Hour) })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the sync: %s", counts(s))
	}
	key := e.keyOf(t, node(10))
	tv, _ := e.srv.dispatch.Ticket(context.Background(), key)
	if tv.ExternalRead == nil || tv.ExternalRead.IssueETag != "" {
		t.Fatalf("the read kept: %+v", tv.ExternalRead)
	}
	n := len(g.f.Requests())
	e.expect(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID(), "images": false}, http.StatusOK, "")
	for _, r := range g.f.Requests()[n:] {
		if r.Path == itemsRepo+"/issues/10" && r.Header.Get("If-None-Match") != "" {
			t.Fatalf("the refresh sent If-None-Match %q", r.Header.Get("If-None-Match"))
		}
	}
	if tv, _ := e.srv.dispatch.Ticket(context.Background(), key); tv.ExternalRead == nil || tv.ExternalRead.IssueETag == "" {
		t.Fatalf("the refresh kept no validator of its own: %+v", tv.ExternalRead)
	}
}

// One issue is one live ticket whatever runs beside a sync: an Import of
// one of its issues committed while the sync is held at the listing
// (counted held), a second press while one runs (it joins it and answers
// its result; a quiet one is skipped), and a second project of the same
// repository (its issues held elsewhere; the two projects' syncs at once
// are TestSyncTwoProjectsAtOnce's).
func TestSyncNeverTwice(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11, 12)
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	first, second := make(chan map[string]any, 1), make(chan map[string]any, 1)
	go func() {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		first <- out
	}()
	<-gate.Reached()
	e.importItem(t, "SYN", "octo/app#11", opID(), http.StatusCreated, map[string]any{"images": false})
	// A press while it runs waits for it; a quiet one is skipped at once.
	waiting := make(chan struct{})
	go func() {
		close(waiting)
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		second <- out
	}()
	<-waiting
	if s := e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, ""); s["skipped"] != true {
		t.Fatalf("a quiet sync while one runs: %v", s)
	}
	// The second press has joined the run before the gate opens: the run
	// is the only one that reads the listing.
	if !waitFor(testWait, func() bool {
		e.srv.external.sync.mu.Lock()
		defer e.srv.external.sync.mu.Unlock()
		return len(e.srv.external.sync.runs) == 1 && slices.Collect(maps.Values(e.srv.external.sync.runs))[0].joined == 1
	}) {
		t.Fatal("no run")
	}
	gate.Open()
	a, b := entityOf(t, <-first, "sync"), entityOf(t, <-second, "sync")
	if counts(a) != "new 2 refreshed 0 unchanged 0 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the held sync: %s", counts(a))
	}
	if counts(b) != counts(a) && counts(b) != "new 0 refreshed 0 unchanged 3 held 3 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the press beside it: %s", counts(b))
	}
	if e.keyOf(t, node(11)) != "SYN-1" {
		t.Fatalf("#11 is %s", e.keyOf(t, node(11)))
	}
	e.newDispatchProject(t, "TWO", map[string]any{"trackerUrl": "https://github.com/octo/app", "tracker": "external"})
	if s := e.syncOf(t, "TWO", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 3 left 0 failed 0" {
		t.Fatalf("a second project of the repository: %s", counts(s))
	}
	if n, m := ticketsIn(t, e, "SYN"), ticketsIn(t, e, "TWO"); n != 3 || m != 0 {
		t.Fatalf("%d and %d tickets for three issues", n, m)
	}
}

// ticketsIn is the count of the project's live tickets.
func ticketsIn(t *testing.T, e *testEnv, project string) int {
	t.Helper()
	page, err := e.srv.dispatch.List(context.Background(), dispatch.Query{Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return page.Total
}

// A ticket a person deleted or unlinked is never brought back by a sync,
// and no count names it; Import by its address still takes it.
func TestSyncLeavesRemovedOut(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11, 12)
	_ = g
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	e.expect(t, "POST", "/api/dispatch/tickets/"+e.keyOf(t, node(10))+"/delete", map[string]any{"opId": opID()}, http.StatusOK, "")
	unlinked := e.keyOf(t, node(11))
	e.expect(t, "POST", "/api/dispatch/tickets/"+unlinked+"/external/delete", map[string]any{"opId": opID()}, http.StatusOK, "")
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 1 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the sync after: %s", counts(s))
	}
	if e.keyOf(t, node(10)) != "" || e.keyOf(t, node(11)) != "" {
		t.Fatal("a removed issue was brought back")
	}
	e.importItem(t, "SYN", "octo/app#11", opID(), http.StatusCreated, map[string]any{"images": false})
}

// A press makes at most MaxSyncWrites imports and refreshes from the
// listing and MaxSyncReads reads of its own; what they leave is counted
// left, and the next press goes on from it.
func TestSyncCaps(t *testing.T) {
	nums := make([]int, MaxSyncWrites+1)
	for i := range nums {
		nums[i] = 1000 + i
	}
	e, g := projectSyncEnv(t, nums...)
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != fmt.Sprintf("new %d refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed 0", MaxSyncWrites) {
		t.Fatalf("the first press: %s", counts(s))
	}
	// The newest is the one left: the imports go oldest first.
	if e.keyOf(t, node(1000+MaxSyncWrites)) != "" {
		t.Fatal("the newest was imported first")
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != fmt.Sprintf("new 1 refreshed 0 unchanged %d held %d elsewhere 0 left 0 failed 0", MaxSyncWrites, MaxSyncWrites) {
		t.Fatalf("the second press: %s", counts(s))
	}
	// MaxSyncReads+1 held tickets the listing no longer holds, each read by
	// itself: one left for the next press.
	for i := range MaxSyncReads + 1 {
		g.edit(1000+i, func(it *ghItem) { it.State, it.Updated = "closed", t0.Add(time.Hour) })
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != fmt.Sprintf("new 0 refreshed %d unchanged %d held %d elsewhere 0 left 1 failed 0", MaxSyncReads,
		MaxSyncWrites+1-MaxSyncReads-1, MaxSyncWrites+1-MaxSyncReads-1) {
		t.Fatalf("the reads' press: %s", counts(s))
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); !strings.HasPrefix(counts(s), "new 0 refreshed 1 ") || !strings.HasSuffix(counts(s), "left 0 failed 0") {
		t.Fatalf("the press after: %s", counts(s))
	}
}

// What the items' budget cuts is left for later, nothing half written: the
// phase ended (syncPhase, as its budget would) while a ticket's own read is
// held at the fake leaves it and the reads after it, the import before it
// committed.
func TestSyncBudget(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11, 12)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.State, i.Updated = "closed", t0.Add(time.Hour) })
	g.edit(11, func(i *ghItem) { i.State, i.Updated = "closed", t0.Add(time.Hour) })
	g.set(13, issue(node(13), "Issue 13", t0))
	phase := make(chan func(), 1)
	e.srv.external.syncPhase = func(end, _ func()) { phase <- end }
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues/10")
	gate2 := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues/11")
	defer gate.Open()
	defer gate2.Open()
	done := make(chan map[string]any, 1)
	go func() {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		done <- out
	}()
	end := <-phase
	<-gate.Reached()
	// The import comes before the reads: #13 is committed by now.
	if e.keyOf(t, node(13)) == "" {
		t.Fatal("#13 not imported before the reads")
	}
	end()
	s := entityOf(t, <-done, "sync")
	if counts(s) != "new 1 refreshed 0 unchanged 1 held 1 elsewhere 0 left 2 failed 0" {
		t.Fatalf("the cut sync: %s", counts(s))
	}
	if g.count("api.github.com", itemsRepo+"/issues/11") != 0 {
		t.Fatal("#11 was read after the phase ended")
	}
	for _, n := range []int{10, 11} {
		tv, _ := e.srv.dispatch.Ticket(context.Background(), e.keyOf(t, node(n)))
		if sn, _ := dispatch.ParseSnapshot(string(tv.ExternalSnapshot)); sn.State != "open" {
			t.Fatalf("#%d half written: %q", n, sn.State)
		}
	}
	e.srv.external.syncPhase = nil
	gate.Open()
	gate2.Open()
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 2 unchanged 2 held 2 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the press after: %s", counts(s))
	}
}

// A sync's refusals, each in fixed words holding nothing the fake sent,
// nothing written: before GitHub is asked (no repository, an archived
// project, no token), and the lookup's or the first page's failure; after
// the first page, a later page's failure cuts the listing with what was
// read kept, and a ticket's own read's failure is one failure named, a
// rate limit stopping the reads there.
func TestSyncErrors(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	e.newDispatchProject(t, "NON", nil)
	e.syncOf(t, "NON", nil, http.StatusBadRequest, "not_a_tracker_url")
	e.newDispatchProject(t, "WIK", map[string]any{"trackerUrl": "https://github.com/octo/app/wiki", "tracker": "external"})
	e.syncOf(t, "WIK", nil, http.StatusBadRequest, "not_a_tracker_url")
	e.newDispatchProject(t, "ARC", map[string]any{"trackerUrl": "https://github.com/octo/app", "tracker": "external"})
	e.expect(t, "POST", "/api/dispatch/projects/ARC/archive", map[string]any{"opId": opID()}, http.StatusOK, "")
	e.syncOf(t, "ARC", nil, http.StatusConflict, "archived")
	e.syncOf(t, "NOPE", nil, http.StatusNotFound, "")
	asked := len(g.f.Requests())
	for _, c := range []struct {
		fail   int
		status int
		code   string
	}{
		{http.StatusUnauthorized, http.StatusUnprocessableEntity, "token_refused"}, {http.StatusForbidden, http.StatusForbidden, "token_permission"},
		{http.StatusTooManyRequests, http.StatusTooManyRequests, "rate_limited"}, {http.StatusNotFound, http.StatusNotFound, "external_not_found"},
		{http.StatusServiceUnavailable, http.StatusBadGateway, "tracker_unavailable"},
	} {
		g.mu.Lock()
		g.listFail[1] = c.fail
		g.mu.Unlock()
		status, data, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		if status != c.status || errorCode(out) != c.code || strings.Contains(string(data), "refused for") || strings.Contains(string(data), "Bearer") {
			t.Fatalf("a first page answered %d: %d %s", c.fail, status, data)
		}
		if c.code == "external_not_found" && !strings.Contains(string(data), "GitHub has no repository octo/app, or the token cannot see it") {
			t.Fatalf("the words: %s", data)
		}
	}
	if len(g.f.Requests()) == asked {
		t.Fatal("nothing asked")
	}
	if n := ticketsIn(t, e, "SYN"); n != 0 {
		t.Fatalf("%d tickets written", n)
	}
	g.mu.Lock()
	g.listFail[1] = 0
	g.mu.Unlock()
	// A later page's failure: the pages before kept.
	for n := 100; n < 200; n++ {
		g.set(n, issue(node(n), fmt.Sprintf("Issue %d", n), t0))
	}
	g.mu.Lock()
	g.listFail[2] = http.StatusServiceUnavailable
	g.mu.Unlock()
	s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if counts(s) != "new 100 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" || s["cut"] != "unavailable" {
		t.Fatalf("a later page failed: %s, cut %v", counts(s), s["cut"])
	}
	g.mu.Lock()
	g.listFail[2] = 0
	g.mu.Unlock()
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	// A ticket's own read: gone (a failure named), then rate limited (the
	// reads stopped there).
	g.edit(100, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusNotFound })
	s = e.syncOf(t, "SYN", nil, http.StatusOK, "")
	failures, _ := s["failures"].([]any)
	if s["failed"] != float64(1) || len(failures) != 1 || failures[0].(map[string]any)["code"] != "not_found" || failures[0].(map[string]any)["ref"] != "octo/app#100" ||
		failures[0].(map[string]any)["key"] != e.keyOf(t, node(100)) {
		t.Fatalf("a read gone: %v", s)
	}
	// #100 waits its backoff, counted nowhere: the reads go to #101 and
	// #102, the one tried longest ago first, and #101's rate limit stops
	// them there, the one after it left.
	g.edit(101, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusTooManyRequests })
	g.edit(102, func(i *ghItem) { i.State = "closed" })
	s = e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if s["stopped"] != "rate_limited" || s["left"] != float64(2) || s["refreshed"] != float64(0) || s["failed"] != float64(0) {
		t.Fatalf("a read rate limited: %v", s)
	}
	// No token: 412 before anything is asked.
	e.expect(t, "POST", "/api/trackers/github/remove", map[string]any{"host": "github.com"}, http.StatusOK, "")
	asked = len(g.f.Requests())
	e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusPreconditionFailed, "no_token")
	e.syncOf(t, "SYN", nil, http.StatusPreconditionFailed, "no_token")
	if len(g.f.Requests()) != asked {
		t.Fatal("a sync with no token asked GitHub")
	}
}

// A quiet sync (the page's, as it opens) runs only for a project a person
// here synced by a press, at the tracker address it has now: before the
// first press it does nothing, asking nothing. Then it runs when no sync
// of the project began within SyncQuiet on the server's clock, and is
// skipped otherwise; a press always runs. Once the project's tracker
// address changes it does nothing again until a person presses Sync.
func TestSyncQuiet(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	var mu sync.Mutex
	now := t0
	e.srv.external.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	lists := func() int { return g.count("api.github.com", itemsRepo+"/issues") }
	quiet := func() map[string]any { return e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, "") }
	if s := quiet(); s["skipped"] != true || s["repository"] != "octo/app" || lists() != 0 || e.keyOf(t, node(10)) != "" {
		t.Fatalf("a quiet sync before any press: %v, %d listings", s, lists())
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["skipped"] == true || lists() != 1 {
		t.Fatalf("the first press: %v, %d listings", s, lists())
	}
	advance(SyncQuiet - time.Second)
	if s := quiet(); s["skipped"] != true || lists() != 1 {
		t.Fatalf("a quiet sync within ten minutes: %v, %d listings", s, lists())
	}
	advance(time.Second)
	if s := quiet(); s["skipped"] == true || lists() != 2 {
		t.Fatalf("a quiet sync ten minutes after: %v, %d listings", s, lists())
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["skipped"] == true || lists() != 3 {
		t.Fatalf("a press: %v, %d listings", s, lists())
	}
	advance(SyncQuiet - time.Second)
	if quiet()["skipped"] != true {
		t.Fatal("the press's start did not count")
	}
	// A quiet one that fails counts too: a refused token is not asked again
	// on every open.
	advance(time.Second)
	g.mu.Lock()
	g.listFail[1] = http.StatusUnauthorized
	g.mu.Unlock()
	e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusUnprocessableEntity, "token_refused")
	if quiet()["skipped"] != true || lists() != 4 {
		t.Fatalf("a quiet sync after a refusal: %d listings", lists())
	}
	g.mu.Lock()
	delete(g.listFail, 1)
	g.mu.Unlock()
	// The tracker address changed: the quiet sync does nothing, however
	// long after, until a person presses again.
	otherRepository(g)
	e.expect(t, "POST", "/api/dispatch/projects/SYN/edit", map[string]any{"opId": opID(), "trackerUrl": "https://github.com/octo/other"}, http.StatusOK, "")
	for range 2 {
		advance(SyncQuiet)
		if s := quiet(); s["skipped"] != true || lists() != 4 || g.count("api.github.com", "/repositories/4000002/issues") != 0 {
			t.Fatalf("a quiet sync after the address changed: %v, %d listings", s, lists())
		}
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["repository"] != "octo/other" || g.count("api.github.com", "/repositories/4000002/issues") != 1 {
		t.Fatalf("a press at the new address: %v", s)
	}
	advance(SyncQuiet)
	if s := quiet(); s["skipped"] == true || g.count("api.github.com", "/repositories/4000002/issues") != 2 {
		t.Fatalf("a quiet sync after the press at the new address: %v", s)
	}
}

// The answer at its worst is under MaxSyncReply: every count at its
// largest, MaxSyncFailures failures each naming the longest reference a
// parse admits and the longest key, the cut and the stop.
func TestSyncReplyBound(t *testing.T) {
	res := syncResult{Repository: strings.Repeat("o", 39) + "/" + strings.Repeat("n", 100), New: 1 << 30, Refreshed: 1 << 30, Unchanged: 1 << 30, Held: 1 << 30,
		HeldElsewhere: 1 << 30, Left: 1 << 30, Failed: 1 << 30, Cut: "rate_limited", Stopped: syncCodeTokenRefused}
	for range MaxSyncFailures + 5 {
		res.fail(res.Repository+"#18446744073709551615", "ABCDEF-999999999", syncCodeUnavailable)
	}
	b, err := json.Marshal(map[string]any{"sync": res})
	if err != nil || len(b) > MaxSyncReply || len(res.Failures) != MaxSyncFailures {
		t.Fatalf("%d bytes, %d failures, %v", len(b), len(res.Failures), err)
	}
}

// A sync's imports are checked again inside each import against what the
// sync read before its listing: a project rekeyed while the listing is
// held (its key another project's now) or whose tracker address changed
// gets nothing, the sync stopping its imports; an issue imported and then
// deleted or unlinked while the listing is held is not brought back, and
// counted nowhere.
func TestSyncGuardsItsImports(t *testing.T) {
	held := func(t *testing.T, e *testEnv, g *ghItems, meanwhile func()) map[string]any {
		t.Helper()
		gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
		done := make(chan map[string]any, 1)
		go func() {
			_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
			done <- out
		}()
		<-gate.Reached()
		meanwhile()
		gate.Open()
		return entityOf(t, <-done, "sync")
	}
	t.Run("rekeyed", func(t *testing.T) {
		e, g := projectSyncEnv(t, 10, 11)
		s := held(t, e, g, func() {
			e.expect(t, "POST", "/api/dispatch/projects/SYN/rekey", map[string]any{"opId": opID(), "key": "SYX"}, http.StatusOK, "")
			e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/app/issues", "tracker": "external"})
		})
		if counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 2 failed 0" || s["stopped"] != syncCodeProjectChanged {
			t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
		}
		if n, m := ticketsIn(t, e, "SYN"), ticketsIn(t, e, "SYX"); n != 0 || m != 0 {
			t.Fatalf("%d tickets in the new SYN, %d in the rekeyed one", n, m)
		}
	})
	t.Run("its tracker address changed", func(t *testing.T) {
		e, g := projectSyncEnv(t, 10, 11)
		s := held(t, e, g, func() {
			e.expect(t, "POST", "/api/dispatch/projects/SYN/edit", map[string]any{"opId": opID(), "trackerUrl": "https://github.com/octo/other"}, http.StatusOK, "")
		})
		if s["stopped"] != syncCodeProjectChanged || ticketsIn(t, e, "SYN") != 0 {
			t.Fatalf("the sync: %s, stopped %v, %d tickets", counts(s), s["stopped"], ticketsIn(t, e, "SYN"))
		}
	})
	t.Run("removed while it listed", func(t *testing.T) {
		e, g := projectSyncEnv(t, 10, 11, 12)
		s := held(t, e, g, func() {
			e.importItem(t, "SYN", "octo/app#10", opID(), http.StatusCreated, map[string]any{"images": false})
			e.expect(t, "POST", "/api/dispatch/tickets/"+e.keyOf(t, node(10))+"/delete", map[string]any{"opId": opID()}, http.StatusOK, "")
			e.importItem(t, "SYN", "octo/app#11", opID(), http.StatusCreated, map[string]any{"images": false})
			e.expect(t, "POST", "/api/dispatch/tickets/"+e.keyOf(t, node(11))+"/external/delete", map[string]any{"opId": opID()}, http.StatusOK, "")
		})
		if counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" || s["stopped"] != nil {
			t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
		}
		if e.keyOf(t, node(10)) != "" || e.keyOf(t, node(11)) != "" || e.keyOf(t, node(12)) == "" {
			t.Fatal("a removed issue was brought back, or the other not imported")
		}
		// The deleted ticket comes back whole by its undelete.
		e.expect(t, "POST", "/api/dispatch/tickets/SYN-1/undelete", map[string]any{"opId": opID()}, http.StatusOK, "")
	})
}

// A press sent again with its op id, its reply lost, is answered the
// result its run had and runs nothing more, a press that joined a run
// too: an issue opened since is imported by the next press, not by the
// one sent again.
func TestSyncReplaysAPressSentAgain(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	first := opID()
	a := e.syncOf(t, "SYN", map[string]any{"opId": first}, http.StatusOK, "")
	g.set(11, issue(node(11), "Issue 11", t0))
	if b := e.syncOf(t, "SYN", map[string]any{"opId": first}, http.StatusOK, ""); counts(b) != counts(a) || e.keyOf(t, node(11)) != "" {
		t.Fatalf("the press sent again: %s (first %s), #11 %q", counts(b), counts(a), e.keyOf(t, node(11)))
	}
	// A press that joined a run, sent again after it ended.
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	joiner := opID()
	runs, joined := make(chan map[string]any, 1), make(chan map[string]any, 1)
	go func() {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		runs <- out
	}()
	<-gate.Reached()
	go func() {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": joiner})
		joined <- out
	}()
	if !waitFor(testWait, func() bool {
		e.srv.external.sync.mu.Lock()
		defer e.srv.external.sync.mu.Unlock()
		for _, r := range e.srv.external.sync.runs {
			return r.joined == 1
		}
		return false
	}) {
		t.Fatal("the second press never joined")
	}
	gate.Open()
	r, j := entityOf(t, <-runs, "sync"), entityOf(t, <-joined, "sync")
	if counts(r) != "new 1 refreshed 0 unchanged 1 held 1 elsewhere 0 left 0 failed 0" || counts(j) != counts(r) {
		t.Fatalf("the run %s, the press that joined it %s", counts(r), counts(j))
	}
	g.set(12, issue(node(12), "Issue 12", t0))
	if again := e.syncOf(t, "SYN", map[string]any{"opId": joiner}, http.StatusOK, ""); counts(again) != counts(r) || e.keyOf(t, node(12)) != "" {
		t.Fatalf("the joined press sent again: %s, #12 %q", counts(again), e.keyOf(t, node(12)))
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 2 held 2 elsewhere 0 left 0 failed 0" {
		t.Fatalf("a new press: %s", counts(s))
	}
}

// A ticket whose own read keeps failing (GitHub unavailable for it) never
// holds the others back: the reads go to the one tried longest ago first,
// a failed read a try, so the ticket read last time's failures leave goes
// first the next time.
func TestSyncReadsPassFailures(t *testing.T) {
	nums := make([]int, MaxSyncReads+1)
	for i := range nums {
		nums[i] = 1000 + i
	}
	e, g := projectSyncEnv(t, nums...)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	readable := nums[MaxSyncReads]
	for _, n := range nums[:MaxSyncReads] {
		g.edit(n, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusBadGateway })
	}
	g.edit(readable, func(i *ghItem) { i.State, i.Reason, i.Updated = "closed", "completed", t0.Add(time.Hour) })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != fmt.Sprintf("new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed %d", MaxSyncReads) {
		t.Fatalf("the first reads: %s", counts(s))
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != fmt.Sprintf("new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 1 failed %d", MaxSyncReads-1) {
		t.Fatalf("the next reads: %s", counts(s))
	}
	tv, _ := e.srv.dispatch.Ticket(context.Background(), e.keyOf(t, node(readable)))
	if sn, _ := dispatch.ParseSnapshot(string(tv.ExternalSnapshot)); sn.State != "closed" {
		t.Fatalf("the readable ticket's issue shown %q", sn.State)
	}
}

// A renamed repository is still known by its name now when its last open
// issue closes: its held ticket, whose snapshot names the repository as
// GitHub calls it now, is read by itself.
func TestSyncRenamedRepository(t *testing.T) {
	e, g := externalEnv(t)
	g.f.Reply("GET", "api.github.com", "/repos/octo/old-app", http.StatusMovedPermanently, map[string]any{"message": "Moved Permanently"}, "Location", "https://api.github.com"+itemsRepo)
	g.f.Reply("GET", "api.github.com", itemsRepo, http.StatusOK, map[string]any{"id": 4000001, "full_name": "octo/app"})
	g.set(10, issue(node(10), "Issue 10", t0))
	e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/old-app", "tracker": "external"})
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the first sync: %s", counts(s))
	}
	g.edit(10, func(i *ghItem) { i.State, i.Reason, i.Updated = "closed", "completed", t0.Add(time.Hour) })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the sync after its last issue closed: %s", counts(s))
	}
}

// heldSync starts a press of SYN with the listing held at the fake, runs
// meanwhile once the sync has reached the listing, then lets it go and
// gives its answer's sync.
func heldSync(t *testing.T, e *testEnv, g *ghItems, body map[string]any, meanwhile func()) map[string]any {
	t.Helper()
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	defer gate.Open()
	if body == nil {
		body = map[string]any{}
	}
	body["opId"] = opID()
	done := make(chan map[string]any, 1)
	go func() {
		_, _, out := e.syncCall(t, "SYN", body)
		done <- out
	}()
	<-gate.Reached()
	meanwhile()
	gate.Open()
	return entityOf(t, <-done, "sync")
}

// A sync is bound to the project it began with: its refreshes, as its
// imports, stop the whole sync (project_changed) when the project's
// tracker address changed while the listing was held, or when it was
// rekeyed and its key given to a new project, and nothing of either
// project is written.
func TestSyncGuardsItsRefreshes(t *testing.T) {
	edited := func(t *testing.T) (*testEnv, *ghItems) {
		e, g := projectSyncEnv(t, 10, 11)
		e.syncOf(t, "SYN", nil, http.StatusOK, "")
		for _, n := range []int{10, 11} {
			g.edit(n, func(i *ghItem) { i.Title, i.Updated = "Edited", t0.Add(time.Hour) })
		}
		return e, g
	}
	titles := func(t *testing.T, e *testEnv, keys ...string) {
		t.Helper()
		for _, k := range keys {
			if tv, err := e.srv.dispatch.Ticket(context.Background(), k); err != nil || tv.Title == "Edited" {
				t.Fatalf("%s refreshed after the project changed: %q %v", k, tv.Title, err)
			}
		}
	}
	t.Run("its tracker address changed", func(t *testing.T) {
		e, g := edited(t)
		s := heldSync(t, e, g, nil, func() {
			e.expect(t, "POST", "/api/dispatch/projects/SYN/edit", map[string]any{"opId": opID(), "trackerUrl": "https://github.com/octo/other"}, http.StatusOK, "")
		})
		if counts(s) != "new 0 refreshed 0 unchanged 0 held 2 elsewhere 0 left 2 failed 0" || s["stopped"] != syncCodeProjectChanged {
			t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
		}
		titles(t, e, "SYN-1", "SYN-2")
	})
	t.Run("rekeyed, its key a new project's", func(t *testing.T) {
		e, g := edited(t)
		s := heldSync(t, e, g, nil, func() {
			e.expect(t, "POST", "/api/dispatch/projects/SYN/rekey", map[string]any{"opId": opID(), "key": "SYX"}, http.StatusOK, "")
			e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/app/issues", "tracker": "external"})
		})
		if s["stopped"] != syncCodeProjectChanged || s["refreshed"] != float64(0) {
			t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
		}
		titles(t, e, "SYX-1", "SYX-2")
		if n := ticketsIn(t, e, "SYN"); n != 0 {
			t.Fatalf("%d tickets in the new SYN", n)
		}
	})
}

// A press sent again with its op id, its reply lost, is answered the
// result it had before its key is read: the project rekeyed since and its
// key given to a new project of the same repository, the press sent again
// runs nothing against the new one.
func TestSyncReplaysBeforeTheKey(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	first := opID()
	a := e.syncOf(t, "SYN", map[string]any{"opId": first}, http.StatusOK, "")
	e.expect(t, "POST", "/api/dispatch/projects/SYN/rekey", map[string]any{"opId": opID(), "key": "SYX"}, http.StatusOK, "")
	e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/app/issues", "tracker": "external"})
	g.set(11, issue(node(11), "Issue 11", t0))
	lists := g.count("api.github.com", itemsRepo+"/issues")
	b := e.syncOf(t, "SYN", map[string]any{"opId": first}, http.StatusOK, "")
	if counts(b) != counts(a) || g.count("api.github.com", itemsRepo+"/issues") != lists || ticketsIn(t, e, "SYN") != 0 {
		t.Fatalf("the press sent again: %s (first %s), %d listings more, %d tickets in the new SYN", counts(b), counts(a),
			g.count("api.github.com", itemsRepo+"/issues")-lists, ticketsIn(t, e, "SYN"))
	}
}

// A press that comes while a run of its project runs for another target
// (the tracker address changed under a quiet sync held at its listing)
// does not join it: it ends it (its target no longer the project's, it
// can only end project_changed), waits for its end and runs its own,
// against the address as it is now.
func TestSyncPressAfterATargetChange(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	pressedHere(t, e, "SYN")
	g.f.Reply("GET", "api.github.com", "/repos/octo/other", http.StatusOK, map[string]any{"id": 4000002, "full_name": "octo/other"})
	other := g.issueJSON(1, issue("I_kwDOother1", "Other 1", t0))
	other["html_url"] = "https://github.com/octo/other/issues/1"
	g.f.Reply("GET", "api.github.com", "/repositories/4000002/issues", http.StatusOK, []any{other})
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	defer gate.Open()
	quiet := make(chan map[string]any, 1)
	go func() {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID(), "quiet": true})
		quiet <- out
	}()
	<-gate.Reached()
	e.expect(t, "POST", "/api/dispatch/projects/SYN/edit", map[string]any{"opId": opID(), "trackerUrl": "https://github.com/octo/other"}, http.StatusOK, "")
	stale := make(chan struct{}, 1)
	e.srv.external.syncAt = func(at string) {
		if at == "stale" {
			stale <- struct{}{}
		}
	}
	press := make(chan map[string]any, 1)
	go func() {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		press <- out
	}()
	<-stale
	// The press ends the quiet run (its target no longer the project's):
	// it answers project_changed though its listing is still held.
	if q := entityOf(t, <-quiet, "sync"); q["stopped"] != syncCodeProjectChanged || q["new"] != float64(0) {
		t.Fatalf("the quiet sync: %v", q)
	}
	gate.Open()
	p := entityOf(t, <-press, "sync")
	if p["repository"] != "octo/other" || counts(p) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the press: %v", p)
	}
	if e.keyOf(t, node(10)) != "" || e.keyOf(t, "I_kwDOother1") != "SYN-1" {
		t.Fatalf("#10 %q, the other's #1 %q", e.keyOf(t, node(10)), e.keyOf(t, "I_kwDOother1"))
	}
}

// Every press a run answered stays answerable for SyncQuiet: a run that
// sixteen presses joined, each sent again at once after it ended, is
// answered its result every time, nothing run again.
func TestSyncReplaysEveryJoinedPress(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	defer gate.Open()
	ops := make([]string, 17)
	for i := range ops {
		ops[i] = opID()
	}
	outs := make(chan map[string]any, len(ops))
	press := func(op string) {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": op})
		outs <- out
	}
	go press(ops[0])
	<-gate.Reached()
	for _, op := range ops[1:] {
		go press(op)
	}
	if !waitFor(testWait, func() bool {
		e.srv.external.sync.mu.Lock()
		defer e.srv.external.sync.mu.Unlock()
		for _, r := range e.srv.external.sync.runs {
			return r.joined == len(ops)-1
		}
		return false
	}) {
		t.Fatal("the presses never joined")
	}
	gate.Open()
	var want string
	for range ops {
		s := entityOf(t, <-outs, "sync")
		if want == "" {
			want = counts(s)
		} else if counts(s) != want {
			t.Fatalf("a press answered %s, another %s", counts(s), want)
		}
	}
	g.set(11, issue(node(11), "Issue 11", t0))
	lists := g.count("api.github.com", itemsRepo+"/issues")
	for _, op := range ops {
		go press(op)
	}
	for range ops {
		if s := entityOf(t, <-outs, "sync"); counts(s) != want {
			t.Fatalf("a press sent again: %s, not %s", counts(s), want)
		}
	}
	if n := g.count("api.github.com", itemsRepo+"/issues") - lists; n != 0 || e.keyOf(t, node(11)) != "" {
		t.Fatalf("%d listings more, #11 %q", n, e.keyOf(t, node(11)))
	}
}

// The presses kept for a resend are bounded by count, the oldest let go
// first, and by SyncQuiet; a press being answered is kept whatever the
// count, and a resend of it is not the resender's to answer.
func TestSyncEndedBound(t *testing.T) {
	var x syncState
	now := t0
	op := func(i int) string { return fmt.Sprint("admin\x00op-", i) }
	pending, mine := x.reserve("admin\x00pending", now)
	if !mine {
		t.Fatal("a new op not the caller's")
	}
	for i := range maxSyncEnded + 3 {
		p, mine := x.reserve(op(i), now)
		if !mine {
			t.Fatalf("op %d not the caller's", i)
		}
		x.answer(p, syncReply{status: http.StatusOK, body: []byte(fmt.Sprint(i))}, "p", now)
		now = now.Add(time.Millisecond)
	}
	if x.kept != maxSyncEnded || len(x.presses) != maxSyncEnded+1 || len(x.order) > maxSyncEnded {
		t.Fatalf("%d kept, %d presses, %d in order", x.kept, len(x.presses), len(x.order))
	}
	for i := range 3 {
		if _, mine := x.reserve(op(i), now); !mine {
			t.Fatalf("op %d, among the oldest, still kept", i)
		}
	}
	if p, mine := x.reserve(op(maxSyncEnded+2), now); mine || string(p.reply.body) != fmt.Sprint(maxSyncEnded+2) {
		t.Fatalf("the newest: %v %q", mine, p.reply.body)
	}
	if p, mine := x.reserve("admin\x00pending", now.Add(time.Hour)); mine || p != pending {
		t.Fatal("a press being answered was let go, or its resend made its own")
	}
	if _, mine := x.reserve(op(maxSyncEnded+2), now.Add(SyncQuiet)); !mine {
		t.Fatal("kept past SyncQuiet")
	}
}

// A time is taken before the state's lock: two presses answered at once
// can lock in the other order, and a resend can take its time before its
// press is answered. A press answered after the time it is judged at is
// kept, and its resend answered it.
func TestSyncKeepsAPressAnsweredAfterItsJudge(t *testing.T) {
	var x syncState
	a, _ := x.reserve("admin\x00a", t0)
	b, _ := x.reserve("admin\x00b", t0)
	x.answer(b, syncReply{status: http.StatusOK, body: []byte("b")}, "p", t0.Add(time.Millisecond))
	x.answer(a, syncReply{status: http.StatusOK, body: []byte("a")}, "p", t0)
	for _, op := range []string{"a", "b"} {
		if p, mine := x.reserve("admin\x00"+op, t0); mine || string(p.reply.body) != op {
			t.Fatalf("%s: let go as another was answered at once (%v)", op, mine)
		}
	}
	if x.kept != 2 {
		t.Fatalf("%d kept", x.kept)
	}
}

// A listed item whose repository is not its ticket's snapshot's (the
// repository renamed, the issue's time the same) is refreshed from the
// listing: once the tracker address names the new name and the issue
// closes, its own read finds it, and it shows closed.
func TestSyncRefreshesARenameAtTheSameTime(t *testing.T) {
	e, g := externalEnv(t)
	g.f.Reply("GET", "api.github.com", "/repos/octo/old-app", http.StatusOK, map[string]any{"id": 4000001, "full_name": "octo/old-app"})
	it := issue(node(10), "Issue 10", t0)
	it.Space = "octo/old-app"
	g.set(10, it)
	e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/old-app", "tracker": "external"})
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the first sync: %s", counts(s))
	}
	g.f.Reply("GET", "api.github.com", "/repos/octo/old-app", http.StatusMovedPermanently, map[string]any{"message": "Moved Permanently"}, "Location", "https://api.github.com"+itemsRepo)
	g.f.Reply("GET", "api.github.com", itemsRepo, http.StatusOK, map[string]any{"id": 4000001, "full_name": "octo/app"})
	g.edit(10, func(i *ghItem) { i.Space = "octo/app" })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the sync after the rename: %s", counts(s))
	}
	e.expect(t, "POST", "/api/dispatch/projects/SYN/edit", map[string]any{"opId": opID(), "trackerUrl": "https://github.com/octo/app"}, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.State, i.Reason, i.Updated = "closed", "completed", t0.Add(time.Hour) })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the sync after it closed: %s", counts(s))
	}
	tv, _ := e.srv.dispatch.Ticket(context.Background(), e.keyOf(t, node(10)))
	if sn, _ := dispatch.ParseSnapshot(string(tv.ExternalSnapshot)); sn.State != "closed" || sn.Space != "octo/app" {
		t.Fatalf("the issue shown %q in %q", sn.State, sn.Space)
	}
}

// replicaTickets makes, on a store of another machine joined to the
// workspace w1, the shared project SYN of octo/app with a ticket imported
// for each issue number, and applies its rows to the server's store: the
// tickets arrive linked to their issues and without a snapshot, which
// never leaves a machine.
func replicaTickets(t *testing.T, e *testEnv, nums ...int) {
	t.Helper()
	ctx := context.Background()
	other, err := dispatch.OpenOptions(filepath.Join(t.TempDir(), "dispatch"), dispatch.Options{Systems: []string{"github"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	if err := other.Join(ctx, "a1", "w1", "dev-a", 1_000_001, 1_100_000); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.dispatch.Join(ctx, "b1", "w1", "dev-b", 2_000_001, 2_100_000); err != nil {
		t.Fatal(err)
	}
	op := func(id string) dispatch.Op { return dispatch.Op{Actor: "admin", ID: id, By: "Operator"} }
	if rc, err := other.CreateProject(ctx, op("p"), dispatch.NewProject{Key: "SYN", Name: "Sync", Tracker: "external", TrackerURL: "https://github.com/octo/app"}); err != nil || rc.Status != dispatch.StatusDone {
		t.Fatalf("project %+v %v", rc, err)
	}
	if err := other.ShareForTest(ctx, "SYN", "w1"); err != nil {
		t.Fatal(err)
	}
	for _, n := range nums {
		sn := dispatch.ExternalSnapshot{V: dispatch.SnapshotVersion, System: "github", Host: "github.com", Space: "octo/app", Kind: "issue", ID: fmt.Sprint(n),
			NodeID: node(n), URL: fmt.Sprintf("https://github.com/octo/app/issues/%d", n), Title: fmt.Sprintf("Issue %d", n), State: "open", CreatedAt: t0, UpdatedAt: t0}
		rc, err := other.ImportTicket(ctx, op(fmt.Sprint("imp-", n)), dispatch.ImportArgs{Project: "SYN", URL: sn.URL}, dispatch.ExternalRead{Snapshot: sn, Body: "Body"})
		if err != nil || rc.Status != dispatch.StatusDone {
			t.Fatalf("import %d: %+v %v", n, rc, err)
		}
	}
	rows, _, err := other.ChangesFrom(ctx, 0, dispatch.MaxChangesPage)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.dispatch.ApplyRemote(ctx, rows, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// A ticket another machine shared, its snapshot never sent, is refreshed
// from the listing like any other: the listed item makes its snapshot. At
// the write cap, the next press goes on to the tickets the first left.
func TestSyncMakesASharedTicketsSnapshot(t *testing.T) {
	e, g := externalEnv(t)
	for _, n := range []int{10, 11, 12} {
		g.set(n, issue(node(n), fmt.Sprintf("Issue %d", n), t0))
	}
	replicaTickets(t, e, 10, 11, 12)
	for _, n := range []int{10, 11, 12} {
		if tv, err := e.srv.dispatch.Ticket(context.Background(), e.keyOf(t, node(n))); err != nil || len(tv.ExternalSnapshot) != 0 || tv.ExternalID == "" {
			t.Fatalf("#%d arrived with a snapshot, or unlinked: %v", n, err)
		}
	}
	caps := defaultTrackerCaps
	caps.syncWrites = 2
	e.srv.external.caps = &caps
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 2 unchanged 0 held 3 elsewhere 0 left 1 failed 0" {
		t.Fatalf("the first press: %s", counts(s))
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 2 held 3 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the next press: %s", counts(s))
	}
	for _, n := range []int{10, 11, 12} {
		tv, _ := e.srv.dispatch.Ticket(context.Background(), e.keyOf(t, node(n)))
		if sn, ok := dispatch.ParseSnapshot(string(tv.ExternalSnapshot)); !ok || sn.Space != "octo/app" || sn.ID != fmt.Sprint(n) {
			t.Fatalf("#%d's snapshot: %s", n, tv.ExternalSnapshot)
		}
	}
}

// syncSeam is a test's hold on a press's steps (syncAt): each step's
// first call is signalled on its channel and, for one held, waits for
// release.
type syncSeam struct {
	mu      sync.Mutex
	seen    map[string]chan struct{}
	again   map[string]chan struct{}
	calls   map[string]int
	held    map[string]chan struct{}
	release chan struct{}
}

func newSyncSeam(e *testEnv, held ...string) *syncSeam {
	x := &syncSeam{seen: map[string]chan struct{}{}, again: map[string]chan struct{}{}, calls: map[string]int{}, held: map[string]chan struct{}{}, release: make(chan struct{})}
	for _, at := range []string{"reserved", "stale", "resend"} {
		x.seen[at], x.again[at] = make(chan struct{}), make(chan struct{})
	}
	for _, at := range held {
		x.held[at] = x.release
	}
	e.srv.external.syncAt = func(at string) {
		x.mu.Lock()
		x.calls[at]++
		if x.calls[at] == 2 && x.again[at] != nil {
			close(x.again[at])
		}
		ch, first := x.seen[at], false
		if ch != nil {
			select {
			case <-ch:
			default:
				close(ch)
				first = true
			}
		}
		wait := x.held[at]
		if first {
			delete(x.held, at)
		}
		x.mu.Unlock()
		if first && wait != nil {
			<-wait
		}
	}
	return x
}

func (x *syncSeam) at(at string) <-chan struct{} { return x.seen[at] }

// second is closed once the step is reached a second time.
func (x *syncSeam) second(at string) <-chan struct{} { return x.again[at] }

// otherRepository serves octo/other (id 4000002) with one open issue.
func otherRepository(g *ghItems) {
	g.f.Reply("GET", "api.github.com", "/repos/octo/other", http.StatusOK, map[string]any{"id": 4000002, "full_name": "octo/other"})
	other := g.issueJSON(1, issue("I_kwDOother1", "Other 1", t0))
	other["html_url"] = "https://github.com/octo/other/issues/1"
	g.f.Reply("GET", "api.github.com", "/repositories/4000002/issues", http.StatusOK, []any{other})
}

// A press is reserved before its key is read and stays reserved while it
// waits behind a run of its project for another target, and keeps the
// whole target it first read (the key, the project's id, the tracker
// address): sent again then (its reply lost), and the project changed
// again before the first send goes on (rekeyed, its key given to a new
// project; or its tracker address changed once more), the resend waits
// for the first send's answer and is answered it, project_changed, and
// nothing is synced.
func TestSyncResendWhileItsPressWaits(t *testing.T) {
	for _, c := range []struct {
		name   string
		during func(t *testing.T, e *testEnv)
		third  bool
	}{
		{"rekeyed, its key a new project's", func(t *testing.T, e *testEnv) {
			e.expect(t, "POST", "/api/dispatch/projects/SYN/rekey", map[string]any{"opId": opID(), "key": "SYX"}, http.StatusOK, "")
			e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/app/issues", "tracker": "external"})
		}, false},
		{"its tracker address changed again", func(t *testing.T, e *testEnv) {
			e.expect(t, "POST", "/api/dispatch/projects/SYN/edit", map[string]any{"opId": opID(), "trackerUrl": "https://github.com/octo/third"}, http.StatusOK, "")
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, g := projectSyncEnv(t, 10)
			pressedHere(t, e, "SYN")
			otherRepository(g)
			g.f.Reply("GET", "api.github.com", "/repos/octo/third", http.StatusOK, map[string]any{"id": 4000003, "full_name": "octo/third"})
			g.f.Reply("GET", "api.github.com", "/repositories/4000003/issues", http.StatusOK, []any{})
			gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
			defer gate.Open()
			quiet := make(chan map[string]any, 1)
			go func() {
				_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID(), "quiet": true})
				quiet <- out
			}()
			<-gate.Reached()
			e.expect(t, "POST", "/api/dispatch/projects/SYN/edit", map[string]any{"opId": opID(), "trackerUrl": "https://github.com/octo/other"}, http.StatusOK, "")
			seam := newSyncSeam(e, "stale")
			op := opID()
			type answer struct {
				status int
				data   string
			}
			first, again := make(chan answer, 1), make(chan answer, 1)
			go func() {
				status, data, _ := e.syncCall(t, "SYN", map[string]any{"opId": op})
				first <- answer{status, string(data)}
			}()
			<-seam.at("stale")
			c.during(t, e)
			go func() {
				status, data, _ := e.syncCall(t, "SYN", map[string]any{"opId": op})
				again <- answer{status, string(data)}
			}()
			select {
			case <-seam.at("resend"):
			case <-seam.second("reserved"):
				close(seam.release)
				gate.Open()
				t.Fatal("the resend took its op as its own")
			case a := <-again:
				t.Fatalf("the resend ran by itself: %d %s", a.status, a.data)
			}
			close(seam.release)
			a, b := <-first, <-again
			if a != b || a.status != http.StatusOK || !strings.Contains(a.data, `"stopped":"project_changed"`) || !strings.Contains(a.data, `"repository":"octo/other"`) {
				t.Fatalf("the press %d %s, its resend %d %s", a.status, a.data, b.status, b.data)
			}
			<-quiet
			if n, m := ticketsIn(t, e, "SYN"), ticketsIn(t, e, "SYX"); n != 0 || m != 0 {
				t.Fatalf("%d tickets in SYN, %d in SYX", n, m)
			}
			if g.count("api.github.com", itemsRepo+"/issues") != 1 || g.count("api.github.com", "/repositories/4000002/issues") != 0 || g.count("api.github.com", "/repositories/4000003/issues") != 0 {
				t.Fatal("a listing was read for the press")
			}
		})
	}
}

// Two sends of one op at once are one press: the second, sent while the
// first is between its reservation and its run, waits for the first's
// answer, and the repository is listed once.
func TestSyncTwoSendsAtOnce(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	seam := newSyncSeam(e, "reserved")
	op := opID()
	type answer struct {
		status int
		data   string
	}
	first, again := make(chan answer, 1), make(chan answer, 1)
	go func() {
		status, data, _ := e.syncCall(t, "SYN", map[string]any{"opId": op})
		first <- answer{status, string(data)}
	}()
	<-seam.at("reserved")
	go func() {
		status, data, _ := e.syncCall(t, "SYN", map[string]any{"opId": op})
		again <- answer{status, string(data)}
	}()
	var b answer
	got := false
	select {
	case <-seam.at("resend"):
	case b = <-again:
		got = true
	}
	close(seam.release)
	a := <-first
	if !got {
		b = <-again
	}
	if a != b || a.status != http.StatusOK || g.count("api.github.com", itemsRepo+"/issues") != 1 {
		t.Fatalf("the sends %d %s and %d %s, %d listings", a.status, a.data, b.status, b.data, g.count("api.github.com", itemsRepo+"/issues"))
	}
}

// A press that failed is kept for its resend as one that did not: its
// first page failing, the key then given to a new project, the press sent
// again is answered the same failure, nothing listed, and the new project
// gets nothing; a new press syncs.
func TestSyncResendOfAFailedPress(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	g.mu.Lock()
	g.listFail[1] = http.StatusServiceUnavailable
	g.mu.Unlock()
	op := opID()
	status, data, _ := e.syncCall(t, "SYN", map[string]any{"opId": op})
	if status != http.StatusBadGateway {
		t.Fatalf("the first page failing: %d %s", status, data)
	}
	g.mu.Lock()
	g.listFail[1] = 0
	g.mu.Unlock()
	e.expect(t, "POST", "/api/dispatch/projects/SYN/rekey", map[string]any{"opId": opID(), "key": "SYX"}, http.StatusOK, "")
	e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/app/issues", "tracker": "external"})
	lists := g.count("api.github.com", itemsRepo+"/issues")
	again, data2, _ := e.syncCall(t, "SYN", map[string]any{"opId": op})
	if again != status || string(data2) != string(data) || g.count("api.github.com", itemsRepo+"/issues") != lists || ticketsIn(t, e, "SYN") != 0 {
		t.Fatalf("the press sent again: %d %s (first %d %s), %d listings more, %d tickets in the new SYN", again, data2, status, data,
			g.count("api.github.com", itemsRepo+"/issues")-lists, ticketsIn(t, e, "SYN"))
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("a new press: %s", counts(s))
	}
}

// A press answers its run's result whenever the run has ended: the run's
// own deadline ended (syncPhase's endRun) while a ticket's own read is
// held, the press is answered 200 with what was committed and what was
// left, never "under way".
func TestSyncAnswersARunPastItsDeadline(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11, 12)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.State, i.Updated = "closed", t0.Add(time.Hour) })
	g.edit(11, func(i *ghItem) { i.State, i.Updated = "closed", t0.Add(time.Hour) })
	g.set(13, issue(node(13), "Issue 13", t0))
	phase := make(chan func(), 1)
	e.srv.external.syncPhase = func(_, endRun func()) { phase <- endRun }
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues/10")
	defer gate.Open()
	done := make(chan int, 1)
	var out map[string]any
	go func() {
		var status int
		status, _, out = e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		done <- status
	}()
	endRun := <-phase
	<-gate.Reached()
	endRun()
	gate.Open()
	if status := <-done; status != http.StatusOK {
		t.Fatalf("a run past its deadline answered %d %v", status, out)
	}
	if s := entityOf(t, out, "sync"); counts(s) != "new 1 refreshed 0 unchanged 1 held 1 elsewhere 0 left 2 failed 0" {
		t.Fatalf("the run: %s", counts(s))
	}
}

// renamedEnv is SYN of octo/old-app with #10 imported, then the
// repository renamed octo/app (the old name's lookup redirected to it),
// the tracker address changed to the new name and #10 closed, with no
// sync between.
func renamedEnv(t *testing.T) (*testEnv, *ghItems) {
	t.Helper()
	e, g := externalEnv(t)
	g.f.Reply("GET", "api.github.com", "/repos/octo/old-app", http.StatusOK, map[string]any{"id": 4000001, "full_name": "octo/old-app"})
	it := issue(node(10), "Issue 10", t0)
	it.Space = "octo/old-app"
	g.set(10, it)
	e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/old-app", "tracker": "external"})
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the first sync: %s", counts(s))
	}
	g.f.Reply("GET", "api.github.com", "/repos/octo/old-app", http.StatusMovedPermanently, map[string]any{"message": "Moved Permanently"}, "Location", "https://api.github.com"+itemsRepo)
	g.f.Reply("GET", "api.github.com", itemsRepo, http.StatusOK, map[string]any{"id": 4000001, "full_name": "octo/app"})
	g.edit(10, func(i *ghItem) {
		i.Space, i.State, i.Reason, i.Updated = "octo/app", "closed", "completed", t0.Add(time.Hour)
	})
	e.expect(t, "POST", "/api/dispatch/projects/SYN/edit", map[string]any{"opId": opID(), "trackerUrl": "https://github.com/octo/app"}, http.StatusOK, "")
	return e, g
}

// A ticket whose snapshot names the repository by a former name is read
// by itself once a lookup of that name answers the listing's repository
// (by its id): renamed, its tracker address changed and its issue closed
// with no sync between, the next sync shows it closed, under the new
// name.
func TestSyncReadsAFormerName(t *testing.T) {
	e, _ := renamedEnv(t)
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the sync after the rename: %s", counts(s))
	}
	tv, _ := e.srv.dispatch.Ticket(context.Background(), e.keyOf(t, node(10)))
	if sn, _ := dispatch.ParseSnapshot(string(tv.ExternalSnapshot)); sn.State != "closed" || sn.Space != "octo/app" {
		t.Fatalf("the issue shown %q in %q", sn.State, sn.Space)
	}
}

// A ticket imported by its address from another repository is not read
// by the sync: the lookup of its repository's name answers another id, one
// request, and a press within SyncQuiet asks nothing of it; nothing is
// left or failed for it.
func TestSyncLeavesAnotherRepository(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	g.f.Reply("GET", "api.github.com", "/repos/octo/lib", http.StatusOK, map[string]any{"id": 4000009, "full_name": "octo/lib"})
	sn := dispatch.ExternalSnapshot{V: dispatch.SnapshotVersion, System: "github", Host: "github.com", Space: "octo/lib", Kind: "issue", ID: "5",
		NodeID: "I_kwDOlib5", URL: "https://github.com/octo/lib/issues/5", Title: "Lib 5", State: "open", CreatedAt: t0, UpdatedAt: t0}
	if rc, err := e.srv.dispatch.ImportTicket(context.Background(), dispatch.Op{Actor: "admin", ID: opID(), By: "Operator"}, dispatch.ImportArgs{Project: "SYN", URL: sn.URL},
		dispatch.ExternalRead{Snapshot: sn, Body: "Body"}); err != nil || rc.Status != dispatch.StatusDone {
		t.Fatalf("the import: %+v %v", rc, err)
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the first press: %s", counts(s))
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 1 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the next press: %s", counts(s))
	}
	if n := g.count("api.github.com", "/repos/octo/lib"); n != 1 {
		t.Fatalf("octo/lib looked up %d times", n)
	}
	for _, r := range g.f.Requests() {
		if strings.Contains(r.Path, "/repositories/4000009") {
			t.Fatalf("octo/lib's issue read: %s", r.Path)
		}
	}
}

// A store that cannot write stops the sync as a store failure, never as
// GitHub's or a ticket's: an import's write, a refresh's from the
// listing, a failed read's record each stop it store_failed, what is left
// counted, nothing counted failed, and the log names the step and no text
// of the ticket's.
func TestSyncStopsOnAStoreFailure(t *testing.T) {
	for _, c := range []struct {
		name, table, want string
		before            func(t *testing.T, e *testEnv, g *ghItems)
	}{
		{"an import", "tickets", "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed 0", nil},
		{"a refresh from the listing", "tickets", "new 0 refreshed 0 unchanged 0 held 1 elsewhere 0 left 1 failed 0", func(t *testing.T, e *testEnv, g *ghItems) {
			e.syncOf(t, "SYN", nil, http.StatusOK, "")
			g.edit(10, func(i *ghItem) { i.Title, i.Updated = "Kept nowhere", t0.Add(time.Hour) })
		}},
		{"a failed read's record", "ticket_reads", "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed 0", func(t *testing.T, e *testEnv, g *ghItems) {
			e.syncOf(t, "SYN", nil, http.StatusOK, "")
			g.edit(10, func(i *ghItem) { i.State, i.Updated, i.Fail = "closed", t0.Add(time.Hour), http.StatusBadGateway })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs bytes.Buffer
			var mu sync.Mutex
			e, g := projectSyncEnvLogging(t, slog.New(slog.NewTextHandler(lockedWriter{&logs, &mu}, nil)), 10)
			if c.before != nil {
				c.before(t, e, g)
			}
			if err := e.srv.dispatch.FailWritesForTest(context.Background(), c.table); err != nil {
				t.Fatal(err)
			}
			s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
			if counts(s) != c.want || s["stopped"] != syncCodeStoreFailed || len(s["failures"].([]any)) != 0 {
				t.Fatalf("the sync: %s, stopped %v, failures %v", counts(s), s["stopped"], s["failures"])
			}
			mu.Lock()
			line := logs.String()
			mu.Unlock()
			if !strings.Contains(line, "dispatch sync: the store failed") || strings.Contains(line, "Issue 10") || strings.Contains(line, "Kept nowhere") {
				t.Fatalf("the log: %s", line)
			}
		})
	}
}

// A run whose press panics is ended all the same: the press is answered
// 500 by the server's recovery, a press that joined it is told the sync
// ended without an answer, and the next press runs a sync of its own.
func TestSyncPanicLeavesNoRun(t *testing.T) {
	e, _ := projectSyncEnv(t, 10)
	running, joined, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.srv.external.syncAt = func(at string) {
		switch at {
		case "run":
			once.Do(func() {
				close(running)
				<-release
				panic("a fault of the test's")
			})
		case "joined":
			close(joined)
		}
	}
	owner := make(chan int, 1)
	go func() {
		status, _, _ := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		owner <- status
	}()
	<-running
	type answer struct {
		status int
		out    map[string]any
	}
	joiner := make(chan answer, 1)
	go func() {
		status, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		joiner <- answer{status, out}
	}()
	<-joined
	close(release)
	if status := <-owner; status != http.StatusInternalServerError {
		t.Fatalf("the press that panicked: %d", status)
	}
	if a := <-joiner; a.status != http.StatusInternalServerError || !strings.Contains(fmt.Sprint(a.out), "press Sync to see where things stand") {
		t.Fatalf("the press that joined it: %d %v", a.status, a.out)
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the next press: %s", counts(s))
	}
}

// libTicket imports octo/lib#5 into SYN by its address, through the
// store: a ticket whose repository's name the listing of octo/app never
// holds.
func libTicket(t *testing.T, e *testEnv) {
	t.Helper()
	sn := dispatch.ExternalSnapshot{V: dispatch.SnapshotVersion, System: "github", Host: "github.com", Space: "octo/lib", Kind: "issue", ID: "5",
		NodeID: "I_kwDOlib5", URL: "https://github.com/octo/lib/issues/5", Title: "Lib 5", State: "open", CreatedAt: t0, UpdatedAt: t0}
	if rc, err := e.srv.dispatch.ImportTicket(context.Background(), dispatch.Op{Actor: "admin", ID: opID(), By: "Operator"}, dispatch.ImportArgs{Project: "SYN", URL: sn.URL},
		dispatch.ExternalRead{Snapshot: sn, Body: "Body"}); err != nil || rc.Status != dispatch.StatusDone {
		t.Fatalf("the import: %+v %v", rc, err)
	}
}

// Lookups take no read, so neither starves the other: at a budget of one
// read, with a former name whose lookup keeps failing and a ticket whose
// issue closed, a press with a lookup due looks the name up and reads the
// ticket, the next press within the lookup's backoff asks nothing of the
// name, and the failing name is never counted failed:
// it waits SyncQuiet, then twice that, between its tries, across presses
// and quiet syncs alike. A name GitHub refuses (403, 404) is another
// repository's, left alone for a day.
func TestSyncLookupsAndReadsBothGoOn(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	var mu sync.Mutex
	now := t0
	e.srv.external.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	g.f.Reply("GET", "api.github.com", "/repos/octo/lib", http.StatusBadGateway, map[string]any{"message": "Bad gateway"})
	libTicket(t, e)
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the first press: %s", counts(s))
	}
	lookups := func() int { return g.count("api.github.com", "/repos/octo/lib") }
	caps := defaultTrackerCaps
	caps.syncReads = 1
	e.srv.external.caps = &caps
	g.edit(10, func(i *ghItem) { i.State, i.Updated = "closed", t0.Add(time.Hour) })
	key := e.keyOf(t, node(10))
	closed := func() bool {
		tv, _ := e.srv.dispatch.Ticket(context.Background(), key)
		sn, _ := dispatch.ParseSnapshot(string(tv.ExternalSnapshot))
		return sn.State == "closed"
	}
	// The lookup takes no read: at one read, the press looks the name up
	// (it failed, uncounted) and reads the ticket.
	base := lookups()
	advance(SyncQuiet)
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 0 failed 0" || lookups() != base+1 || !closed() {
		t.Fatalf("a press with a lookup due: %s, %d lookups", counts(s), lookups()-base)
	}
	// Within the lookup's backoff, the name is not asked.
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" || lookups() != base+1 {
		t.Fatalf("a press within the backoff: %s, %d lookups", counts(s), lookups()-base)
	}
	pressedHere(t, e, "SYN")
	quiet := func() map[string]any { return e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, "") }
	// The backoff doubles: the second failure waits twice SyncQuiet, the
	// third four times, the quiet syncs between asking nothing of the name.
	for _, c := range []struct {
		after   time.Duration
		lookups int
	}{{SyncQuiet, 1}, {SyncQuiet, 2}, {SyncQuiet, 2}, {SyncQuiet, 2}, {SyncQuiet, 2}, {SyncQuiet, 3}, {SyncQuiet, 3}} {
		advance(c.after)
		if s := quiet(); s["skipped"] == true || s["failed"] != float64(0) || lookups() != base+c.lookups {
			t.Fatalf("a quiet sync: %v, %d lookups, want %d", s, lookups()-base, c.lookups)
		}
	}
	// Refused (403): another repository's, left alone for a day.
	g.f.Reply("GET", "api.github.com", "/repos/octo/lib", http.StatusForbidden, map[string]any{"message": "Forbidden"})
	advance(8 * SyncQuiet)
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["failed"] != float64(0) || s["left"] != float64(0) || lookups() != base+4 {
		t.Fatalf("a press as the name is refused: %v, %d lookups", s, lookups()-base)
	}
	advance(23 * time.Hour)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if lookups() != base+4 {
		t.Fatalf("a refused name asked again within a day: %d lookups", lookups()-base)
	}
	advance(time.Hour)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if lookups() != base+5 {
		t.Fatalf("a refused name not asked again after a day: %d lookups", lookups()-base)
	}
}

// Two machines that each imported #10 before their stores merged keep two
// tickets of it, neither with a snapshot here: both are refreshed from
// the listing, each a write of the cap, and at a cap of one the next press
// refreshes the one the first left.
func TestSyncRefreshesEveryTicketOfAnIssue(t *testing.T) {
	e, _, ks := twoTicketsOfOneIssue(t)
	ctx := context.Background()
	caps := defaultTrackerCaps
	caps.syncWrites = 1
	e.srv.external.caps = &caps
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 1 elsewhere 0 left 1 failed 0" {
		t.Fatalf("the first press: %s", counts(s))
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 1 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the next press: %s", counts(s))
	}
	for _, k := range ks {
		tv, _ := e.srv.dispatch.Ticket(ctx, k)
		if sn, ok := dispatch.ParseSnapshot(string(tv.ExternalSnapshot)); !ok || sn.ID != "10" {
			t.Fatalf("%s's snapshot: %s", k, tv.ExternalSnapshot)
		}
	}
}

// Two tickets of one issue whose own reads GitHub answers not_found are
// read once a press: the first's 404 starts the issue's wait, checked
// again before the second's try, so the issue is asked once and counted
// failed once.
func TestSyncGoneCountsAnIssueOnce(t *testing.T) {
	e, g, _ := twoTicketsOfOneIssue(t)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	asked := g.count("api.github.com", itemsRepo+"/issues/10")
	g.edit(10, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusNotFound })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" {
		t.Fatalf("the press: %s", counts(s))
	}
	if n := g.count("api.github.com", itemsRepo+"/issues/10") - asked; n != 1 {
		t.Fatalf("the issue asked %d times", n)
	}
}

// twoTicketsOfOneIssue is a server whose project SYN holds two tickets of
// octo/app#10, as two machines that each imported it before their stores
// merged keep, neither with a snapshot here; and their keys.
func twoTicketsOfOneIssue(t *testing.T) (*testEnv, *ghItems, []string) {
	t.Helper()
	e, g := externalEnv(t)
	g.set(10, issue(node(10), "Issue 10", t0))
	ctx := context.Background()
	op := func(id string) dispatch.Op { return dispatch.Op{Actor: "admin", ID: id, By: "Operator"} }
	open := func(tag, device string, lo int64) *dispatch.Store {
		ds, err := dispatch.OpenOptions(filepath.Join(t.TempDir(), "dispatch"), dispatch.Options{Systems: []string{"github"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ds.Close() })
		if err := ds.Join(ctx, tag, "w1", device, lo, lo+99_999); err != nil {
			t.Fatal(err)
		}
		return ds
	}
	a, b := open("a1", "dev-a", 1_000_001), open("c1", "dev-c", 3_000_001)
	if err := e.srv.dispatch.Join(ctx, "b1", "w1", "dev-b", 2_000_001, 2_100_000); err != nil {
		t.Fatal(err)
	}
	if rc, err := a.CreateProject(ctx, op("p"), dispatch.NewProject{Key: "SYN", Name: "Sync", Tracker: "external", TrackerURL: "https://github.com/octo/app"}); err != nil || rc.Status != dispatch.StatusDone {
		t.Fatalf("project %+v %v", rc, err)
	}
	if err := a.ShareForTest(ctx, "SYN", "w1"); err != nil {
		t.Fatal(err)
	}
	apply := func(from, to *dispatch.Store) {
		rows, _, err := from.ChangesFrom(ctx, 0, dispatch.MaxChangesPage)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := to.ApplyRemote(ctx, rows, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	apply(a, b)
	sn := dispatch.ExternalSnapshot{V: dispatch.SnapshotVersion, System: "github", Host: "github.com", Space: "octo/app", Kind: "issue", ID: "10",
		NodeID: node(10), URL: "https://github.com/octo/app/issues/10", Title: "Issue 10", State: "open", CreatedAt: t0, UpdatedAt: t0}
	for i, ds := range []*dispatch.Store{a, b} {
		if rc, err := ds.ImportTicket(ctx, op(fmt.Sprint("imp-", i)), dispatch.ImportArgs{Project: "SYN", URL: sn.URL}, dispatch.ExternalRead{Snapshot: sn, Body: "Body"}); err != nil || rc.Status != dispatch.StatusDone {
			t.Fatalf("import on replica %d: %+v %v", i, rc, err)
		}
	}
	apply(a, e.srv.dispatch)
	apply(b, e.srv.dispatch)
	page, err := e.srv.dispatch.List(ctx, dispatch.Query{Project: "SYN"})
	if err != nil {
		t.Fatal(err)
	}
	var ks []string
	for _, tk := range page.Tickets {
		ks = append(ks, tk.Key)
	}
	if len(ks) != 2 {
		t.Fatalf("the tickets of #10: %v", ks)
	}
	return e, g, ks
}

// A failed read's record refused by the sync's guard stops the sync, over
// what GitHub answered: the tracker address changed while a ticket's own
// read is held, and the read then failing, the sync stops project_changed,
// nothing failed, the read left.
func TestSyncStopsAtAFailedReadsRecord(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.State, i.Updated = "closed", t0.Add(time.Hour) })
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues/10")
	defer gate.Open()
	done := make(chan map[string]any, 1)
	go func() {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		done <- out
	}()
	<-gate.Reached()
	e.expect(t, "POST", "/api/dispatch/projects/SYN/edit", map[string]any{"opId": opID(), "trackerUrl": "https://github.com/octo/other"}, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.Fail = http.StatusBadGateway })
	gate.Open()
	s := entityOf(t, <-done, "sync")
	if counts(s) != "new 0 refreshed 0 unchanged 1 held 1 elsewhere 0 left 1 failed 0" || s["stopped"] != syncCodeProjectChanged {
		t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
	}
}

// A sync's stop says what happened: a project archived while the listing
// is held stops it archived (not "the key or tracker address changed"),
// and a store that cannot be read at a refresh stops it store_failed.
func TestSyncStopsSayWhatHappened(t *testing.T) {
	t.Run("archived", func(t *testing.T) {
		e, g := projectSyncEnv(t, 10, 11)
		e.syncOf(t, "SYN", nil, http.StatusOK, "")
		for _, n := range []int{10, 11} {
			g.edit(n, func(i *ghItem) { i.Title, i.Updated = "Edited", t0.Add(time.Hour) })
		}
		s := heldSync(t, e, g, nil, func() {
			e.expect(t, "POST", "/api/dispatch/projects/SYN/archive", map[string]any{"opId": opID()}, http.StatusOK, "")
		})
		if counts(s) != "new 0 refreshed 0 unchanged 0 held 2 elsewhere 0 left 2 failed 0" || s["stopped"] != syncCodeArchived {
			t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
		}
	})
	t.Run("the store", func(t *testing.T) {
		e, _ := projectSyncEnv(t)
		ds, err := dispatch.OpenOptions(filepath.Join(t.TempDir(), "dispatch"), dispatch.Options{Systems: []string{"github"}})
		if err != nil {
			t.Fatal(err)
		}
		ds.Close()
		res := syncResult{Failures: []syncFailure{}}
		target := syncTarget{key: "SYN", guard: dispatch.ImportSync{ProjectID: "p", Key: "SYN", TrackerURL: "https://github.com/octo/app"}}
		e.srv.syncRefresh(context.Background(), ds, dispatch.Op{Actor: "admin", ID: opID()}, target, dispatch.HeldTicket{Key: "SYN-1"}, nil, time.Time{}, nil, &res)
		if res.Stopped != syncCodeStoreFailed || res.Left != 1 {
			t.Fatalf("a store that cannot be read: %+v", res)
		}
	})
}

// The sync is the admin's alone: no Brakeman grant and no shared read
// names its route, so a turn's principal reaches it never, and its
// operation is the admin's with no tool. TestDispatchRoutesAreTheAdminsAlone
// walks the route with every other token (none, a wrong one, the host's,
// a share link's), and TestDispatchOnASwitchyard on a switchyard (403).
func TestSyncIsTheAdminsAlone(t *testing.T) {
	const route = "POST /api/dispatch/projects/{key}/sync"
	if _, ok := actRoutes[route]; ok {
		t.Error("the sync is a Brakeman grant's route")
	}
	if _, ok := sharedReadSpec(route); ok {
		t.Error("the sync is a shared read")
	}
	found := false
	for _, op := range Operations() {
		if op.Name == "project_sync" {
			found = true
			if op.Scope != "admin" || op.MCP != "" {
				t.Errorf("project_sync: scope %s, tool %q", op.Scope, op.MCP)
			}
		}
	}
	if !found {
		t.Fatal("no project_sync operation")
	}
}

// sharedPair is two servers that share the project SYN of octo/app: a,
// whose store made and shared it, and b, whose store received it; each
// with GitHub's fake of its own (the same issues set on both). exchange
// hands each store's rows to the other, as a provider would.
func sharedPair(t *testing.T) (a, b *testEnv, ga, gb *ghItems, exchange func()) {
	t.Helper()
	ctx := context.Background()
	a, ga = externalEnv(t)
	b, gb = externalEnv(t)
	if err := a.srv.dispatch.Join(ctx, "a1", "w1", "dev-a", 1_000_001, 1_100_000); err != nil {
		t.Fatal(err)
	}
	if err := b.srv.dispatch.Join(ctx, "b1", "w1", "dev-b", 2_000_001, 2_100_000); err != nil {
		t.Fatal(err)
	}
	op := dispatch.Op{Actor: "admin", ID: opID(), By: "Operator"}
	if rc, err := a.srv.dispatch.CreateProject(ctx, op, dispatch.NewProject{Key: "SYN", Name: "Sync", Tracker: "external", TrackerURL: "https://github.com/octo/app"}); err != nil || rc.Status != dispatch.StatusDone {
		t.Fatalf("project %+v %v", rc, err)
	}
	if err := a.srv.dispatch.ShareForTest(ctx, "SYN", "w1"); err != nil {
		t.Fatal(err)
	}
	apply := func(from, to *dispatch.Store) {
		rows, _, err := from.ChangesFrom(ctx, 0, dispatch.MaxChangesPage)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := to.ApplyRemote(ctx, rows, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	exchange = func() {
		for range 2 {
			apply(a.srv.dispatch, b.srv.dispatch)
			apply(b.srv.dispatch, a.srv.dispatch)
		}
	}
	exchange()
	pressedHere(t, a, "SYN")
	pressedHere(t, b, "SYN")
	return a, b, ga, gb, exchange
}

// linkedTo is how many live tickets of the store are linked to the issue
// with the node.
func linkedTo(t *testing.T, e *testEnv, n string) int {
	t.Helper()
	ks, err := e.srv.dispatch.TicketsLinkedTo(context.Background(), dispatch.ExternalIdentity("github", "github.com", n))
	if err != nil {
		t.Fatal(err)
	}
	return len(ks)
}

// In a project shared with other devices, only the device that shared it
// imports from its quiet sync: another device's quiet sync refreshes the
// tickets it holds and imports nothing (left), so the devices' quiet
// syncs never make two tickets of one issue; after the exchange each
// issue has one ticket on both. A press imports on any device.
func TestSyncQuietImportsOnlyWhereShared(t *testing.T) {
	a, b, ga, gb, exchange := sharedPair(t)
	quiet := map[string]any{"quiet": true}
	for _, g := range []*ghItems{ga, gb} {
		g.set(10, issue(node(10), "Issue 10", t0))
	}
	if s := a.syncOf(t, "SYN", quiet, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("a's quiet sync: %s", counts(s))
	}
	exchange()
	gb.edit(10, func(it *ghItem) { it.Title, it.Updated = "Issue 10, edited", t0.Add(time.Hour) })
	gb.set(11, issue(node(11), "Issue 11", t0))
	if s := b.syncOf(t, "SYN", quiet, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 1 elsewhere 0 left 1 failed 0" || s["stopped"] != nil {
		t.Fatalf("b's quiet sync: %s %v", counts(s), s["stopped"])
	}
	if k := b.keyOf(t, node(10)); k == "" {
		t.Fatal("b lost #10")
	} else if tv, _ := b.srv.dispatch.Ticket(context.Background(), k); tv.Title != "Issue 10, edited" {
		t.Fatalf("b's #10: %q", tv.Title)
	}
	exchange()
	for _, e := range []*testEnv{a, b} {
		if n10, n11 := linkedTo(t, e, node(10)), linkedTo(t, e, node(11)); n10 != 1 || n11 != 0 {
			t.Fatalf("#10 has %d tickets, #11 %d", n10, n11)
		}
	}
	if s := b.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 1 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("b's press: %s", counts(s))
	}
	exchange()
	for _, e := range []*testEnv{a, b} {
		if n10, n11 := linkedTo(t, e, node(10)), linkedTo(t, e, node(11)); n10 != 1 || n11 != 1 {
			t.Fatalf("after the press: #10 has %d tickets, #11 %d", n10, n11)
		}
	}
}

// A press that comes while a quiet sync that imports nothing runs (a
// device the project was shared to, its listing held) does not join it:
// it ends it (pressed), waits for its end and runs its own, which imports.
func TestSyncPressTakesOverAQuietSyncThatImportsNothing(t *testing.T) {
	_, b, _, gb, _ := sharedPair(t)
	gb.set(10, issue(node(10), "Issue 10", t0))
	gate := gb.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	defer gate.Open()
	quiet := make(chan map[string]any, 1)
	go func() {
		_, _, out := b.syncCall(t, "SYN", map[string]any{"opId": opID(), "quiet": true})
		quiet <- out
	}()
	<-gate.Reached()
	press := make(chan map[string]any, 1)
	go func() {
		_, _, out := b.syncCall(t, "SYN", map[string]any{"opId": opID()})
		press <- out
	}()
	if q := entityOf(t, <-quiet, "sync"); q["stopped"] != syncCodePressed || q["new"] != float64(0) {
		t.Fatalf("the quiet sync: %v", q)
	}
	gate.Open()
	if p := entityOf(t, <-press, "sync"); counts(p) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the press: %v", p)
	}
	if b.keyOf(t, node(10)) == "" {
		t.Fatal("the press imported nothing")
	}
}

// A ticket's own read held at GitHub while the project is archived, or
// rekeyed, is let go: whether the read succeeds (the issue closed: a
// refresh) or fails (a failed read's record), its write checks the
// project (its id, key and tracker address, not archived) before it
// resolves the ticket, so nothing of the ticket's read is written, and
// the stop says what happened (archived, or project_changed), never a
// failure of GitHub's.
func TestSyncHeldReadMeetsAnArchiveOrARekey(t *testing.T) {
	for _, c := range []struct {
		name, key, stop string
		change          func(t *testing.T, e *testEnv)
	}{
		{"archived", "SYN", syncCodeArchived, func(t *testing.T, e *testEnv) {
			e.expect(t, "POST", "/api/dispatch/projects/SYN/archive", map[string]any{"opId": opID()}, http.StatusOK, "")
		}},
		{"rekeyed", "SYX", syncCodeProjectChanged, func(t *testing.T, e *testEnv) {
			e.expect(t, "POST", "/api/dispatch/projects/SYN/rekey", map[string]any{"opId": opID(), "key": "SYX"}, http.StatusOK, "")
		}},
	} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the read failing %v", c.name, fails), func(t *testing.T) {
				e, g := projectSyncEnv(t, 10, 11)
				e.syncOf(t, "SYN", nil, http.StatusOK, "")
				ctx := context.Background()
				before, err := e.srv.dispatch.Ticket(ctx, "SYN-1")
				if err != nil || before.ExternalRead == nil {
					t.Fatalf("SYN-1 %+v %v", before.ExternalRead, err)
				}
				g.edit(10, func(i *ghItem) { i.State, i.Updated = "closed", t0.Add(time.Hour) })
				gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues/10")
				defer gate.Open()
				done := make(chan map[string]any, 1)
				go func() {
					_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
					done <- out
				}()
				<-gate.Reached()
				c.change(t, e)
				if fails {
					g.edit(10, func(i *ghItem) { i.Fail = http.StatusBadGateway })
				}
				gate.Open()
				s := entityOf(t, <-done, "sync")
				if counts(s) != "new 0 refreshed 0 unchanged 1 held 1 elsewhere 0 left 1 failed 0" || s["stopped"] != c.stop {
					t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
				}
				after, err := e.srv.dispatch.Ticket(ctx, c.key+"-1")
				if err != nil {
					t.Fatal(err)
				}
				if *after.ExternalRead != *before.ExternalRead || string(after.ExternalSnapshot) != string(before.ExternalSnapshot) {
					t.Fatalf("the read was written: %+v, before %+v", after.ExternalRead, before.ExternalRead)
				}
			})
		}
	}
}

// pressedAt reports whether the store keeps a press of the project at its
// tracker address now (SyncPressed), with the repository's id it kept.
func pressedAt(t *testing.T, e *testEnv, key string) (string, bool) {
	t.Helper()
	pv, err := e.srv.dispatch.Project(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	p, ok, err := e.srv.dispatch.SyncPressed(context.Background(), pv.Project.ID, pv.Project.TrackerURL)
	if err != nil {
		t.Fatal(err)
	}
	return p.SpaceID, ok
}

// pressClock gives the server a clock the test moves (s.external.now), and
// the func that moves it.
func pressClock(e *testEnv) func(time.Duration) {
	var mu sync.Mutex
	now := t0
	e.srv.external.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	return func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
}

// A press names the project its sender read, its id and its tracker
// address, and its retry the same: a project that is no longer that one
// when the server reads it answers project_changed, nothing asked of
// GitHub and nothing kept, whether its tracker address changed while the
// press was held before the server's first read of it, or its key was
// given to another project before the press was sent; the sender reads
// the project again. A body without the project's id, or with an address
// past its bound, is refused invalid before anything is read.
func TestSyncNamesTheProjectItRead(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	asked := len(g.f.Requests())
	// Held before the server's first read of the project; its tracker
	// address changed meanwhile.
	body := e.syncBody(t, "SYN", nil)
	var once sync.Once
	edited := make(chan error, 1)
	e.srv.external.syncAt = func(at string) {
		if at == "reserved" {
			once.Do(func() {
				u := "https://github.com/octo/app"
				_, err := e.srv.dispatch.EditProject(context.Background(), dispatch.Op{Actor: "admin", ID: opID(), By: "Operator"}, "SYN", dispatch.ProjectEdit{TrackerURL: &u})
				edited <- err
			})
		}
	}
	s := e.syncOf(t, "SYN", body, http.StatusOK, "")
	if err := <-edited; err != nil {
		t.Fatal(err)
	}
	if s["stopped"] != syncCodeProjectChanged || counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("a press held while the address changed: %v", s)
	}
	e.srv.external.syncAt = nil
	// Its key given to another project of the same repository before the
	// press was sent.
	body = e.syncBody(t, "SYN", nil)
	e.expect(t, "POST", "/api/dispatch/projects/SYN/rekey", map[string]any{"opId": opID(), "key": "SYX"}, http.StatusOK, "")
	e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/app", "tracker": "external"})
	if s := e.syncOf(t, "SYN", body, http.StatusOK, ""); s["stopped"] != syncCodeProjectChanged {
		t.Fatalf("a press of a key given to another project: %v", s)
	}
	if len(g.f.Requests()) != asked {
		t.Fatalf("%d requests to GitHub", len(g.f.Requests())-asked)
	}
	for _, key := range []string{"SYN", "SYX"} {
		if _, ok := pressedAt(t, e, key); ok || ticketsIn(t, e, key) != 0 {
			t.Fatalf("%s: a press kept, or %d tickets", key, ticketsIn(t, e, key))
		}
	}
	// The project as it is now: synced.
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("a press of the project as it is: %v", s)
	}
	// No id, or an address past its bound: invalid.
	e.syncOf(t, "SYN", map[string]any{"projectId": ""}, http.StatusBadRequest, "invalid")
	e.syncOf(t, "SYN", map[string]any{"trackerUrl": "https://github.com/" + strings.Repeat("a", dispatch.MaxTrackerURL)}, http.StatusBadRequest, "invalid")
}

// A press keeps the repository's id its listing read, and a quiet sync
// lists that repository or does nothing: a rename that keeps the id (the
// old name's lookup redirected) syncs as before; the name the press synced,
// taken since by another repository (another id), makes the quiet sync do
// nothing (skipped: no page of the other's issues asked, none imported,
// nothing refreshed) while it does, and syncs again once the name is back
// on the pressed repository; a press keeps the new id.
func TestSyncQuietListsThePressedRepository(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	advance := pressClock(e)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if id, ok := pressedAt(t, e, "SYN"); !ok || id != "4000001" {
		t.Fatalf("the press kept %q %v", id, ok)
	}
	quiet := func() map[string]any { return e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, "") }
	// Renamed octo/app-two, the old name redirected: the same id.
	g.f.Reply("GET", "api.github.com", "/repos/octo/app", http.StatusMovedPermanently, map[string]any{"message": "Moved Permanently"}, "Location", "https://api.github.com"+itemsRepo)
	g.f.Reply("GET", "api.github.com", itemsRepo, http.StatusOK, map[string]any{"id": 4000001, "full_name": "octo/app-two"})
	g.edit(10, func(i *ghItem) { i.Space = "octo/app-two" })
	it := issue(node(11), "Issue 11", t0.Add(time.Hour))
	it.Space = "octo/app-two"
	g.set(11, it)
	advance(SyncQuiet)
	if s := quiet(); s["skipped"] == true || s["new"] != float64(1) {
		t.Fatalf("a quiet sync after a rename that keeps the id: %v", s)
	}
	// The old name taken by another repository, with an issue of its own.
	g.f.Reply("GET", "api.github.com", "/repos/octo/app", http.StatusOK, map[string]any{"id": 4000002, "full_name": "octo/app"})
	other := g.issueJSON(1, issue("I_kwDOtaken1", "Taken 1", t0))
	g.f.Reply("GET", "api.github.com", "/repositories/4000002/issues", http.StatusOK, []any{other})
	otherPages := func() int {
		n := 0
		for _, r := range g.f.Requests() {
			if r.Path == "/repositories/4000002/issues" {
				n++
			}
		}
		return n
	}
	advance(SyncQuiet)
	if s := quiet(); s["skipped"] != true || ticketsIn(t, e, "SYN") != 2 || otherPages() != 0 {
		t.Fatalf("a quiet sync of a name another repository took: %v, %d tickets, %d pages of the other's asked", s, ticketsIn(t, e, "SYN"), otherPages())
	}
	if k := e.keyOf(t, "I_kwDOtaken1"); k != "" {
		t.Fatalf("the other repository's issue imported as %s", k)
	}
	advance(SyncQuiet)
	if s := quiet(); s["skipped"] != true {
		t.Fatalf("a second quiet sync: %v", s)
	}
	// The name back on the pressed repository: the quiet sync runs again
	// (nothing was kept of the mismatch).
	g.f.Reply("GET", "api.github.com", "/repos/octo/app", http.StatusOK, map[string]any{"id": 4000001, "full_name": "octo/app-two"})
	advance(SyncQuiet)
	if s := quiet(); s["skipped"] == true || ticketsIn(t, e, "SYN") != 2 {
		t.Fatalf("a quiet sync with the name back: %v", s)
	}
	g.f.Reply("GET", "api.github.com", "/repos/octo/app", http.StatusOK, map[string]any{"id": 4000002, "full_name": "octo/app"})
	// A press syncs what the name is now, and keeps its id.
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["new"] != float64(1) || otherPages() != 1 {
		t.Fatalf("a press: %v, %d pages", s, otherPages())
	}
	if id, _ := pressedAt(t, e, "SYN"); id != "4000002" {
		t.Fatalf("the press kept %q", id)
	}
}

// A press is kept only once its listing's first page is read, under the
// whole guard, before any item is applied: a first press whose
// repository's lookup or first page fails (404, 422, 502) keeps nothing,
// so the project's quiet syncs stay off; a press whose keeping fails stops
// the sync store_failed before any item, nothing imported, nothing kept.
func TestSyncKeepsAPressOnceListed(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	for _, fail := range []int{http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusBadGateway} {
		g.mu.Lock()
		g.listFail[1] = fail
		g.mu.Unlock()
		if status, data, _ := e.syncCall(t, "SYN", nil); status == http.StatusOK {
			t.Fatalf("a first page answered %d: %d %s", fail, status, data)
		}
		if _, ok := pressedAt(t, e, "SYN"); ok {
			t.Fatalf("a press kept from a first page answered %d", fail)
		}
	}
	g.mu.Lock()
	g.listFail[1] = 0
	g.mu.Unlock()
	g.f.Reply("GET", "api.github.com", "/repos/octo/app", http.StatusNotFound, map[string]any{"message": "Not Found"})
	e.syncOf(t, "SYN", nil, http.StatusNotFound, "external_not_found")
	if _, ok := pressedAt(t, e, "SYN"); ok {
		t.Fatal("a press kept from a lookup answered 404")
	}
	if s := e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, ""); s["skipped"] != true {
		t.Fatalf("a quiet sync after the failed presses: %v", s)
	}
	g.f.Reply("GET", "api.github.com", "/repos/octo/app", http.StatusOK, map[string]any{"id": 4000001, "full_name": "octo/app"})
	var logs bytes.Buffer
	var mu sync.Mutex
	e.srv.log = slog.New(slog.NewTextHandler(lockedWriter{&logs, &mu}, nil))
	if err := e.srv.dispatch.FailWritesForTest(context.Background(), "sync_presses"); err != nil {
		t.Fatal(err)
	}
	s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if s["stopped"] != syncCodeStoreFailed || counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed 0" {
		t.Fatalf("a press whose keeping failed: %v", s)
	}
	if _, ok := pressedAt(t, e, "SYN"); ok || ticketsIn(t, e, "SYN") != 0 {
		t.Fatalf("kept or imported: %d tickets", ticketsIn(t, e, "SYN"))
	}
	mu.Lock()
	line := logs.String()
	mu.Unlock()
	if !strings.Contains(line, "dispatch sync: the store failed") || !strings.Contains(line, "step=press") {
		t.Fatalf("the log: %s", line)
	}
}

// A ticket under a former name that a lookup found the listing's joins
// the own reads, the one tried longest ago first, and keeps its place
// across presses: at a budget of one read, with an own read that fails
// every time (GitHub unavailable for it) and was tried before it, the
// failing ticket takes the read, the one found left (the lookup takes no
// read); the quiet sync an hour on, at two reads, looks the name up no
// more (what a lookup found is kept a day) and reads the ticket found
// first, now the one tried longest ago, then the failing one.
func TestSyncFoundFormerNameKeepsItsPlace(t *testing.T) {
	e, g := renamedEnv(t)
	advance := pressClock(e)
	caps := defaultTrackerCaps
	caps.syncReads = 0
	e.srv.external.caps = &caps
	g.set(12, issue(node(12), "Issue 12", t0))
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["new"] != float64(1) {
		t.Fatalf("the press that imports #12: %v", s)
	}
	g.edit(12, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusBadGateway })
	// #10 tried after #12: its failed read kept now.
	key := e.keyOf(t, node(10))
	pv, _ := e.srv.dispatch.Project(context.Background(), "SYN")
	guard := dispatch.ImportSync{ProjectID: pv.Project.ID, Key: "SYN", TrackerURL: pv.Project.TrackerURL}
	if err := e.srv.dispatch.SyncRecordReadError(context.Background(), key, "github:github.com:"+node(10), "failed", guard); err != nil {
		t.Fatal(err)
	}
	caps.syncReads = 1
	looked := func() []time.Time {
		e.srv.external.sync.mu.Lock()
		defer e.srv.external.sync.mu.Unlock()
		var at []time.Time
		for _, n := range e.srv.external.sync.names {
			at = append(at, n.at)
		}
		return at
	}
	closed := func() bool {
		tv, _ := e.srv.dispatch.Ticket(context.Background(), key)
		sn, _ := dispatch.ParseSnapshot(string(tv.ExternalSnapshot))
		return sn.State == "closed"
	}
	advance(SyncQuiet)
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed 1" || closed() {
		t.Fatalf("the press with a lookup due: %s", counts(s))
	}
	first := looked()
	if len(first) != 1 {
		t.Fatalf("the lookups kept: %v", first)
	}
	advance(time.Hour)
	caps.syncReads = 2
	if s := e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 0 failed 1" || !closed() {
		t.Fatalf("the quiet sync an hour on: %s", counts(s))
	}
	if again := looked(); !slices.Equal(again, first) {
		t.Fatalf("the name looked up again: %v, first %v", again, first)
	}
}

// A ticket a lookup found is read in the same press beside the project's
// own, the one tried longest ago first: at a budget of one read (the
// lookup takes none), a found ticket tried before a failing own read is
// read and the failing one left.
func TestSyncFoundFormerNameReadsOldestFirst(t *testing.T) {
	e, g := renamedEnv(t)
	advance := pressClock(e)
	caps := defaultTrackerCaps
	caps.syncReads = 0
	e.srv.external.caps = &caps
	g.set(12, issue(node(12), "Issue 12", t0))
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["new"] != float64(1) {
		t.Fatalf("the press that imports #12: %v", s)
	}
	g.edit(12, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusBadGateway })
	// #12 tried after #10: its failed read kept now.
	pv, _ := e.srv.dispatch.Project(context.Background(), "SYN")
	guard := dispatch.ImportSync{ProjectID: pv.Project.ID, Key: "SYN", TrackerURL: pv.Project.TrackerURL}
	if err := e.srv.dispatch.SyncRecordReadError(context.Background(), e.keyOf(t, node(12)), "github:github.com:"+node(12), "failed", guard); err != nil {
		t.Fatal(err)
	}
	caps.syncReads = 1
	advance(SyncQuiet)
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 1 failed 0" {
		t.Fatalf("the press with a lookup due: %s", counts(s))
	}
	tv, _ := e.srv.dispatch.Ticket(context.Background(), e.keyOf(t, node(10)))
	if sn, _ := dispatch.ParseSnapshot(string(tv.ExternalSnapshot)); sn.State != "closed" {
		t.Fatalf("the found ticket shown %q", sn.State)
	}
}

// A run is ended whatever happens from the moment it begins: a panic
// between its begin and its sync (the "begun" seam) answers the press 500
// by the server's recovery and leaves no run, and the next press runs a
// sync of its own.
func TestSyncPanicAtItsBeginLeavesNoRun(t *testing.T) {
	e, _ := projectSyncEnv(t, 10)
	var once sync.Once
	e.srv.external.syncAt = func(at string) {
		if at == "begun" {
			once.Do(func() { panic("a fault of the test's") })
		}
	}
	if status, _, _ := e.syncCall(t, "SYN", nil); status != http.StatusInternalServerError {
		t.Fatalf("the press that panicked: %d", status)
	}
	e.srv.external.sync.mu.Lock()
	runs := len(e.srv.external.sync.runs)
	e.srv.external.sync.mu.Unlock()
	if runs != 0 {
		t.Fatalf("%d runs left", runs)
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the next press: %s", counts(s))
	}
}

// An own read GitHub answers not_found (the issue deleted, or moved where
// the token cannot see it) is counted failed once, then waits a backoff as
// a lookup does, counted nowhere: SyncQuiet, then twice that after each
// failure in a row; an answer ends the backoff, forgotten.
func TestSyncGoneReadWaits(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	advance := pressClock(e)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusNotFound })
	reads := func() int { return g.count("api.github.com", itemsRepo+"/issues/10") }
	for i, c := range []struct {
		after  time.Duration
		read   bool
		failed int
	}{
		{0, true, 1}, {0, false, 0}, {SyncQuiet - time.Second, false, 0}, {time.Second, true, 0},
		{SyncQuiet, false, 0}, {SyncQuiet, true, 0}, {3 * SyncQuiet, false, 0}, {SyncQuiet, true, 0},
	} {
		advance(c.after)
		before := reads()
		s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
		if (reads() != before) != c.read || s["failed"] != float64(c.failed) || s["left"] != float64(0) {
			t.Fatalf("press %d: %v, read %v", i, s, reads() != before)
		}
	}
	g.edit(10, func(i *ghItem) { i.Fail, i.Updated = 0, t0.Add(time.Hour) })
	advance(8 * SyncQuiet)
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["refreshed"] != float64(1) {
		t.Fatalf("the read answered: %v", s)
	}
	e.srv.external.sync.mu.Lock()
	gone := len(e.srv.external.sync.gone)
	e.srv.external.sync.mu.Unlock()
	if gone != 0 {
		t.Fatalf("%d not_found kept after the answer", gone)
	}
}

// Two projects of one repository synced at once, their listings held at
// one gate until both are under way: each issue is one live ticket, of one
// project or the other, and each project counts the rest held elsewhere.
func TestSyncTwoProjectsAtOnce(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11, 12)
	e.newDispatchProject(t, "TWO", map[string]any{"trackerUrl": "https://github.com/octo/app", "tracker": "external"})
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	answers := map[string]chan map[string]any{"SYN": make(chan map[string]any, 1), "TWO": make(chan map[string]any, 1)}
	for key, ch := range answers {
		body := e.syncBody(t, key, nil)
		go func() {
			_, _, out := e.call(t, "POST", "/api/dispatch/projects/"+key+"/sync", body)
			ch <- out
		}()
	}
	if !waitFor(testWait, func() bool { return g.count("api.github.com", itemsRepo+"/issues") == 2 }) {
		t.Fatal("the two listings never reached the gate")
	}
	gate.Open()
	a, b := entityOf(t, <-answers["SYN"], "sync"), entityOf(t, <-answers["TWO"], "sync")
	n := func(s map[string]any, k string) int { f, _ := s[k].(float64); return int(f) }
	if n(a, "new")+n(b, "new") != 3 || n(a, "new")+n(a, "heldElsewhere") != 3 || n(b, "new")+n(b, "heldElsewhere") != 3 {
		t.Fatalf("the two syncs: %s; %s", counts(a), counts(b))
	}
	if x, y := ticketsIn(t, e, "SYN"), ticketsIn(t, e, "TWO"); x+y != 3 {
		t.Fatalf("%d and %d tickets for three issues", x, y)
	}
}

// A press keeps its record only once a page of its listing is read: an
// empty first page counts (a repository with no open issue is kept), and
// a rename followed to an answer naming no repository reads no page,
// keeps nothing and leaves the earlier record as it was (its id).
func TestSyncKeepsAPressOnlyOnceAPageIsRead(t *testing.T) {
	e, g := projectSyncEnv(t)
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("an empty repository's press: %v", s)
	}
	if id, ok := pressedAt(t, e, "SYN"); !ok || id != "4000001" {
		t.Fatalf("an empty first page kept %q %v", id, ok)
	}
	g.f.Reply("GET", "api.github.com", "/repos/octo/app", http.StatusMovedPermanently, map[string]any{"message": "Moved Permanently"}, "Location", "https://api.github.com/repositories/4000002")
	g.f.Reply("GET", "api.github.com", "/repositories/4000002", http.StatusOK, map[string]any{"id": 4000002})
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["failed"] != float64(1) {
		t.Fatalf("a nameless rename's press: %v", s)
	}
	if id, ok := pressedAt(t, e, "SYN"); !ok || id != "4000001" {
		t.Fatalf("a press that read no page kept %q %v", id, ok)
	}
}

// A quiet sync's every import checks again, inside its transaction, that
// this store imports the project quietly: a project made before version
// 10 (no maker) whose share is asked during the quiet sync's listing has
// the sync's imports refused from then on, counted left, nothing
// imported, and its refreshes go on; a press then imports.
func TestSyncAShareDuringAQuietListing(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	advance := pressClock(e)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if err := e.srv.dispatch.ForgetMakersForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.set(11, issue(node(11), "Issue 11", t0))
	g.set(12, issue(node(12), "Issue 12", t0))
	g.edit(10, func(i *ghItem) { i.Title, i.Updated = "Issue 10, renamed", t0.Add(time.Hour) })
	advance(SyncQuiet)
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	done := make(chan map[string]any, 1)
	go func() {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"quiet": true})
		done <- out
	}()
	<-gate.Reached()
	if err := e.srv.dispatch.ShareForTest(context.Background(), "SYN", "w1"); err != nil {
		t.Fatal(err)
	}
	gate.Open()
	s := entityOf(t, <-done, "sync")
	if counts(s) != "new 0 refreshed 1 unchanged 0 held 1 elsewhere 0 left 2 failed 0" || s["stopped"] != nil {
		t.Fatalf("the quiet sync a share met: %v", s)
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["new"] != float64(2) {
		t.Fatalf("the press after it: %v", s)
	}
}

// heldTicket imports an issue of space into SYN by its address, through
// the store, open, its snapshot naming space and the number: a ticket the
// listing of octo/app holds only when the fake lists it.
func heldTicket(t *testing.T, e *testEnv, space string, n int) string {
	t.Helper()
	sn := dispatch.ExternalSnapshot{V: dispatch.SnapshotVersion, System: "github", Host: "github.com", Space: space, Kind: "issue", ID: strconv.Itoa(n),
		NodeID: node(n), URL: fmt.Sprintf("https://github.com/%s/issues/%d", space, n), Title: fmt.Sprintf("Issue %d", n), State: "open", CreatedAt: t0, UpdatedAt: t0}
	rc, err := e.srv.dispatch.ImportTicket(context.Background(), dispatch.Op{Actor: "admin", ID: opID(), By: "Operator"}, dispatch.ImportArgs{Project: "SYN", URL: sn.URL},
		dispatch.ExternalRead{Snapshot: sn, Body: "Body"})
	if err != nil || rc.Status != dispatch.StatusDone {
		t.Fatalf("the import: %+v %v", rc, err)
	}
	return rc.Key
}

// An own read is bound to the listing's repository, but an issue
// transferred to another repository is still followed: its lookup answers
// the listing's id, its issue's answer comes from a redirect to the other
// repository's issue with the same node id, and the ticket is refreshed
// to the issue's new place.
func TestSyncOwnReadFollowsATransfer(t *testing.T) {
	e, g := projectSyncEnv(t)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	key := heldTicket(t, e, "octo/app", 21)
	g.f.Reply("GET", "api.github.com", itemsRepo+"/issues/21", http.StatusMovedPermanently, map[string]any{"message": "Moved Permanently"}, "Location", "https://api.github.com/repositories/5000000/issues/3")
	moved := issue(node(21), "Issue 21", t0.Add(time.Hour))
	moved.State, moved.Reason, moved.Space, moved.Images = "closed", "completed", "octo/other", nil
	g.f.Reply("GET", "api.github.com", "/repositories/5000000/issues/3", http.StatusOK, g.issueJSON(3, moved))
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the press: %s %v", counts(s), s["failures"])
	}
	tv, _ := e.srv.dispatch.Ticket(context.Background(), key)
	if sn, _ := dispatch.ParseSnapshot(string(tv.ExternalSnapshot)); sn.Space != "octo/other" || sn.ID != "3" || sn.State != "closed" {
		t.Fatalf("the transferred issue's snapshot: %s", tv.ExternalSnapshot)
	}
}

// An own read under a former name known as the listing's is bound to the
// listing's repository: once the name answers another repository (taken
// since), the read's lookup refuses before any issue is asked (the other
// repository's 404 never reached), no read's error is recorded, no wait
// noted, nothing counted, the name is another repository's from then on,
// and the name's other ticket is left alone in the same press.
func TestSyncOwnReadBoundToTheListing(t *testing.T) {
	e, g := renamedEnv(t)
	key := e.keyOf(t, node(10))
	heldTicket(t, e, "octo/old-app", 11)
	pv, _ := e.srv.dispatch.Project(context.Background(), "SYN")
	e.srv.external.sync.noteName("github.com", pv.Project.ID, "4000001", "octo/old-app", syncNameOurs, e.srv.syncNow(), func() bool { return true })
	g.f.Reply("GET", "api.github.com", "/repos/octo/old-app", http.StatusOK, map[string]any{"id": 4000002, "full_name": "octo/old-app"})
	g.f.Reply("GET", "api.github.com", "/repositories/4000002/issues/10", http.StatusNotFound, map[string]any{"message": "Not Found"})
	g.f.Reply("GET", "api.github.com", "/repositories/4000002/issues/11", http.StatusNotFound, map[string]any{"message": "Not Found"})
	lookups := g.count("api.github.com", "/repos/octo/old-app")
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the press: %s %v", counts(s), s["failures"])
	}
	if n := g.count("api.github.com", "/repositories/4000002/") + g.count("api.github.com", itemsRepo+"/issues/1"); n != 0 {
		t.Fatalf("%d issues asked", n)
	}
	if n := g.count("api.github.com", "/repos/octo/old-app") - lookups; n != 1 {
		t.Fatalf("the name's lookups in the press: %d", n)
	}
	tv, _ := e.srv.dispatch.Ticket(context.Background(), key)
	if tv.ExternalRead != nil && tv.ExternalRead.Error != "" {
		t.Fatalf("a read's error kept: %q", tv.ExternalRead.Error)
	}
	if e.srv.external.sync.waits(pv.Project.ID, "github:github.com:"+node(10), e.srv.syncNow()) {
		t.Fatal("a wait noted")
	}
	if n := e.srv.external.sync.formerNames("github.com", pv.Project.ID, "4000001", []string{"octo/old-app"}, e.srv.syncNow()); n[0].verdict != syncNameForeign {
		t.Fatalf("the name's verdict: %+v", n)
	}
}

// A not_found wait ends on any evidence that the issue is there: an own
// read answered 404 waits; the issue back in the listing, unchanged, ends
// the wait at once; so once it closes, the next press reads it at once.
// A not_found from a read that a success of the issue answered after it
// was sent superseded is no evidence, and one made under a token replaced
// since keeps nothing (syncState.keepGone); no clock decides it.
func TestSyncGoneEndsOnAListing(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusNotFound })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" {
		t.Fatalf("the 404: %s", counts(s))
	}
	g.edit(10, func(i *ghItem) { i.State, i.Fail = "open", 0 })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 1 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("back in the listing: %s", counts(s))
	}
	g.edit(10, func(i *ghItem) { i.State, i.Reason, i.Updated = "closed", "completed", t0.Add(time.Hour) })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("closed since: %s", counts(s))
	}
	var x syncState
	yes, no := func() bool { return true }, func() bool { return false }
	m := x.markRead("id")
	x.answered("id", x.readNumber(), yes)
	if v, _ := x.keepGone("p", "id", m, t0, yes); v != dispatch.ReadSuperseded || x.waits("p", "id", t0) {
		t.Fatalf("a 404 of a read a later success answered: %v", v)
	}
	x.unmarkRead("id", m)
	m = x.markRead("id")
	x.answered("id", x.readNumber(), no)
	if v, n := x.keepGone("p", "id", m, t0, yes); v != dispatch.ReadRecorded || n != 1 || !x.waits("p", "id", t0) {
		t.Fatalf("a 404, a later success under an old token between: %v %d", v, n)
	}
	x.unmarkRead("id", m)
	x.answered("id", x.readNumber(), yes)
	if x.waits("p", "id", t0) {
		t.Fatal("a later answer kept the wait")
	}
	m = x.markRead("id")
	if v, _ := x.keepGone("p", "id", m, t0, no); v != dispatch.ReadStale || x.waits("p", "id", t0) {
		t.Fatalf("a 404 under a token replaced since: %v", v)
	}
	x.unmarkRead("id", m)
	if len(x.markers) != 0 {
		t.Fatalf("markers left: %v", x.markers)
	}
}

// The reads of an issue are ordered by the number each takes as it
// begins, never by the order their answers come in (rule 18): a success
// ends only failures begun before it, in every project, before or after
// their wait is kept; a success begun before a failure ends neither its
// marker nor its wait, whether it is answered before or after the
// failure's judgement; a wait keeps the highest number of its failures.
func TestReadsAreOrderedByTheirStart(t *testing.T) {
	yes := func() bool { return true }
	t.Run("an earlier success, answered before the later failure's judgement", func(t *testing.T) {
		var x syncState
		early := x.readNumber()
		m := x.markRead("id")
		x.answered("id", early, yes)
		if v, n := x.keepGone("p", "id", m, t0, yes); v != dispatch.ReadRecorded || n != 1 || !x.waits("p", "id", t0) {
			t.Fatalf("the later failure: %v %d", v, n)
		}
	})
	t.Run("an earlier success, answered after the later failure's judgement", func(t *testing.T) {
		var x syncState
		early := x.readNumber()
		m := x.markRead("id")
		x.keepGone("p", "id", m, t0, yes)
		x.unmarkRead("id", m)
		x.answered("id", early, yes)
		if !x.waits("p", "id", t0) {
			t.Fatal("an earlier success ended a later failure's wait")
		}
	})
	t.Run("a later success, in another project, before and after the wait", func(t *testing.T) {
		var x syncState
		a, b := x.markRead("id"), x.markRead("id")
		x.keepGone("p", "id", a, t0, yes)
		x.unmarkRead("id", a)
		x.answered("id", x.readNumber(), yes)
		if x.waits("p", "id", t0) {
			t.Fatal("a later success in another project left the wait")
		}
		if v, _ := x.keepGone("q", "id", b, t0, yes); v != dispatch.ReadSuperseded || x.waits("q", "id", t0) {
			t.Fatalf("a failure a later success answered first: %v", v)
		}
	})
	t.Run("a wait keeps its highest failure", func(t *testing.T) {
		var x syncState
		a := x.markRead("id")
		between := x.readNumber()
		b := x.markRead("id")
		x.keepGone("p", "id", b, t0, yes)
		x.keepGone("p", "id", a, t0, yes)
		x.answered("id", between, yes)
		if !x.waits("p", "id", t0) {
			t.Fatal("a success between the two failures ended the wait of the later one")
		}
	})
}

// Due former names are asked in name order after the last name the
// project's previous press asked, wrapping, at most the cap a press, the
// cursor kept whatever the verdicts' eviction: with more names than the
// verdicts kept (1,024), a press past the first round asks the names not
// yet asked before the evicted ones asked again, so every name is asked;
// in name order alone, the evicted names (the first ones) would fill
// every press and the last names never be asked (at a cap of 50 and 1,080
// names for the test's time; the product's 5 and 1,030 names alike).
func TestSyncLookupsRotateEveryName(t *testing.T) {
	e, g := projectSyncEnv(t)
	const names = maxSyncNames + 56
	for i := range names {
		heldTicket(t, e, fmt.Sprintf("octo/lib%04d", i), 100+i)
	}
	caps := defaultTrackerCaps
	caps.syncLookups = 50
	e.srv.external.caps = &caps
	for range (names + caps.syncLookups - 1) / caps.syncLookups {
		e.syncOf(t, "SYN", nil, http.StatusOK, "")
	}
	for i := range names {
		if n := g.count("api.github.com", fmt.Sprintf("/repos/octo/lib%04d", i)); n == 0 {
			t.Fatalf("octo/lib%04d never asked", i)
		}
	}
}

// The lookups' sub-budget is the lesser of their cap and half the items'
// time left (none left: none), and their cap alone when the items' phase
// has no deadline.
func TestLookupBudget(t *testing.T) {
	for _, c := range []struct {
		limit, left time.Duration
		bounded     bool
		want        time.Duration
	}{
		{20 * time.Second, 100 * time.Second, true, 20 * time.Second},
		{20 * time.Second, 30 * time.Second, true, 15 * time.Second},
		{20 * time.Second, 40 * time.Second, true, 20 * time.Second},
		{20 * time.Second, 0, true, 0},
		{20 * time.Second, 0, false, 20 * time.Second},
	} {
		if got := lookupBudget(c.limit, c.left, c.bounded); got != c.want {
			t.Errorf("lookupBudget(%v, %v, %v) = %v, want %v", c.limit, c.left, c.bounded, got, c.want)
		}
	}
}

// The lookups have a sub-budget of their own: a lookup that hangs is cut
// off at its end, its tickets left (not failed, no verdict kept), and the
// own reads go on in the items' time, which the sub-budget's end leaves
// running. The lookup is held at the fake until the press has asked it;
// then the seam ends the sub-budget as its deadline would (lookupPhase),
// the items' phase at its default.
func TestSyncLookupsSubBudget(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	libTicket(t, e)
	gate := g.f.Hold("GET", "api.github.com", "/repos/octo/lib")
	t.Cleanup(gate.Open)
	ends := make(chan func(), 1)
	e.srv.external.lookupPhase = func(end func()) { ends <- end }
	g.edit(10, func(i *ghItem) { i.State, i.Reason, i.Updated = "closed", "completed", t0.Add(time.Hour) })
	answer := make(chan map[string]any, 1)
	go func() {
		_, _, out := e.syncCall(t, "SYN", map[string]any{"opId": opID()})
		answer <- out
	}()
	select {
	case <-gate.Reached():
	case out := <-answer:
		t.Fatalf("the press ended before the lookup was asked: %v", out)
	}
	select {
	case end := <-ends:
		end()
	case <-time.After(testWait):
		t.Fatal("the lookups' sub-budget was never begun")
	}
	if s := entityOf(t, <-answer, "sync"); counts(s) != "new 0 refreshed 1 unchanged 0 held 0 elsewhere 0 left 1 failed 0" {
		t.Fatalf("the press: %s", counts(s))
	}
	e.srv.external.sync.mu.Lock()
	kept := len(e.srv.external.sync.names)
	e.srv.external.sync.mu.Unlock()
	if kept != 0 {
		t.Fatalf("%d verdicts kept of a lookup cut off", kept)
	}
}

// A token saved for a host forgets what lookups and own reads said under
// it: a name found another repository's and an issue's not_found wait are
// asked again at the next press.
func TestSyncTokenSaveForgetsTheHost(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	libTicket(t, e)
	g.edit(10, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusNotFound })
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	lookups, reads := g.count("api.github.com", "/repos/octo/lib"), g.count("api.github.com", itemsRepo+"/issues/10")
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if g.count("api.github.com", "/repos/octo/lib") != lookups || g.count("api.github.com", itemsRepo+"/issues/10") != reads {
		t.Fatal("asked again before the save")
	}
	if status, data, _ := e.saveToken(t, "", plantedToken); status != http.StatusOK {
		t.Fatalf("the save: %d %s", status, data)
	}
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if g.count("api.github.com", "/repos/octo/lib") != lookups+1 || g.count("api.github.com", itemsRepo+"/issues/10") != reads+1 {
		t.Fatal("not asked again after the save")
	}
}

// A read of the ticket that GitHub answers outside a sync (a person's
// Refresh) ends its issue's not_found wait, keyed by the ticket's project
// and its issue.
func TestSyncGoneEndsOnARefresh(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	key := e.keyOf(t, node(10))
	pv, _ := e.srv.dispatch.Project(context.Background(), "SYN")
	identity := "github:github.com:" + node(10)
	g.edit(10, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusNotFound })
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["failed"] != float64(1) || !e.srv.external.sync.waits(pv.Project.ID, identity, e.srv.syncNow()) {
		t.Fatalf("the 404: %v", s)
	}
	g.edit(10, func(i *ghItem) { i.Fail = 0 })
	e.expect(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID(), "images": false}, http.StatusOK, "")
	if e.srv.external.sync.waits(pv.Project.ID, identity, e.srv.syncNow()) {
		t.Fatal("the wait outlived a person's Refresh")
	}
}

// The guide states a press's bounds as the route applies them: its pages,
// writes, reads, failures, reply and the five lookups of former names.
func TestGuideStatesASyncsBounds(t *testing.T) {
	ops := Operations()
	i := slices.IndexFunc(ops, func(o Operation) bool { return o.Name == "project_sync" })
	if i < 0 {
		t.Fatal("no project_sync")
	}
	b := ops[i].Bounds
	if b["pages"] != syncMaxPages || b["writes"] != MaxSyncWrites || b["reads"] != MaxSyncReads || b["failures"] != MaxSyncFailures ||
		b["reply"] != MaxSyncReply || b["lookups"] != MaxSyncLookups || MaxSyncLookups != 5 {
		t.Fatalf("the guide's bounds: %v", b)
	}
}
