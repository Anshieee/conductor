package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
	"github.com/rocksolidlabs/conductor/internal/tracker"
)

// quietEnv is externalEnv with a project QUI holding the import of issue
// 80, whose two images could not be downloaded (both pending, each noted
// as tried at the import), made with the server's clock moved by start;
// the ticket's key and id, and the func that moves the clock to an
// offset from now.
func quietEnv(t *testing.T, start time.Duration) (e *testEnv, g *ghItems, key, id string, at func(time.Duration)) {
	t.Helper()
	e, g = externalEnv(t)
	var ahead atomic.Int64
	e.srv.external.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	at = func(d time.Duration) { ahead.Store(int64(d)) }
	at(start)
	g.set(80, issue("I_kwDOitem80", "Quiet", t0))
	e.newDispatchProject(t, "QUI", nil)
	out := e.importItem(t, "QUI", "https://github.com/octo/app/issues/80", opID(), http.StatusCreated, nil)
	if ims := imagesOf(t, out); ims[pngID]["pending"] != true || ims[svgID]["pending"] != true || g.count(imageHost, "/1/") != 2 {
		t.Fatalf("the import's images: %v, %d downloads", out["images"], g.count(imageHost, "/1/"))
	}
	tk := entityOf(t, out, "ticket")
	return e, g, tk["key"].(string), tk["id"].(string), at
}

// quiet sends the page's read on opening of key and answers its reply.
func (e *testEnv) quiet(t *testing.T, key string, status int) map[string]any {
	t.Helper()
	return e.refresh(t, key, status, map[string]any{"quiet": true})
}

const item80 = itemsRepo + "/issues/80"

// A quiet refresh reads GitHub only when the ticket is due: its stored
// read at least ten minutes old (by the server's clock), or a pending
// image no download of which started in the last day; and never within
// ten minutes of a quiet read admitted for it. It then tries only the due
// images. Otherwise it answers skipped, the ticket and its images, and
// asks GitHub nothing. A person's Refresh reads at once and tries every
// pending image.
func TestQuietRefreshReadsOnlyWhenDue(t *testing.T) {
	// The import's downloads a day and more ago; its read now.
	e, g, key, _, at := quietEnv(t, -25*time.Hour)
	at(0)
	reads, downloads := g.count("api.github.com", item80), g.count(imageHost, "/1/")
	out := e.quiet(t, key, http.StatusOK)
	if out["skipped"] == true || g.count("api.github.com", item80) == reads || g.count(imageHost, "/1/") != downloads+2 {
		t.Fatalf("images due: %v, %d reads, %d downloads", out, g.count("api.github.com", item80)-reads, g.count(imageHost, "/1/")-downloads)
	}
	// Admitted now: the second tab reads nothing, and gets the ticket.
	reads, downloads = g.count("api.github.com", item80), g.count(imageHost, "/1/")
	out = e.quiet(t, key, http.StatusOK)
	if out["skipped"] != true || out["changed"] != false || entityOf(t, out, "ticket")["key"] != key || len(imagesOf(t, out)) != 2 ||
		g.count("api.github.com", item80) != reads || g.count(imageHost, "/1/") != downloads {
		t.Fatalf("a second open: %v", out)
	}
	// Eleven minutes on: the read is due, the images (tried eleven minutes
	// ago) are not.
	at(11 * time.Minute)
	out = e.quiet(t, key, http.StatusOK)
	if out["skipped"] == true || g.count("api.github.com", item80) != reads+1 || g.count(imageHost, "/1/") != downloads {
		t.Fatalf("a stale read: %v, %d reads, %d downloads", out, g.count("api.github.com", item80)-reads, g.count(imageHost, "/1/")-downloads)
	}
	reads = g.count("api.github.com", item80)
	if out = e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item80) != reads {
		t.Fatalf("a fresh read: %v", out)
	}
	// A person's Refresh reads at once and tries every pending image.
	e.refresh(t, key, http.StatusOK, nil)
	if g.count("api.github.com", item80) == reads || g.count(imageHost, "/1/") != downloads+2 {
		t.Fatalf("a Refresh: %d reads, %d downloads", g.count("api.github.com", item80)-reads, g.count(imageHost, "/1/")-downloads)
	}
}

// A quiet read that fails at GitHub (its words kept as the read's) or
// that the store refuses (an older answer than the one kept) is admitted
// all the same: opened again, it reads nothing.
func TestQuietRefreshFailedOpenedTwice(t *testing.T) {
	for _, c := range []struct {
		name   string
		edit   func(*ghItem)
		status int
	}{
		{"failed", func(i *ghItem) { i.Fail = http.StatusInternalServerError }, http.StatusBadGateway},
		{"refused", func(i *ghItem) { i.Title, i.Updated = "Older", t0.Add(-time.Hour) }, http.StatusConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, g, key, _, at := quietEnv(t, 0)
			g.edit(80, c.edit)
			at(11 * time.Minute)
			reads := g.count("api.github.com", item80)
			e.quiet(t, key, c.status)
			if g.count("api.github.com", item80) == reads {
				t.Fatal("not read")
			}
			reads = g.count("api.github.com", item80)
			if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item80) != reads {
				t.Fatalf("opened again: %v", out)
			}
		})
	}
}

// A quiet refresh waits for the ticket's lock, which is taken by the
// ticket's id: held past the wait (another read of the ticket), it
// answers skipped with the ticket, GitHub not asked, where a person's
// Refresh is tracker_busy; a server that stops during the wait answers
// tracker_busy.
func TestQuietRefreshBehindTheLock(t *testing.T) {
	e, g, key, id, at := quietEnv(t, 0)
	at(11 * time.Minute)
	release, ok := e.srv.external.lock(context.Background(), "ticket:"+id, 0)
	if !ok {
		t.Fatal("the lock")
	}
	defer release()
	caps := defaultTrackerCaps
	caps.busy = 50 * time.Millisecond
	e.srv.external.caps = &caps
	reads := g.count("api.github.com", item80)
	if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || entityOf(t, out, "ticket")["key"] != key || g.count("api.github.com", item80) != reads {
		t.Fatalf("behind the lock: %v", out)
	}
	e.refresh(t, key, http.StatusServiceUnavailable, nil)

	caps.busy = time.Hour
	waits := heldWaits(e)
	done := make(chan int, 1)
	go func() {
		status, _, _ := e.call(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID(), "quiet": true})
		done <- status
	}()
	waitLock(t, waits, "ticket:"+id)
	e.srv.external.end()
	if status := <-done; status != http.StatusServiceUnavailable {
		t.Fatalf("a stop during the wait: %d", status)
	}
}

// A quiet refresh is its own operation: its op id sent again as a
// person's Refresh is op_conflict, and the same quiet send again answers
// its receipt.
func TestQuietRefreshFingerprint(t *testing.T) {
	e, g, key, _, at := quietEnv(t, 0)
	at(11 * time.Minute)
	g.edit(80, func(i *ghItem) { i.Title, i.Updated = "Quiet, renamed", t0.Add(time.Hour) })
	op := opID()
	out := e.refresh(t, key, http.StatusOK, map[string]any{"opId": op, "quiet": true})
	if out["changed"] != true {
		t.Fatalf("the quiet read: %v", out)
	}
	rc := out["receipt"].(map[string]any)
	if again := e.refresh(t, key, http.StatusOK, map[string]any{"opId": op, "quiet": true}); again["receipt"].(map[string]any)["opId"] != rc["opId"] {
		t.Fatalf("the resend: %v", again)
	}
	status, _, refused := e.call(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": op})
	rcv, _ := refused["receipt"].(map[string]any)
	if status != http.StatusConflict || rcv["refusal"] != dispatch.RefusalOpConflict {
		t.Fatalf("a Refresh under the quiet read's op id: %d %v", status, refused)
	}
}

// A pending image a read GitHub answered with a body no longer names is
// noted as tried, as a download is: a quiet read due by its images alone
// then reads nothing; a read that failed notes nothing.
func TestQuietRefreshNotesAnImageGone(t *testing.T) {
	e, g, key, id, at := quietEnv(t, -25*time.Hour)
	at(0)
	ctx := context.Background()
	tv, _ := e.srv.dispatch.Ticket(ctx, key)
	op := dispatch.Op{Actor: "admin", ID: opID()}
	// One more read, which GitHub fails.
	g.edit(80, func(i *ghItem) { i.Fail = http.StatusBadGateway })
	e.srv.completeImages(ctx, e.srv.dispatch, passOf(op, tv, false), imageOpts{})
	g.edit(80, func(i *ghItem) { i.Fail = 0 })
	if !e.srv.external.quiet.imageDue(id, tv.ExternalID, svgID, e.srv.syncNow()) {
		t.Fatal("an image noted by a read that failed")
	}
	// A read that names none of them.
	p := passOf(op, tv, false)
	p.images = []tracker.ImageRef{}
	e.srv.completeImages(ctx, e.srv.dispatch, p, imageOpts{})
	for _, im := range []string{pngID, svgID} {
		if e.srv.external.quiet.imageDue(id, tv.ExternalID, im, e.srv.syncNow()) {
			t.Fatalf("%s, which the read no longer names, is due", im)
		}
	}
	reads := g.count("api.github.com", item80)
	if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item80) != reads {
		t.Fatalf("opened: %v", out)
	}
}

// Two tabs that open a due ticket at once read it once: the first holds
// the ticket's lock through its read, held at the fake; the second waits
// for the lock, then finds a quiet read admitted and answers skipped with
// the ticket as the first left it.
func TestQuietRefreshTwoTabsAtOnce(t *testing.T) {
	e, g, key, id, at := quietEnv(t, 0)
	at(11 * time.Minute)
	g.edit(80, func(i *ghItem) { i.Title, i.Updated = "Quiet, renamed", t0.Add(time.Hour) })
	waits := heldWaits(e)
	reads := g.count("api.github.com", item80)
	gate := g.f.Hold("GET", "api.github.com", item80)
	first, second := make(chan map[string]any, 1), make(chan map[string]any, 1)
	quietly := func(to chan<- map[string]any) {
		_, _, out := e.call(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": opID(), "quiet": true})
		to <- out
	}
	go quietly(first)
	<-gate.Reached()
	go quietly(second)
	waitLock(t, waits, "ticket:"+id)
	gate.Open()
	a, b := <-first, <-second
	if a["changed"] != true || b["skipped"] != true || entityOf(t, b, "ticket")["title"] != "Quiet, renamed" || g.count("api.github.com", item80) != reads+1 {
		t.Fatalf("the first %v, the second %v, %d reads", a, b, g.count("api.github.com", item80)-reads)
	}
}

// The stored time a quiet refresh judges by is the failed read's when the
// ticket's read row has one, else the read's, and a time ahead of the
// server's clock counts as due: a Refresh that failed eleven minutes after
// a read leaves the ticket not due, though its read is eleven minutes old.
func TestQuietRefreshStoredTime(t *testing.T) {
	e, g, key, _, at := quietEnv(t, 0)
	// The server's clock an hour behind the import's read: due.
	at(-time.Hour)
	reads := g.count("api.github.com", item80)
	if out := e.quiet(t, key, http.StatusOK); out["skipped"] == true || g.count("api.github.com", item80) != reads+1 {
		t.Fatalf("a read ahead of the clock: %v", out)
	}
	// The store's clock is the server's from here: the read just made is
	// an hour back, and a Refresh that fails eleven minutes on keeps its
	// failure's time beside it.
	e.srv.dispatch.SetClockForTest(e.srv.syncNow)
	at(11 * time.Minute)
	g.edit(80, func(i *ghItem) { i.Fail = http.StatusInternalServerError })
	e.refresh(t, key, http.StatusBadGateway, map[string]any{"images": false})
	g.edit(80, func(i *ghItem) { i.Fail = 0 })
	reads = g.count("api.github.com", item80)
	if out := e.quiet(t, key, http.StatusOK); out["skipped"] != true || g.count("api.github.com", item80) != reads {
		t.Fatalf("a failure just kept, its read an hour old: %v", out)
	}
	at(22 * time.Minute)
	if out := e.quiet(t, key, http.StatusOK); out["skipped"] == true || g.count("api.github.com", item80) != reads+1 {
		t.Fatalf("a failure eleven minutes old: %v", out)
	}
}

// A ticket's lock is its id's, and the read on opening is pinned to the
// ticket its key named as it came: one that waited on that lock while the
// project was rekeyed and its key given to a new project whose first
// ticket has that key now answers skipped, unrecorded and naming no
// ticket, and reads neither ticket's issue.
func TestQuietRefreshRekeyedDuringItsWait(t *testing.T) {
	e, g, key, id, at := quietEnv(t, 0)
	at(11 * time.Minute)
	g.set(81, issue("I_kwDOitem81", "The new QUI's", t0))
	waits := heldWaits(e)
	release, ok := e.srv.external.lock(context.Background(), "ticket:"+id, 0)
	if !ok {
		t.Fatal("the lock")
	}
	op := opID()
	done := make(chan reply, 1)
	go func() {
		status, _, out := e.call(t, "POST", "/api/dispatch/tickets/"+key+"/external/refresh", map[string]any{"opId": op, "quiet": true})
		done <- reply{status, out}
	}()
	waitLock(t, waits, "ticket:"+id)
	e.expect(t, "POST", "/api/dispatch/projects/QUI/rekey", map[string]any{"opId": opID(), "key": "QUX"}, http.StatusOK, "")
	e.newDispatchProject(t, "QUI", nil)
	tk := entityOf(t, e.importItem(t, "QUI", "https://github.com/octo/app/issues/81", opID(), http.StatusCreated, map[string]any{"images": false}), "ticket")
	if tk["key"] != key {
		t.Fatalf("the new ticket's key %v", tk["key"])
	}
	reads := g.count("api.github.com", itemsRepo+"/issues/80") + g.count("api.github.com", itemsRepo+"/issues/81")
	release()
	got := <-done
	if got.status != http.StatusOK || got.out["skipped"] != true || got.out["ticket"] != nil || got.out["receipt"] != nil {
		t.Fatalf("the read after the wait: %d %v", got.status, got.out)
	}
	if n := g.count("api.github.com", itemsRepo+"/issues/80") + g.count("api.github.com", itemsRepo+"/issues/81"); n != reads {
		t.Fatalf("GitHub read %d times", n-reads)
	}
	if _, found, err := e.srv.dispatch.Receipt(t.Context(), adminActor, op); err != nil || found {
		t.Fatalf("a receipt kept: %v %v", found, err)
	}
}
