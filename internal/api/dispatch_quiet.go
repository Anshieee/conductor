package api

import (
	"sync"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
)

// The page's read on opening a linked ticket is a quiet refresh
// (docs/plans/tracker-linking.md, "Sync", rule 15): the server decides,
// under the ticket's lock, whether it reads GitHub, from the ticket's
// stored read times and two notes it keeps in memory; the page keeps no
// note and judges nothing by its own clock.

// The quiet refresh's ages: a read stored more than quietReadAge ago is
// due again, and so is a ticket a quiet read was admitted for more than
// quietReadAge ago; a pending image is due when no download of it started
// within quietImageAge.
const (
	quietReadAge  = SyncQuiet
	quietImageAge = 24 * time.Hour
	// maxQuietNotes bounds each kind of note, the oldest let go first.
	maxQuietNotes = 10_000
)

// quietState is the server's notes for the quiet refresh, under one lock,
// on the server's monotonic clock: when a quiet read of each ticket's
// linked issue was last admitted (by the ticket's id and the issue's
// identity), and when a download of each of its images last started (by
// the ticket's id, the identity and the image's id). A restart forgets
// them; so does a note let go past maxQuietNotes.
type quietState struct {
	mu        sync.Mutex
	admitted  map[string]time.Time
	downloads map[string]time.Time
}

func quietTicketKey(ticketID, identity string) string { return ticketID + "\x00" + identity }

func quietImageKey(ticketID, identity, image string) string {
	return ticketID + "\x00" + identity + "\x00" + image
}

// keepNote keeps at as key's note in m, letting the oldest go past
// maxQuietNotes.
func keepNote(m map[string]time.Time, key string, at time.Time) {
	m[key] = at
	for len(m) > maxQuietNotes {
		oldest := ""
		for k, v := range m {
			if oldest == "" || v.Before(m[oldest]) {
				oldest = k
			}
		}
		delete(m, oldest)
	}
}

// admit notes a quiet read of the ticket's issue admitted at now.
func (q *quietState) admit(ticketID, identity string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.admitted == nil {
		q.admitted = map[string]time.Time{}
	}
	keepNote(q.admitted, quietTicketKey(ticketID, identity), now)
}

// admittedWithin reports whether a quiet read of the ticket's issue was
// admitted within quietReadAge of now.
func (q *quietState) admittedWithin(ticketID, identity string, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	at, ok := q.admitted[quietTicketKey(ticketID, identity)]
	return ok && now.Sub(at) < quietReadAge
}

// noteDownload notes that a download of the image started at now (or
// that a read GitHub answered no longer names it, which waits as long).
func (q *quietState) noteDownload(ticketID, identity, image string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.downloads == nil {
		q.downloads = map[string]time.Time{}
	}
	keepNote(q.downloads, quietImageKey(ticketID, identity, image), now)
}

// imageDue reports whether no download of the image started within
// quietImageAge of now.
func (q *quietState) imageDue(ticketID, identity, image string, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	at, ok := q.downloads[quietImageKey(ticketID, identity, image)]
	return !ok || now.Sub(at) >= quietImageAge
}

// quietDue is whether a quiet refresh of tv reads GitHub at now: never
// within quietReadAge of a quiet read admitted for its issue; otherwise
// when its stored read time for the issue it holds (the failed read's
// time when the row has one, else the read's; none for a row of another
// issue or no row) is at least quietReadAge old, or in the future, or
// when one of its pending images (as the stored snapshot names them) is
// due (imageDue).
func (s *Server) quietDue(tv dispatch.TicketView, now time.Time) bool {
	q := &s.external.quiet
	if q.admittedWithin(tv.ID, tv.ExternalID, now) {
		return false
	}
	var stored time.Time
	if er := tv.ExternalRead; er != nil && er.ExternalID == tv.ExternalID {
		stored = er.ReadAt
		if !er.ErrorAt.IsZero() {
			stored = er.ErrorAt
		}
	}
	if stored.IsZero() || stored.After(now) || now.Sub(stored) >= quietReadAge {
		return true
	}
	for _, im := range manifestOf(tv.Ticket) {
		if im.Pending && q.imageDue(tv.ID, tv.ExternalID, im.ID, now) {
			return true
		}
	}
	return false
}
