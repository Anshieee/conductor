package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/rocksolidlabs/conductor/internal/gitcli"
)

// The remote of a ticket's pull request: the project's own, as the person's
// git reads it, on github.com alone. Its address may hold a password, so
// nothing git or gh says leaves here but through say.

type pullRemote struct {
	folder, name, repository string
	env                      map[string]string
	secrets                  []string
}

var (
	// githubRemote is a remote's address on github.com, over https or ssh,
	// with whatever sign-in it holds; its groups are the owner and the name.
	githubRemote = regexp.MustCompile(`(?i)^(?:https://(?:[^/\s]*@)?github\.com(?::443)?/|ssh://git@(?:github\.com(?::22)?|ssh\.github\.com:443)/|git@github\.com:/?)([a-z0-9_-]+)/([a-z0-9._-]+?)(?:\.git)?/?$`)
	addressLogin = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/'"]*@`)
	githubToken  = regexp.MustCompile(`\b(?:gh[a-z]_[A-Za-z0-9_]{16,}|github_pat_[A-Za-z0-9_]{16,})`)
)

// pullRemote reads the remote of the folder's repository: origin, else its
// only one.
func (s *Server) pullRemote(ctx context.Context, folder string, env map[string]string) (pullRemote, error) {
	p := pullRemote{env: env}
	dir, err := s.resolveCwd(folder)
	if err != nil {
		return p, refusedf("The project's folder cannot be used: %s.", err)
	}
	p.folder = dir
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		p.secrets = append(p.secrets, env[name])
	}
	for name, v := range env {
		if strings.HasSuffix(strings.ToLower(name), "_proxy") {
			p.secrets = append(p.secrets, addressSecrets(v)...)
		}
	}
	names, said, err := p.git(ctx, "remote")
	if err != nil {
		return p, refusedf("The project's remotes could not be read: %s", p.say(said, err))
	}
	list := strings.Fields(names)
	switch {
	case slices.Contains(list, "origin"):
		p.name = "origin"
	case len(list) == 1:
		p.name = list[0]
	case len(list) == 0:
		return p, refusedf("The project's repository has no remote. Add its GitHub repository as origin (git remote add origin …).")
	default:
		return p, refusedf("The project's repository has several remotes and none is named origin. Name the one to use origin.")
	}
	if !gitcli.ValidRemote(p.name) {
		return p, refusedf("The project's remote has a name that cannot be used. Name it origin.")
	}
	from, said, err := p.git(ctx, "remote", "get-url", "--all", "--", p.name)
	if err != nil {
		return p, refusedf("The remote %s could not be read: %s", p.name, p.say(said, err))
	}
	to, said, err := p.git(ctx, "remote", "get-url", "--push", "--all", "--", p.name)
	if err != nil {
		return p, refusedf("The remote %s could not be read: %s", p.name, p.say(said, err))
	}
	// git reads from the first address and pushes to every one it lists.
	where := strings.Split(strings.TrimSpace(to), "\n")
	fetch, _, _ := strings.Cut(from, "\n")
	for _, addr := range append(where, fetch) {
		p.secrets = append(p.secrets, addressSecrets(addr)...)
		m := githubRemote.FindStringSubmatch(strings.TrimSpace(addr))
		if m == nil || strings.Trim(m[2], ".") == "" {
			return p, refusedf("The remote %s is not on github.com. Conductor opens pull requests on GitHub alone.", p.name)
		}
		repository := m[1] + "/" + m[2]
		if p.repository != "" && !strings.EqualFold(p.repository, repository) || len(where) > 1 {
			p.repository = ""
			return p, refusedf("The remote %s reads from one place and pushes to another. Give it one address, that of the repository the pull request is for.", p.name)
		}
		p.repository = repository
	}
	return p, nil
}

// addressSecrets is the secrets an address holds: its password, and a name alone
// (a token is given as one), as written and decoded.
func addressSecrets(addr string) []string {
	_, rest, ok := strings.Cut(addr, "://")
	if !ok {
		return nil
	}
	rest, _, _ = strings.Cut(rest, "/")
	i := strings.LastIndex(rest, "@")
	if i < 0 {
		return nil
	}
	secret := rest[:i]
	if _, pass, ok := strings.Cut(secret, ":"); ok && pass != "" {
		secret = pass
	}
	out := []string{secret}
	if plain, err := url.PathUnescape(secret); err == nil {
		out = append(out, plain)
	}
	return out
}

// say is what git or gh said, safe to show: with no sign-in in it, its last
// lines on one, bounded; how it ended when it said nothing.
func (p pullRemote) say(said string, err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "it did not answer in time."
	}
	if strings.TrimSpace(said) == "" && err != nil {
		said = err.Error()
	}
	for _, secret := range p.secrets {
		if len(secret) > 3 && secret != "git" {
			said = strings.ReplaceAll(said, secret, "…")
		}
	}
	said = addressLogin.ReplaceAllString(said, "$1")
	said = githubToken.ReplaceAllString(said, "…")
	var lines []string
	for l := range strings.Lines(said) {
		if l = oneLine(strings.ToValidUTF8(l, "")); l != "" && !strings.HasPrefix(l, "hint:") {
			lines = append(lines, l)
		}
	}
	return cutRunes(strings.Join(lines[max(0, len(lines)-6):], " "), 600)
}

func (p pullRemote) git(ctx context.Context, args ...string) (out, said string, err error) {
	ctx, cancel := context.WithTimeout(ctx, pullReadTimeout)
	defer cancel()
	return gitcli.PersonGit(ctx, p.folder, p.env, args...)
}

func (p pullRemote) gh(ctx context.Context, stdin string, args ...string) (out, said string, err error) {
	ctx, cancel := context.WithTimeout(ctx, pullReadTimeout)
	defer cancel()
	return gitcli.GH(ctx, p.env, stdin, args...)
}

// signIn is the words for a git that could not sign in, "" for another
// failure.
func (p pullRemote) signIn(said string) string {
	low := strings.ToLower(said)
	for _, sign := range []string{"terminal prompts disabled", "could not read username", "could not read password", "authentication failed", "permission denied (", "host key verification failed"} {
		if strings.Contains(low, sign) {
			return "Your git could not sign in to GitHub without asking. Sign it in once in a terminal (gh auth login, then gh auth setup-git), then press again. "
		}
	}
	return ""
}

// heads asks the remote for the branch it merges into and for the ticket's
// branches (key, in lower case, or beginning with it and a dash), each with
// its commit.
func (p pullRemote) heads(ctx context.Context, key string) (base string, heads map[string]string, err error) {
	out, said, err := p.git(ctx, "ls-remote", "--symref", p.name, "HEAD", "refs/heads/"+key, "refs/heads/"+key+"-*")
	if err != nil {
		return "", nil, refusedf("%s could not be read, so nothing was pushed. %sgit said: %s", p.repository, p.signIn(said), p.say(said, err))
	}
	heads = map[string]string{}
	for l := range strings.Lines(out) {
		what, ref, _ := strings.Cut(strings.TrimRight(l, "\r\n"), "\t")
		if to, ok := strings.CutPrefix(what, "ref: refs/heads/"); ok && ref == "HEAD" {
			base = to
		}
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok && (name == key || strings.HasPrefix(name, key+"-")) {
			heads[name] = what
		}
	}
	if base == "" {
		return "", nil, refusedf("%s has no branch to merge into yet. Push its first branch, then press again.", p.repository)
	}
	return base, heads, nil
}

// unpublished counts the commits up to base, the one the crew began from,
// that no branch of the remote has, as the folder last saw them.
func (p pullRemote) unpublished(ctx context.Context, base string) (int, error) {
	out, err := gitcli.Run(ctx, p.folder, "rev-list", "--count", base, "--not", "--remotes="+p.name)
	if err != nil {
		return 0, refusedf("The commit %.7s, which the crew began from, could not be read: %s", base, p.say("", err))
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// push pushes the commit to the new branch.
func (p pullRemote) push(ctx context.Context, commit, branch string) error {
	ctx, cancel := context.WithTimeout(ctx, pullPushTimeout)
	defer cancel()
	said, err := gitcli.PushOne(ctx, p.folder, p.env, p.name, commit, branch)
	if err != nil {
		return refusedf("The change was not pushed to %s. %sgit said: %s", p.repository, p.signIn(said), p.say(said, err))
	}
	return nil
}

// noGH is a gh that is not there or not signed in: the press goes on
// without it.
type noGH string

func (n noGH) Error() string { return string(n) }

// ghMissing is a noGH's words, "" for any other error or none.
func ghMissing(err error) string {
	var n noGH
	errors.As(err, &n)
	return string(n)
}

// ghFailed is the error of a gh that failed.
func (p pullRemote) ghFailed(doing, said string, err error) error {
	var exit *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return noGH("GitHub's command line tool, gh, is not installed on this server.")
	case strings.Contains(said, "gh auth login"), errors.As(err, &exit) && exit.ExitCode() == 4:
		return noGH("GitHub's command line tool, gh, is not signed in on this server.")
	}
	return refusedf("%s gh said: %s", doing, p.say(said, err))
}

// pullOf is the address of the pull request that holds the commit among
// those by and what name (--head a branch, --search the commit), "" for
// none. One closed and not merged is a refusal: a second is never
// made of the same change.
func (p pullRemote) pullOf(ctx context.Context, commit, by, what string) (string, error) {
	args := []string{"pr", "list", "--repo", "github.com/" + p.repository, by, what, "--state", "all", "--limit", "10",
		"--json", "url,state,headRefOid,isCrossRepository,commits"}
	out, said, err := p.gh(ctx, "", args...)
	if err != nil {
		return "", p.ghFailed("GitHub could not be asked for the change's pull request, so none was opened. Press again.", said, err)
	}
	var pulls []struct {
		URL     string `json:"url"`
		State   string `json:"state"`
		Head    string `json:"headRefOid"`
		Fork    bool   `json:"isCrossRepository"`
		Commits []struct {
			OID string `json:"oid"`
		} `json:"commits"`
	}
	if err := json.Unmarshal([]byte(out), &pulls); err != nil {
		return "", refusedf("gh's list of pull requests could not be read, so none was opened. Bring gh up to date, then press again.")
	}
	closed := ""
	for _, pr := range pulls {
		if pr.Fork || !pullAddress.MatchString(pr.URL) || pr.Head != commit && !slices.ContainsFunc(pr.Commits, func(c struct {
			OID string `json:"oid"`
		}) bool {
			return c.OID == commit
		}) {
			continue
		}
		if pr.State != "CLOSED" {
			return pr.URL, nil
		}
		closed = pr.URL
	}
	if closed != "" {
		return "", refusedf("This change's pull request was closed on GitHub: %s. Open it again there; a second one is not made.", closed)
	}
	return "", nil
}

// create opens the pull request, its title and text given on gh's standard
// input. gh pr create takes a title as an argument alone, so this is gh's
// api call, which names the repository and the branch as that one does.
func (p pullRemote) create(ctx context.Context, base, branch string, body pullBody) (string, error) {
	in, err := json.Marshal(map[string]string{"title": body.Title, "body": body.Text, "head": branch, "base": base})
	if err != nil {
		return "", err
	}
	out, said, err := p.gh(ctx, string(in), "api", "--hostname", "github.com", "--method", "POST", "repos/"+p.repository+"/pulls", "--input", "-")
	if err != nil {
		return "", p.ghFailed("The change is pushed to the branch "+branch+", but its pull request was not opened. Press again.", said, err)
	}
	var made struct {
		URL string `json:"html_url"`
	}
	if err := json.Unmarshal([]byte(out), &made); err != nil || !pullAddress.MatchString(made.URL) {
		return "", refusedf("The change is pushed to the branch %s, but gh did not say where its pull request is. Press again: it finds it.", branch)
	}
	return made.URL, nil
}
