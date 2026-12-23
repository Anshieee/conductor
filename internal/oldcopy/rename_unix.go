//go:build unix

package oldcopy

import (
	"errors"
	"os"
	"path/filepath"
)

// rename gives the copy its name, and returns once the name is on the disk:
// a file's own sync does not carry its directory's entry, nor the
// directory's that of the one it is in, which may be new.
func rename(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	dir := filepath.Dir(to)
	return errors.Join(syncDir(dir), syncDir(filepath.Dir(dir)))
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
