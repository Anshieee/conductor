package api

import (
	"context"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
)

// The notes a server keeps from GitHub's answers are kept only under the
// token generation their request took (dispatch_gens.go), and a not_found
// counts only when no success of the issue was answered after its read
// was sent (syncState.answered, keepGone); docs/plans/tracker-linking.md,
// "Sync", rules 17 and 18.

// orderedReads holds the reads of octo/app#n one by one, in the order they
// arrive: the i-th (from 1) waits at its own gate until the test opens it,
// then is answered with status[i], or as the fake serves the item when
// that is 0; a read past the last gate is answered at once, as status[0]
// says (0: as the fake serves it).
type orderedReads struct {
	mu      sync.Mutex
	arrived int
	reached []chan struct{}
	gates   []chan struct{}
}

func holdReads(g *ghItems, n, gates int, status map[int]int) *orderedReads {
	o := &orderedReads{}
	for range gates {
		o.reached, o.gates = append(o.reached, make(chan struct{})), append(o.gates, make(chan struct{}))
	}
	g.f.Handle("GET", "api.github.com", itemsRepo+"/issues/"+strconv.Itoa(n), func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.arrived++
		i := o.arrived
		o.mu.Unlock()
		code := status[0]
		if i <= gates {
			close(o.reached[i-1])
			select {
			case <-o.gates[i-1]:
			case <-r.Context().Done():
				return
			}
			code = status[i]
		}
		if code != 0 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		g.serve(w, r, n, false)
	})
	return o
}

// reach waits until the i-th read has arrived, testWait bounding a hang.
func (o *orderedReads) reach(t *testing.T, i int) {
	t.Helper()
	select {
	case <-o.reached[i-1]:
	case <-time.After(testWait):
		t.Fatalf("read %d never arrived", i)
	}
}

func (o *orderedReads) open(i int) { close(o.gates[i-1]) }

// resave saves the token again (an unchanged save: a new reason to ask),
// raising the host's generation; t.Error on a failure, so a server's
// goroutine may call it.
func resave(t *testing.T, e *testEnv) {
	if status, data, _ := e.saveToken(t, "", plantedToken); status != http.StatusOK {
		t.Errorf("the save: %d %s", status, data)
	}
}

// pressing posts a press of SYN and gives the channel its sync arrives on.
func pressing(t *testing.T, e *testEnv) chan map[string]any {
	done := make(chan map[string]any, 1)
	body := e.syncBody(t, "SYN", nil)
	go func() {
		_, _, out := e.call(t, "POST", "/api/dispatch/projects/SYN/sync", body)
		s, _ := out["sync"].(map[string]any)
		done <- s
	}()
	return done
}

// closedTen is projectSyncEnv with #10 imported and closed since, so that a
// press reads its ticket by itself (an own read).
func closedTen(t *testing.T) (*testEnv, *ghItems, string, string) {
	t.Helper()
	e, g := projectSyncEnv(t, 10)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	g.edit(10, func(i *ghItem) { i.State = "closed" })
	pv, _ := e.srv.dispatch.Project(context.Background(), "SYN")
	return e, g, pv.Project.ID, dispatch.ExternalIdentity("github", "github.com", node(10))
}

// readError is the failure the store keeps as the key's ticket's last read.
func readError(t *testing.T, e *testEnv, key string) string {
	t.Helper()
	if er := ticketOf(t, e, key).ExternalRead; er != nil {
		return er.Error
	}
	return ""
}

// A lookup or an own read held across a token's save answers after it:
// what it said is the press's alone (the line), and no note outlives it:
// no verdict for the name, no not_found wait, no name marked another
// repository's, no read's error kept; the next press asks again.
func TestANoteUnderAReplacedTokenIsNotKept(t *testing.T) {
	t.Run("a lookup answering 404", func(t *testing.T) {
		e, g := projectSyncEnv(t, 10)
		heldTicket(t, e, "octo/old-app", 11)
		g.f.Reply("GET", "api.github.com", "/repos/octo/old-app", http.StatusNotFound, map[string]any{"message": "Not Found"})
		gate := g.f.Hold("GET", "api.github.com", "/repos/octo/old-app")
		defer gate.Open()
		done := pressing(t, e)
		<-gate.Reached()
		resave(t, e)
		gate.Open()
		<-done
		pv, _ := e.srv.dispatch.Project(context.Background(), "SYN")
		if n := e.srv.external.sync.formerNames("github.com", pv.Project.ID, "4000001", []string{"octo/old-app"}, e.srv.syncNow()); n[0].verdict != syncNameUnknown {
			t.Fatalf("a verdict kept from an answer under the old token: %+v", n)
		}
		lookups := g.count("api.github.com", "/repos/octo/old-app")
		e.syncOf(t, "SYN", nil, http.StatusOK, "")
		if g.count("api.github.com", "/repos/octo/old-app") != lookups+1 {
			t.Fatal("the next press did not ask the name again")
		}
	})
	t.Run("an own read answering not_found", func(t *testing.T) {
		e, g, project, identity := closedTen(t)
		key := e.keyOf(t, node(10))
		o := holdReads(g, 10, 1, map[int]int{0: http.StatusNotFound, 1: http.StatusNotFound})
		done := pressing(t, e)
		o.reach(t, 1)
		resave(t, e)
		o.open(1)
		// The press failed to read it: counted once in its line.
		if s := <-done; counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" {
			t.Fatalf("the press: %s", counts(s))
		}
		if e.srv.external.sync.waits(project, identity, e.srv.syncNow()) || readError(t, e, key) != "" {
			t.Fatalf("kept from an answer under the old token: a wait %v, the error %q", e.srv.external.sync.waits(project, identity, e.srv.syncNow()), readError(t, e, key))
		}
		// The next press reads it again, under the new token: kept now.
		if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" || !e.srv.external.sync.waits(project, identity, e.srv.syncNow()) {
			t.Fatalf("the next press: %s", counts(s))
		}
	})
	t.Run("an own read whose name answers another repository", func(t *testing.T) {
		e, g := renamedEnv(t)
		heldTicket(t, e, "octo/old-app", 11)
		pv, _ := e.srv.dispatch.Project(context.Background(), "SYN")
		yes := func() bool { return true }
		e.srv.external.sync.noteName("github.com", pv.Project.ID, "4000001", "octo/old-app", syncNameOurs, e.srv.syncNow(), yes)
		g.f.Reply("GET", "api.github.com", "/repos/octo/old-app", http.StatusOK, map[string]any{"id": 4000002, "full_name": "octo/old-app"})
		gate := g.f.Hold("GET", "api.github.com", "/repos/octo/old-app")
		defer gate.Open()
		var once sync.Once
		// The save lands as the first own read's lookup is held; the
		// verdict "ours" it forgets is put back, so the press reads.
		done := pressing(t, e)
		<-gate.Reached()
		once.Do(func() {
			resave(t, e)
			e.srv.external.sync.noteName("github.com", pv.Project.ID, "4000001", "octo/old-app", syncNameOurs, e.srv.syncNow(), yes)
		})
		gate.Open()
		<-done
		if n := e.srv.external.sync.formerNames("github.com", pv.Project.ID, "4000001", []string{"octo/old-app"}, e.srv.syncNow()); n[0].verdict == syncNameForeign {
			t.Fatalf("a name marked another repository's from an answer under the old token: %+v", n)
		}
	})
}

// The quiet refresh's notes follow the generation too: a read held across
// a save that names none of the pending images notes none of them, and
// starts no download; a removal during a pass of several images starts no
// download after it; a save between the read's credential and its
// admission admits nothing, and nothing is read.
func TestTheImageNotesFollowTheToken(t *testing.T) {
	t.Run("a held read that names no image", func(t *testing.T) {
		e, g, key, id, at := quietEnv(t, -25*time.Hour)
		at(0)
		identity := ticketOf(t, e, key).ExternalID
		gate := g.f.Hold("GET", "api.github.com", item80)
		defer gate.Open()
		done := make(chan int, 1)
		// No t.Fatal off the test's goroutine: the status is judged below.
		go func() {
			status, _, _ := e.call(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID(), "quiet": true})
			done <- status
		}()
		<-gate.Reached()
		g.edit(80, func(i *ghItem) { i.Images, i.Updated = nil, t0.Add(time.Hour) })
		resave(t, e)
		downloads := g.count(imageHost, "/1/")
		gate.Open()
		if status := <-done; status != http.StatusOK {
			t.Fatalf("the quiet refresh: %d", status)
		}
		for _, im := range []string{pngID, svgID} {
			if !e.srv.external.quiet.imageDue(id, identity, im, e.srv.syncNow()) {
				t.Fatalf("%s noted from a read under the old token", im)
			}
		}
		if g.count(imageHost, "/1/") != downloads {
			t.Fatal("a download under the old token")
		}
	})
	t.Run("a removal during a pass", func(t *testing.T) {
		e, g := externalEnv(t)
		g.set(50, issue("I_kwDOitem50", "Fifty", t0))
		e.newDispatchProject(t, "REM", nil)
		key := entityOf(t, e.importItem(t, "REM", "https://github.com/octo/app/issues/50", opID(), http.StatusCreated, nil), "ticket")["key"].(string)
		serveImages(g)
		var once sync.Once
		e.srv.external.beforeImport = func(string) {
			once.Do(func() {
				if status, data, _ := e.call(t, "POST", "/api/trackers/github/remove", map[string]any{"host": "github.com"}); status != http.StatusOK {
					t.Errorf("the removal: %d %s", status, data)
				}
			})
		}
		downloads := g.count(imageHost, "/1/")
		e.refresh(t, key, http.StatusOK, nil)
		e.srv.external.beforeImport = nil
		if n := g.count(imageHost, "/1/") - downloads; n != 1 {
			t.Fatalf("%d downloads: one started after the removal", n)
		}
	})
	t.Run("a save between the credential and the admission", func(t *testing.T) {
		e, g, key, _, at := quietEnv(t, 0)
		at(11 * time.Minute)
		var once sync.Once
		e.srv.external.tookCredential = func(string) { once.Do(func() { resave(t, e) }) }
		reads := g.count("api.github.com", item80)
		out := e.quiet(t, key, http.StatusOK)
		e.srv.external.tookCredential = nil
		if out["skipped"] != true || g.count("api.github.com", item80) != reads {
			t.Fatalf("a read admitted under the old token: %v", out)
		}
		if out := e.quiet(t, key, http.StatusOK); out["skipped"] == true || g.count("api.github.com", item80) == reads {
			t.Fatalf("the next open: %v", out)
		}
	})
}

// After a save, a ticket whose stored read is a failure is read at its
// next quiet open, once, whatever its times say; one read successfully,
// or imported after the save, is not read again for it.
func TestAFailedTicketIsReadOnceAfterASave(t *testing.T) {
	t.Run("a failed read", func(t *testing.T) {
		e, g, key, _, at := quietEnv(t, 0)
		at(11 * time.Minute)
		g.edit(80, func(i *ghItem) { i.Fail = http.StatusBadGateway })
		reads := g.count("api.github.com", item80)
		e.quiet(t, key, http.StatusBadGateway)
		if g.count("api.github.com", item80) != reads+1 || readError(t, e, key) == "" {
			t.Fatal("the failed read")
		}
		if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item80) != reads+1 {
			t.Fatalf("a second tab: %v", out)
		}
		resave(t, e)
		e.quiet(t, key, http.StatusBadGateway)
		if g.count("api.github.com", item80) != reads+2 {
			t.Fatal("not read after the save")
		}
		if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item80) != reads+2 {
			t.Fatalf("read twice after one save: %v", out)
		}
	})
	t.Run("a failed read of a ticket with no image", func(t *testing.T) {
		// No pending image to make it due, and its failure fresh: what reads
		// it after the save is the save alone.
		e, g := externalEnv(t)
		it := issue("I_kwDOitem90", "No image", t0)
		it.Images = nil
		g.set(90, it)
		e.newDispatchProject(t, "QUJ", nil)
		key := entityOf(t, e.importItem(t, "QUJ", "https://github.com/octo/app/issues/90", opID(), http.StatusCreated, nil), "ticket")["key"].(string)
		const item90 = itemsRepo + "/issues/90"
		var ahead atomic.Int64
		e.srv.external.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		ahead.Store(int64(11 * time.Minute))
		g.edit(90, func(i *ghItem) { i.Fail = http.StatusBadGateway })
		reads := g.count("api.github.com", item90)
		e.quiet(t, key, http.StatusBadGateway)
		ahead.Store(0)
		if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item90) != reads+1 {
			t.Fatalf("a second tab: %v", out)
		}
		resave(t, e)
		e.quiet(t, key, http.StatusBadGateway)
		if g.count("api.github.com", item90) != reads+2 {
			t.Fatal("not read after the save")
		}
		if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item90) != reads+2 {
			t.Fatalf("read twice after one save: %v", out)
		}
	})
	t.Run("a token file edited by hand", func(t *testing.T) {
		// The Limit (rule 17): a token put in the file by hand, not through a
		// save, is used from the next credential taken, and raises nothing:
		// the notes made under the old token stay until a save here.
		e, g, key, _, at := quietEnv(t, 0)
		at(11 * time.Minute)
		g.edit(80, func(i *ghItem) { i.Fail = http.StatusBadGateway })
		reads := g.count("api.github.com", item80)
		e.quiet(t, key, http.StatusBadGateway)
		if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item80) != reads+1 {
			t.Fatalf("a second tab: %v", out)
		}
		host := "github.com"
		gen := e.srv.external.gens.of(host)
		f, err := e.srv.trackers.read()
		if err != nil {
			t.Fatal(err)
		}
		f.GitHub[0].keptSecret = kept(plantedToken + "x")
		if err := writeTrackerFile(e.srv.trackers, f); err != nil {
			t.Fatal(err)
		}
		// A person's Refresh reads with the new token, and raises nothing.
		e.call(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID()})
		if e.srv.external.gens.of(host) != gen || g.count("api.github.com", item80) != reads+2 {
			t.Fatalf("the hand edit raised the generation (%d, was %d), or the Refresh read nothing", e.srv.external.gens.of(host), gen)
		}
		if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true {
			t.Fatalf("an open after the hand edit read again: %v", out)
		}
		// A save in Settings clears the notes: the failed ticket is due at
		// its next open, once.
		resave(t, e)
		e.quiet(t, key, http.StatusBadGateway)
		if g.count("api.github.com", item80) != reads+3 {
			t.Fatal("not read after the save")
		}
		if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true {
			t.Fatalf("read twice after one save: %v", out)
		}
	})
	t.Run("imported after a save", func(t *testing.T) {
		e, g := externalEnv(t)
		resave(t, e)
		g.set(80, issue("I_kwDOitem80", "Quiet", t0))
		e.newDispatchProject(t, "QUI", nil)
		key := entityOf(t, e.importItem(t, "QUI", "https://github.com/octo/app/issues/80", opID(), http.StatusCreated, nil), "ticket")["key"].(string)
		reads := g.count("api.github.com", item80)
		if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item80) != reads {
			t.Fatalf("opened after the import: %v", out)
		}
	})
}

// A press that finds its project's sync begun under an older token (a save
// since) retires it, stopped "pressed", and runs its own: its own answer,
// never a 503.
func TestAPressAfterASaveRunsItsOwn(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
	defer gate.Open()
	first := pressing(t, e)
	<-gate.Reached()
	resave(t, e)
	second := make(chan int, 1)
	var out map[string]any
	go func() {
		var status int
		status, _, out = e.syncCall(t, "SYN", nil)
		second <- status
	}()
	if s := <-first; s["stopped"] != syncCodePressed {
		t.Fatalf("the run under the old token: %v", s)
	}
	gate.Open()
	if status := <-second; status != http.StatusOK {
		t.Fatalf("the press after the save: %d %v", status, out)
	}
	if s := entityOf(t, out, "sync"); s["stopped"] != nil || counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the press after the save: %v", s)
	}
}

// Two tickets of one issue whose own read is held across a save and
// answers not_found: the press counts it once and reads the second
// ticket's issue no more; nothing is kept.
func TestTwoTicketsOfOneIssueAcrossASave(t *testing.T) {
	e, g, project, identity := closedTen(t)
	second := heldTicket(t, e, "octo/app", 12)
	raw := openRaw(t, filepath.Join(e.srv.dispatch.Dir(), dispatch.File))
	if _, err := raw.Exec(`UPDATE tickets SET external_id = (SELECT external_id FROM tickets WHERE key = ?), external_snapshot = (SELECT external_snapshot FROM tickets WHERE key = ?) WHERE key = ?`,
		e.keyOf(t, node(10)), e.keyOf(t, node(10)), second); err != nil {
		t.Fatal(err)
	}
	o := holdReads(g, 10, 1, map[int]int{0: http.StatusNotFound, 1: http.StatusNotFound})
	done := pressing(t, e)
	o.reach(t, 1)
	resave(t, e)
	o.open(1)
	if s := <-done; counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" {
		t.Fatalf("the press: %s %v", counts(s), s["failures"])
	}
	if n := g.count("api.github.com", itemsRepo+"/issues/10"); n != 1 {
		t.Fatalf("the issue read %d times in the press", n)
	}
	if e.srv.external.sync.waits(project, identity, e.srv.syncNow()) {
		t.Fatal("a wait kept")
	}
}

// A not_found counts unless a success of the issue begun after its read
// was answered (rule 18: the reads' order is the order they began, never
// the order their answers come in, and no clock decides it): a success
// that began first is no evidence against it, whether it is answered while
// the failing read is held or before that read was sent (the failure
// counts and waits). A success under a token replaced since supersedes
// nothing and ends no wait.
func TestANotFoundAfterASuccess(t *testing.T) {
	importTen := func(t *testing.T, e *testEnv) map[string]any {
		_, _, out := e.call(t, "POST", "/api/dispatch/projects/SYN/import", map[string]any{"opId": opID(), "url": "https://github.com/octo/app/issues/10"})
		return out
	}
	t.Run("begun first, answered after the failing read was sent", func(t *testing.T) {
		e, g, project, identity := closedTen(t)
		key := e.keyOf(t, node(10))
		o := holdReads(g, 10, 2, map[int]int{2: http.StatusNotFound})
		imported := make(chan map[string]any, 1)
		go func() { imported <- importTen(t, e) }()
		o.reach(t, 1)
		done := pressing(t, e)
		o.reach(t, 2)
		o.open(1)
		<-imported
		o.open(2)
		if s := <-done; counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" {
			t.Fatalf("the press: %s %v", counts(s), s["failures"])
		}
		if !e.srv.external.sync.waits(project, identity, e.srv.syncNow()) || readError(t, e, key) == "" {
			t.Fatalf("a not_found begun after the success kept nothing: a wait %v, the error %q", e.srv.external.sync.waits(project, identity, e.srv.syncNow()), readError(t, e, key))
		}
	})
	t.Run("answered before the failing read was sent", func(t *testing.T) {
		e, g, project, identity := closedTen(t)
		key := e.keyOf(t, node(10))
		holdReads(g, 10, 0, map[int]int{0: 0})
		importTen(t, e)
		holdReads(g, 10, 0, map[int]int{0: http.StatusNotFound})
		if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" {
			t.Fatalf("the press: %s", counts(s))
		}
		if !e.srv.external.sync.waits(project, identity, e.srv.syncNow()) || readError(t, e, key) == "" {
			t.Fatal("the not_found kept nothing")
		}
	})
	t.Run("an old success after a new failure", func(t *testing.T) {
		e, g, project, identity := closedTen(t)
		o := holdReads(g, 10, 1, map[int]int{0: http.StatusNotFound})
		imported := make(chan map[string]any, 1)
		go func() { imported <- importTen(t, e) }()
		o.reach(t, 1)
		resave(t, e)
		if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" {
			t.Fatalf("the press: %s", counts(s))
		}
		o.open(1)
		<-imported
		if !e.srv.external.sync.waits(project, identity, e.srv.syncNow()) {
			t.Fatal("a success under the old token ended the new failure's wait")
		}
	})
}

// An own read whose name answers another repository marks the name the
// request asked GitHub about, never the one the press planned: a Refresh
// that followed a rename between the press's plan and its read moved the
// ticket's snapshot to the new name.
func TestTheForeignMarkNamesTheNameAsked(t *testing.T) {
	e, g, _, _ := closedTen(t)
	key := e.keyOf(t, node(10))
	g.f.Reply("GET", "api.github.com", "/repos/octo/moved", http.StatusOK, map[string]any{"id": 4000002, "full_name": "octo/moved"})
	var once sync.Once
	e.srv.external.syncPhase = func(_, _ func()) {
		once.Do(func() {
			g.edit(10, func(i *ghItem) { i.Space, i.Updated = "octo/moved", t0.Add(time.Hour) })
			if status, data, _ := e.call(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID(), "images": false}); status != http.StatusOK {
				t.Errorf("the refresh: %d %s", status, data)
			}
		})
	}
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	e.srv.external.syncPhase = nil
	if sn, _ := dispatch.ParseSnapshot(string(ticketOf(t, e, key).ExternalSnapshot)); sn.Space != "octo/moved" {
		t.Fatalf("the refresh did not follow the rename: %q", sn.Space)
	}
	pv, _ := e.srv.dispatch.Project(context.Background(), "SYN")
	n := e.srv.external.sync.formerNames("github.com", pv.Project.ID, "4000001", []string{"octo/app", "octo/moved"}, e.srv.syncNow())
	if n[0].verdict != syncNameUnknown || n[1].verdict != syncNameForeign {
		t.Fatalf("the marks: %+v", n)
	}
}

// The not_found wait is decided after the record commits, under the sync
// state's lock, and again by what holds then: a save landing between the
// commit and that decision (the store tells its OnRead listeners there)
// keeps no wait, the read counted failed once (stale); a success answered
// there keeps none either, counted nowhere (superseded).
func TestTheWaitIsDecidedAfterTheCommit(t *testing.T) {
	for _, c := range []struct {
		name, line string
		between    func(t *testing.T, e *testEnv, identity string)
	}{
		{"a save", "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1", func(t *testing.T, e *testEnv, _ string) { resave(t, e) }},
		{"a success", "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0", func(_ *testing.T, e *testEnv, identity string) {
			// A success whose read began after the failing one: a higher
			// number in the reads' order.
			e.srv.external.sync.answered(identity, e.srv.external.sync.readNumber(), func() bool { return true })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, g, project, identity := closedTen(t)
			holdReads(g, 10, 0, map[int]int{0: http.StatusNotFound})
			var once sync.Once
			var armed atomic.Bool
			e.srv.dispatch.OnRead(func(dispatch.ReadNotice) {
				if armed.Load() {
					once.Do(func() { c.between(t, e, identity) })
				}
			})
			armed.Store(true)
			s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
			armed.Store(false)
			if counts(s) != c.line {
				t.Fatalf("the press: %s %v", counts(s), s["failures"])
			}
			if e.srv.external.sync.waits(project, identity, e.srv.syncNow()) {
				t.Fatal("a wait kept")
			}
		})
	}
}
