package gitcli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"strings"
)

// The person's own git and gh, for a ticket's pull request (#1333). The
// server's other git has no network and no credential helper (Run); these
// run as Alone's Person does, in a session of their own with no terminal,
// their whole process group ended with them or at ctx's end, so that a
// sign-in that would ask fails and never waits. env is the person's
// environment (crew.PersonEnvironment). What they print may name an
// address with its password: the caller scrubs it before anybody or a log
// sees it.

// maxSaid bounds what is kept of an error stream.
const maxSaid = 16 << 10

// quiet is set over the person's environment: nobody answers a prompt.
var quiet = map[string]string{
	"GIT_TERMINAL_PROMPT": "0",
	"SSH_ASKPASS_REQUIRE": "never",
	"GCM_INTERACTIVE":     "never",
}

// PersonGit runs git with args in dir as the person's own: its output,
// at most 1 MiB, and what it said on its error stream.
func PersonGit(ctx context.Context, dir string, env map[string]string, args ...string) (out, said string, err error) {
	set := personEnv()
	maps.Copy(set, env)
	maps.Copy(set, quiet)
	return capture(ctx, func(stdout, stderr io.Writer) error {
		return execAlone(ctx, dir, append(personArgs(), args...), set, stdout, stderr)
	})
}

var (
	remoteName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]*$`)
	commitID   = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	branchName = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// ValidRemote reports whether name is a remote's name PushOne takes: never
// an option, an address or a path.
func ValidRemote(name string) bool {
	return remoteName.MatchString(name) && !strings.Contains(name, "..")
}

// PushOne pushes the commit to the branch of the remote with the person's
// own git, and nothing else: one refspec with no force, and what their
// settings could add to it (tags, submodules, a mirror) turned off. A
// branch that is there at a commit this one does not follow is refused by
// git. It answers what git said.
func PushOne(ctx context.Context, dir string, env map[string]string, remote, commit, branch string) (said string, err error) {
	if !ValidRemote(remote) || !commitID.MatchString(commit) || !branchName.MatchString(branch) {
		return "", fmt.Errorf("git push: not a remote, a commit and a branch: %q %q %q", remote, commit, branch)
	}
	_, said, err = PersonGit(ctx, dir, env, "-c", "remote."+remote+".mirror=false",
		"push", "--no-follow-tags", "--recurse-submodules=no", remote, commit+":refs/heads/"+branch)
	return said, err
}

// GH runs the person's own gh with args, stdin on its standard input ("" for
// none): what a person wrote is given to it there, never as an argument. It
// asks nothing and runs in no repository; its sign-in is its own. The error
// is exec.ErrNotFound where there is no gh.
func GH(ctx context.Context, env map[string]string, stdin string, args ...string) (out, said string, err error) {
	set := maps.Clone(env)
	if set == nil {
		set = map[string]string{}
	}
	maps.Copy(set, quiet)
	for _, name := range []string{"GH_DEBUG", "GH_FORCE_TTY", "GH_HOST", "GH_REPO"} {
		delete(set, name)
	}
	maps.Copy(set, map[string]string{"GH_PROMPT_DISABLED": "1", "GH_NO_UPDATE_NOTIFIER": "1", "GH_SPINNER_DISABLED": "1", "NO_COLOR": "1", "CLICOLOR_FORCE": "0", "LC_ALL": "C"})
	return capture(ctx, func(stdout, stderr io.Writer) error {
		var in io.Reader
		if stdin != "" {
			in = strings.NewReader(stdin)
		}
		return execAloneAs(ctx, "gh", os.TempDir(), args, set, in, stdout, stderr)
	})
}

// capture runs f with bounded writers and answers what each kept.
func capture(ctx context.Context, f func(stdout, stderr io.Writer) error) (out, said string, err error) {
	o, e := &bounded{n: maxAloneOut, over: func() {}}, &Head{N: maxSaid}
	err = f(o, e)
	switch {
	case ctx.Err() != nil:
		return "", e.String(), ctx.Err()
	case err != nil:
		return string(o.buf), e.String(), err
	case o.past:
		return "", e.String(), ErrOutputLimit
	}
	return string(o.buf), e.String(), nil
}
