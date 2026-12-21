package api

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
)

// twoTickets is externalEnv with two projects, AAA and BBB, each with the
// ticket of an issue (octo/app#81, #82) whose two images could not be
// downloaded (pending): their ids.
func twoTickets(t *testing.T) (e *testEnv, g *ghItems, x, y string) {
	t.Helper()
	e, g = externalEnv(t)
	for _, n := range []int{81, 82} {
		g.set(n, issue(fmt.Sprintf("I_kwDOitem%d", n), fmt.Sprintf("Item %d", n), t0))
	}
	e.newDispatchProject(t, "AAA", nil)
	e.newDispatchProject(t, "BBB", nil)
	x = entityOf(t, e.importItem(t, "AAA", "https://github.com/octo/app/issues/81", opID(), http.StatusCreated, nil), "ticket")["id"].(string)
	y = entityOf(t, e.importItem(t, "BBB", "https://github.com/octo/app/issues/82", opID(), http.StatusCreated, nil), "ticket")["id"].(string)
	return e, g, x, y
}

// serveImages serves the images issue() names.
func serveImages(g *ghItems) {
	g.image("/1/a.png", []byte(pngBytes))
	g.image("/1/b.svg", []byte(svgBytes))
}

// rekeyTwice gives AAA's key to BBB (AAA becomes CCC, then BBB becomes
// AAA): AAA-1 names BBB's ticket from then on, CCC-1 AAA's. It reports a
// failure with t.Error, so a server's goroutine may call it.
func rekeyTwice(t *testing.T, e *testEnv) {
	for _, r := range [][2]string{{"AAA", "CCC"}, {"BBB", "AAA"}} {
		if status, data, _ := e.call(t, "POST", "/api/dispatch/projects/"+r[0]+"/rekey", map[string]any{"opId": opID(), "key": r[1]}); status != http.StatusOK {
			t.Errorf("the rekey of %s: %d %s", r[0], status, data)
		}
	}
}

// ticketOf is the ticket the key names now.
func ticketOf(t *testing.T, e *testEnv, key string) dispatch.TicketView {
	t.Helper()
	tv, err := e.srv.dispatch.Ticket(context.Background(), key)
	if err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	return tv
}

// pendingOf is how many images of the key's ticket are pending, and how
// many attachments it has.
func pendingOf(t *testing.T, e *testEnv, key string) (pending, attached int) {
	t.Helper()
	tv := ticketOf(t, e, key)
	for _, im := range manifestOf(tv.Ticket) {
		if im.Pending {
			pending++
		}
	}
	return pending, len(tv.Attachments)
}

// A replayed refresh completes images only for the ticket its operation
// refreshed (the first row of its changes, by the ticket's id), while the
// key names it still and it was not linked since; after two rekeys gave
// its key to another ticket, a resend reads and writes nothing of either;
// a receipt pruned does no image work; a key that names no ticket now
// downloads nothing (docs/plans/tracker-linking.md, "Sync", rule 16).
func TestARefreshReplayActsOnlyOnItsTicket(t *testing.T) {
	// first refreshes AAA-1 with a change, its images left pending
	// (images false), under op, and then serves the images.
	first := func(t *testing.T, e *testEnv, g *ghItems) string {
		t.Helper()
		g.edit(81, func(i *ghItem) { i.Title, i.Updated = "Item 81, renamed", t0.Add(time.Hour) })
		op := opID()
		if out := e.refresh(t, "AAA-1", http.StatusOK, map[string]any{"opId": op, "images": false}); out["changed"] != true {
			t.Fatalf("the first send: %v", out)
		}
		serveImages(g)
		return op
	}
	t.Run("its own ticket", func(t *testing.T) {
		e, g, _, _ := twoTickets(t)
		op := first(t, e, g)
		downloads := g.count(imageHost, "/1/")
		if out := e.refresh(t, "AAA-1", http.StatusOK, map[string]any{"opId": op}); rcOf(out)["repeat"] != true {
			t.Fatalf("the resend: %v", out)
		}
		// The PNG attached, the SVG's skip recorded (a type the store does
		// not take).
		if p, a := pendingOf(t, e, "AAA-1"); p != 0 || a != 1 || g.count(imageHost, "/1/") != downloads+2 {
			t.Fatalf("the resend's images: %d pending, %d attached, %d downloads", p, a, g.count(imageHost, "/1/")-downloads)
		}
	})
	t.Run("two rekeys reuse its key", func(t *testing.T) {
		e, g, x, y := twoTickets(t)
		op := first(t, e, g)
		rekeyTwice(t, e)
		downloads, reads := g.count(imageHost, "/1/"), g.count("api.github.com", itemsRepo+"/issues/82")
		out := e.refresh(t, "AAA-1", http.StatusOK, map[string]any{"opId": op})
		if rcOf(out)["repeat"] != true || entityOf(t, out, "ticket")["id"] != y {
			t.Fatalf("the resend: %v", out)
		}
		if g.count(imageHost, "/1/") != downloads || g.count("api.github.com", itemsRepo+"/issues/82") != reads {
			t.Fatalf("the resend asked GitHub: %d downloads, %d reads", g.count(imageHost, "/1/")-downloads, g.count("api.github.com", itemsRepo+"/issues/82")-reads)
		}
		for key, id := range map[string]string{"AAA-1": y, "CCC-1": x} {
			if p, a := pendingOf(t, e, key); p != 2 || a != 0 || ticketOf(t, e, key).ID != id {
				t.Fatalf("%s after the resend: %d pending, %d attached", key, p, a)
			}
		}
	})
	t.Run("its receipt pruned", func(t *testing.T) {
		e, g, _, _ := twoTickets(t)
		op := first(t, e, g)
		raw := openRaw(t, filepath.Join(e.srv.dispatch.Dir(), dispatch.File))
		if _, err := raw.Exec("DELETE FROM ops"); err != nil {
			t.Fatal(err)
		}
		downloads := g.count(imageHost, "/1/")
		if out := e.refresh(t, "AAA-1", http.StatusOK, map[string]any{"opId": op}); rcOf(out)["repeat"] != true {
			t.Fatalf("the resend: %v", out)
		}
		if p, _ := pendingOf(t, e, "AAA-1"); p != 2 || g.count(imageHost, "/1/") != downloads {
			t.Fatalf("a pruned receipt's resend: %d pending, %d downloads", p, g.count(imageHost, "/1/")-downloads)
		}
	})
	t.Run("a key that names no ticket", func(t *testing.T) {
		e, g, _, _ := twoTickets(t)
		op := first(t, e, g)
		e.expect(t, "POST", "/api/dispatch/projects/AAA/rekey", map[string]any{"opId": opID(), "key": "CCC"}, http.StatusOK, "")
		downloads := g.count(imageHost, "/1/")
		e.refresh(t, "AAA-1", http.StatusNotFound, map[string]any{"opId": op})
		if p, _ := pendingOf(t, e, "CCC-1"); p != 2 || g.count(imageHost, "/1/") != downloads {
			t.Fatalf("a resend under a key that names no ticket: %d pending, %d downloads", p, g.count(imageHost, "/1/")-downloads)
		}
	})
}

// An import's resend is answered with the ticket it made, under its key
// now, and completes images only while its receipt's key names that
// ticket: after two rekeys gave the key to another, it reads and writes
// nothing of either.
func TestAnImportReplayActsOnlyOnItsTicket(t *testing.T) {
	e, g := externalEnv(t)
	for _, n := range []int{81, 82} {
		g.set(n, issue(fmt.Sprintf("I_kwDOitem%d", n), fmt.Sprintf("Item %d", n), t0))
	}
	e.newDispatchProject(t, "AAA", nil)
	e.newDispatchProject(t, "BBB", nil)
	// BBB's ticket first: linked before the import, so that nothing but
	// the binding (LinkedSince asked of it says no) keeps the resend off it.
	y := entityOf(t, e.importItem(t, "BBB", "https://github.com/octo/app/issues/82", opID(), http.StatusCreated, nil), "ticket")["id"].(string)
	op := opID()
	x := entityOf(t, e.importItem(t, "AAA", "https://github.com/octo/app/issues/81", op, http.StatusCreated, nil), "ticket")["id"].(string)
	serveImages(g)
	rekeyTwice(t, e)
	downloads, reads := g.count(imageHost, "/1/"), g.count("api.github.com", itemsRepo+"/issues/82")+g.count("api.github.com", itemsRepo+"/issues/81")
	out := e.importItem(t, "AAA", "https://github.com/octo/app/issues/81", op, http.StatusOK, nil)
	if tk := entityOf(t, out, "ticket"); tk["id"] != x || tk["key"] != "CCC-1" || rcOf(out)["repeat"] != true {
		t.Fatalf("the resend's answer: %v", out)
	}
	if g.count(imageHost, "/1/") != downloads || g.count("api.github.com", itemsRepo+"/issues/82")+g.count("api.github.com", itemsRepo+"/issues/81") != reads {
		t.Fatalf("the resend asked GitHub: %d downloads", g.count(imageHost, "/1/")-downloads)
	}
	for key, id := range map[string]string{"AAA-1": y, "CCC-1": x} {
		if p, a := pendingOf(t, e, key); p != 2 || a != 0 || ticketOf(t, e, key).ID != id {
			t.Fatalf("%s after the resend: %d pending, %d attached", key, p, a)
		}
	}
}

// A rekey between an image's download and its import gives the ticket's
// key to another: the import is refused (ticket_changed), nothing is
// written to either ticket, and the pass stops, its next image never
// downloaded.
func TestARekeyBetweenADownloadAndItsImport(t *testing.T) {
	e, g, x, y := twoTickets(t)
	serveImages(g)
	var once sync.Once
	e.srv.external.beforeImport = func(string) { once.Do(func() { rekeyTwice(t, e) }) }
	downloads := g.count(imageHost, "/1/")
	op := opID()
	e.refresh(t, "AAA-1", http.StatusOK, map[string]any{"opId": op})
	e.srv.external.beforeImport = nil
	if n := g.count(imageHost, "/1/") - downloads; n != 1 {
		t.Fatalf("%d downloads: the pass went on past the refusal", n)
	}
	for key, id := range map[string]string{"AAA-1": y, "CCC-1": x} {
		if p, a := pendingOf(t, e, key); p != 2 || a != 0 || ticketOf(t, e, key).ID != id {
			t.Fatalf("%s: %d pending, %d attached", key, p, a)
		}
	}
	// The key given back to the ticket and the same refresh sent again (it
	// changed nothing, so kept no receipt: a new read): the first image's
	// refusal is its import's receipt, a repeat, skipped; the pass goes on
	// to the next.
	for _, r := range [][2]string{{"AAA", "DDD"}, {"CCC", "AAA"}} {
		e.expect(t, "POST", "/api/dispatch/projects/"+r[0]+"/rekey", map[string]any{"opId": opID(), "key": r[1]}, http.StatusOK, "")
	}
	out := e.refresh(t, "AAA-1", http.StatusOK, map[string]any{"opId": op})
	ims := imagesOf(t, out)
	if ticketOf(t, e, "AAA-1").ID != x || ims[pngID]["pending"] != true || ims[svgID]["skipped"] == nil {
		t.Fatalf("the resend after the key came back: %v", ims)
	}
}

// Every write made under a ticket's lock is for the ticket locked: a key a
// rekey gave to another ticket after the lock is answered as a lock not
// taken where the request reads the ticket (a refresh, an authority move:
// tracker_busy; the read on opening: nothing read), and refused by the
// store inside the write where the rekey lands later (an unlink, a link:
// ticket_changed), nothing written to either ticket. A rekey during the
// lock's wait is followed: the request locks the ticket the key names
// then, and reads it.
func TestTheLockedTicketIsTheOneWritten(t *testing.T) {
	// rekeyAt rekeys once, as the lock of the ticket with the id is taken.
	rekeyAt := func(t *testing.T, e *testEnv, id string) {
		var once sync.Once
		e.srv.external.locked = func(name string) {
			if name == "ticket:"+id {
				once.Do(func() { rekeyTwice(t, e) })
			}
		}
		t.Cleanup(func() { e.srv.external.locked = nil })
	}
	reads := func(g *ghItems) int {
		return g.count("api.github.com", itemsRepo+"/issues/81") + g.count("api.github.com", itemsRepo+"/issues/82")
	}
	for _, c := range []struct {
		name, path string
		body       map[string]any
		status     int
		code       string
	}{
		{"a refresh", "/external/refresh", map[string]any{}, http.StatusServiceUnavailable, "tracker_busy"},
		{"the read on opening", "/external/refresh", map[string]any{"quiet": true}, http.StatusOK, ""},
		{"an authority move", "/external/authority", map[string]any{"field": "title", "owner": "github"}, http.StatusServiceUnavailable, "tracker_busy"},
		{"an unlink", "/external/delete", map[string]any{}, http.StatusConflict, dispatch.RefusalTicketChanged},
	} {
		t.Run(c.name+", rekeyed after its lock", func(t *testing.T) {
			e, g, x, y := twoTickets(t)
			// Eleven minutes on, by the server's clock: the read on opening
			// finds either ticket due, so what keeps it from reading is the
			// lock's check alone.
			e.srv.external.now = func() time.Time { return time.Now().Add(11 * time.Minute) }
			rekeyAt(t, e, x)
			before := reads(g)
			body := map[string]any{"opId": opID()}
			for k, v := range c.body {
				body[k] = v
			}
			status, data, out := e.call(t, "POST", "/api/dispatch/tickets/AAA-1"+c.path, body)
			code, _ := errorCode(out).(string)
			if rc, _ := out["receipt"].(map[string]any); rc != nil && code == "" {
				code, _ = rc["refusal"].(string)
			}
			if status != c.status || code != c.code || c.code == "" && out["skipped"] != true {
				t.Fatalf("%d %s", status, data)
			}
			if reads(g) != before {
				t.Fatalf("GitHub read %d times", reads(g)-before)
			}
			for key, id := range map[string]string{"AAA-1": y, "CCC-1": x} {
				if tv := ticketOf(t, e, key); tv.ID != id || tv.ExternalID == "" {
					t.Fatalf("%s: %+v", key, tv.Ticket)
				}
			}
		})
	}
	t.Run("a link, rekeyed before its write", func(t *testing.T) {
		e, g, x, y := twoTickets(t)
		e.expect(t, "POST", "/api/dispatch/tickets/AAA-1/external/delete", map[string]any{"opId": opID()}, http.StatusOK, "")
		gate := g.f.Hold("GET", "api.github.com", itemsRepo+"/issues/81")
		defer gate.Open()
		done := make(chan map[string]any, 1)
		go func() {
			_, _, out := e.call(t, "POST", "/api/dispatch/tickets/AAA-1/external", map[string]any{"opId": opID(), "url": "https://github.com/octo/app/issues/81"})
			done <- out
		}()
		select {
		case <-gate.Reached():
		case out := <-done:
			t.Fatalf("the link ended before its read: %v", out)
		}
		rekeyTwice(t, e)
		gate.Open()
		out := <-done
		if rcOf(out)["refusal"] != dispatch.RefusalTicketChanged {
			t.Fatalf("the link: %v", out)
		}
		if tv := ticketOf(t, e, "CCC-1"); tv.ID != x || tv.ExternalID != "" {
			t.Fatalf("the unlinked ticket: %+v", tv.Ticket)
		}
		if tv := ticketOf(t, e, "AAA-1"); tv.ID != y || tv.ExternalID != dispatch.ExternalIdentity("github", "github.com", "I_kwDOitem82") {
			t.Fatalf("the other ticket: %+v", tv.Ticket)
		}
	})
	t.Run("a refresh, rekeyed during its wait", func(t *testing.T) {
		e, g, x, y := twoTickets(t)
		waits := heldWaits(e)
		release, ok := e.srv.external.lock(context.Background(), "ticket:"+x, 0)
		if !ok {
			t.Fatal("the lock")
		}
		var locked []string
		var mu sync.Mutex
		e.srv.external.locked = func(name string) { mu.Lock(); locked = append(locked, name); mu.Unlock() }
		before81, before82 := g.count("api.github.com", itemsRepo+"/issues/81"), g.count("api.github.com", itemsRepo+"/issues/82")
		type reply struct {
			status int
			out    map[string]any
		}
		done := make(chan reply, 1)
		// No t.Fatal off the test's goroutine: the answer is judged below.
		go func() {
			status, _, out := e.call(t, "POST", "/api/dispatch/tickets/AAA-1/external/refresh", map[string]any{"opId": opID()})
			done <- reply{status, out}
		}()
		waitLock(t, waits, "ticket:"+x)
		rekeyTwice(t, e)
		release()
		got := <-done
		e.srv.external.locked = nil
		out := got.out
		if got.status != http.StatusOK {
			t.Fatalf("the refresh after the wait: %d %v", got.status, out)
		}
		if entityOf(t, out, "ticket")["id"] != y || g.count("api.github.com", itemsRepo+"/issues/81") != before81 || g.count("api.github.com", itemsRepo+"/issues/82") == before82 {
			t.Fatalf("the refresh after the wait: %v", out)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(locked) != 1 || locked[0] != "ticket:"+y {
			t.Fatalf("the locks it held as it read: %v", locked)
		}
	})
}

// A prepare to the linked issue is pinned to the ticket its first
// judgement read: a rekey during its wait that gives its key to another
// linked ticket is refused (409 ticket_changed, kept under its
// operation: a resend gets the same refusal), never followed; and the
// store refuses the pin inside the write when the rekey lands after the
// lock, before the target is resolved.
func TestAPrepareIsPinnedToItsTicket(t *testing.T) {
	// pinEnv is pubEnv with a second project, QQQ, whose ticket is linked
	// to another issue a prepare may target.
	pinEnv := func(t *testing.T) (*testEnv, *pubGH, string) {
		e, p := pubEnv(t)
		p.g.set(13, ghItem{Node: "I_kwDOpub13", Title: "Another", Body: "It breaks too.", Updated: t0, Labels: []string{}})
		p.node("I_kwDOpub13", "Issue", "octo/app", 13, 4000001)
		e.newDispatchProject(t, "QQQ", nil)
		e.importItem(t, "QQQ", "https://github.com/octo/app/issues/13", opID(), http.StatusCreated, map[string]any{"images": false})
		return e, p, ticketOf(t, e, "PUB-1").ID
	}
	// swap gives PUB's key to QQQ: PUB-1 names QQQ's ticket from then on.
	swap := func(t *testing.T, e *testEnv) {
		for _, r := range [][2]string{{"PUB", "PUX"}, {"QQQ", "PUB"}} {
			if status, data, _ := e.call(t, "POST", "/api/dispatch/projects/"+r[0]+"/rekey", map[string]any{"opId": opID(), "key": r[1]}); status != http.StatusOK {
				t.Errorf("the rekey of %s: %d %s", r[0], status, data)
			}
		}
	}
	none := func(t *testing.T, e *testEnv) {
		t.Helper()
		for _, key := range []string{"PUB-1", "PUX-1"} {
			if page, _, err := e.srv.dispatch.Publications(t.Context(), key, "", false); err != nil || len(page) != 0 {
				t.Fatalf("%s's publications: %v %v", key, page, err)
			}
		}
	}
	t.Run("rekeyed during its wait", func(t *testing.T) {
		e, _, x := pinEnv(t)
		waits := heldWaits(e)
		release, ok := e.srv.external.lock(context.Background(), "ticket:"+x, 0)
		if !ok {
			t.Fatal("the lock")
		}
		body := map[string]any{"opId": opID(), "target": "linked", "body": "Fixed in v2."}
		reply := preparing(t, e, body)
		waitLock(t, waits, "ticket:"+x)
		swap(t, e)
		release()
		got := <-reply
		rc, _ := got.out["receipt"].(map[string]any)
		if got.status != http.StatusConflict || rc["refusal"] != dispatch.RefusalTicketChanged {
			t.Fatalf("the prepare after the wait: %d %v", got.status, got.out)
		}
		none(t, e)
		// Its reply lost: the resend gets the same refusal, kept under its
		// operation.
		status, _, out := e.call(t, "POST", "/api/dispatch/tickets/PUB-1/publications", body)
		if again, _ := out["receipt"].(map[string]any); status != http.StatusConflict || again["refusal"] != dispatch.RefusalTicketChanged || again["repeat"] != true {
			t.Fatalf("the resend: %d %v", status, out)
		}
		none(t, e)
	})
	t.Run("rekeyed before its target is resolved", func(t *testing.T) {
		e, _, _ := pinEnv(t)
		var once sync.Once
		e.srv.external.publishStep = func(_ context.Context, at, _ string) {
			if at == "resolving" {
				once.Do(func() { swap(t, e) })
			}
		}
		defer func() { e.srv.external.publishStep = nil }()
		out := e.prepare(t, "PUB-1", nil, http.StatusConflict, "")
		if rcOf(out)["refusal"] != dispatch.RefusalTicketChanged {
			t.Fatalf("the prepare: %v", out)
		}
		none(t, e)
	})
}
