package api

import (
	"os"
	"syscall"
)

// memoryTemp puts the tests' temporary folders in memory (/dev/shm) and
// returns what takes them away: every server a test makes syncs its stores to
// disk, and on a busy disk that was half of the package's time. What a sync
// keeps is tested where the stores are. The disk stays in use when TMPDIR
// is set, or when the memory file system is small, runs no program or
// cannot be written.
func memoryTemp() (remove func()) {
	const (
		shm    = "/dev/shm"
		noExec = 0x8 // ST_NOEXEC of statfs(2)
		room   = 4 << 30
	)
	remove = func() {}
	var fs syscall.Statfs_t
	if os.Getenv("TMPDIR") != "" || syscall.Statfs(shm, &fs) != nil || fs.Flags&noExec != 0 || fs.Bavail*uint64(fs.Bsize) < room {
		return remove
	}
	dir, err := os.MkdirTemp(shm, "conductor-api-")
	if err != nil {
		return remove
	}
	os.Setenv("TMPDIR", dir)
	return func() { os.RemoveAll(dir) }
}
