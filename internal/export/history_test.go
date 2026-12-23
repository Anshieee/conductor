package export_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/export"
	"github.com/rocksolidlabs/conductor/internal/oldcopy"
)

// The history's index (docs/plans/history.md) is derived: an export
// leaves it out, with the file a damaged one was moved to and the history's
// owner lock, and a restore refuses an archive that holds any of them;
// the session records and their counter ride in the archive.
func TestTheIndexIsLeftOutOfAnExportAndRefusedInOne(t *testing.T) {
	f := newFixture(t)
	for rel, content := range map[string]string{
		"history/index.sqlite":                   "SQLite format 3",
		"history/index.sqlite-wal":               "wal",
		"history/index.sqlite.damaged":           "junk",
		"history/owner.lock":                     "pid 1",
		"history/state.json":                     `{"v":1,"seq":64}`,
		"history/sessions/0123456789abcdef.json": `{"v":1,"id":"0123456789abcdef"}`,
	} {
		put(t, f.dir, rel, content)
	}
	b, m := archive(t, f.source())
	left := map[string]string{}
	for _, l := range m.Left {
		left[l.Path] = l.Why
	}
	for p, why := range map[string]string{
		"history/index.sqlite":         export.WhyDerived,
		"history/index.sqlite-wal":     export.WhyTemporary,
		"history/index.sqlite.damaged": export.WhyDerived,
		"history/owner.lock":           export.WhyLock,
	} {
		if left[p] != why {
			t.Errorf("%s: left %q, not %q", p, left[p], why)
		}
	}
	names, _ := entries(t, b)
	for _, name := range names {
		if strings.Contains(name, "index.sqlite") || strings.HasSuffix(name, "owner.lock") {
			t.Errorf("the archive holds %s", name)
		}
	}
	for _, want := range []string{"history/state.json", "history/sessions/0123456789abcdef.json"} {
		if !slices.Contains(names, export.DataDir+want) {
			t.Errorf("the archive does not hold %s: %v", want, names)
		}
	}
	for _, rel := range []string{"history/index.sqlite", "History/Index.SQLITE", "history/index.sqlite.damaged", "history/owner.lock"} {
		refused(t, craft(t, [2]string{"crews/team.json", "{}"}, [2]string{rel, "x"}), "which no restore takes")
	}
}

// The copies from before an update are left out of an export, and taken
// where an older Conductor's export holds them (#1347): it does not know
// them, and its archive is as good as any.
func TestOldCopiesAreLeftOutOfAnExportAndTakenFromOne(t *testing.T) {
	f := newFixture(t)
	copies := []string{"dispatch/" + oldcopy.Dir + "/20261223T080000.000Z-v8-dispatch.sqlite", "runs/" + oldcopy.Dir + "/20261223T080000.000Z-v16-managed.sqlite"}
	for _, rel := range copies {
		put(t, f.dir, rel, "SQLite format 3")
	}
	b, m := archive(t, f.source())
	left := map[string]string{}
	for _, l := range m.Left {
		left[l.Path] = l.Why
	}
	names, _ := entries(t, b)
	for i, dir := range []string{"dispatch/" + oldcopy.Dir + "/", "runs/" + oldcopy.Dir + "/"} {
		if left[dir] != export.WhyOldCopy || slices.Contains(names, export.DataDir+copies[i]) {
			t.Errorf("%s: left %q, the archive holds %v", dir, left[dir], names)
		}
	}
	dir := filepath.Join(t.TempDir(), "data")
	if _, err := restore(craft(t, [2]string{"crews/team.json", "{}"}, [2]string{copies[0], "x"}), dir); err != nil {
		t.Fatalf("an older Conductor's export: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(copies[0]))); err != nil {
		t.Fatal(err)
	}
}
