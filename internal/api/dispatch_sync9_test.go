package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
)

// Round 9's server rulings (Q2 to Q7): the quiet path's replies, the
// replay before the pin, the listing's pages told as each is accepted, an
// archive that retires the runs begun under an older revision, a listing's
// time outside an operation's content, and one token stop per answer.

// A sync's own read whose answer was not read (an Enterprise host's
// redirect, ErrUnsupported) asks syncTokenStop once, and stops on that
// answer: a token saved just after the take it made was refused (the
// refused-credential seam) leaves the sync stopped no_token, never stopped
// with no reason and going on.
func TestATokenStopIsAskedOnce(t *testing.T) {
	e, g, _, _ := closedTen(t)
	o := holdReads(g, 10, 1, map[int]int{1: http.StatusFound})
	var refused atomic.Int32
	e.srv.external.refusedCredential = func(string) {
		if refused.Add(1) == 1 {
			resave(t, e)
		}
	}
	done := pressing(t, e)
	o.reach(t, 1)
	if status, data, _ := e.call(t, "POST", "/api/trackers/github/remove", map[string]any{"host": "github.com"}); status != http.StatusOK {
		t.Fatalf("the removal: %d %s", status, data)
	}
	o.open(1)
	s := <-done
	e.srv.external.refusedCredential = nil
	if s["stopped"] != syncCodeNoToken || counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 1 failed 0" || refused.Load() != 1 {
		t.Fatalf("the sync: %s, stopped %v, %d refused takes", counts(s), s["stopped"], refused.Load())
	}
}

// A press resent after a restart (which forgets its answer) lists again,
// at a later moment: a refresh from that listing is the same operation as
// its first send's (the moment the page was asked is no part of its
// content), answered its receipt, never op_conflict, and counted left, not
// refreshed: the ticket keeps what the first send wrote, no read's error is
// kept, and the next press refreshes it.
func TestARefreshResentFromALaterListingIsItsReplay(t *testing.T) {
	e, g := projectSyncEnv(t, 10)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	key := e.keyOf(t, node(10))
	g.edit(10, func(i *ghItem) { i.Title, i.Updated = "Renamed", t0.Add(time.Hour) })
	op := opID()
	if s := e.syncOf(t, "SYN", map[string]any{"opId": op}, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 1 elsewhere 0 left 0 failed 0" {
		t.Fatalf("the first send: %s", counts(s))
	}
	// The issue changed again: the resend's listing must refresh it.
	g.edit(10, func(i *ghItem) { i.Title, i.Updated = "Renamed again", t0.Add(2*time.Hour) })
	e2 := e.restart()
	useFake(e2.srv, g.f)
	e2.srv.limiter = newRateLimiter(1e6, 1e6)
	if s := e2.syncOf(t, "SYN", map[string]any{"opId": op}, http.StatusOK, ""); counts(s) != "new 0 refreshed 0 unchanged 0 held 1 elsewhere 0 left 1 failed 0" {
		t.Fatalf("the resend after the restart: %s %v", counts(s), s["failures"])
	}
	if tk := ticketOf(t, e2, key); tk.Title != "Renamed" || readError(t, e2, key) != "" {
		t.Fatalf("after the resend: %q, the read's error %q", tk.Title, readError(t, e2, key))
	}
	if s := e2.syncOf(t, "SYN", nil, http.StatusOK, ""); counts(s) != "new 0 refreshed 1 unchanged 0 held 1 elsewhere 0 left 0 failed 0" || ticketOf(t, e2, key).Title != "Renamed again" {
		t.Fatalf("the next press: %s, %q", counts(s), ticketOf(t, e2, key).Title)
	}
}

// pageGate holds a listing's page (pagedListing): reached closes as the
// page's request arrives, and the page is answered once open is closed.
type pageGate struct{ reached, open chan struct{} }

func newPageGate() *pageGate { return &pageGate{make(chan struct{}), make(chan struct{})} }

// pagedListing serves octo/app's listing from the issues each page holds
// (pages[p-1], g's items, as given, an issue on two pages repeated), no
// Link, so that a full page is followed by the next; a page with a gate
// waits for it.
func pagedListing(g *ghItems, pages [][]int, gates map[int]*pageGate) {
	g.f.Handle("GET", "api.github.com", itemsRepo+"/issues", func(w http.ResponseWriter, r *http.Request) {
		p, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if gt := gates[p]; gt != nil {
			close(gt.reached)
			select {
			case <-gt.open:
			case <-r.Context().Done():
				return
			}
		}
		out := []any{}
		if p >= 1 && p <= len(pages) {
			for _, n := range pages[p-1] {
				g.mu.Lock()
				it := *g.items[n]
				g.mu.Unlock()
				out = append(out, g.issueJSON(n, it))
			}
		}
		b, _ := json.Marshal(out)
		_, _ = w.Write(b)
	})
}

// pageEnv is projectSyncEnv with #2000 imported as SYN's ticket and 100
// more open issues (#1000 to #1099) that the sync never imports (no
// writes), the server's clock 11 minutes on so that the ticket's read on
// opening is due; the ticket's key.
func pageEnv(t *testing.T) (*testEnv, *ghItems, string) {
	t.Helper()
	e, g := projectSyncEnv(t, 2000)
	e.syncOf(t, "SYN", nil, http.StatusOK, "")
	for n := 1000; n < 1100; n++ {
		g.set(n, issue(node(n), fmt.Sprintf("Issue %d", n), t0))
	}
	caps := defaultTrackerCaps
	caps.syncWrites = 0
	e.srv.external.caps = &caps
	e.srv.external.now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	return e, g, e.keyOf(t, node(2000))
}

// descendingFrom is hi, then hi-1 down to lo.
func descendingFrom(first, hi, lo int) []int {
	out := []int{first}
	for n := hi; n >= lo; n-- {
		out = append(out, n)
	}
	return out
}

// A listing's page counts as an answer for the issues it holds as it is
// accepted, at that page's number, not once the whole listing returns
// (Q4): an older read of an issue failing not_found while the listing's
// next page is held is superseded by the page before it, and keeps no
// read's error; and a failure begun between two pages that both hold the
// issue (before the second page is asked) is superseded by the second.
func TestAListingsPageAnswersAsItIsAccepted(t *testing.T) {
	quietly := func(t *testing.T, e *testEnv, key string) chan reply {
		return sending(t, e, "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID(), "quiet": true, "images": false})
	}
	t.Run("an older read failing while the next page is held", func(t *testing.T) {
		e, g, key := pageEnv(t)
		second := newPageGate()
		pagedListing(g, [][]int{descendingFrom(2000, 1099, 1001), {1000}}, map[int]*pageGate{2: second})
		release := sync.OnceFunc(func() { close(second.open) })
		defer release()
		o := holdReads(g, 2000, 1, map[int]int{1: http.StatusNotFound})
		read := quietly(t, e, key)
		o.reach(t, 1)
		done := pressing(t, e)
		<-second.reached
		o.open(1)
		if got := <-read; got.status != http.StatusNotFound {
			t.Fatalf("the older read: %d %v", got.status, got.out)
		}
		if words := readError(t, e, key); words != "" {
			t.Fatalf("an older read's not_found kept after a page answered the issue: %q", words)
		}
		release()
		<-done
	})
	t.Run("a failure begun between two pages that both hold the issue", func(t *testing.T) {
		e, g, key := pageEnv(t)
		first := newPageGate()
		pagedListing(g, [][]int{descendingFrom(2000, 1099, 1001), {2000, 1000}}, map[int]*pageGate{1: first})
		release := sync.OnceFunc(func() { close(first.open) })
		defer release()
		o := holdReads(g, 2000, 1, map[int]int{1: http.StatusNotFound})
		done := pressing(t, e)
		<-first.reached
		read := quietly(t, e, key)
		o.reach(t, 1)
		release()
		<-done
		o.open(1)
		if got := <-read; got.status != http.StatusNotFound {
			t.Fatalf("the read begun between the pages: %d %v", got.status, got.out)
		}
		if words := readError(t, e, key); words != "" {
			t.Fatalf("a not_found begun before the second page, which holds the issue too, kept: %q", words)
		}
	})
}

// A press that reads its project archived retires the project's run begun
// under an older revision of it, ended archived, and never one begun
// after the archive's revision (Q5).
func TestAnArchivedReadRetiresOlderRuns(t *testing.T) {
	archive := func(t *testing.T, e *testEnv, how string) {
		t.Helper()
		e.expect(t, "POST", "/api/dispatch/projects/SYN/"+how, map[string]any{"opId": opID()}, http.StatusOK, "")
	}
	t.Run("a run held at its listing, the project archived and unarchived", func(t *testing.T) {
		// Press 1 held at its listing; the project archived; press 2 reads
		// it archived; the project unarchived; press 1's listing answers.
		e, g := projectSyncEnv(t, 10)
		gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
		defer gate.Open()
		first := pressing(t, e)
		<-gate.Reached()
		archive(t, e, "archive")
		status, _, out := e.syncCall(t, "SYN", nil)
		if status != http.StatusConflict || codeOf(out) != "archived" {
			t.Fatalf("the press that read the archive: %d %v", status, out)
		}
		archive(t, e, "unarchive")
		gate.Open()
		if s := <-first; s["stopped"] != syncCodeArchived || counts(s) != "new 0 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
			t.Fatalf("the run begun before the archive: %s, stopped %v", counts(s), s["stopped"])
		}
		if k, err := e.srv.dispatch.LinkedTicket(context.Background(), "github", "github.com", node(10)); err != nil || k != "" {
			t.Fatalf("the run begun before the archive imported #10: %q %v", k, err)
		}
	})
	t.Run("a run begun after the archived read's revision", func(t *testing.T) {
		// Press 2 reads the project archived and is held there; the project
		// is unarchived and press 3 starts its run, held at its listing; then
		// press 2 goes on and answers archived, and press 3's run goes on.
		e, g := projectSyncEnv(t, 10)
		archive(t, e, "archive")
		gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues")
		defer gate.Open()
		var third chan map[string]any
		// The first read alone (press 2's) is held; press 3's goes on.
		var held atomic.Bool
		e.srv.external.syncAt = func(at string) {
			if at == "read" && held.CompareAndSwap(false, true) {
				archive(t, e, "unarchive")
				third = pressing(t, e)
				<-gate.Reached()
			}
		}
		status, _, out := e.syncCall(t, "SYN", nil)
		e.srv.external.syncAt = nil
		if third == nil {
			t.Fatal("no read of the project was held")
		}
		if status != http.StatusConflict || codeOf(out) != "archived" {
			t.Fatalf("the press that read the archive: %d %v", status, out)
		}
		gate.Open()
		if s := <-third; s["stopped"] != nil || counts(s) != "new 1 refreshed 0 unchanged 0 held 0 elsewhere 0 left 0 failed 0" {
			t.Fatalf("the run begun after the unarchive: %s, stopped %v", counts(s), s["stopped"])
		}
	})
}

// replaceKey rekeys QUI to QUX, so that QUI-1 names no ticket, and with
// another, makes a new QUI whose first ticket (an import of #81) takes the
// key QUI-1. It reports a failure with t.Error, so a server's goroutine
// may call it.
func replaceKey(t *testing.T, e *testEnv, g *ghItems, another bool) {
	if status, data, _ := e.call(t, "POST", "/api/dispatch/projects/QUI/rekey", map[string]any{"opId": opID(), "key": "QUX"}); status != http.StatusOK {
		t.Errorf("the rekey: %d %s", status, data)
		return
	}
	if !another {
		return
	}
	g.set(81, issue("I_kwDOitem81", "The new QUI's", t0))
	if status, data, _ := e.call(t, "POST", "/api/dispatch/projects", map[string]any{"opId": opID(), "key": "QUI", "name": "QUI"}); status != http.StatusCreated {
		t.Errorf("the new QUI: %d %s", status, data)
		return
	}
	if status, data, out := e.call(t, "POST", "/api/dispatch/projects/QUI/import", map[string]any{"opId": opID(), "url": "https://github.com/octo/app/issues/81", "images": false}); status != http.StatusCreated || keyIn(out) != "QUI-1" {
		t.Errorf("the new QUI-1: %d %s", status, data)
	}
}

// keyIn is the key of the ticket a reply names, "" for none.
func keyIn(out map[string]any) string {
	tk, _ := out["ticket"].(map[string]any)
	k, _ := tk["key"].(string)
	return k
}

// skipped reports whether a reply is the read on opening's that it read
// nothing and names no ticket and no receipt.
func skipped(got reply) bool {
	return got.status == http.StatusOK && got.out["skipped"] == true && got.out["changed"] == false && got.out["ticket"] == nil && got.out["receipt"] == nil
}

// The read on opening names a ticket only when it is the operation's own
// (Q2): its lock's wait run out while a rekey gave its key to another
// ticket, or left it naming none (the wait driven to its end through the
// lock's seam, the lock held, never a race); its reservation's wait run
// out before any pin; a rekey during its read of GitHub that answered
// not_found, or during a read whose write it then refused; that refusal's
// resend; and its replay once the key names another ticket than the one
// it refreshed. Each answers skipped, with no ticket, receipt, 404 or
// 409. A person's Refresh, a separate operation, keeps its answers: 503
// behind the lock.
func TestTheReadOnOpeningNamesOnlyItsOwnTicket(t *testing.T) {
	quiet := func(t *testing.T, e *testEnv, key, op string) chan reply {
		return sending(t, e, "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": op, "quiet": true, "images": false})
	}
	noWait := func(e *testEnv) {
		caps := defaultTrackerCaps
		caps.busy = 0
		e.srv.external.caps = &caps
	}
	for _, another := range []bool{true, false} {
		name := map[bool]string{true: "given to another ticket", false: "left naming none"}[another]
		t.Run("the lock's wait, the key "+name, func(t *testing.T) {
			e, g, key, id, at := quietEnv(t, 0)
			at(11 * time.Minute)
			release, ok := e.srv.external.lock(context.Background(), "ticket:"+id, 0)
			if !ok {
				t.Fatal("the lock")
			}
			defer release()
			noWait(e)
			// A person's Refresh, its own operation, behind the same lock.
			if status, data, _ := e.call(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID()}); status != http.StatusServiceUnavailable {
				t.Fatalf("a person's Refresh behind the lock: %d %s", status, data)
			}
			var once atomic.Bool
			e.srv.external.waiting = func(k string) {
				if k == "ticket:"+id && once.CompareAndSwap(false, true) {
					replaceKey(t, e, g, another)
				}
			}
			got := <-quiet(t, e, key, opID())
			e.srv.external.waiting = nil
			if !once.Load() || !skipped(got) {
				t.Fatalf("the read on opening: %d %v", got.status, got.out)
			}
		})
	}
	t.Run("a key that names no ticket as it comes", func(t *testing.T) {
		e, g, key, _, at := quietEnv(t, 0)
		at(11 * time.Minute)
		replaceKey(t, e, g, false)
		if got := <-quiet(t, e, key, opID()); !skipped(got) {
			t.Fatalf("the read on opening: %d %v", got.status, got.out)
		}
	})
	t.Run("the reservation's wait, before any pin", func(t *testing.T) {
		e, _, key, _, at := quietEnv(t, 0)
		at(11 * time.Minute)
		op := opID()
		release, ok := e.srv.external.lock(context.Background(), opLockName(dispatch.Op{Actor: adminActor, ID: op}), 0)
		if !ok {
			t.Fatal("the reservation")
		}
		defer release()
		noWait(e)
		if got := <-quiet(t, e, key, op); !skipped(got) {
			t.Fatalf("the read on opening: %d %v", got.status, got.out)
		}
	})
	for _, another := range []bool{true, false} {
		name := map[bool]string{true: "given to another ticket", false: "left naming none"}[another]
		t.Run("a rekey during its read, which GitHub answers not_found, the key "+name, func(t *testing.T) {
			e, g, key, _, at := quietEnv(t, 0)
			at(11 * time.Minute)
			o := holdReads(g, 80, 1, map[int]int{1: http.StatusNotFound})
			read := quiet(t, e, key, opID())
			o.reach(t, 1)
			replaceKey(t, e, g, another)
			o.open(1)
			if got := <-read; !skipped(got) {
				t.Fatalf("the read on opening: %d %v", got.status, got.out)
			}
		})
	}
	t.Run("a rekey during its read, whose write it refuses, and the refusal's resend", func(t *testing.T) {
		e, g, key, _, at := quietEnv(t, 0)
		at(11 * time.Minute)
		g.edit(80, func(i *ghItem) { i.Title, i.Updated = "Renamed", t0.Add(time.Hour) })
		o := holdReads(g, 80, 1, map[int]int{})
		op := opID()
		read := quiet(t, e, key, op)
		o.reach(t, 1)
		replaceKey(t, e, g, true)
		o.open(1)
		if got := <-read; !skipped(got) {
			t.Fatalf("the read on opening: %d %v", got.status, got.out)
		}
		if rc, found, err := e.srv.dispatch.Receipt(t.Context(), adminActor, op); err != nil || !found || rc.Refusal != dispatch.RefusalTicketChanged {
			t.Fatalf("its receipt: %+v %v %v", rc, found, err)
		}
		if got := <-quiet(t, e, key, op); !skipped(got) {
			t.Fatalf("its resend: %d %v", got.status, got.out)
		}
	})
	t.Run("its replay, the key naming another ticket now, and its own", func(t *testing.T) {
		e, g, key, id, at := quietEnv(t, 0)
		at(11 * time.Minute)
		g.edit(80, func(i *ghItem) { i.Title, i.Updated = "Renamed", t0.Add(time.Hour) })
		op := opID()
		if got := <-quiet(t, e, key, op); got.out["changed"] != true || entityOf(t, got.out, "ticket")["id"] != id {
			t.Fatalf("the read on opening: %d %v", got.status, got.out)
		}
		// Its own still: the replay names it, with its receipt.
		if got := <-quiet(t, e, key, op); got.out["changed"] != true || rcOf(got.out)["repeat"] != true || entityOf(t, got.out, "ticket")["id"] != id {
			t.Fatalf("the replay, the key naming its ticket: %d %v", got.status, got.out)
		}
		replaceKey(t, e, g, true)
		if got := <-quiet(t, e, key, op); !skipped(got) {
			t.Fatalf("the replay, the key naming another ticket: %d %v", got.status, got.out)
		}
	})
}

// A resend of a refresh that changed its ticket is answered its receipt
// before its key is resolved and before any lock but its own ticket's
// (Q3): with the lock of the ticket the key names now held, with the
// key's resolution failing, with the key naming no ticket, and with its
// own ticket's lock held past the wait (its receipt all the same, no
// image work). A person's Refresh answers as round 8's does (the ticket
// the key names, or 404 where it names none); an unlink resent while the
// lock of the ticket its key names now is held answers its receipt.
func TestAResendIsAnsweredBeforeItsPin(t *testing.T) {
	// changed refreshes AAA-1 (x's) under a new op, its images left pending.
	changed := func(t *testing.T, e *testEnv, g *ghItems) string {
		t.Helper()
		g.edit(81, func(i *ghItem) { i.Title, i.Updated = "Item 81, renamed", t0.Add(time.Hour) })
		op := opID()
		if out := e.refresh(t, "AAA-1", http.StatusOK, map[string]any{"opId": op, "images": false}); out["changed"] != true {
			t.Fatalf("the first send: %v", out)
		}
		return op
	}
	// pins counts the key's resolutions.
	pins := func(e *testEnv) *atomic.Int32 {
		var n atomic.Int32
		e.srv.external.pinRead = func(key, id string, err error) (string, error) {
			n.Add(1)
			return id, err
		}
		return &n
	}
	noWait := func(e *testEnv) {
		caps := defaultTrackerCaps
		caps.busy = 0
		e.srv.external.caps = &caps
	}
	held := func(t *testing.T, e *testEnv, name string) {
		t.Helper()
		release, ok := e.srv.external.lock(context.Background(), name, 0)
		if !ok {
			t.Fatal("the lock")
		}
		t.Cleanup(release)
	}
	resend := func(t *testing.T, e *testEnv, op string) reply {
		return <-sending(t, e, "/api/dispatch/tickets/AAA-1/external/refresh", map[string]any{"opId": op})
	}
	t.Run("the lock of the ticket its key names now held", func(t *testing.T) {
		e, g, _, y := twoTickets(t)
		op := changed(t, e, g)
		rekeyTwice(t, e)
		held(t, e, "ticket:"+y)
		noWait(e)
		n := pins(e)
		if got := resend(t, e, op); got.status != http.StatusOK || rcOf(got.out)["repeat"] != true || entityOf(t, got.out, "ticket")["id"] != y || n.Load() != 0 {
			t.Fatalf("the resend: %d %v, %d pins", got.status, got.out, n.Load())
		}
	})
	t.Run("the key's resolution failing", func(t *testing.T) {
		e, g, x, _ := twoTickets(t)
		op := changed(t, e, g)
		e.srv.external.pinRead = func(key, id string, err error) (string, error) { return "", errors.New("the store failed") }
		if got := resend(t, e, op); got.status != http.StatusOK || rcOf(got.out)["repeat"] != true || entityOf(t, got.out, "ticket")["id"] != x {
			t.Fatalf("the resend: %d %v", got.status, got.out)
		}
	})
	t.Run("the key naming no ticket", func(t *testing.T) {
		e, g, _, _ := twoTickets(t)
		op := changed(t, e, g)
		e.expect(t, "POST", "/api/dispatch/projects/AAA/rekey", map[string]any{"opId": opID(), "key": "CCC"}, http.StatusOK, "")
		held(t, e, ticketLockName("", "AAA-1"))
		noWait(e)
		n := pins(e)
		// A person's Refresh: round 8's answer, the key naming none (404),
		// with no lock by the key waited for and the key not resolved.
		if got := resend(t, e, op); got.status != http.StatusNotFound || n.Load() != 0 {
			t.Fatalf("the resend: %d %v, %d pins", got.status, got.out, n.Load())
		}
	})
	t.Run("its own ticket's lock held past the wait", func(t *testing.T) {
		e, g, x, _ := twoTickets(t)
		op := changed(t, e, g)
		serveImages(g)
		held(t, e, "ticket:"+x)
		noWait(e)
		downloads := g.count(imageHost, "/1/")
		if got := resend(t, e, op); got.status != http.StatusOK || rcOf(got.out)["repeat"] != true || entityOf(t, got.out, "ticket")["id"] != x || g.count(imageHost, "/1/") != downloads {
			t.Fatalf("the resend: %d %v, %d downloads", got.status, got.out, g.count(imageHost, "/1/")-downloads)
		}
	})
	t.Run("an unlink, the lock of the ticket its key names now held", func(t *testing.T) {
		e, _, x, y := twoTickets(t)
		body := map[string]any{"opId": opID()}
		e.expect(t, "POST", "/api/dispatch/tickets/AAA-1/external/delete", body, http.StatusOK, "")
		rekeyTwice(t, e)
		held(t, e, "ticket:"+y)
		noWait(e)
		n := pins(e)
		got := <-sending(t, e, "/api/dispatch/tickets/AAA-1/external/delete", body)
		if rc := rcOf(got.out); got.status != http.StatusOK || rc["repeat"] != true || rc["status"] != "done" || n.Load() != 0 {
			t.Fatalf("the unlink's resend: %d %v, %d pins", got.status, got.out, n.Load())
		}
		if ticketOf(t, e, "AAA-1").ExternalID == "" || ticketOf(t, e, "CCC-1").ID != x || ticketOf(t, e, "CCC-1").ExternalID != "" {
			t.Fatal("the resend unlinked the ticket its key names now, or linked its own again")
		}
	})
}
