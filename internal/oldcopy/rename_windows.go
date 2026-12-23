//go:build windows

package oldcopy

import "golang.org/x/sys/windows"

// rename gives the copy its name, and returns once the name is on the disk:
// a directory cannot be flushed on Windows, so the move is written through.
func rename(from, to string) error {
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(src, dst, windows.MOVEFILE_WRITE_THROUGH)
}
