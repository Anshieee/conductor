package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// ghReadOn is ghRead for the issue n with the node, on host.
func ghReadOn(host, node string, n, m int) ExternalRead {
	r := ghRead(node, m, "Issue", "Body")
	r.Snapshot.Host, r.Snapshot.ID = host, fmt.Sprint(n)
	r.Snapshot.URL = fmt.Sprintf("https://%s/rocksolidlabs/conductor/issues/%d", host, n)
	return r
}

// What a sync is told a project holds: its live tickets linked to an item
// on the host, with their snapshot's state and their read's times; the
// identities a deleted ticket keeps and an unlinked one's history keeps
// (removed), never one a live ticket of the project holds again; another
// project's live tickets apart (elsewhere), its deleted ones not; another
// host's items in none of them.
func TestSyncHeld(t *testing.T) {
	ctx := context.Background()
	s := linkedStore(t)
	newProject(t, s, "CND")
	newProject(t, s, "OTH")
	live := mustImport(t, s, "i1", "CND", ghReadOn("github.com", "I_live", 1, 5))
	deleted := mustImport(t, s, "i2", "CND", ghReadOn("github.com", "I_deleted", 2, 0))
	unlinked := mustImport(t, s, "i3", "CND", ghReadOn("github.com", "I_unlinked", 3, 0))
	mustImport(t, s, "i4", "CND", ghReadOn("ghe.example.test", "I_otherhost", 4, 0))
	again := mustImport(t, s, "i5", "CND", ghReadOn("github.com", "I_again", 5, 0))
	mustImport(t, s, "i6", "OTH", ghReadOn("github.com", "I_elsewhere", 6, 0))
	gone := mustImport(t, s, "i7", "OTH", ghReadOn("github.com", "I_gone_elsewhere", 7, 0))
	_, native := newTicket(t, s, "CND", "Native")
	for _, step := range []func() (Receipt, error){
		func() (Receipt, error) { return s.DeleteTicket(ctx, testOp("d1"), deleted) },
		func() (Receipt, error) { return s.UnlinkExternal(ctx, testOp("u1"), unlinked) },
		func() (Receipt, error) { return s.UnlinkExternal(ctx, testOp("u2"), again) },
		func() (Receipt, error) {
			return s.LinkExternal(ctx, testOp("l1"), LinkArgs{Key: native, URL: "x"}, ghReadOn("github.com", "I_again", 5, 1))
		},
		func() (Receipt, error) { return s.DeleteTicket(ctx, testOp("d2"), gone) },
	} {
		rc, err := step()
		want(t, rc, err, StatusDone, "")
	}
	if err := s.RecordTicketReadError(ctx, live, "github:github.com:I_live", "GitHub could not be reached"); err != nil {
		t.Fatal(err)
	}
	h, err := s.SyncHeld(ctx, "CND", "github", "github.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Tickets) != 2 {
		t.Fatalf("held %v", h.Tickets)
	}
	if len(h.Tickets["github:github.com:I_live"]) != 1 || len(h.Tickets["github:github.com:I_again"]) != 1 {
		t.Fatalf("held %v", h.Tickets)
	}
	lt := h.Tickets["github:github.com:I_live"][0]
	if lt.Key != live || lt.Space != "rocksolidlabs/conductor" || lt.ID != "1" || lt.Kind != ExternalIssue || lt.State != "open" || !lt.UpdatedAt.Equal(day0.Add(5*60e9)) || !lt.ReadUpdate.Equal(day0.Add(5*60e9)) ||
		lt.ReadAt.IsZero() || !lt.ReadFailed {
		t.Fatalf("the live ticket %+v", lt)
	}
	if at := h.Tickets["github:github.com:I_again"][0]; at.Key != native || at.ReadFailed {
		t.Fatalf("the ticket linked again %+v", at)
	}
	if len(h.Removed) != 2 || !h.Removed["github:github.com:I_deleted"] || !h.Removed["github:github.com:I_unlinked"] {
		t.Fatalf("removed %v", h.Removed)
	}
	if len(h.Elsewhere) != 1 || h.Elsewhere["github:github.com:I_elsewhere"] == "" {
		t.Fatalf("elsewhere %v", h.Elsewhere)
	}
	other, err := s.SyncHeld(ctx, "CND", "github", "ghe.example.test")
	if err != nil || len(other.Tickets) != 1 || len(other.Removed) != 0 || len(other.Elsewhere) != 0 {
		t.Fatalf("the other host: %+v, %v", other, err)
	}
	if _, err := s.SyncHeld(ctx, "NOPE", "github", "github.com"); !isRefusal(err, RefusalNotFound) {
		t.Fatalf("a project not found: %v", err)
	}
}

// Every write of a sync checks, inside its transaction, that the project
// is the one the sync read as it began (ImportSync): an import, a
// refresh, a read's record and a failed read's are refused
// project_changed, nothing written, once the project's tracker address
// changed or its key names another project; with the guard as the project
// is, each is done.
func TestSyncWritesGuarded(t *testing.T) {
	ctx := context.Background()
	s := linkedStore(t)
	url := "https://github.com/rocksolidlabs/conductor"
	rc, err := s.CreateProject(ctx, testOp("p"), NewProject{Key: "CND", Name: "CND", Tracker: "external", TrackerURL: url})
	want(t, rc, err, StatusDone, "")
	pv, err := s.Project(ctx, "CND")
	if err != nil {
		t.Fatal(err)
	}
	g := ImportSync{ProjectID: pv.Project.ID, Key: "CND", TrackerURL: url}
	key := mustImport(t, s, "i1", "CND", ghReadOn("github.com", "I_one", 1, 0))
	identity := "github:github.com:I_one"
	other := "https://github.com/rocksolidlabs/other"
	rc, err = s.EditProject(ctx, testOp("e1"), "CND", ProjectEdit{TrackerURL: &other})
	want(t, rc, err, StatusDone, "")
	before := ticketOf(t, s, key)
	rc, err = s.ImportTicket(ctx, testOp("si"), ImportArgs{Project: "CND", URL: "x", Sync: &g}, ghReadOn("github.com", "I_two", 2, 0))
	want(t, rc, err, StatusFailed, RefusalProjectChanged)
	rc, err = s.SyncRefresh(ctx, testOp("sr"), key, ghReadOn("github.com", "I_one", 1, 5), g)
	want(t, rc, err, StatusFailed, RefusalProjectChanged)
	if err := s.SyncRecordRead(ctx, key, identity, TicketRead{UpdatedAt: day0.Add(time.Hour)}, g); !isRefusal(err, RefusalProjectChanged) {
		t.Fatalf("a read's record: %v", err)
	}
	if err := s.SyncRecordReadError(ctx, key, identity, "failed", g); !isRefusal(err, RefusalProjectChanged) {
		t.Fatalf("a failed read's record: %v", err)
	}
	after := ticketOf(t, s, key)
	if string(after.ExternalSnapshot) != string(before.ExternalSnapshot) {
		t.Fatal("the refresh wrote the snapshot")
	}
	if tv, _ := s.Ticket(ctx, key); tv.ExternalRead == nil || tv.ExternalRead.Error != "" || !tv.ExternalRead.UpdatedAt.Equal(day0) {
		t.Fatalf("a record was written: %+v", tv.ExternalRead)
	}
	// Rekeyed, its key another project's: the import is refused.
	rc, err = s.RekeyProject(ctx, testOp("rk"), "CND", "CNX")
	want(t, rc, err, StatusDone, "")
	rc, err = s.CreateProject(ctx, testOp("p2"), NewProject{Key: "CND", Name: "CND", Tracker: "external", TrackerURL: other})
	want(t, rc, err, StatusDone, "")
	g.TrackerURL = other
	rc, err = s.ImportTicket(ctx, testOp("si2"), ImportArgs{Project: "CND", URL: "x", Sync: &g}, ghReadOn("github.com", "I_two", 2, 0))
	want(t, rc, err, StatusFailed, RefusalProjectChanged)
	// Rekeyed, by its new key: the guard's key is the one the sync read.
	rk := "CNX" + strings.TrimPrefix(key, "CND")
	rc, err = s.SyncRefresh(ctx, testOp("srk"), rk, ghReadOn("github.com", "I_one", 1, 5), g)
	want(t, rc, err, StatusFailed, RefusalProjectChanged)
	if err := s.SyncRecordRead(ctx, rk, identity, TicketRead{UpdatedAt: day0.Add(time.Hour)}, g); !isRefusal(err, RefusalProjectChanged) {
		t.Fatalf("a read's record after the rekey: %v", err)
	}
	// By the old key, which names a ticket no more: project_changed, the
	// project read before the ticket.
	if err := s.SyncRecordReadError(ctx, key, identity, "failed", g); !isRefusal(err, RefusalProjectChanged) {
		t.Fatalf("a failed read's record by the old key: %v", err)
	}
	rc, err = s.SyncRefresh(ctx, testOp("sok"), key, ghReadOn("github.com", "I_one", 1, 5), g)
	want(t, rc, err, StatusFailed, RefusalProjectChanged)
	// The guard as the project is: each write done.
	g.Key = "CNX"
	rc, err = s.SyncRefresh(ctx, testOp("sr2"), rk, ghReadOn("github.com", "I_one", 1, 5), g)
	want(t, rc, err, StatusDone, "")
	if err := s.SyncRecordRead(ctx, rk, identity, TicketRead{UpdatedAt: day0.Add(time.Hour)}, g); err != nil {
		t.Fatalf("a read's record: %v", err)
	}
	if err := s.SyncRecordReadError(ctx, rk, identity, "failed", g); err != nil {
		t.Fatalf("a failed read's record: %v", err)
	}
	// Archived: each write refused archived, nothing written.
	before = ticketOf(t, s, rk)
	read, _ := s.Ticket(ctx, rk)
	rc, err = s.ArchiveProject(ctx, testOp("ar"), "CNX")
	want(t, rc, err, StatusDone, "")
	rc, err = s.SyncRefresh(ctx, testOp("sr3"), rk, ghReadOn("github.com", "I_one", 1, 9), g)
	want(t, rc, err, StatusFailed, RefusalArchived)
	if err := s.SyncRecordRead(ctx, rk, identity, TicketRead{UpdatedAt: day0.Add(2 * time.Hour)}, g); !isRefusal(err, RefusalArchived) {
		t.Fatalf("a read's record when archived: %v", err)
	}
	if err := s.SyncRecordReadError(ctx, rk, identity, "failed again", g); !isRefusal(err, RefusalArchived) {
		t.Fatalf("a failed read's record when archived: %v", err)
	}
	if after, _ := s.Ticket(ctx, rk); string(after.ExternalSnapshot) != string(before.ExternalSnapshot) || *after.ExternalRead != *read.ExternalRead {
		t.Fatalf("written when archived: %+v, before %+v", after.ExternalRead, read.ExternalRead)
	}
}

// A sync's import checks its project before the item: an Import beside it
// that took the item, while the project was rekeyed, archived or given
// another tracker address, leaves the sync told its stop (project_changed,
// archived), never external_linked, which a sync counts as held and goes
// on past; with the project as the sync read it, the import is
// external_linked as before.
func TestSyncImportChecksItsProjectFirst(t *testing.T) {
	ctx := context.Background()
	url := "https://github.com/rocksolidlabs/conductor"
	other := url + "/issues"
	for _, c := range []struct {
		name    string
		change  func(t *testing.T, s *Store)
		refusal string
	}{
		{"as it was", func(*testing.T, *Store) {}, RefusalExternalLinked},
		{"rekeyed", func(t *testing.T, s *Store) {
			rc, err := s.RekeyProject(ctx, testOp("rk"), "CND", "CNX")
			want(t, rc, err, StatusDone, "")
		}, RefusalProjectChanged},
		{"its address changed", func(t *testing.T, s *Store) {
			rc, err := s.EditProject(ctx, testOp("e"), "CND", ProjectEdit{TrackerURL: &other})
			want(t, rc, err, StatusDone, "")
		}, RefusalProjectChanged},
		{"archived", func(t *testing.T, s *Store) {
			rc, err := s.ArchiveProject(ctx, testOp("ar"), "CND")
			want(t, rc, err, StatusDone, "")
		}, RefusalArchived},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := linkedStore(t)
			rc, err := s.CreateProject(ctx, testOp("p"), NewProject{Key: "CND", Name: "CND", Tracker: "external", TrackerURL: url})
			want(t, rc, err, StatusDone, "")
			pv, _ := s.Project(ctx, "CND")
			g := ImportSync{ProjectID: pv.Project.ID, Key: "CND", TrackerURL: url}
			// The Import beside the sync takes the item, then the project
			// changes, then the sync's import of it lands.
			mustImport(t, s, "imp", "CND", ghReadOn("github.com", "I_one", 1, 0))
			c.change(t, s)
			rc, err = s.ImportTicket(ctx, testOp("si"), ImportArgs{Project: "CND", URL: "x", Sync: &g}, ghReadOn("github.com", "I_one", 1, 0))
			want(t, rc, err, StatusFailed, c.refusal)
		})
	}
}

// A quiet sync imports where the project was made, shared or not, and on a
// store that made one of its own; never on the store a share brought it
// to; and of a restore's copy (another instance) of the store that shared
// it, only its projects never shared: no two stores of one shared project
// import it quietly. A project not held is not_found.
func TestSyncImports(t *testing.T) {
	ctx := context.Background()
	a, b, after := linkedPair(t)
	pv, err := a.Project(ctx, "CND")
	if err != nil {
		t.Fatal(err)
	}
	newProject(t, a, "SOLO")
	solo, _ := a.Project(ctx, "SOLO")
	newProject(t, b, "OWN")
	own, err := b.Project(ctx, "OWN")
	if err != nil {
		t.Fatal(err)
	}
	pull(t, a, b, after)
	if n := count(t, a, "SELECT COUNT(*) FROM projects WHERE id = ? AND shared != ''", pv.Project.ID); n != 1 {
		t.Fatal("CND is not shared")
	}
	// a's copy, as an export's restore stages it: its rows a's, its
	// instance new.
	dir := restoredDir(t)
	if err := a.Snapshot(ctx, filepath.Join(dir, File)); err != nil {
		t.Fatal(err)
	}
	if err := Reissue(ctx, filepath.Join(dir, File)); err != nil {
		t.Fatal(err)
	}
	restored := openStore(t, dir)
	for _, c := range []struct {
		name string
		s    *Store
		id   string
		want bool
	}{
		{"the sharer's shared project", a, pv.Project.ID, true},
		{"the sharer's own", a, solo.Project.ID, true},
		{"a shared project received", b, pv.Project.ID, false},
		{"the receiver's own", b, own.Project.ID, true},
		{"the restored copy's shared project", restored, pv.Project.ID, false},
		{"the restored copy's own", restored, solo.Project.ID, true},
	} {
		if got, err := c.s.SyncImports(ctx, c.id); err != nil || got != c.want {
			t.Errorf("%s: imports %v %v, want %v", c.name, got, err, c.want)
		}
	}
	if _, err := b.SyncImports(ctx, "no-such-project"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a project not held: %v", err)
	}
}

// A quiet sync's import checks again, inside its transaction, that this
// store imports the project quietly: a project never shared does; one
// whose share is pending (shared with no workspace yet), with no maker (a
// project an older Conductor made), is refused not_importer, and so is one
// shared since; a press's import is never refused so; and a project whose
// maker is this store's instance imports, shared or not. SyncImports says
// the same at each step.
func TestAQuietImportChecksItsImporter(t *testing.T) {
	ctx := context.Background()
	url := "https://github.com/rocksolidlabs/conductor"
	s := linkedStore(t)
	rc, err := s.CreateProject(ctx, testOp("p"), NewProject{Key: "CND", Name: "CND", Tracker: "external", TrackerURL: url})
	want(t, rc, err, StatusDone, "")
	pv, _ := s.Project(ctx, "CND")
	quiet := ImportSync{ProjectID: pv.Project.ID, Key: "CND", TrackerURL: url, Quiet: true}
	press := quiet
	press.Quiet = false
	n := 0
	imp := func(g ImportSync, status, refusal string, imports bool) {
		t.Helper()
		n++
		rc, err := s.ImportTicket(ctx, testOp(fmt.Sprint("i", n)), ImportArgs{Project: "CND", URL: "x", Sync: &g}, ghReadOn("github.com", fmt.Sprint("I_", n), n, 0))
		want(t, rc, err, status, refusal)
		if got, err := s.SyncImports(ctx, pv.Project.ID); err != nil || got != imports {
			t.Fatalf("SyncImports %v %v, want %v", got, err, imports)
		}
	}
	// An older Conductor's: no maker.
	if _, err := s.db.Exec("DELETE FROM project_makers"); err != nil {
		t.Fatal(err)
	}
	imp(quiet, StatusDone, "", true)
	rc, err = s.ShareProject(ctx, testOp("share"), "CND")
	want(t, rc, err, StatusDone, "")
	imp(quiet, StatusFailed, RefusalNotImporter, false)
	imp(press, StatusDone, "", false)
	shareAll(t, s)
	imp(quiet, StatusFailed, RefusalNotImporter, false)
	if _, err := s.db.Exec("INSERT INTO project_makers (project_id, instance) SELECT ?, id FROM store_instance", pv.Project.ID); err != nil {
		t.Fatal(err)
	}
	imp(quiet, StatusDone, "", true)
}

// A press is kept on this store alone, in its instance and across a
// restart: SyncPressed holds the repository's id the press's listing read
// for the project at the address the press synced, none at any other or
// once the address changes, none for a project never pressed, and none in
// a restore's copy (another instance) until a press there; the press
// writes no changes row, so no replica receives it; a press is kept under
// the whole guard: another key or address, an archived project or none,
// nothing kept.
func TestSyncPressKeptHereAlone(t *testing.T) {
	ctx := context.Background()
	dir := storeDir(t)
	s := openStore(t, dir)
	url := "https://github.com/rocksolidlabs/conductor"
	rc, err := s.CreateProject(ctx, testOp("p"), NewProject{Key: "CND", Name: "CND", Tracker: "external", TrackerURL: url})
	want(t, rc, err, StatusDone, "")
	rc, err = s.CreateProject(ctx, testOp("p2"), NewProject{Key: "OLD", Name: "OLD", Tracker: "external", TrackerURL: url})
	want(t, rc, err, StatusDone, "")
	newProject(t, s, "TWO")
	pv, _ := s.Project(ctx, "CND")
	two, _ := s.Project(ctx, "TWO")
	old, _ := s.Project(ctx, "OLD")
	id := pv.Project.ID
	g := ImportSync{ProjectID: id, Key: "CND", TrackerURL: url}
	changes := count(t, s, "SELECT COUNT(*) FROM changes")
	if _, ok, err := s.SyncPressed(ctx, id, url); ok || err != nil {
		t.Fatalf("never pressed: %v %v", ok, err)
	}
	archived := ImportSync{ProjectID: old.Project.ID, Key: "OLD", TrackerURL: url}
	rc, err = s.ArchiveProject(ctx, testOp("a"), "OLD")
	want(t, rc, err, StatusDone, "")
	for _, c := range []struct {
		name    string
		g       ImportSync
		refusal string
	}{
		{"another address", ImportSync{ProjectID: id, Key: "CND", TrackerURL: "https://github.com/rocksolidlabs/other"}, RefusalProjectChanged},
		{"another key", ImportSync{ProjectID: id, Key: "TWO", TrackerURL: url}, RefusalProjectChanged},
		{"no project", ImportSync{ProjectID: "no-such-project", Key: "CND", TrackerURL: url}, RefusalProjectChanged},
		{"an archived project", archived, RefusalArchived},
	} {
		if err := s.RecordSyncPress(ctx, c.g, "R_1"); !isRefusal(err, c.refusal) {
			t.Errorf("a press of %s: %v, want %s", c.name, err, c.refusal)
		}
	}
	if n := count(t, s, "SELECT COUNT(*) FROM sync_presses"); n != 0 {
		t.Fatalf("%d presses kept from refused ones", n)
	}
	if err := s.RecordSyncPress(ctx, g, "R_1"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSyncPress(ctx, g, "R_2"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "SELECT COUNT(*) FROM changes"); n != changes+1 {
		t.Fatalf("%d changes rows written besides the archive's", n-changes-1)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, dir)
	for _, c := range []struct {
		id, url string
		want    bool
	}{{id, url, true}, {id, url + "/issues", false}, {two.Project.ID, url, false}, {two.Project.ID, "", false}} {
		got, ok, err := s.SyncPressed(ctx, c.id, c.url)
		if err != nil || ok != c.want || (ok && got.SpaceID != "R_2") {
			t.Errorf("%s at %q: %+v %v %v, want %v", c.id, c.url, got, ok, err, c.want)
		}
	}
	// A restore's copy: the press is the instance's that made it.
	copyDir := restoredDir(t)
	if err := s.Snapshot(ctx, filepath.Join(copyDir, File)); err != nil {
		t.Fatal(err)
	}
	if err := Reissue(ctx, filepath.Join(copyDir, File)); err != nil {
		t.Fatal(err)
	}
	restored := openStore(t, copyDir)
	if _, ok, err := restored.SyncPressed(ctx, id, url); ok || err != nil {
		t.Fatalf("the restored copy inherited the press: %v %v", ok, err)
	}
	if err := restored.RecordSyncPress(ctx, g, "R_3"); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := restored.SyncPressed(ctx, id, url); !ok || err != nil || got.SpaceID != "R_3" {
		t.Fatalf("the restored copy's own press: %+v %v %v", got, ok, err)
	}
	other := url + "/issues"
	rc, err = s.EditProject(ctx, testOp("e"), "CND", ProjectEdit{TrackerURL: &other})
	want(t, rc, err, StatusDone, "")
	if _, ok, _ := s.SyncPressed(ctx, id, other); ok {
		t.Fatal("pressed at an address the press never synced")
	}
}

// asAnOlderConductorLeftIt takes from the closed store at dir what the
// additions made and sets its version: the database as a Conductor that
// does not know them wrote it.
func asAnOlderConductorLeftIt(t *testing.T, dir string, version int) {
	t.Helper()
	raw := openRaw(t, filepath.Join(dir, File))
	defer raw.Close()
	for _, stmt := range []string{"DROP TABLE sync_presses", "DROP TABLE project_makers", "DROP INDEX changes_external", fmt.Sprintf("UPDATE schema_version SET version = %d", version)} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

// What this Conductor adds to an older one's database is made as it opens,
// empty, with the version and every other row as they were, so the older
// one goes on writing it (#1347).
func TestAdditionsLeaveTheVersionAsItIs(t *testing.T) {
	dir := storeDir(t)
	s := openStore(t, dir)
	newProject(t, s, "CND")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	asAnOlderConductorLeftIt(t, dir, syncKeptSchema)
	s = openStore(t, dir)
	if ro, why := s.ReadOnly(); ro {
		t.Fatalf("read-only: %s", why)
	}
	for query, want := range map[string]int{
		"SELECT version FROM schema_version":  syncKeptSchema,
		"SELECT COUNT(*) FROM projects":       1,
		"SELECT COUNT(*) FROM sync_presses":   0,
		"SELECT COUNT(*) FROM project_makers": 0, // none is guessed
	} {
		if n := count(t, s, query); n != want {
			t.Errorf("%s: %d, want %d", query, n, want)
		}
	}
	fresh := openStore(t, storeDir(t))
	if got, want := schemaShape(t, s.db), schemaShape(t, fresh.db); !slices.Equal(got, want) {
		t.Fatalf("the schema:\n got %v\nwant %v", got, want)
	}
}

// A database main's builds of two days wrote as version 10, which no
// release did, is version 9 again once opened, with all it holds: a
// press kept in it, and its tickets for an older Conductor to change.
func TestAnUnpublishedVersionIsPutBack(t *testing.T) {
	ctx := context.Background()
	dir := storeDir(t)
	s := openStore(t, dir)
	url := "https://github.com/rocksolidlabs/conductor"
	rc, err := s.CreateProject(ctx, testOp("p"), NewProject{Key: "CND", Name: "CND", Tracker: "external", TrackerURL: url})
	want(t, rc, err, StatusDone, "")
	pv, _ := s.Project(ctx, "CND")
	if err := s.RecordSyncPress(ctx, ImportSync{ProjectID: pv.Project.ID, Key: "CND", TrackerURL: url}, "R_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE schema_version SET version = ?", unpublishedSchema); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, dir)
	if ro, why := s.ReadOnly(); ro {
		t.Fatalf("read-only: %s", why)
	}
	if n := count(t, s, "SELECT version FROM schema_version"); n != syncKeptSchema {
		t.Fatalf("version %d", n)
	}
	if got, ok, err := s.SyncPressed(ctx, pv.Project.ID, url); !ok || err != nil || got.SpaceID != "R_1" {
		t.Fatalf("the press kept: %+v %v %v", got, ok, err)
	}
}

// A database an older Conductor made, opened read-only (another holds it),
// has no table of the additions: no press is found in it, and it says so
// without an error.
func TestAReadOnlyDatabaseWithoutTheAdditions(t *testing.T) {
	ctx := context.Background()
	dir := storeDir(t)
	s := openStore(t, dir)
	newProject(t, s, "CND")
	pv, _ := s.Project(ctx, "CND")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	asAnOlderConductorLeftIt(t, dir, syncKeptSchema)
	if err := os.Chmod(filepath.Join(dir, File), 0o400); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if ro, _ := s.ReadOnly(); !ro {
		t.Skip("this account writes a file with no write permission")
	}
	if _, ok, err := s.SyncPressed(ctx, pv.Project.ID, "https://github.com/rocksolidlabs/conductor"); ok || err != nil {
		t.Fatalf("a press: %v %v", ok, err)
	}
	if imports, err := s.SyncImports(ctx, pv.Project.ID); !imports || err != nil {
		t.Fatalf("imports: %v %v", imports, err)
	}
}

// restoredDir is a fresh store directory, made, for a restore's copy.
func restoredDir(t *testing.T) string {
	t.Helper()
	dir := storeDir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
