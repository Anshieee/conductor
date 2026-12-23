// Package oldcopy keeps a database as it was before Conductor converts it
// to a version of its own (#1347). A conversion cannot be taken back and an
// older Conductor cannot write what it leaves, so the copy is made first,
// by Conductor, and nobody is asked to make one.
package oldcopy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Dir is the folder of the copies, beside the database they are of. An
// export leaves it out (internal/export).
const Dir = "before-update"

// Kept is how many copies of a database are kept, the newest.
const Kept = 3

// now is time.Now, which a test replaces.
var now = time.Now

// Make copies the database at path, which is at the version given, into Dir,
// and then removes its copies past the newest Kept. snapshot writes the copy
// to the file it is given, which is not there yet. An error means there is no
// copy, so the caller converts nothing; a copy past Kept that cannot be
// removed is no error, and goes with the next.
func Make(path string, version int, snapshot func(dst string) error) error {
	dir, name := filepath.Join(filepath.Dir(path), Dir), filepath.Base(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// The time first, so the names sort by age.
	to := filepath.Join(dir, fmt.Sprintf("%s-v%d-%s", now().UTC().Format("20060102T150405.000Z"), version, name))
	part := to + ".tmp"
	if err := os.Remove(part); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	err := snapshot(part)
	if err == nil {
		err = sync(part)
	}
	if err == nil {
		err = os.Rename(part, to)
	}
	if err != nil {
		_ = os.Remove(part)
		return err
	}
	prune(dir, name, filepath.Base(to))
	return nil
}

// sync has the file's bytes on the disk.
func sync(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// prune removes the copies of the database called name past the newest Kept,
// never made, the one just made (a clock set back sorts it first), and what
// a copy that did not end left.
func prune(dir, name, made string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var copies []string
	for _, e := range entries {
		switch n := e.Name(); {
		case strings.HasSuffix(n, "-"+name+".tmp"):
			_ = os.Remove(filepath.Join(dir, n))
		case strings.HasSuffix(n, "-"+name) && n != made:
			copies = append(copies, n)
		}
	}
	slices.Sort(copies)
	for _, n := range copies[:max(0, len(copies)-(Kept-1))] {
		_ = os.Remove(filepath.Join(dir, n))
	}
}
