//go:build unix

package gitcli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// PushOne takes a remote's name, one full commit and a plain branch, and
// nothing an argument could turn into another ref, a force or an option.
func TestPushOneTakesOneCommitAndOneBranch(t *testing.T) {
	commit := strings.Repeat("a", 40)
	for _, c := range [][3]string{
		{"--force", commit, "b"}, {"https://github.com/a/b", commit, "b"}, {"../x", commit, "b"},
		{"origin", "HEAD", "b"}, {"origin", "+" + commit, "b"}, {"origin", "", "b"},
		{"origin", commit, "b:refs/heads/main"}, {"origin", commit, "refs/x"}, {"origin", commit, ""}, {"origin", commit, "-b"},
	} {
		if _, err := PushOne(t.Context(), t.TempDir(), nil, c[0], c[1], c[2]); err == nil || !strings.Contains(err.Error(), "not a remote, a commit and a branch") {
			t.Fatalf("%q: %v", c, err)
		}
	}
}

// gh gets what a person wrote on its standard input, no terminal and no
// prompt, and none of the settings that would send it elsewhere; one that
// hangs ends with its bound, and one that is not there says so.
func TestGHRunsWithNobodyToAsk(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	if _, _, err := GH(t.Context(), nil, "", "version"); !errors.Is(err, exec.ErrNotFound) {
		t.Skipf("a gh is in the system's own folders: %v", err)
	}
	stub := "#!/bin/sh\n[ \"$1\" = hang ] && exec sleep 60\necho \"$GH_PROMPT_DISABLED|$GH_REPO|$GH_HOST|$MINE|$1\"\ncat\n(: </dev/tty) 2>/dev/null && echo terminal\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	out, _, err := GH(t.Context(), map[string]string{"GH_REPO": "x/y", "GH_HOST": "h", "MINE": "kept"}, "$(a) `b`", "one two")
	if err != nil || out != "1|||kept|one two\n$(a) `b`" {
		t.Fatalf("%q %v", out, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, _, err := GH(ctx, nil, "", "hang"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a gh that hangs: %v", err)
	}
}
