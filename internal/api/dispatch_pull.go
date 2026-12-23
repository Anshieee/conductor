package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rocksolidlabs/conductor/internal/crew"
	"github.com/rocksolidlabs/conductor/internal/crew/ledger"
	"github.com/rocksolidlabs/conductor/internal/dispatch"
	"github.com/rocksolidlabs/conductor/internal/gitcli"
)

// A ticket's pull request (#1333): the change its crew finished with and its
// checker approved, pushed to a branch of its own and opened on GitHub by
// one press of the operator's, with the person's own git and their
// signed-in gh, never a token of Conductor's. The title and the text are
// made from the done lines and the checks, shown before the press, and are
// what the press sends. What finds the pull request again is GitHub, asked
// by the commit; so a press sent twice, or after a lost answer, makes no
// second one.

const (
	// maxPullTitle and maxPullText bound the title, in characters, and the
	// text, in bytes, under GitHub's own (256 and 65,536 characters).
	maxPullTitle = 256
	maxPullText  = 60 << 10
	// maxPullForm bounds the address of GitHub's form, which refuses a
	// longer one: the text is cut to fit.
	maxPullForm = 7500
	// maxPullRuns bounds the runs of a chain looked through for the attempt
	// whose commit was approved.
	maxPullRuns = 20

	pullReadTimeout = 45 * time.Second
	// pullPushTimeout is longer: the person's own pre-push hook runs in it.
	pullPushTimeout = 5 * time.Minute
	// PullRequestTimeout bounds a press whole, its wait for another of the
	// same ticket among it.
	PullRequestTimeout = 10 * time.Minute

	pullRefused = "pull_request_refused"
)

// pullOffer is a ticket's pull request before the press, or, with URL, the
// one its change has. Unpublished counts the commits the crew began from
// that the remote does not have, which the press publishes too. Refused
// says why it cannot be opened, in words.
type pullOffer struct {
	Candidate   string `json:"candidate,omitempty"`
	Repository  string `json:"repository,omitempty"`
	Title       string `json:"title,omitempty"`
	Text        string `json:"text,omitempty"`
	Unpublished int    `json:"unpublished,omitempty"`
	URL         string `json:"url,omitempty"`
	Refused     string `json:"refused,omitempty"`
}

// pullBody is the press: the change and the repository the person was
// shown, and the title and text as they left them.
type pullBody struct {
	ByName     string `json:"byName,omitempty"`
	Candidate  string `json:"candidate"`
	Repository string `json:"repository"`
	Title      string `json:"title"`
	Text       string `json:"text"`
}

// pullOpened answers a press: State "opened" with the pull request's URL
// (Found for one that was there), or "form" with the address of GitHub's
// own form, filled in, and Why; Cut says the text did not fit it. Notice is
// what is left to the person, in words.
type pullOpened struct {
	State  string `json:"state"`
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
	Found  bool   `json:"found,omitempty"`
	Cut    bool   `json:"cut,omitempty"`
	Why    string `json:"why,omitempty"`
	Notice string `json:"notice,omitempty"`
}

// pullChange is the change a ticket's newest crew finished with.
type pullChange struct {
	candidate dispatch.Candidate
	folder    string
	base      string // the commit the crew began from
	lines     []crew.LineAnswer
	verified  *dispatch.Verified
}

// pullWords is a refusal said to the person as it is.
type pullWords string

func (r pullWords) Error() string { return string(r) }

func refusedf(format string, args ...any) error { return pullWords(fmt.Sprintf(format, args...)) }

// handleDispatchPullOffer answers the ticket's pull request before the
// press: {pullRequest}, null when its newest crew has not finished with an
// approved change. It reads the ledger and the project's git settings, and
// asks nothing of GitHub.
func (s *Server) handleDispatchPullOffer(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.dispatchStore(w)
	if !ok {
		return
	}
	key, ok := ticketKey(w, r)
	if !ok || !noQuery(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pullReadTimeout)
	defer cancel()
	tk, err := ds.Ticket(ctx, key)
	if err != nil {
		s.dispatchError(w, "ticket", err)
		return
	}
	var offer *pullOffer
	ch, err := s.pullChangeOf(ctx, ds, key)
	switch words := pullWords(""); {
	case errors.As(err, &words):
		offer = &pullOffer{Refused: string(words)}
	case err != nil:
		s.ticketRunsError(w, err)
		return
	case ch != nil:
		offer = &pullOffer{Candidate: ch.candidate.String(), URL: pullLinked(tk.Links, ch.candidate.Commit)}
		if offer.URL != "" {
			break
		}
		offer.Title, offer.Text = cutRunes(oneLine(tk.Title), maxPullTitle), pullText(key, ch)
		remote, err := s.pullRemote(ctx, ch.folder, crew.PersonEnvironment())
		if offer.Repository = remote.repository; err == nil {
			offer.Unpublished, err = remote.unpublished(ctx, ch.base)
		}
		if err != nil {
			offer.Refused = err.Error()
		}
	}
	writeDispatch(w, http.StatusOK, map[string]any{"pullRequest": offer})
}

// handleDispatchOpenPull is the press: the change pushed to a branch of its
// own and its pull request opened, linked to the ticket, which moves to In
// review: {pullRequest, ticket}. Without gh, or with it signed out, the
// branch is pushed and the answer is GitHub's form, filled in; the ticket
// stays as it is. 409 pull_request_refused says why nothing was opened.
func (s *Server) handleDispatchOpenPull(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.dispatchWriter(w)
	if !ok {
		return
	}
	key, ok := ticketKey(w, r)
	if !ok || !noQuery(w, r) {
		return
	}
	var body pullBody
	if err := decodeJSONLimit(w, r, &body, maxTicketBody); errors.Is(err, errBodyTooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "bound", fmt.Sprintf("the body is more than %d KiB", maxTicketBody>>10))
		return
	} else if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	body.Title = strings.TrimSpace(body.Title)
	switch {
	case body.Title == "" || utf8.RuneCountInString(body.Title) > maxPullTitle || strings.ContainsFunc(body.Title, unicode.IsControl):
		writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("the title is one line of 1 to %d characters", maxPullTitle))
		return
	case body.Repository == "":
		writeError(w, http.StatusBadRequest, "invalid_request", "repository is the one the offer named")
		return
	case len(body.Text) > maxPullText || strings.ContainsRune(body.Text, 0):
		writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("the text is at most %d KiB", maxPullText>>10))
		return
	}
	// A press goes on when its page is gone: the next one finds what it made.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), PullRequestTimeout)
	defer cancel()
	tk, err := ds.Ticket(ctx, key)
	if err != nil {
		s.dispatchError(w, "ticket", err)
		return
	}
	release, got := s.external.lock(ctx, "pull:"+tk.ID, PullRequestTimeout)
	if !got {
		writeError(w, http.StatusConflict, pullRefused, "Another press for this ticket is still at work. Try again in a minute.")
		return
	}
	defer release()
	out, err := s.openPull(ctx, ds, key, body, dispatch.Op{Actor: actorOf(r), By: body.ByName})
	switch words := pullWords(""); {
	case errors.As(err, &words):
		writeError(w, http.StatusConflict, pullRefused, string(words))
		return
	case err != nil:
		s.ticketRunsError(w, err)
		return
	}
	reply := map[string]any{"pullRequest": out}
	if tk, err := ds.Ticket(ctx, key); err == nil {
		reply["ticket"] = tk
	}
	writeDispatch(w, http.StatusOK, reply)
}

// openPull does the press, one at a time for a ticket. A refusal is
// pullWords; any other error is a store's.
func (s *Server) openPull(ctx context.Context, ds *dispatch.Store, key string, body pullBody, op dispatch.Op) (*pullOpened, error) {
	tk, err := ds.Ticket(ctx, key)
	if err != nil {
		return nil, err
	}
	project, _, _ := dispatch.ParseKey(key)
	pv, err := ds.Project(ctx, project)
	if err != nil {
		return nil, err
	}
	switch {
	case !tk.DeletedAt.IsZero():
		return nil, refusedf("%s is deleted: bring it back first.", key)
	case !pv.Project.ArchivedAt.IsZero():
		return nil, refusedf("The project %s is archived: unarchive it first.", project)
	case tk.Status == dispatch.TicketDone || tk.Status == dispatch.TicketCancelled:
		return nil, refusedf("%s is closed: open it again first.", key)
	}
	ch, err := s.pullChangeOf(ctx, ds, key)
	if err != nil {
		return nil, err
	}
	if ch == nil {
		return nil, refusedf("%s has no approved change: its last crew has not finished with one.", key)
	}
	if ch.candidate.String() != body.Candidate {
		return nil, refusedf("%s has another change since this page read it. Read the page again, then press.", key)
	}
	commit := ch.candidate.Commit
	if u := pullLinked(tk.Links, commit); u != "" {
		return &pullOpened{State: "opened", URL: u, Found: true}, nil
	}
	env := crew.PersonEnvironment()
	remote, err := s.pullRemote(ctx, ch.folder, env)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(remote.repository, body.Repository) {
		return nil, refusedf("The project's changes go to %s now, not %s as this page showed. Read the page again, then press.", remote.repository, cutRunes(oneLine(body.Repository), 140))
	}
	if _, err := gitcli.Run(ctx, ch.folder, "rev-parse", "--verify", "--quiet", commit+"^{commit}"); err != nil {
		return nil, refusedf("The commit %.7s is no longer in the project's folder, so it cannot be pushed.", commit)
	}
	base, heads, err := remote.heads(ctx, strings.ToLower(key))
	if err != nil {
		return nil, err
	}

	branch, pushed := pullBranch(key, tk.Title, commit, heads)
	if branch == base {
		return nil, refusedf("The branch would be %s, the one %s merges into, and nothing is pushed there. Change the ticket's title.", base, remote.repository)
	}
	// The change's own pull request, when an earlier press or the form made
	// it: GitHub's search finds it by its commit, whatever became of its
	// branch, but lags a few seconds, so the branch that holds the commit is
	// asked for too.
	found, err := remote.pullOf(ctx, commit, "--search", commit)
	if err == nil && found == "" && pushed {
		found, err = remote.pullOf(ctx, commit, "--head", branch)
	}
	noGH := ghMissing(err)
	if err != nil && noGH == "" {
		return nil, err
	}
	if found != "" {
		return s.linkPull(ctx, ds, key, ch.candidate, op, &pullOpened{State: "opened", URL: found, Found: true})
	}

	if !pushed {
		if err := remote.push(ctx, commit, branch); err != nil {
			return nil, err
		}
		s.log.Info("a ticket's change was pushed for its pull request", "ticket", key, "branch", branch, "commit", commit)
	}
	if noGH == "" {
		opened, err := remote.create(ctx, base, branch, body)
		if err != nil && ghMissing(err) == "" {
			// It may have been made and its answer lost.
			if found, ferr := remote.pullOf(ctx, commit, "--head", branch); ferr == nil && found != "" {
				opened, err = found, nil
			}
		}
		if noGH = ghMissing(err); err != nil && noGH == "" {
			return nil, err
		}
		if err == nil {
			s.log.Info("a ticket's pull request was opened", "ticket", key, "url", opened)
			return s.linkPull(ctx, ds, key, ch.candidate, op, &pullOpened{State: "opened", URL: opened, Branch: branch})
		}
	}
	form, cut := pullForm(remote.repository, base, branch, body.Title, body.Text)
	return &pullOpened{State: "form", URL: form, Branch: branch, Cut: cut, Why: noGH}, nil
}

// linkPull links the ticket to its pull request, as the delivery of its
// change, and moves it to In review from a state before that. The pull
// request is open whatever becomes of these: what was refused is said.
func (s *Server) linkPull(ctx context.Context, ds *dispatch.Store, key string, c dispatch.Candidate, op dispatch.Op, out *pullOpened) (*pullOpened, error) {
	notice := func(what string, rc dispatch.Receipt, err error) {
		words := rc.Error
		if err != nil {
			s.log.Warn("a ticket's pull request is open and the ticket was not changed", "ticket", key, "what", what, "err", err)
			words = "the store failed"
		} else if rc.Status == dispatch.StatusDone {
			return
		}
		out.Notice = strings.TrimSpace(out.Notice + " The pull request is open, but the ticket was not " + what + ": " + words + ".")
	}
	tk, err := ds.Ticket(ctx, key)
	if err != nil {
		notice("linked to it", dispatch.Receipt{}, err)
		return out, nil
	}
	if !slices.ContainsFunc(tk.Links, func(l dispatch.Link) bool { return l.Kind == dispatch.LinkDelivery && l.Ref == out.URL }) {
		l := dispatch.NewLink{Kind: dispatch.LinkDelivery, URL: out.URL, Candidate: c.String()}
		v, _, words, err := s.candidateVerified(ctx, c)
		rc := dispatch.Receipt{Error: words}
		if err == nil && v != nil {
			// The link is not read from GitHub here, as one a person adds is:
			// that read takes Settings' token, and this press never does.
			op.ID = rand.Text()
			rc, err = ds.AddLink(ctx, op, key, l, v)
		}
		notice("linked to it", rc, err)
	}
	if slices.Contains([]string{dispatch.TicketBacklog, dispatch.TicketReady, dispatch.TicketInProgress}, tk.Status) {
		status := dispatch.TicketInReview
		op.ID = rand.Text()
		rc, err := ds.EditTicket(ctx, op, key, dispatch.TicketEdit{Set: dispatch.TicketSet{Status: &status}})
		notice("moved to In review", rc, err)
	}
	return out, nil
}

// pullChangeOf is the change the ticket's newest crew finished with: the
// approved commit that holds every other approved one (in a comparison the
// selected result's), as the work attempt that made it. nil when that crew
// is at work, did not succeed or had no review; pullWords when the change
// cannot be a pull request.
func (s *Server) pullChangeOf(ctx context.Context, ds *dispatch.Store, key string) (*pullChange, error) {
	if s.ledger == nil {
		return nil, nil
	}
	launches, err := ds.Launches(ctx, key, dispatch.MaxLaunches)
	if err != nil {
		return nil, err
	}
	links, err := ds.Links(ctx, key)
	if err != nil {
		return nil, err
	}
	entries, err := s.ticketRunEntries(ctx, ds, key, launches, links)
	if err != nil {
		return nil, err
	}
	// The newest of the ticket's runs that has tasks.
	var row ledger.RunRow
	for _, e := range entries {
		if e.runID == "" || e.Contested != nil {
			continue
		}
		var found bool
		if row, found, err = s.ledger.Run(ctx, e.runID); err != nil {
			return nil, err
		} else if found {
			break
		}
	}
	if row.ID == "" || row.Outcome != ledger.OutcomeSucceeded {
		return nil, nil
	}
	var c crew.Crew
	if err := json.Unmarshal([]byte(row.Crew), &c); err != nil {
		return nil, err
	}
	tasks, err := s.ledger.Tasks(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	commit, lines, cand, unselected := "", []crew.LineAnswer(nil), dispatch.Candidate{}, ""
	for _, t := range c.Tasks {
		i := slices.IndexFunc(tasks, func(tr ledger.TaskRow) bool { return tr.ID == t.ID })
		if i < 0 || t.Kind != crew.TaskReview || tasks[i].State != ledger.TaskSucceeded || tasks[i].Verdict != crew.VerdictApproved {
			continue
		}
		at, said, err := s.reviewedCommit(ctx, row, tasks[i])
		if err != nil {
			return nil, err
		} else if at == "" {
			continue
		}
		if c.Where != "" && c.Where != crew.WhereServer {
			return nil, refusedf("The crew worked on another machine, so its change is not here to push.")
		}
		work, err := s.workOf(ctx, row, at)
		if err != nil {
			return nil, err
		}
		if code, words, err := s.compareDeliveryRefusal(ctx, work); err != nil {
			return nil, err
		} else if code != "" {
			unselected = words
			continue
		}
		if commit != "" {
			if holds(ctx, c.Cwd, commit, at) {
				continue
			}
			if !holds(ctx, c.Cwd, at, commit) {
				return nil, refusedf("The crew ended with more than one approved change, %.7s and %.7s, and neither holds the other. Open their pull requests yourself.", commit, at)
			}
		}
		commit, lines, cand = at, said, work
	}
	switch {
	case commit == "" && unselected != "":
		return nil, pullWords(unselected)
	case commit == "":
		return nil, nil
	case cand.Commit == "":
		return nil, refusedf("The approved commit %.7s joins the work of several tasks, so no one result is the whole change. Open its pull request yourself.", commit)
	}
	v, code, words, err := s.candidateVerified(ctx, cand)
	if err != nil {
		return nil, err
	} else if code != "" {
		return nil, pullWords(words)
	}
	return &pullChange{candidate: cand, folder: c.Cwd, base: row.Base, lines: lines, verified: v}, nil
}

// holds reports whether the commit a is b or came after it, false when the
// folder no longer has one of them.
func holds(ctx context.Context, dir, a, b string) bool {
	_, err := gitcli.Run(ctx, dir, "merge-base", "--is-ancestor", b, a)
	return err == nil
}

// reviewedCommit is the commit the review task tr of the run approved, and
// its answers for the done lines. A review a continuation took over is its
// own run's.
func (s *Server) reviewedCommit(ctx context.Context, row ledger.RunRow, tr ledger.TaskRow) (string, []crew.LineAnswer, error) {
	run, task, n := row.ID, tr.ID, tr.ResultAttempt
	if parts := strings.Split(tr.ImportedFrom, "/"); len(parts) == 3 {
		run, task = parts[0], parts[1]
		if _, err := fmt.Sscanf(parts[2], "%d", &n); err != nil {
			return "", nil, nil
		}
	}
	attempts, err := s.ledger.Attempts(ctx, run)
	if err != nil {
		return "", nil, err
	}
	for _, a := range attempts {
		if a.TaskID != task || a.N != n {
			continue
		}
		var res crew.Result
		if err := json.Unmarshal([]byte(a.Result), &res); err != nil {
			return "", nil, err
		}
		return a.StartCommit, res.DoneLines, nil
	}
	return "", nil, nil
}

// workOf is the work attempt of the run, or of one it continues, whose
// result is the commit: one that succeeded, or that a person took all the
// same ("Accept anyway"). The zero Candidate for none.
func (s *Server) workOf(ctx context.Context, row ledger.RunRow, commit string) (dispatch.Candidate, error) {
	for range maxPullRuns {
		tasks, err := s.ledger.Tasks(ctx, row.ID)
		if err != nil {
			return dispatch.Candidate{}, err
		}
		attempts, err := s.ledger.Attempts(ctx, row.ID)
		if err != nil {
			return dispatch.Candidate{}, err
		}
		for _, a := range slices.Backward(attempts) {
			if a.ResultCommit == commit && slices.ContainsFunc(tasks, func(t ledger.TaskRow) bool {
				return t.ID == a.TaskID && t.Kind != crew.TaskReview &&
					(a.State == ledger.AttemptSucceeded || t.State == ledger.TaskSucceeded && t.ResultAttempt == a.N && t.ImportedFrom == "")
			}) {
				return dispatch.Candidate{Run: row.ID, Task: a.TaskID, Attempt: a.N, Commit: commit}, nil
			}
		}
		if row.ContinuedFrom == "" {
			break
		}
		var found bool
		if row, found, err = s.ledger.Run(ctx, row.ContinuedFrom); err != nil || !found {
			return dispatch.Candidate{}, err
		}
	}
	return dispatch.Candidate{}, nil
}

// oneLine is s with every run of white space one space.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// pullText is the text offered: the checker's answer for each done line,
// the checks that ran on the commit, and who made it. A review too long for
// maxPullText keeps every line, verdict and check: the longest words are
// cut, each ending in "…", until it fits.
func pullText(key string, ch *pullChange) string {
	for words := 500; ; words -= 20 {
		if text := pullTextOf(key, ch, words); len(text) <= maxPullText || words <= 20 {
			return cutBytes(text, maxPullText)
		}
	}
}

// pullTextOf is pullText with each line, and how it was tried, at most
// words characters.
func pullTextOf(key string, ch *pullChange, words int) string {
	var b strings.Builder
	if len(ch.lines) > 0 {
		b.WriteString("## Done\n\n")
		for _, l := range ch.lines {
			box, word := "x", "Met"
			if !l.Met {
				box, word = " ", "Not met"
			}
			fmt.Fprintf(&b, "- [%s] %s\n  %s: %s\n", box, cutRunes(oneLine(l.Text), words), word, cutRunes(oneLine(l.How), words))
		}
		b.WriteString("\n")
	}
	b.WriteString("## Checks\n\n")
	if len(ch.verified.Receipts) == 0 {
		b.WriteString("No check ran on this commit.\n")
	}
	for _, r := range ch.verified.Receipts {
		how := "did not finish"
		switch {
		case r.Exit != nil && *r.Exit == 0 && r.Stable:
			how = "passed"
		case r.Exit != nil && *r.Exit == 0:
			how = "changed files it should not"
		case r.Exit != nil:
			how = fmt.Sprintf("failed (exit %d)", *r.Exit)
		}
		fmt.Fprintf(&b, "- %s: %s\n", r.ID, how)
	}
	fmt.Fprintf(&b, "\nMade by a Conductor crew for the ticket %s; another agent checked the commit %.7s and approved it.\n", key, ch.candidate.Commit)
	return b.String()
}

var pullAddress = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_-]+/[A-Za-z0-9._-]+/pull/[1-9][0-9]*$`)

// pullLinked is the pull request a live delivery link of the ticket names
// for the commit, "" for none.
func pullLinked(links []dispatch.Link, commit string) string {
	for _, l := range links {
		c, err := dispatch.ParseCandidate(l.Candidate)
		if l.Kind == dispatch.LinkDelivery && l.DeletedAt.IsZero() && err == nil && c.Commit == commit && pullAddress.MatchString(l.URL) {
			return l.URL
		}
	}
	return ""
}

// pullBranch is the branch for the commit, from the ticket's key and
// title, and whether the remote has it there already: one of the ticket's
// branches at the commit, else the first name no branch has.
func pullBranch(key, title, commit string, heads map[string]string) (branch string, pushed bool) {
	var b strings.Builder
	b.WriteString(strings.ToLower(key))
	for _, word := range strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
		if b.Len()+1+len(word) > 60 {
			break
		}
		b.WriteString("-" + word)
	}
	name := b.String()
	at := func(n string) bool { return heads[n] == commit }
	if at(name) {
		return name, true
	}
	for _, n := range slices.Sorted(maps.Keys(heads)) {
		if at(n) {
			return n, true
		}
	}
	for n := 2; heads[name] != ""; n++ {
		name = fmt.Sprintf("%s-%d", b.String(), n)
	}
	return name, false
}

// pullForm is the address of GitHub's own form for the branch, filled in,
// and whether the text was cut to fit it.
func pullForm(repository, base, branch, title, text string) (string, bool) {
	at := "https://github.com/" + repository + "/compare/" + strings.ReplaceAll(url.PathEscape(base), "%2F", "/") + "..." + branch +
		"?expand=1&title=" + url.QueryEscape(title) + "&body="
	left, end := maxPullForm-len(at), 0
	for i, r := range text {
		n := len(url.QueryEscape(string(r)))
		if left -= n; left < 0 {
			return at + url.QueryEscape(text[:end]), true
		}
		end = i + utf8.RuneLen(r)
	}
	return at + url.QueryEscape(text), false
}
