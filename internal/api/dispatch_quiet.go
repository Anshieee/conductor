package api

import (
	"strings"
	"sync"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
	"github.com/rocksolidlabs/conductor/internal/tracker"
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
// linked issue was last admitted, and under which of its host's token
// generations (by the ticket's id and the issue's identity), and when a
// download of each of its images last started (by the ticket's id, the
// identity and the image's id). A note is kept only while its host's
// generation is the one its request took (current, judged under this
// lock), and a token's change forgets the host's notes (forgetHost). A
// restart forgets them; so does a note let go past maxQuietNotes.
type quietState struct {
	mu        sync.Mutex
	admitted  map[string]quietAdmission
	downloads map[string]time.Time
}

// quietAdmission is a quiet read admitted: when, and under which
// generation of its host's token.
type quietAdmission struct {
	at  time.Time
	gen uint64
}

func quietTicketKey(ticketID, identity string) string { return ticketID + "\x00" + identity }

func quietImageKey(ticketID, identity, image string) string {
	return ticketID + "\x00" + identity + "\x00" + image
}

// keepNote keeps v as key's note in m, letting the oldest (by at) go past
// maxQuietNotes.
func keepNote[V any](m map[string]V, key string, v V, at func(V) time.Time) {
	m[key] = v
	for len(m) > maxQuietNotes {
		oldest := ""
		for k, v := range m {
			if oldest == "" || at(v).Before(at(m[oldest])) {
				oldest = k
			}
		}
		delete(m, oldest)
	}
}

// admit notes a quiet read of the ticket's issue admitted at now under the
// generation gen, while current says gen is the host's still: false, with
// nothing noted, once it is not (the read is then not made).
func (q *quietState) admit(ticketID, identity string, now time.Time, gen uint64, current func() bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !current() {
		return false
	}
	if q.admitted == nil {
		q.admitted = map[string]quietAdmission{}
	}
	keepNote(q.admitted, quietTicketKey(ticketID, identity), quietAdmission{at: now, gen: gen}, func(a quietAdmission) time.Time { return a.at })
	return true
}

// admission is the quiet read of the ticket's issue last admitted, if any.
func (q *quietState) admission(ticketID, identity string) (quietAdmission, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	a, ok := q.admitted[quietTicketKey(ticketID, identity)]
	return a, ok
}

// noteDownload admits a download of the image at now, noting that it
// started (or notes that a read GitHub answered no longer names it, which
// waits as long), while current says the generation its read took is the
// host's still: false, with nothing noted, once it is not, and the caller
// starts no download.
func (q *quietState) noteDownload(ticketID, identity, image string, now time.Time, current func() bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !current() {
		return false
	}
	if q.downloads == nil {
		q.downloads = map[string]time.Time{}
	}
	keepNote(q.downloads, quietImageKey(ticketID, identity, image), now, func(t time.Time) time.Time { return t })
	return true
}

// imageDue reports whether no download of the image started within
// quietImageAge of now.
func (q *quietState) imageDue(ticketID, identity, image string, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	at, ok := q.downloads[quietImageKey(ticketID, identity, image)]
	return !ok || now.Sub(at) >= quietImageAge
}

// forgetHost forgets the notes of the issues on the host: a token changed
// for it (tokenChanged).
func (q *quietState) forgetHost(host string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	issue := "\x00" + dispatch.ExternalIdentity(tracker.GitHub, host, "")
	for k := range q.admitted {
		if strings.Contains(k, issue) {
			delete(q.admitted, k)
		}
	}
	for k := range q.downloads {
		if strings.Contains(k, issue) {
			delete(q.downloads, k)
		}
	}
}

// quietDue is whether a quiet refresh of tv reads GitHub at now: never
// within quietReadAge of a quiet read admitted for its issue under its
// host's token generation now; otherwise, once a token's change has
// raised that generation (gen above 0), when its stored read is a failure
// and no quiet read of it was admitted under that generation (once after
// a save: a ticket read successfully is not read again for a save);
// otherwise when its stored read time for the issue it holds (the failed
// read's time when the row has one, else the read's; none for a row of
// another issue or no row) is at least quietReadAge old, or in the future,
// or when one of its pending images (as the stored snapshot names them) is
// due (imageDue).
func (s *Server) quietDue(tv dispatch.TicketView, host string, now time.Time) bool {
	q := &s.external.quiet
	gen := s.external.gens.of(host)
	a, admitted := q.admission(tv.ID, tv.ExternalID)
	if admitted && a.gen == gen && now.Sub(a.at) < quietReadAge {
		return false
	}
	var stored time.Time
	failed := false
	if er := tv.ExternalRead; er != nil && er.ExternalID == tv.ExternalID {
		stored = er.ReadAt
		if !er.ErrorAt.IsZero() {
			stored, failed = er.ErrorAt, true
		}
	}
	if failed && gen > 0 && (!admitted || a.gen != gen) {
		return true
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
