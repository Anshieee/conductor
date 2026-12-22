package api

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"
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
