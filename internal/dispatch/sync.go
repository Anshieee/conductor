package dispatch

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"time"
)

// A project's sync of its repository's open issues
// (docs/plans/tracker-linking.md, "Sync"): the store's one read for it.
// Every write a sync makes is an operation of its own (ticket.import,
// ticket.refresh), which keeps its rules; this read only tells the API
// which issues the project holds, which it once held, and which another
// project's live ticket holds.

// HeldTicket is a live ticket of the project whose linked issue is on the
// host read: its id (which a rekey keeps), its key and number, its identity, what its snapshot says of
// the item (its repository and number, kind, state, the system's time),
// and its last read's times (zero for none), whether that read failed and
// when the last read that failed was made.
type HeldTicket struct {
	TicketID   string
	Key        string
	Number     int
	Identity   string
	Space      string
	ID         string
	Kind       string
	State      string
	UpdatedAt  time.Time
	ReadAt     time.Time
	ReadUpdate time.Time
	ReadFailed bool
	ErrorAt    time.Time
}

// TriedAt is when the ticket's item was last read, or last failed to be:
// a sync's own reads go to the one tried longest ago first, so a read that
// keeps failing never holds the others back.
func (h HeldTicket) TriedAt() time.Time {
	if h.ErrorAt.After(h.ReadAt) {
		return h.ErrorAt
	}
	return h.ReadAt
}

// Held is what SyncHeld reads: the project's id and tracker address as the
// read found them (a sync checks them against what it began with);
// Tickets by identity, every live ticket of it, the lowest number first
// (two machines that each imported an issue before their stores merged
// keep two tickets of it, side by side); Removed the identities
// a ticket of the project once had as its linked issue and no live ticket
// of it has now (a deleted ticket's, which keeps its identity, and an
// unlinked one's, which its history keeps), never brought back by a sync;
// Elsewhere the identities another project's live ticket holds, by that
// ticket's key.
type Held struct {
	ProjectID  string
	TrackerURL string
	Tickets    map[string][]HeldTicket
	Removed    map[string]bool
	Elsewhere  map[string]string
}

// SyncHeld reads what the project with the key holds of system's items on
// host (identities of the form system:host:node): its live tickets linked
// to one, the ones it once held (Removed), and those of other projects'
// live tickets (Elsewhere), all in one read. A project not found is
// not_found.
func (s *Store) SyncHeld(ctx context.Context, project, system, host string) (Held, error) {
	h := Held{Tickets: map[string][]HeldTicket{}, Removed: map[string]bool{}, Elsewhere: map[string]string{}}
	prefix := ExternalIdentity(system, host, "")
	err := s.read(ctx, func(q queryer) error {
		var pid string
		if err := q.QueryRowContext(ctx, "SELECT id, tracker_url FROM projects WHERE key = ?", project).Scan(&pid, &h.TrackerURL); err != nil {
			if isNoRows(err) {
				return refuse(RefusalNotFound, "no project %s", project)
			}
			return err
		}
		h.ProjectID = pid
		withReads := schemaOf(q) >= 4
		query := `SELECT t.id, t.key, t.number, t.external_id, t.external_snapshot, t.deleted_at, '', '', '', '' FROM tickets t
			WHERE t.project_id = ? AND substr(t.external_id, 1, ?) = ? AND length(t.external_id) > ?`
		if withReads {
			query = `SELECT t.id, t.key, t.number, t.external_id, t.external_snapshot, t.deleted_at,
				COALESCE(r.read_at, ''), COALESCE(r.updated_at, ''), CASE WHEN r.external_id = t.external_id THEN COALESCE(r.error, '') ELSE '' END,
				CASE WHEN r.external_id = t.external_id THEN COALESCE(r.error_at, '') ELSE '' END
				FROM tickets t LEFT JOIN ticket_reads r ON r.ticket_id = t.id
				WHERE t.project_id = ? AND substr(t.external_id, 1, ?) = ? AND length(t.external_id) > ?`
		}
		rows, err := q.QueryContext(ctx, query, pid, len(prefix), prefix, len(prefix))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ht HeldTicket
			var snapshot, deleted, readAt, readUpdated, readErr, errorAt string
			if err := rows.Scan(&ht.TicketID, &ht.Key, &ht.Number, &ht.Identity, &snapshot, &deleted, &readAt, &readUpdated, &readErr, &errorAt); err != nil {
				return err
			}
			if deleted != "" {
				h.Removed[ht.Identity] = true
				continue
			}
			if sn, ok := ParseSnapshot(snapshot); ok {
				ht.Space, ht.ID, ht.Kind, ht.State, ht.UpdatedAt = sn.Space, sn.ID, sn.Kind, sn.State, sn.UpdatedAt
			}
			if readAt != "" {
				ht.ReadAt = unstamp(readAt)
			}
			if readUpdated != "" {
				ht.ReadUpdate = unstamp(readUpdated)
			}
			ht.ReadFailed = readErr != ""
			if errorAt != "" {
				ht.ErrorAt = unstamp(errorAt)
			}
			h.Tickets[ht.Identity] = append(h.Tickets[ht.Identity], ht)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// The identities the project's history once set: a ticket unlinked
		// since keeps none, its changes do.
		hist, err := q.QueryContext(ctx, `SELECT DISTINCT c.value FROM changes c JOIN tickets t ON t.id = c.ticket_id
			WHERE t.project_id = ? AND c.field = 'external_id' AND substr(c.value, 1, ?) = ? AND length(c.value) > ?`, pid, len(prefix), prefix, len(prefix))
		if err != nil {
			return err
		}
		defer hist.Close()
		for hist.Next() {
			var id string
			if err := hist.Scan(&id); err != nil {
				return err
			}
			h.Removed[id] = true
		}
		if err := hist.Err(); err != nil {
			return err
		}
		others, err := q.QueryContext(ctx, `SELECT key, external_id FROM tickets
			WHERE project_id != ? AND deleted_at = '' AND substr(external_id, 1, ?) = ? AND length(external_id) > ?`, pid, len(prefix), prefix, len(prefix))
		if err != nil {
			return err
		}
		defer others.Close()
		for others.Next() {
			var key, id string
			if err := others.Scan(&key, &id); err != nil {
				return err
			}
			h.Elsewhere[id] = key
		}
		return others.Err()
	})
	if err != nil {
		return Held{}, err
	}
	for id, hts := range h.Tickets {
		delete(h.Removed, id)
		slices.SortFunc(hts, func(a, b HeldTicket) int { return cmp.Compare(a.Number, b.Number) })
	}
	return h, nil
}

// SyncImports reports whether a quiet sync of the project with the id
// imports here (quietImporter). A press imports on any store.
func (s *Store) SyncImports(ctx context.Context, id string) (bool, error) {
	imports := false
	err := s.read(ctx, func(q queryer) error {
		var err error
		imports, err = quietImporter(ctx, q, id)
		return err
	})
	return imports, err
}

// quietImporter reports whether a quiet sync of the project with the id
// imports in this store: a project never shared does; a shared one
// (shared with a workspace, or its share pending, completing or dormant)
// only where this store's instance made it (projectMakersTable), so that
// no two stores of one shared project import it quietly: not where
// another device shared it (received here), not in a restore's copy of
// the device that did (another instance), and not for a project an older
// Conductor made, which has no maker. A database without the makers' table
// imports for a project not received. A project not found is ErrNotFound.
func quietImporter(ctx context.Context, q queryer, id string) (bool, error) {
	var shared, state string
	switch err := q.QueryRowContext(ctx, "SELECT shared, share_state FROM projects WHERE id = ?", id).Scan(&shared, &state); {
	case isNoRows(err):
		return false, ErrNotFound
	case err != nil:
		return false, err
	}
	received := 0
	if schemaOf(q) >= syncSchema {
		if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM changes WHERE entity = ? AND entity_id = ? AND op = ? AND remote = 1",
			EntityProject, id, OpCreate).Scan(&received); err != nil {
			return false, err
		}
	}
	switch {
	case received > 0:
		return false, nil
	case shared == "" && !slices.Contains([]string{SharePending, ShareCompleting, ShareShared, ShareDormant}, state):
		return true, nil
	}
	if kept, err := hasTable(ctx, q, "project_makers"); err != nil || !kept {
		return err == nil, err
	}
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_makers m JOIN store_instance i ON i.id = m.instance WHERE m.project_id = ?`, id).Scan(&n)
	return n > 0, err
}

// SyncPress is what a press kept of a project (RecordSyncPress): the
// repository's id the press's listing read.
type SyncPress struct {
	SpaceID string
}

// RecordSyncPress keeps that a person here synced the project the guard
// names by a press whose listing read the repository with the id
// (sync_presses: this machine's alone, in this store's instance, never a
// changes row), replacing what an earlier press kept. It is kept under
// the whole guard, inside its transaction: a project that is no longer
// the one the press read (another key or tracker address, or none) is
// project_changed and an archived one archived, nothing kept.
func (s *Store) RecordSyncPress(ctx context.Context, g ImportSync, spaceID string) error {
	return s.derived(ctx, func(dbtx *sql.Tx, now time.Time) error {
		if _, err := g.bound(ctx, dbtx); err != nil {
			return err
		}
		_, err := dbtx.ExecContext(ctx, `INSERT INTO sync_presses (project_id, tracker_url, space_id, instance, pressed_at)
			SELECT p.id, p.tracker_url, ?, i.id, ? FROM projects p, store_instance i WHERE p.id = ?
			ON CONFLICT (project_id) DO UPDATE SET tracker_url = excluded.tracker_url, space_id = excluded.space_id,
			instance = excluded.instance, pressed_at = excluded.pressed_at`, spaceID, stamp(now), g.ProjectID)
		return err
	})
}

// SyncPressed is what a person here kept of the project with the id by a
// press at the tracker address (RecordSyncPress), and whether there is
// one: none for a project never pressed here, pressed at another address
// since changed (here or on another device), pressed in another instance
// of the store (a restore's copy needs a press of its own), and on a
// database without the presses' table.
func (s *Store) SyncPressed(ctx context.Context, projectID, trackerURL string) (SyncPress, bool, error) {
	var p SyncPress
	found := false
	err := s.read(ctx, func(q queryer) error {
		if kept, err := hasTable(ctx, q, "sync_presses"); err != nil || !kept {
			return err
		}
		err := q.QueryRowContext(ctx, `SELECT s.space_id FROM sync_presses s JOIN store_instance i ON i.id = s.instance
			WHERE s.project_id = ? AND s.tracker_url = ?`, projectID, trackerURL).Scan(&p.SpaceID)
		switch {
		case isNoRows(err):
			return nil
		case err != nil:
			return err
		}
		found = true
		return nil
	})
	return p, found, err
}

// ForgetMakersForTest forgets every project's maker, as a project an older
// Conductor made has none, for a test of the store's callers.
func (s *Store) ForgetMakersForTest(ctx context.Context) error {
	return s.writeTx(ctx, func(dbtx *sql.Tx, _ time.Time) error {
		_, err := dbtx.ExecContext(ctx, "DELETE FROM project_makers")
		return err
	})
}
