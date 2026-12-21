package api

import (
	"net/http"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
)

// Rule 17 as round 8 narrowed it: the server's own token lock holds a
// change's write, its raise and its forgetting together; one credential
// serves one read; a sync takes afresh for each read and stops when none
// is left; a download is admitted under the generation its read took.

// A token's change raises the host's generation and forgets its notes
// inside the server's token lock, which every take of a credential needs:
// no take falls between the change and its forgetting.
func TestATokensChangeForgetsUnderTheTokenLock(t *testing.T) {
	e, _ := externalEnv(t)
	var seen []string
	var mu sync.Mutex
	e.srv.external.forgetting = func(host string) {
		held := !e.srv.external.tokens.TryLock()
		if !held {
			e.srv.external.tokens.Unlock()
		}
		mu.Lock()
		seen = append(seen, map[bool]string{true: "held", false: "free"}[held])
		mu.Unlock()
	}
	resave(t, e)
	if status, data, _ := e.call(t, "POST", "/api/trackers/github/remove", map[string]any{"host": "github.com"}); status != http.StatusOK {
		t.Fatalf("the removal: %d %s", status, data)
	}
	if status, data, _ := e.call(t, "POST", "/api/trackers/github/remove", map[string]any{"host": "github.com"}); status != http.StatusOK {
		t.Fatalf("the removal of nothing: %d %s", status, data)
	}
	e.srv.external.forgetting = nil
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 3 {
		t.Fatalf("forgot %d times", len(seen))
	}
	for i, s := range seen {
		if s != "held" {
			t.Fatalf("change %d forgot with the token lock %s", i+1, s)
		}
	}
}

// A download is admitted under the generation its read took: a save
// between the read's check of its images and the download's admission
// starts no download.
func TestADownloadAfterASaveIsNotStarted(t *testing.T) {
	e, g := externalEnv(t)
	g.set(50, issue("I_kwDOitem50", "Fifty", t0))
	e.newDispatchProject(t, "ADM", nil)
	key := entityOf(t, e.importItem(t, "ADM", "https://github.com/octo/app/issues/50", opID(), http.StatusCreated, nil), "ticket")["key"].(string)
	serveImages(g)
	var once sync.Once
	e.srv.external.admitting = func(string) { once.Do(func() { resave(t, e) }) }
	downloads := g.count(imageHost, "/1/")
	e.refresh(t, key, http.StatusOK, nil)
	e.srv.external.admitting = nil
	if n := g.count(imageHost, "/1/") - downloads; n != 0 {
		t.Fatalf("%d downloads started after the save", n)
	}
	// The next refresh, under the new token, downloads them.
	e.refresh(t, key, http.StatusOK, nil)
	if g.count(imageHost, "/1/") == downloads {
		t.Fatal("no download after the save")
	}
}

// A sync takes a credential afresh for each read: a token removed while
// its listing is held stops the sync no_token at its next read, the
// counts kept and nothing counted failed; a token file the server can no
// longer use stops it credentials_unusable; an answer Conductor does not
// read (a redirect) to a read whose token was removed meanwhile is
// checked against the credential once more, and stops no_token.
func TestATokenGoneDuringASyncStopsIt(t *testing.T) {
	remove := func(t *testing.T, e *testEnv) {
		if status, data, _ := e.call(t, "POST", "/api/trackers/github/remove", map[string]any{"host": "github.com"}); status != http.StatusOK {
			t.Errorf("the removal: %d %s", status, data)
		}
	}
	t.Run("an own read", func(t *testing.T) {
		e, g, project, identity := closedTen(t)
		key := e.keyOf(t, node(10))
		s := heldSync(t, e, g, nil, func() { remove(t, e) })
		if s["stopped"] != syncCodeNoToken || counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed 0" {
			t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
		}
		if readError(t, e, key) != "" || e.srv.external.sync.waits(project, identity, e.srv.syncNow()) {
			t.Fatalf("a read's failure kept: %q", readError(t, e, key))
		}
	})
	t.Run("a lookup", func(t *testing.T) {
		e, g := projectSyncEnv(t, 10)
		heldTicket(t, e, "octo/old-app", 11)
		s := heldSync(t, e, g, nil, func() { remove(t, e) })
		if s["stopped"] != syncCodeNoToken || s["failed"] != float64(0) {
			t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
		}
	})
	t.Run("a token file the server cannot use", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("file modes")
		}
		e, g, _, _ := closedTen(t)
		s := heldSync(t, e, g, nil, func() {
			if err := os.Chmod(e.credentialsFile(), 0o644); err != nil {
				t.Error(err)
			}
		})
		_ = os.Chmod(e.credentialsFile(), 0o600)
		if s["stopped"] != syncCodeCredentialsUnusable || counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed 0" {
			t.Fatalf("the sync: %s, stopped %v", counts(s), s["stopped"])
		}
	})
	t.Run("an answer not read, the token removed meanwhile", func(t *testing.T) {
		e, g, _, _ := closedTen(t)
		o := holdReads(g, 10, 1, map[int]int{1: http.StatusFound})
		done := pressing(t, e)
		o.reach(t, 1)
		remove(t, e)
		o.open(1)
		if s := <-done; s["stopped"] != syncCodeNoToken || counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed 0" {
			t.Fatalf("the sync: %s, stopped %v, %v", counts(s), s["stopped"], s["failures"])
		}
	})
}

// A read that took its credential before a save writes what it read (the
// ticket's refresh commits) but keeps no note: a press's own read whose
// credential was taken just before the save, answered not_found, keeps
// no wait and no read's error, counted failed once.
func TestAReadBeforeASaveWritesButNotes(t *testing.T) {
	t.Run("a success", func(t *testing.T) {
		e, g, _, _ := closedTen(t)
		key := e.keyOf(t, node(10))
		g.edit(10, func(i *ghItem) { i.Title, i.Updated = "Edited", t0.Add(2*time.Hour) })
		var once sync.Once
		e.srv.external.tookCredential = func(string) { once.Do(func() { resave(t, e) }) }
		e.refresh(t, key, http.StatusOK, map[string]any{"images": false})
		e.srv.external.tookCredential = nil
		if tk := ticketOf(t, e, key); tk.Title != "Edited" {
			t.Fatalf("the refresh read before the save wrote nothing: %q", tk.Title)
		}
	})
	t.Run("a not_found", func(t *testing.T) {
		e, g, project, identity := closedTen(t)
		key := e.keyOf(t, node(10))
		holdReads(g, 10, 0, map[int]int{0: http.StatusNotFound})
		var takes atomic.Int32
		// The press's own take first, then the own read's.
		e.srv.external.tookCredential = func(string) {
			if takes.Add(1) == 2 {
				resave(t, e)
			}
		}
		s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
		e.srv.external.tookCredential = nil
		if counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" || takes.Load() != 2 {
			t.Fatalf("the press: %s, %d takes", counts(s), takes.Load())
		}
		if e.srv.external.sync.waits(project, identity, e.srv.syncNow()) || readError(t, e, key) != "" {
			t.Fatalf("a note kept from a read before the save: a wait %v, the error %q", e.srv.external.sync.waits(project, identity, e.srv.syncNow()), readError(t, e, key))
		}
	})
}

// A read of an issue answered successfully ends its not_found waits in
// every project, a preview's too: the project's next press reads it.
func TestASuccessAnywhereEndsTheWait(t *testing.T) {
	e, g, project, identity := closedTen(t)
	holdReads(g, 10, 0, map[int]int{0: http.StatusNotFound})
	if s := e.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 1" {
		t.Fatalf("the 404: %s", counts(s))
	}
	if !e.srv.external.sync.waits(project, identity, e.srv.syncNow()) {
		t.Fatal("no wait")
	}
	holdReads(g, 10, 0, map[int]int{0: 0})
	e.expect(t, "POST", "/api/dispatch/external/preview", map[string]any{"url": "octo/app#10"}, http.StatusOK, "")
	if e.srv.external.sync.waits(project, identity, e.srv.syncNow()) {
		t.Fatal("a preview's success left the wait")
	}
	reads := g.count("api.github.com", itemsRepo+"/issues/10")
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	if g.count("api.github.com", itemsRepo+"/issues/10") != reads+1 {
		t.Fatal("the next press did not read the issue")
	}
}

// An archive's retirement stands: a press that finds its project archived
// while a run under an older token is held retires that run archived,
// never project_changed; a retirement after an archive's leaves it
// archived; and a run that met its project archived itself ends archived,
// whatever retirement came after.
func TestAnArchiveRetiresArchived(t *testing.T) {
	t.Run("a press", func(t *testing.T) {
		e, g := projectSyncEnv(t, 10)
		gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
		defer gate.Open()
		first := pressing(t, e)
		<-gate.Reached()
		resave(t, e)
		var once sync.Once
		e.srv.external.tookCredential = func(string) {
			once.Do(func() {
				e.expect(t, "POST", "/api/dispatch/projects/SYN/archive", map[string]any{"opId": opID()}, http.StatusOK, "")
			})
		}
		status, _, out := e.syncCall(t, "SYN", nil)
		e.srv.external.tookCredential = nil
		if s := <-first; s["stopped"] != syncCodeArchived {
			t.Fatalf("the run under the old token: %v", s["stopped"])
		}
		if status != http.StatusConflict || codeOf(out) != "archived" {
			t.Fatalf("the press: %d %v", status, out)
		}
	})
	t.Run("the run's own state", func(t *testing.T) {
		var x syncState
		r := &syncRun{done: make(chan struct{}), cancel: func() {}}
		x.retire(r, syncCodeArchived)
		x.retire(r, syncCodePressed)
		x.end(r)
		if r.res.Stopped != syncCodeArchived {
			t.Fatalf("a retirement after the archive's: %q", r.res.Stopped)
		}
		r = &syncRun{done: make(chan struct{}), cancel: func() {}}
		r.res.Stopped = syncCodeArchived
		x.retire(r, syncCodePressed)
		x.end(r)
		if r.res.Stopped != syncCodeArchived {
			t.Fatalf("a run that met the archive, retired after: %q", r.res.Stopped)
		}
	})
}

// A refresh from the listing writes nothing over a read of the ticket
// newer than the moment its page was requested: the listing read, then a
// save, the repository renamed (GitHub keeps the issue's time) and a
// person's Refresh under the new name; the listing's write, resumed,
// leaves the newer name and snapshot.
func TestAListingLeavesANewerRead(t *testing.T) {
	e, g, _, _ := closedTen(t)
	key := e.keyOf(t, node(10))
	g.edit(10, func(i *ghItem) { i.State, i.Title, i.Updated = "open", "Edited", t0.Add(time.Hour) })
	var once sync.Once
	e.srv.external.syncPhase = func(_, _ func()) {
		once.Do(func() {
			resave(t, e)
			g.edit(10, func(i *ghItem) { i.Space = "octo/moved" })
			if status, data, _ := e.call(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID(), "images": false}); status != http.StatusOK {
				t.Errorf("the refresh: %d %s", status, data)
			}
		})
	}
	s := e.syncOf(t, "SYN", nil, http.StatusOK, "")
	e.srv.external.syncPhase = nil
	tk := ticketOf(t, e, key)
	if sn, _ := dispatch.ParseSnapshot(string(tk.ExternalSnapshot)); sn.Space != "octo/moved" {
		t.Fatalf("the listing wrote over the newer read: %q, %s", sn.Space, counts(s))
	}
	if counts(s) != "new 0 refreshed 0 unchanged 1 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the sync: %s", counts(s))
	}
}

// A use with no credential (a take refused) is never current, even on a
// host whose token was never changed (its generation the zero one).
func TestAUseWithNoCredentialIsNeverCurrent(t *testing.T) {
	e, _ := externalEnv(t)
	if e.srv.current(ghUse{host: "never-saved.example.com"})() {
		t.Fatal("a use with no credential is current")
	}
}
