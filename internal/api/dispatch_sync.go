package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
	"github.com/rocksolidlabs/conductor/internal/tracker"
)

// A project's sync of its repository's open issues
// (docs/plans/tracker-linking.md, "Sync"): one press imports each open
// issue the project does not hold and refreshes the tickets it holds;
// nothing is written to GitHub, and a ticket's status stays Dispatch's.
// Every write is an operation of its own (ticket.import, ticket.refresh,
// a read's record), so one issue is one live ticket by the store's own
// rule (linkedTo), whatever runs beside the sync. Every request to GitHub
// goes through atGitHub, as every route of dispatch_external.go.

// The sync's bounds: its deadline is the sum of its phases' caps.
const (
	// SyncTimeout bounds a sync: the listing's phase (the store's read of
	// what is held, the repository's lookup and its pages) and the items'
	// phase (the imports and the refreshes).
	SyncTimeout = syncListBudget + syncItemsBudget
	// syncListBudget bounds the listing's phase: at most
	// tracker.MaxListPages pages and the lookup, each within the adapter's
	// RequestTimeout.
	syncListBudget = 60 * time.Second
	// syncItemsBudget bounds the items' phase: each write and each read
	// within what is left of it, none begun once it has ended.
	syncItemsBudget = 90 * time.Second
	// SyncQuiet is how long after a sync's start a quiet one (the page's,
	// as it opens) is skipped: Owner decision 5's age for a ticket page's
	// own read.
	SyncQuiet = 10 * time.Minute
	// MaxSyncWrites bounds a press's imports and refreshes from the
	// listing together; MaxSyncReads its refreshes by their own read (two
	// requests each). What they leave is left for the next press.
	MaxSyncWrites = 200
	MaxSyncReads  = 20
	// MaxSyncFailures bounds the failures an answer names (the rest are
	// counted), and MaxSyncReply the answer.
	MaxSyncFailures = 20
	MaxSyncReply    = 16 << 10
	// syncMaxPages is the listing's pages, the guide's bound.
	syncMaxPages = tracker.MaxListPages
)

// The codes of a failed issue (syncFailure.Code), and of a sync's stop
// (syncResult.Stopped).
const (
	syncCodeNotFound     = "not_found"
	syncCodeUnavailable  = "unavailable"
	syncCodeBound        = "bound"
	syncCodeUnreadable   = "unreadable"
	syncCodeInvalid      = "invalid"
	syncCodeRateLimited  = "rate_limited"
	syncCodeTokenRefused = "token_refused"
	// syncCodeProjectChanged stops a sync's imports: the project was
	// rekeyed, or its tracker address changed, while the sync ran.
	syncCodeProjectChanged = "project_changed"
)

type syncBody struct {
	dispatchOp
	// Quiet is the page's sync as it opens: skipped within SyncQuiet of a
	// sync's start, or while one runs.
	Quiet bool `json:"quiet,omitempty"`
}

// syncFailure is an issue a sync could not import or read: the issue as
// its parse reads it, the ticket's key when it has one, a code.
type syncFailure struct {
	Ref  string `json:"ref"`
	Key  string `json:"key,omitempty"`
	Code string `json:"code"`
}

// syncResult is a sync's answer: counts, at most MaxSyncFailures failures
// named, the listing's cut and the reads' stop as codes, never GitHub's
// words.
type syncResult struct {
	Repository    string        `json:"repository"`
	Skipped       bool          `json:"skipped,omitempty"`
	New           int           `json:"new"`
	Refreshed     int           `json:"refreshed"`
	Unchanged     int           `json:"unchanged"`
	Held          int           `json:"held"`
	HeldElsewhere int           `json:"heldElsewhere"`
	Left          int           `json:"left"`
	Failed        int           `json:"failed"`
	Failures      []syncFailure `json:"failures"`
	Cut           string        `json:"cut,omitempty"`
	Stopped       string        `json:"stopped,omitempty"`
}

func (r *syncResult) fail(ref, key, code string) {
	r.Failed++
	if len(r.Failures) < MaxSyncFailures {
		r.Failures = append(r.Failures, syncFailure{Ref: ref, Key: key, Code: code})
	}
}

// syncState is the server's memory of its syncs, by the project's id
// (which a rekey keeps): the one running for each project (a press that
// comes while it runs waits for it and answers its result), when each
// project's last began (a quiet sync within SyncQuiet of it is skipped),
// and the presses its last runs answered (a press sent again, its reply
// lost, is answered the result it had, never run again). A restart
// forgets it.
type syncState struct {
	mu    sync.Mutex
	runs  map[string]*syncRun
	last  map[string]time.Time
	ended map[string][]syncEnded
}

// syncRun is a sync under way: done closed once res and err are set; ops
// the presses it answers (its own and those that joined it).
type syncRun struct {
	done chan struct{}
	res  syncResult
	err  error
	ops  []string
}

// syncEnded is a press a run answered: its actor and op id, the result,
// and when the run ended.
type syncEnded struct {
	op  string
	res syncResult
	at  time.Time
}

// maxSyncEnded bounds the presses a project's ended runs are kept for; a
// press is kept for SyncQuiet.
const maxSyncEnded = 16

// syncOpKey is a press's actor and op id, the key its result is kept by.
func syncOpKey(op dispatch.Op) string { return op.Actor + "\x00" + op.ID }

// begin starts project's sync at now, or joins the one running (joined),
// or, for a quiet one, skips it when one runs or began within SyncQuiet;
// a press its project's ended runs answered within SyncQuiet is answered
// that result (replayed).
func (x *syncState) begin(project, op string, quiet bool, now time.Time) (run *syncRun, joined, skipped bool, replayed *syncResult) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.runs == nil {
		x.runs, x.last, x.ended = map[string]*syncRun{}, map[string]time.Time{}, map[string][]syncEnded{}
	}
	for _, e := range x.ended[project] {
		if e.op == op && now.Sub(e.at) < SyncQuiet && !now.Before(e.at) {
			res := e.res
			return nil, false, false, &res
		}
	}
	if r := x.runs[project]; r != nil {
		if !quiet && !slices.Contains(r.ops, op) {
			r.ops = append(r.ops, op)
		}
		return r, true, quiet, nil
	}
	if last, ok := x.last[project]; quiet && ok && now.Sub(last) < SyncQuiet && !now.Before(last) {
		return nil, false, true, nil
	}
	r := &syncRun{done: make(chan struct{}), ops: []string{op}}
	x.runs[project], x.last[project] = r, now
	return r, false, false, nil
}

// end ends project's run at now, keeping the result for its presses when
// it is one (an error wrote nothing: a press sent again runs again).
func (x *syncState) end(project string, r *syncRun, now time.Time) {
	x.mu.Lock()
	delete(x.runs, project)
	if r.err == nil {
		kept := x.ended[project][:0]
		for _, e := range x.ended[project] {
			if now.Sub(e.at) < SyncQuiet && !now.Before(e.at) {
				kept = append(kept, e)
			}
		}
		for _, op := range r.ops {
			kept = append(kept, syncEnded{op: op, res: r.res, at: now})
		}
		if len(kept) > maxSyncEnded {
			kept = kept[len(kept)-maxSyncEnded:]
		}
		x.ended[project] = kept
	}
	x.mu.Unlock()
	close(r.done)
}

var (
	errSyncArchived = newAPIError(http.StatusConflict, "archived", "the project is archived: nothing is synced")
	errSyncNoRepo   = newAPIError(http.StatusBadRequest, "not_a_tracker_url", "the project's tracker address is not a GitHub repository this server reads: set it in the project's settings (https://github.com/<owner>/<repo>)")
	errSyncBusy     = newAPIError(http.StatusServiceUnavailable, "tracker_busy", "a sync of this project is under way: try again")
)

// syncStoreError is a store's failure in a sync's listing phase.
type syncStoreError struct{ err error }

func (e syncStoreError) Error() string { return e.err.Error() }
func (e syncStoreError) Unwrap() error { return e.err }

// syncAnswer is a failure of the repository's lookup or of its first page
// as trackerAnswer says it, the repository named as the parse read the
// tracker address.
func syncAnswer(err error, repo tracker.Ref) *apiError {
	ae := trackerAnswer(err, repo)
	what := "the repository " + repo.Space
	switch ae.Code {
	case "external_not_found":
		return newAPIError(ae.status, ae.Code, "GitHub has no repository "+repo.Space+", or the token cannot see it")
	case "tracker_bound":
		return newAPIError(ae.status, ae.Code, "GitHub's answer for "+what+" was past its bound")
	case "tracker_unavailable":
		return newAPIError(ae.status, ae.Code, "GitHub could not be reached for "+what+", or its answer could not be read")
	case "moved":
		return newAPIError(ae.status, ae.Code, what+" now names another repository")
	}
	return ae
}

// syncRepository is the repository a project's tracker address names, as
// a short form's default is read (projectItem): a Ref whose host and space
// are the repository's, or errSyncNoRepo.
func (s *Server) syncRepository(p dispatch.Project) (tracker.Ref, *apiError) {
	if p.TrackerURL == "" {
		return tracker.Ref{}, errSyncNoRepo
	}
	d, err := s.trackers.gh.Parse("#1", p.TrackerURL)
	if err != nil {
		return tracker.Ref{}, errSyncNoRepo
	}
	return d, nil
}

func (s *Server) syncNow() time.Time {
	if s.external.now != nil {
		return s.external.now()
	}
	return time.Now()
}

// handleDispatchSync syncs the project with the key with its repository
// (body syncBody): the project read (404, 409 archived), its tracker
// address read as a repository (400 not_a_tracker_url), a token for its
// host (412 no_token), before anything else; then one sync of the project
// at a time (a press joins the one running and answers its result; a
// quiet one is skipped, as it is within SyncQuiet of a sync's start:
// 200 {sync: {repository, skipped: true}}). 200 {sync: syncResult}; the
// lookup's or the first page's failure as syncAnswer says it, nothing
// written.
func (s *Server) handleDispatchSync(w http.ResponseWriter, r *http.Request) {
	var body syncBody
	ds, key, ok := s.externalStart(w, r, &body, &body.dispatchOp, projectKey)
	if !ok {
		return
	}
	// The operation as the store would judge it (its id, its display name),
	// before anything is read: every import and refresh is derived from it.
	op := body.op(r)
	if err := op.Check(); err != nil {
		s.dispatchError(w, "project", err)
		return
	}
	caps := s.trackerCaps()
	ctx, cancel := s.trackerContext(r, caps.syncList+caps.syncItems)
	defer cancel()
	pv, err := ds.Project(ctx, key)
	if err != nil {
		s.dispatchError(w, "project", err)
		return
	}
	if !pv.Project.ArchivedAt.IsZero() {
		writeAPIError(w, errSyncArchived)
		return
	}
	repo, ae := s.syncRepository(pv.Project)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	if _, err := s.credentialFor(ctx, repo); err != nil {
		writeAPIError(w, trackerAnswer(err, repo))
		return
	}
	pid := pv.Project.ID
	run, joined, skipped, replayed := s.external.sync.begin(pid, syncOpKey(op), body.Quiet, s.syncNow())
	if replayed != nil {
		writeDispatch(w, http.StatusOK, map[string]any{"sync": *replayed})
		return
	}
	if skipped {
		writeDispatch(w, http.StatusOK, map[string]any{"sync": syncResult{Repository: repo.Space, Skipped: true, Failures: []syncFailure{}}})
		return
	}
	if joined {
		select {
		case <-run.done:
		case <-ctx.Done():
			w.Header().Set("Retry-After", "5")
			writeAPIError(w, errSyncBusy)
			return
		}
	} else {
		run.res, run.err = s.runSync(ctx, ds, op, key, dispatch.ImportSync{ProjectID: pid, TrackerURL: pv.Project.TrackerURL}, repo)
		s.external.sync.end(pid, run, s.syncNow())
	}
	if err := run.err; err != nil {
		var se syncStoreError
		switch {
		case errors.As(err, &se):
			s.dispatchError(w, "project", se.err)
		case s.external.stopping().Err() != nil:
			w.Header().Set("Retry-After", "5")
			writeAPIError(w, errItemBusy)
		default:
			ae := syncAnswer(err, repo)
			var rl *tracker.ErrRateLimited
			if errors.As(err, &rl) {
				wait := 60
				if !rl.Reset.IsZero() {
					wait = max(1, int(time.Until(rl.Reset).Seconds()+0.999))
				}
				w.Header().Set("Retry-After", strconv.Itoa(wait))
			}
			s.syncLog(r, repo, ae.status)
			writeAPIError(w, ae)
		}
		return
	}
	s.syncLog(r, repo, http.StatusOK)
	writeDispatch(w, http.StatusOK, map[string]any{"sync": run.res})
}

// syncLog is a sync's one line: the route, the repository (as the parse
// read the tracker address), the status answered; nothing GitHub sent.
func (s *Server) syncLog(r *http.Request, repo tracker.Ref, status int) {
	s.log.Info("tracker read", "route", r.Pattern, "repository", repo.System+":"+repo.Host+"/"+repo.Space, "status", status)
}

// syncWork is what a sync's listing gives it to do: the issues to import,
// oldest first; the held tickets to refresh from the listing, each with
// its listed item, the one read longest ago first; and the held tickets to
// read by themselves, the one read longest ago first.
type syncWork struct {
	imports []tracker.Item
	listed  []syncListed
	reads   []dispatch.HeldTicket
}

type syncListed struct {
	ticket dispatch.HeldTicket
	item   tracker.Item
}

// runSync is one sync of the project with the key with repo, within ctx:
// the listing's phase (what the project holds, then the open issues,
// within the caps' syncList), then the items' phase (within syncItems):
// the imports, the refreshes from the listing, the refreshes by their own
// read, in that order, at most MaxSyncWrites and MaxSyncReads; what the
// caps or the budget leave is counted as left. An error is the listing
// phase's alone, nothing written.
func (s *Server) runSync(ctx context.Context, ds *dispatch.Store, op dispatch.Op, key string, guard dispatch.ImportSync, repo tracker.Ref) (syncResult, error) {
	caps := s.trackerCaps()
	res := syncResult{Repository: repo.Space, Failures: []syncFailure{}}
	lctx, lcancel := context.WithTimeout(ctx, caps.syncList)
	held, err := ds.SyncHeld(lctx, key, repo.System, repo.Host)
	if err != nil {
		lcancel()
		return res, syncStoreError{err}
	}
	var list tracker.IssueList
	err = s.atGitHub(lctx, repo, func(ad tracker.Adapter, c tracker.Credential) error {
		var e error
		list, e = ad.OpenIssues(lctx, c, repo.Host, repo.Space)
		return e
	})
	lcancel()
	if err != nil {
		return res, err
	}
	res.Cut = list.Cut
	for range list.Unreadable {
		res.fail(repo.Space, "", syncCodeUnreadable)
	}
	work := s.syncPlan(&res, held, list, repo)

	ictx, icancel := context.WithTimeout(ctx, caps.syncItems)
	defer icancel()
	writes := 0
	for _, it := range work.imports {
		if writes >= MaxSyncWrites || ictx.Err() != nil || res.Stopped == syncCodeProjectChanged {
			res.Left++
			continue
		}
		writes++
		s.syncImport(ictx, ds, op, key, guard, it, &res)
	}
	for _, l := range work.listed {
		if writes >= MaxSyncWrites || ictx.Err() != nil {
			res.Left++
			continue
		}
		writes++
		item := l.item
		s.syncRefresh(ictx, ds, op, l.ticket, &item, &res)
	}
	reads := 0
	for _, ht := range work.reads {
		if reads >= MaxSyncReads || ictx.Err() != nil || res.Stopped != "" {
			res.Left++
			continue
		}
		reads++
		s.syncRefresh(ictx, ds, op, ht, nil, &res)
	}
	return res, nil
}

// syncPlan sorts a listing into the sync's work, counting what is held
// elsewhere: an issue a ticket of the project once had and no longer has
// (deleted, unlinked) is left out and counted nowhere; one a ticket of the
// project holds is refreshed from the listing when the listing's time is
// later than its last read's (or that read failed, or kept no time), and
// counted unchanged otherwise; one another project's live ticket holds is
// that project's; the rest are imported. A held ticket linked to an open
// issue of this repository that the listing does not hold is read by
// itself, when the listing is whole: a cut listing proves nothing of what
// it did not reach.
func (s *Server) syncPlan(res *syncResult, held dispatch.Held, list tracker.IssueList, repo tracker.Ref) syncWork {
	var work syncWork
	listed := map[string]bool{}
	// The repository's names: as the tracker address names it, as GitHub
	// names it now (after a rename), and as each listed issue's place does.
	spaces := map[string]bool{strings.ToLower(repo.Space): true}
	if list.Space != "" {
		spaces[strings.ToLower(list.Space)] = true
	}
	for i := len(list.Items) - 1; i >= 0; i-- {
		it := list.Items[i]
		spaces[strings.ToLower(it.Ref.Space)] = true
		id := dispatch.ExternalIdentity(it.Ref.System, it.Ref.Host, it.NodeID)
		listed[id] = true
		switch ht, ok := held.Tickets[id]; {
		case held.Removed[id]:
		case ok:
			res.Held++
			if ht.ReadFailed || ht.ReadUpdate.IsZero() || it.UpdatedAt.After(ht.ReadUpdate) {
				work.listed = append(work.listed, syncListed{ticket: ht, item: it})
			} else {
				res.Unchanged++
			}
		case held.Elsewhere[id] != "":
			res.HeldElsewhere++
		default:
			work.imports = append(work.imports, it)
		}
	}
	if list.Whole {
		for id, ht := range held.Tickets {
			if !listed[id] && ht.Kind == tracker.KindIssue && ht.State == tracker.StateOpen && spaces[strings.ToLower(ht.Space)] {
				work.reads = append(work.reads, ht)
			}
		}
	}
	// The one tried longest ago first: a read that failed counts as a try,
	// so one that keeps failing never holds the others back.
	byRead := func(a, b dispatch.HeldTicket) int {
		return cmp.Or(a.TriedAt().Compare(b.TriedAt()), cmp.Compare(a.Number, b.Number))
	}
	slices.SortStableFunc(work.listed, func(a, b syncListed) int { return byRead(a.ticket, b.ticket) })
	slices.SortFunc(work.reads, byRead)
	return work
}

// syncImport imports one listed issue (ticket.import under
// DerivedOpID(op, "import", its node id), the listed item its read, the
// guard checked inside it), its images left pending for the ticket's
// first open: an issue another live ticket holds already (a sync or an
// Import beside this one) is counted held, here or elsewhere by the
// ticket's project; one a ticket of the project had and no longer has
// (deleted or unlinked since the sync read what the project holds) is
// counted nowhere; a project that is no longer the one the sync read
// stops the imports.
func (s *Server) syncImport(ctx context.Context, ds *dispatch.Store, op dispatch.Op, key string, guard dispatch.ImportSync, it tracker.Item, res *syncResult) {
	dop := dispatch.Op{Actor: op.Actor, ID: dispatch.DerivedOpID(op.ID, "import", it.NodeID), By: op.By}
	wctx, wcancel := context.WithTimeout(ctx, s.trackerCaps().write)
	rc, err := ds.ImportTicket(wctx, dop, dispatch.ImportArgs{Project: key, URL: it.URL, Sync: &guard}, externalOf(it))
	wcancel()
	switch {
	case err != nil && ctx.Err() != nil:
		res.Left++
	case err != nil:
		res.fail(it.Ref.String(), "", syncCodeUnavailable)
	case rc.Status == dispatch.StatusDone:
		res.New++
	case rc.Refusal == dispatch.RefusalExternalRemoved:
	case rc.Refusal == dispatch.RefusalNotFound, rc.Refusal == dispatch.RefusalArchived:
		res.Stopped, res.Left = syncCodeProjectChanged, res.Left+1
	case rc.Refusal == dispatch.RefusalExternalLinked:
		if project, _, _ := dispatch.ParseKey(rc.Key); project == key {
			res.Held++
		} else {
			res.HeldElsewhere++
		}
	default:
		res.fail(it.Ref.String(), "", syncCodeInvalid)
	}
}

// syncRefresh refreshes one held ticket (refreshTicket, under
// DerivedOpID(op, "refresh", its key)), from its listed item or by its own
// read, under the ticket's lock, never waited for: one another read holds
// is left. A rate limit or a refused token met by its own read stops the
// sync's reads there.
func (s *Server) syncRefresh(ctx context.Context, ds *dispatch.Store, op dispatch.Op, ht dispatch.HeldTicket, listed *tracker.Item, res *syncResult) {
	release, ok := s.external.lock(ctx, "ticket:"+ht.Key, 0)
	if !ok {
		res.Left++
		return
	}
	defer release()
	ref := tracker.Ref{System: tracker.GitHub, Space: ht.Space, Kind: ht.Kind, ID: ht.ID}.String()
	tv, err := ticketFor(ctx, ds, ht.Key)
	if err != nil || tv.ExternalID != ht.Identity {
		// Deleted, unlinked or linked again since the listing: not this
		// sync's any more.
		if ctx.Err() != nil {
			res.Left++
		}
		return
	}
	dop := dispatch.Op{Actor: op.Actor, ID: dispatch.DerivedOpID(op.ID, "refresh", ht.Key), By: op.By}
	out, err := s.refreshTicket(ctx, ctx, ds, dop, ht.Key, tv, listed)
	switch out.stage {
	case "":
		if out.changed {
			res.Refreshed++
		} else {
			res.Unchanged++
		}
	case refreshUnlinked:
	case refreshRead:
		var rl *tracker.ErrRateLimited
		switch {
		case ctx.Err() != nil:
			res.Left++
		case errors.As(err, &rl):
			res.Stopped, res.Left = syncCodeRateLimited, res.Left+1
		case errors.Is(err, tracker.ErrUnauthorized):
			res.Stopped, res.Left = syncCodeTokenRefused, res.Left+1
		default:
			res.fail(ref, ht.Key, syncReadCode(err))
		}
	case refreshWrite:
		if ctx.Err() != nil {
			res.Left++
		} else if out.rc.Refusal == dispatch.RefusalStaleRead {
			res.Unchanged++
		} else {
			res.fail(ref, ht.Key, syncCodeInvalid)
		}
	default:
		if ctx.Err() != nil {
			res.Left++
		} else {
			res.fail(ref, ht.Key, syncCodeInvalid)
		}
	}
}

// syncReadCode is a ticket's own read's failure as a sync's code.
func syncReadCode(err error) string {
	var mv *tracker.ErrMoved
	switch {
	case errors.As(err, &mv), errors.Is(err, tracker.ErrNotFound), errors.Is(err, tracker.ErrTargetChanged), errors.Is(err, tracker.ErrForbidden):
		return syncCodeNotFound
	case errors.Is(err, tracker.ErrBound):
		return syncCodeBound
	}
	return syncCodeUnavailable
}
