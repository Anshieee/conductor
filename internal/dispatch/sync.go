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
// host read: its key and number, its identity, what its snapshot says of
// the item (its repository and number, kind, state, the system's time),
// and its last read's times (zero for none), whether that read failed and
// when the last read that failed was made.
type HeldTicket struct {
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
		query := `SELECT t.key, t.number, t.external_id, t.external_snapshot, t.deleted_at, '', '', '', '' FROM tickets t
			WHERE t.project_id = ? AND substr(t.external_id, 1, ?) = ? AND length(t.external_id) > ?`
		if withReads {
			query = `SELECT t.key, t.number, t.external_id, t.external_snapshot, t.deleted_at,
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
			if err := rows.Scan(&ht.Key, &ht.Number, &ht.Identity, &snapshot, &deleted, &readAt, &readUpdated, &readErr, &errorAt); err != nil {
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

// ProjectReceived reports whether the project with the id came to this
// store from another device's share: its create row is one applied here
// from another replica, not this store's own. A project made here, shared
// or not, is not, and neither is one this store does not hold; a project
// is shared only from the store that made it (ShareProject refuses one
// held from a share), so a project not received here was shared from
// here if it is shared at all.
func (s *Store) ProjectReceived(ctx context.Context, id string) (bool, error) {
	var n int
	err := s.read(ctx, func(q queryer) error {
		if schemaOf(q) < syncSchema {
			return nil
		}
		return q.QueryRowContext(ctx, "SELECT COUNT(*) FROM changes WHERE entity = ? AND entity_id = ? AND op = ? AND remote = 1",
			EntityProject, id, OpCreate).Scan(&n)
	})
	return n > 0, err
}

// RecordSyncPress keeps that a person here synced the project with the id
// by a press, at the tracker address the press synced (sync_presses: this
// machine's alone, never a changes row), replacing what an earlier press
// kept; the address kept is the project's row's, which must be the one
// the press synced (project_changed otherwise, nothing kept). A project
// not held here is ErrNotFound.
func (s *Store) RecordSyncPress(ctx context.Context, projectID, trackerURL string) error {
	return s.derived(ctx, func(dbtx *sql.Tx, now time.Time) error {
		var url string
		switch err := dbtx.QueryRowContext(ctx, "SELECT tracker_url FROM projects WHERE id = ?", projectID).Scan(&url); {
		case isNoRows(err):
			return ErrNotFound
		case err != nil:
			return err
		case url != trackerURL:
			return refuse(RefusalProjectChanged, "the project's tracker address is not the one the press synced")
		}
		_, err := dbtx.ExecContext(ctx, `INSERT INTO sync_presses (project_id, tracker_url, space_id, instance, pressed_at)
			SELECT p.id, p.tracker_url, '', i.id, ? FROM projects p, store_instance i WHERE p.id = ?
			ON CONFLICT (project_id) DO UPDATE SET tracker_url = excluded.tracker_url, space_id = excluded.space_id,
			instance = excluded.instance, pressed_at = excluded.pressed_at`, stamp(now), projectID)
		return err
	})
}

// SyncPressed reports whether a person here synced the project with the
// id by a press at the tracker address (RecordSyncPress): false for a
// project never pressed here, or pressed at another address since changed
// (here or on another device), and on a database older than the presses'.
func (s *Store) SyncPressed(ctx context.Context, projectID, trackerURL string) (bool, error) {
	var n int
	err := s.read(ctx, func(q queryer) error {
		if schemaOf(q) < syncPressSchema {
			return nil
		}
		return q.QueryRowContext(ctx, "SELECT COUNT(*) FROM sync_presses WHERE project_id = ? AND tracker_url = ?", projectID, trackerURL).Scan(&n)
	})
	return n > 0, err
}
