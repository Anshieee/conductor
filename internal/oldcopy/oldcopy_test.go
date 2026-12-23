package oldcopy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// names are the files in the copies' folder of the database at path.
func names(t *testing.T, path string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(filepath.Dir(path), Dir))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func write(text string) func(string) error {
	return func(dst string) error { return os.WriteFile(dst, []byte(text), 0o600) }
}

// The newest three copies of a database are kept, another database's in the
// same folder left alone, and the one just made is never the one removed,
// though the clock was set back.
func TestTheNewestThreeAreKept(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	now = func() time.Time { return at }
	t.Cleanup(func() { now = time.Now })
	path := filepath.Join(t.TempDir(), "a.sqlite")
	other := filepath.Join(filepath.Dir(path), "b.sqlite")
	if err := Make(other, 1, write("other")); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		at = at.Add(time.Minute)
		if err := Make(path, 4+i, write("a")); err != nil {
			t.Fatal(err)
		}
	}
	want := "20261223T080000.000Z-v1-b.sqlite 20261223T080300.000Z-v6-a.sqlite 20261223T080400.000Z-v7-a.sqlite 20261223T080500.000Z-v8-a.sqlite"
	if got := strings.Join(names(t, path), " "); got != want {
		t.Fatalf("kept %s\nwant %s", got, want)
	}
	at = at.Add(-time.Hour)
	if err := Make(path, 9, write("a")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(t, path), " "); !strings.HasPrefix(got, "20261223T070500.000Z-v9-a.sqlite ") || strings.Count(got, "-a.sqlite") != Kept {
		t.Fatalf("the clock set back: kept %s", got)
	}
}

// A copy that fails is an error, and leaves neither a part of itself nor the
// copies before it changed.
func TestACopyThatFailsLeavesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sqlite")
	if err := Make(path, 1, write("whole")); err != nil {
		t.Fatal(err)
	}
	before := names(t, path)
	full := errors.New("the disk is full")
	if err := Make(path, 2, func(dst string) error { return errors.Join(write("par")(dst), full) }); !errors.Is(err, full) {
		t.Fatalf("got %v", err)
	}
	if got := names(t, path); len(got) != 1 || got[0] != before[0] {
		t.Fatalf("left %v, was %v", got, before)
	}
}
