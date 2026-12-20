package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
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
	if body == nil {
		body = map[string]any{}
	}
	if body["opId"] == nil {
		body["opId"] = opID()
	}
	out := e.expect(t, "POST", "/api/dispatch/projects/"+project+"/sync", body, status, code)
	if status != http.StatusOK {
		return out
	}
	return entityOf(t, out, "sync")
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
	e, g := externalEnv(t)
	for _, n := range nums {
		g.set(n, issue(node(n), fmt.Sprintf("Issue %d", n), t0))
	}
	e.newDispatchProject(t, "SYN", map[string]any{"trackerUrl": "https://github.com/octo/app/issues", "tracker": "external"})
	return e, g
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
// repository (its issues held elsewhere).
func TestSyncNeverTwice(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11, 12)
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	first, second := make(chan map[string]any, 1), make(chan map[string]any, 1)
	go func() {
		_, _, out := e.call(t, "POST", "/api/dispatch/projects/SYN/sync", map[string]any{"opId": opID()})
		first <- out
	}()
	<-gate.Reached()
	e.importItem(t, "SYN", "octo/app#11", opID(), http.StatusCreated, map[string]any{"images": false})
	// A press while it runs waits for it; a quiet one is skipped at once.
	waiting := make(chan struct{})
	go func() {
		close(waiting)
		_, _, out := e.call(t, "POST", "/api/dispatch/projects/SYN/sync", map[string]any{"opId": opID()})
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
		return len(e.srv.external.sync.runs) == 1 && len(slices.Collect(maps.Values(e.srv.external.sync.runs))[0].ops) == 2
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

// What the items' budget cuts is left for later, nothing half written: a
// ticket's own read held at the fake past the budget leaves it and the
// reads after it, the imports before it made.
func TestSyncBudget(t *testing.T) {
	e, g := projectSyncEnv(t, 10, 11, 12)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.State, i.Updated = "closed", t0.Add(time.Hour) })
	g.edit(11, func(i *ghItem) { i.State, i.Updated = "closed", t0.Add(time.Hour) })
	g.set(13, issue(node(13), "Issue 13", t0))
	caps := defaultTrackerCaps
	caps.syncItems = 2 * time.Second
	e.srv.external.caps = &caps
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues/10")
	gate2 := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues/11")
	defer gate.Open()
	defer gate2.Open()
	s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if counts(s) != "new 1 refreshed 0 unchanged 1 held 1 elsewhere 0 left 2 failed 0" {
		t.Fatalf("the cut sync: %s", counts(s))
	}
	for _, n := range []int{10, 11} {
		tv, _ := e.srv.dispatch.Ticket(context.Background(), e.keyOf(t, node(n)))
		if sn, _ := dispatch.ParseSnapshot(string(tv.ExternalSnapshot)); sn.State != "open" {
			t.Fatalf("#%d half written: %q", n, sn.State)
		}
	}
	gate.Open()
	gate2.Open()
	e.srv.external.caps = nil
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
		status, data, out := e.call(t, "POST", "/api/dispatch/projects/SYN/sync", map[string]any{"opId": opID()})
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
	// #100's failure is its latest try: the reads go to #101 and #102
	// first, the one tried longest ago first, and #101's rate limit stops
	// them there, the two after it left.
	g.edit(101, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusTooManyRequests })
	g.edit(102, func(i *ghItem) { i.State = "closed" })
	s = e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if s["stopped"] != "rate_limited" || s["left"] != float64(3) || s["refreshed"] != float64(0) || s["failed"] != float64(0) {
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

// A quiet sync (the page's, as it opens) runs when no sync of the project
// began within SyncQuiet on the server's clock, and is skipped otherwise,
// asking nothing; a press always runs.
func TestSyncQuiet(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	var mu sync.Mutex
	now := t0
	e.srv.external.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	lists := func() int { return g.count("api.github.com", itemsRepo+"/issues") }
	if s := e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, ""); s["skipped"] == true || lists() != 1 {
		t.Fatalf("the first quiet sync: %v, %d listings", s, lists())
	}
	advance(SyncQuiet - time.Second)
	if s := e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, ""); s["skipped"] != true || s["repository"] != "octo/app" || lists() != 1 {
		t.Fatalf("a quiet sync within ten minutes: %v, %d listings", s, lists())
	}
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); s["skipped"] == true || lists() != 2 {
		t.Fatalf("a press: %v, %d listings", s, lists())
	}
	advance(SyncQuiet - time.Second)
	if e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, "")["skipped"] != true {
		t.Fatal("the press's start did not count")
	}
	advance(time.Second)
	if s := e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, ""); s["skipped"] == true || lists() != 3 {
		t.Fatalf("a quiet sync ten minutes after: %v, %d listings", s, lists())
	}
	// A quiet one that fails counts too: a refused token is not asked again
	// on every open.
	advance(SyncQuiet)
	g.mu.Lock()
	g.listFail[1] = http.StatusUnauthorized
	g.mu.Unlock()
	e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusUnprocessableEntity, "token_refused")
	if e.syncOf(t, "SYN", map[string]any{"quiet": true}, http.StatusOK, "")["skipped"] != true || lists() != 4 {
		t.Fatalf("a quiet sync after a refusal: %d listings", lists())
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
			_, _, out := e.call(t, "POST", "/api/dispatch/projects/SYN/sync", map[string]any{"opId": opID()})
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
		_, _, out := e.call(t, "POST", "/api/dispatch/projects/SYN/sync", map[string]any{"opId": opID()})
		runs <- out
	}()
	<-gate.Reached()
	go func() {
		_, _, out := e.call(t, "POST", "/api/dispatch/projects/SYN/sync", map[string]any{"opId": joiner})
		joined <- out
	}()
	if !waitFor(testWait, func() bool {
		e.srv.external.sync.mu.Lock()
		defer e.srv.external.sync.mu.Unlock()
		for _, r := range e.srv.external.sync.runs {
			return len(r.ops) == 2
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

// A ticket whose own read keeps failing never holds the others back: the
// reads go to the one tried longest ago first, a failed read a try, so
// the ticket read last time's failures leave goes first the next time.
func TestSyncReadsPassFailures(t *testing.T) {
	nums := make([]int, MaxSyncReads+1)
	for i := range nums {
		nums[i] = 1000 + i
	}
	e, g := projectSyncEnv(t, nums...)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	readable := nums[MaxSyncReads]
	for _, n := range nums[:MaxSyncReads] {
		g.edit(n, func(i *ghItem) { i.State, i.Fail = "closed", http.StatusNotFound })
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
