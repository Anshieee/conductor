package cli

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/agents"
	"github.com/rocksolidlabs/conductor/internal/export"
)

// failedStart runs a start that fails on the data directory dir, with
// --print-listen or without, and returns its exit code; what it says and
// prints is the same either way.
func failedStart(t *testing.T, dir string, printListen bool) int {
	t.Helper()
	cfg := writeServeConfig(t, realTempDir(t), fmt.Sprintf(`{"dataDir":%q}`, dir))
	args := []string{"--listen", "127.0.0.1:0", "--config", cfg}
	if printListen {
		args = append(args, "--print-listen")
	}
	// A start that should have failed and serves ends with the test's bound.
	ctx, cancel := context.WithTimeout(context.Background(), serveStartWait)
	defer cancel()
	var out, logs syncBuffer
	code, err := runServe(ctx, args, strings.NewReader(""), &out, &logs)
	if err == nil {
		t.Fatalf("the start did not fail (code %d):\n%s", code, logs.String())
	}
	if out.String() != "" {
		t.Fatalf("a start that failed printed on stdout: %q", out.String())
	}
	return code
}

// wantCodes checks the exit code with --print-listen, and that without it
// the start exits 1 as ever.
func wantCodes(t *testing.T, dir string, want int) {
	t.Helper()
	if got := failedStart(t, dir, true); got != want {
		t.Errorf("with --print-listen: exit code %d, want %d", got, want)
	}
	if got := failedStart(t, dir, false); got != 1 {
		t.Errorf("without --print-listen: exit code %d, want 1", got)
	}
}

// The parent that reads --print-listen (the desktop app) learns by the exit
// code why the data directory stopped the start; everyone else gets 1.
func TestServeExitCodeSaysWhyTheDataDirStoppedIt(t *testing.T) {
	setup := func(t *testing.T) string {
		clearConductorEnv(t)
		t.Cleanup(agents.ForgetBinary())
		return realTempDir(t)
	}
	t.Run("a folder without permissions", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root opens a folder of mode 000")
		}
		dir := setup(t)
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		wantCodes(t, dir, exitDataDir)
	})
	t.Run("a file in the folder's place", func(t *testing.T) {
		file := filepath.Join(setup(t), "data")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		wantCodes(t, file, exitDataDir)
	})
	t.Run("a reserved folder", func(t *testing.T) {
		dir := setup(t)
		res, err := export.Reserve(dir, export.HolderRestore)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Release()
		wantCodes(t, dir, exitDataDirReserved)
	})
	t.Run("a full disk as the folder is reserved", func(t *testing.T) {
		dir := setup(t)
		old := reserveDataDir
		t.Cleanup(func() { reserveDataDir = old })
		reserveDataDir = func(dir string, _ export.Holder) (*export.Reservation, error) {
			return nil, &fs.PathError{Op: "write", Path: dir, Err: syscall.ENOSPC}
		}
		wantCodes(t, dir, exitDiskFull)
	})
	// The hook assets are written into the data directory too, some of them
	// larger than what the steps before wrote.
	t.Run("a full disk as the hook assets are written", func(t *testing.T) {
		dir := setup(t)
		old := writeAssets
		t.Cleanup(func() { writeAssets = old })
		writeAssets = func(dir, _ string) error {
			return fmt.Errorf("write: %w", &fs.PathError{Op: "write", Path: dir, Err: syscall.ENOSPC})
		}
		wantCodes(t, dir, exitDiskFull)
	})
	// A permission refused elsewhere is never blamed on the folder.
	t.Run("a config file that cannot be read", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a file of mode 000")
		}
		cfg := writeServeConfig(t, setup(t), `{}`)
		if err := os.Chmod(cfg, 0); err != nil {
			t.Fatal(err)
		}
		var out, logs syncBuffer
		code, err := runServe(context.Background(), []string{"--listen", "127.0.0.1:0", "--config", cfg, "--print-listen"}, strings.NewReader(""), &out, &logs)
		if code != 1 || err == nil {
			t.Fatalf("exit code %d (%v), want 1", code, err)
		}
	})
}
