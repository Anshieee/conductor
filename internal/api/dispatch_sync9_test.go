package api

import (
	"net/http"
	"sync/atomic"
	"testing"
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
