package api

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"maps"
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
	// requests each); MaxSyncLookups its lookups of former names, which
	// take no read. What they leave is left for the next press.
	MaxSyncWrites  = 200
	MaxSyncReads   = 20
	MaxSyncLookups = 5
	// syncLookupBudget bounds the lookups' time within the items' budget:
	// the lesser of it and half the items' time left as they begin.
	syncLookupBudget = 20 * time.Second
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
	// syncCodeProjectChanged stops a sync: the project was rekeyed, or its
	// tracker address changed, while the sync ran; syncCodeArchived: it was
	// archived; syncCodeStoreFailed: Dispatch's store could not be read;
	// syncCodePressed: a quiet sync that imports nothing (a project another
	// device shared) ended for a press, which imports and runs its own.
	syncCodeProjectChanged = "project_changed"
	// syncCodeNoToken stops a sync whose host's token was removed while it
	// ran (no token left, none from the environment), and
	// syncCodeCredentialsUnusable one whose token file could not be read:
	// a later read takes its credential afresh, and finds none.
	syncCodeNoToken             = "no_token"
	syncCodeCredentialsUnusable = "credentials_unusable"
	syncCodeArchived            = "archived"
	syncCodeStoreFailed         = "store_failed"
	syncCodePressed             = "pressed"
)

type syncBody struct {
	dispatchOp
	// ProjectID and TrackerURL are the project as the press's sender read
	// it (the page shows, the CLI read first), sent again unchanged by its
	// retry: a project that is no longer that one when the press is read
	// answers project_changed, nothing run.
	ProjectID  string `json:"projectId"`
	TrackerURL string `json:"trackerUrl"`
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

// syncState is the server's memory of its syncs: the one running for
// each project, by the project's id (which a rekey keeps; a press that
// comes while it runs, for the same target, joins it and answers its
// result), when each project's last began (a quiet sync within SyncQuiet
// of it is skipped), and every press by its actor and op id across every
// project (presses): reserved as the press comes, before its key is read,
// in the step that looks for it, and answered once (its reply, whatever
// it is: a result, a refusal, a failure), so a press sent again, its
// reply lost, waits for that answer while it is made and is answered it
// after, never run again, whatever its key names now. The answered are
// kept for SyncQuiet, at most maxSyncEnded of them, the oldest let go
// first (order); the reserved are the presses being answered, one request
// each. A restart forgets it.
type syncState struct {
	mu      sync.Mutex
	runs    map[string]*syncRun
	last    map[string]time.Time
	presses map[string]*syncPress
	order   []*syncPress
	kept    int
	// names is what lookups said of the names the project's tickets give
	// their repository that its listing does not (syncLookups), by host,
	// project, repository id and name, while it holds (syncName.until), at
	// most maxSyncNames.
	names map[string]syncName
	// cursor is each project's last name a lookup asked (by host, project
	// and repository id), kept apart from names so that their eviction
	// never resets it: the next press asks the due names in name order
	// after it, wrapping, at most maxSyncNames.
	cursor map[string]syncCursor
	// gone is the held tickets whose own read GitHub answered not_found,
	// by project and the ticket's linked issue, while each waits its
	// backoff (syncName.until, verdict failed), at most maxSyncNames.
	gone map[string]syncName
	// markers is the own reads under way of each linked issue, by its
	// identity alone (another project's success on the issue is the same
	// evidence): a read of the issue that GitHub answered, begun after one
	// of them, marks it superseded (answered), and a not_found so marked is
	// no evidence.
	markers map[string]map[*ownReadMarker]struct{}
	// seq is the reads' order: each read of an issue takes the next number
	// as it begins (readNumber), a listing one for each page as the page is
	// requested. A success supersedes and ends only the failures with
	// lower numbers, and a failure keeps its wait only while no success
	// with a higher number was seen, whatever order the answers come in.
	seq uint64
}

// ownReadMarker is one own read under way of a linked issue, n its number
// (syncState.seq): superseded once a read of the issue that GitHub
// answered, with a higher number, came.
type ownReadMarker struct {
	n          uint64
	superseded bool
}

// syncCursor is a project's last name asked, and when.
type syncCursor struct {
	name string
	at   time.Time
}

// syncPress is a press by its actor and op id: done closed once reply is
// set, at when (zero while it is being answered), project the id of the
// project it was answered for ("" when none was read).
type syncPress struct {
	op      string
	done    chan struct{}
	reply   syncReply
	at      time.Time
	project string
}

// syncReply is an answer as it was written: its status, its headers (the
// content's type, a Retry-After) and its body.
type syncReply struct {
	status int
	header http.Header
	body   []byte
}

// write answers with the reply.
func (r syncReply) write(w http.ResponseWriter) {
	for k, v := range r.header {
		w.Header()[k] = v
	}
	w.WriteHeader(r.status)
	_, _ = w.Write(r.body)
}

// syncRecorder is the ResponseWriter a press's answer is written to, kept
// and then written to the press's own.
type syncRecorder struct {
	h      http.Header
	status int
	body   bytes.Buffer
}

func (r *syncRecorder) Header() http.Header { return r.h }
func (r *syncRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}
func (r *syncRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(b)
}

func (r *syncRecorder) reply() syncReply {
	return syncReply{status: cmp.Or(r.status, http.StatusOK), header: r.h.Clone(), body: bytes.Clone(r.body.Bytes())}
}

// syncTarget is what a sync runs against, read as it begins: the
// project's key, and its id and tracker address (the guard every write
// checks inside its transaction); whether it imports (all but a quiet
// sync of a shared project this store did not make, which only
// refreshes: its maker imports from its own, and a press imports on any);
// and whether it is quiet, whose every import checks that again inside
// its transaction (ImportSync.Quiet).
type syncTarget struct {
	key     string
	guard   dispatch.ImportSync
	imports bool
	quiet   bool
}

// syncRun is a sync under way: done closed once res and err are set;
// target what it runs against, repo the repository its tracker address
// names; ctx its own deadline (SyncTimeout from its start, whatever the
// press that started it waited before), cancel its end, stop set when a
// press ended it to run its own (project_changed: its target no longer
// the project's; pressed: a quiet run, which a press ends to run its
// own); joined the presses that joined it and waiters those
// for another target that waited for its end (counts the tests read).
type syncRun struct {
	done   chan struct{}
	target syncTarget
	repo   tracker.Ref
	// quiet is a quiet run's (the page's, as it opens): a press never joins
	// it. space is the repository's id the press kept (SyncPress), which a
	// quiet run's listing must answer. ended is set by its one end.
	quiet   bool
	space   tracker.RemoteID
	ended   bool
	ctx     context.Context
	cancel  context.CancelFunc
	stop    string
	res     syncResult
	err     error
	joined  int
	waiters int
	// gen is the generation of its host's token the run began under
	// (begin): a press that finds an older one retires it and runs its own.
	// use is the starting press's credential, taken with gen: the listing's.
	// rev is the project's revision the starting press read: a press that
	// reads the project archived at a later revision retires it
	// (retireArchived).
	gen uint64
	use ghUse
	rev int64
}

// How a press found its project's run (syncState.begin).
const (
	syncStarted = iota
	syncJoined
	syncSkipped
	syncWaits
)

// maxSyncEnded bounds the presses kept for a resend, across every
// project; each is kept for SyncQuiet.
const maxSyncEnded = 1024

// syncStaleWait bounds a press's wait for a run of its project for
// another target, which it ends as it finds it: the run's step under way
// ends with its context, each within its own cap. SyncAnswerTimeout is a
// press's longest answer: that wait and a run of its own.
const (
	syncStaleWait     = 10 * time.Second
	SyncAnswerTimeout = SyncTimeout + syncStaleWait
	// maxSyncTries bounds a press's reads of its project while runs of it
	// for other targets come and go.
	maxSyncTries = 3
)

// syncOpKey is a press's actor and op id, the key its answer is kept by.
func syncOpKey(op dispatch.Op) string { return op.Actor + "\x00" + op.ID }

func (x *syncState) init() {
	if x.runs == nil {
		x.runs, x.last, x.presses = map[string]*syncRun{}, map[string]time.Time{}, map[string]*syncPress{}
	}
}

// reserve is a press's op as it comes, before its key is read: the press
// kept for it (answered within SyncQuiet, or being answered), not the
// caller's to answer (mine false: it waits for done and writes its
// reply), or a new reservation of it, the caller's to answer.
func (x *syncState) reserve(op string, now time.Time) (p *syncPress, mine bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.init()
	if p, ok := x.presses[op]; ok {
		if p.at.IsZero() || now.Sub(p.at) < SyncQuiet {
			return p, false
		}
		x.kept--
	}
	p = &syncPress{op: op, done: make(chan struct{})}
	x.presses[op] = p
	return p, true
}

// answer answers the press reserved with the reply at now, for the
// project (its id, "" for none), and lets go of those answered past
// SyncQuiet or past maxSyncEnded, the oldest first. A time is taken
// before the lock, so a press answered at once with another can find it
// answered after its own now: a time after the one judging it is current,
// here and in reserve, never one past SyncQuiet.
func (x *syncState) answer(p *syncPress, reply syncReply, project string, now time.Time) {
	x.mu.Lock()
	p.reply, p.project, p.at = reply, project, now
	if p.at.IsZero() {
		p.at = time.Unix(0, 1)
	}
	x.order = append(x.order, p)
	x.kept++
	for len(x.order) > 0 {
		e := x.order[0]
		current := x.presses[e.op] == e
		if current && x.kept <= maxSyncEnded && now.Sub(e.at) < SyncQuiet {
			break
		}
		if current {
			delete(x.presses, e.op)
			x.kept--
		}
		x.order = x.order[1:]
	}
	x.mu.Unlock()
	close(p.done)
}

// begin starts the target's sync at now under ctx (its own deadline,
// cancel its end) with the press's use of GitHub (its credential, which
// the listing reads with, and the generation of its host's token taken
// with it), or joins
// the press's run for the same target, or, for a quiet one, skips it when
// one runs or began within SyncQuiet. A press that finds a run of the
// project for another target (rekeyed since, its tracker address
// changed), or a quiet one, or one begun under an older generation than
// the press's (a token saved since), is handed that run (syncWaits), and
// reads its project again once it has ended; one begun under a newer
// generation is joined. ctx is the run's only when it started;
// space the id a quiet run's listing must answer; rev the project's
// revision the press read, which a run it starts keeps.
func (x *syncState) begin(target syncTarget, repo tracker.Ref, quiet bool, space tracker.RemoteID, use ghUse, rev int64, now time.Time, ctx context.Context, cancel context.CancelFunc) (*syncRun, int) {
	gen := use.gen
	x.mu.Lock()
	defer x.mu.Unlock()
	x.init()
	project := target.guard.ProjectID
	if r := x.runs[project]; r != nil {
		switch {
		case quiet:
			return nil, syncSkipped
		case r.target != target, r.quiet, r.gen < gen:
			r.waiters++
			return r, syncWaits
		}
		r.joined++
		return r, syncJoined
	}
	if last, ok := x.last[project]; quiet && ok && now.Sub(last) < SyncQuiet {
		return nil, syncSkipped
	}
	r := &syncRun{done: make(chan struct{}), target: target, repo: repo, quiet: quiet, space: space, ctx: ctx, cancel: cancel, gen: gen, use: use, rev: rev}
	x.runs[project], x.last[project] = r, now
	return r, syncStarted
}

// retire ends a run the press that found it replaces, which runs its own:
// one whose target is no longer its project's ends project_changed, one
// whose project was archived ends archived, a quiet one ends pressed. An
// archive's retirement is never replaced by another's: a press that
// decided pressed before the archive, and retires after it, leaves the
// run archived.
func (x *syncState) retire(r *syncRun, code string) {
	x.mu.Lock()
	if r.stop != syncCodeArchived {
		r.stop = code
	}
	x.mu.Unlock()
	r.cancel()
}

// retireArchived retires the project's run under way when it began under
// a revision of the project older than rev, the revision at which a press
// read the project archived: it ends archived (archived wins over every
// other retirement). A run begun at rev or later (the project unarchived
// and synced again since that read) is left to go on.
func (x *syncState) retireArchived(project string, rev int64) {
	x.mu.Lock()
	r := x.runs[project]
	if r == nil || r.rev >= rev {
		x.mu.Unlock()
		return
	}
	r.stop = syncCodeArchived
	x.mu.Unlock()
	r.cancel()
}

// end ends the run, once: a run retired meanwhile ends with the stop it
// was given, whatever it met as its context ended, with what it did kept;
// a run that met its project archived itself stays archived, whatever
// retirement came after. A second end does nothing.
func (x *syncState) end(r *syncRun) {
	x.mu.Lock()
	if r.ended {
		x.mu.Unlock()
		return
	}
	r.ended = true
	if x.runs[r.target.guard.ProjectID] == r {
		delete(x.runs, r.target.guard.ProjectID)
	}
	if r.stop != "" && !(r.err == nil && r.res.Stopped == syncCodeArchived) {
		r.err, r.res.Stopped = nil, r.stop
	}
	x.mu.Unlock()
	r.cancel()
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

func (s *Server) syncAt(at string) {
	if s.external.syncAt != nil {
		s.external.syncAt(at)
	}
}

// handleDispatchSync syncs the project with the key with its repository
// (body syncBody). The press's op is reserved before anything is read: a
// press sent again (its reply lost) while its first send is answered waits
// for that answer, and one sent again within SyncQuiet of it is answered
// it, whatever it was (syncState); neither reads its key. Then
// syncPressed answers the press, and its answer is kept.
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
	if !dispatch.ValidID(body.ProjectID) || len(body.TrackerURL) > dispatch.MaxTrackerURL {
		writeError(w, http.StatusBadRequest, "invalid", "a sync names the project it read: its id (projectId) and its tracker address (trackerUrl)")
		return
	}
	caps := s.trackerCaps()
	ctx, cancel := s.trackerContext(r, caps.syncList+caps.syncItems+syncStaleWait)
	defer cancel()
	press, mine := s.external.sync.reserve(syncOpKey(op), s.syncNow())
	if !mine {
		s.syncAt("resend")
		select {
		case <-press.done:
		case <-ctx.Done():
			select {
			case <-press.done:
			default:
				w.Header().Set("Retry-After", "5")
				writeAPIError(w, errSyncBusy)
				return
			}
		}
		press.reply.write(w)
		return
	}
	rec := &syncRecorder{h: http.Header{}}
	project := ""
	answered := false
	defer func() {
		// A press is answered whatever happens, a panic too: its resends
		// wait for it.
		if !answered {
			rec = &syncRecorder{h: http.Header{}}
			writeError(rec, http.StatusInternalServerError, "store_failed", "Dispatch's store failed; see the server's log")
			s.external.sync.answer(press, rec.reply(), project, s.syncNow())
		}
	}()
	s.syncAt("reserved")
	project = s.syncPressed(ctx, rec, r, ds, key, op, body)
	reply := rec.reply()
	s.external.sync.answer(press, reply, project, s.syncNow())
	answered = true
	reply.write(w)
}

// syncPressed answers a press (to w, its answer kept by its caller) and
// gives the id of the project it read first: the project read (404), the
// one the press's sender read (body's project id and tracker address,
// project_changed otherwise, nothing run), not archived (409), its tracker
// address read as a repository (400 not_a_tracker_url), a token for its
// host (412 no_token), before anything else; then one sync of the project
// at a time. A press for the same
// target joins the one running and answers its result. A press that finds
// one running for another target ends it (its target no longer the
// project's, it can only end project_changed), waits for its end
// (syncStaleWait), and reads its project again: the press is the
// project's it read first, and a key that names another project by then
// answers project_changed, nothing run. A quiet one is skipped while one
// runs, as it is within SyncQuiet of a sync's start: 200 {sync:
// {repository, skipped: true}}. 200 {sync: syncResult}; the lookup's or
// the first page's failure as syncAnswer says it, nothing written.
func (s *Server) syncPressed(ctx context.Context, w http.ResponseWriter, r *http.Request, ds *dispatch.Store, key string, op dispatch.Op, body syncBody) string {
	caps := s.trackerCaps()
	quiet := body.Quiet
	// The press's whole first target (the key, the project's id, the
	// tracker address), kept through every wait: a read after a wait that
	// differs in any of them answers project_changed, nothing run.
	first, firstRepo := "", tracker.Ref{}
	var firstGuard dispatch.ImportSync
	changed := func() string {
		writeDispatch(w, http.StatusOK, map[string]any{"sync": syncResult{Repository: firstRepo.Space, Failures: []syncFailure{}, Stopped: syncCodeProjectChanged}})
		return first
	}
	wctx, wcancel := context.WithTimeout(ctx, syncStaleWait)
	defer wcancel()
	for try := 0; ; try++ {
		pv, err := ds.Project(ctx, key)
		s.syncAt("read")
		switch {
		case err != nil && first != "" && errors.Is(err, dispatch.ErrNotFound):
			return changed()
		case err != nil:
			s.dispatchError(w, "project", err)
			return first
		case first != "" && (pv.Project.ID != firstGuard.ProjectID || pv.Project.Key != firstGuard.Key || pv.Project.TrackerURL != firstGuard.TrackerURL):
			return changed()
		case first == "" && (pv.Project.ID != body.ProjectID || pv.Project.TrackerURL != body.TrackerURL):
			// Not the project the sender read: it reads it again.
			return changed()
		}
		if !pv.Project.ArchivedAt.IsZero() {
			// The run under way of the project, begun under an older revision
			// of it than this read's (its listing held while the project was
			// archived), ends archived: it writes nothing, though the project
			// is unarchived before its listing answers. One begun after the
			// archive's revision goes on.
			s.external.sync.retireArchived(pv.Project.ID, pv.Project.Rev)
			writeAPIError(w, errSyncArchived)
			return pv.Project.ID
		}
		repo, ae := s.syncRepository(pv.Project)
		if ae != nil {
			writeAPIError(w, ae)
			return pv.Project.ID
		}
		if first == "" {
			first, firstRepo = pv.Project.ID, repo
			firstGuard = dispatch.ImportSync{ProjectID: pv.Project.ID, Key: pv.Project.Key, TrackerURL: pv.Project.TrackerURL}
		}
		skipped := func() string {
			writeDispatch(w, http.StatusOK, map[string]any{"sync": syncResult{Repository: repo.Space, Skipped: true, Failures: []syncFailure{}}})
			return first
		}
		var space tracker.RemoteID
		if quiet {
			// A quiet sync (the page's, as the project opens) runs only for
			// a project a person here synced by a press at the tracker
			// address it has now, in this store's instance: until then it
			// does nothing.
			press, pressed, err := ds.SyncPressed(ctx, pv.Project.ID, pv.Project.TrackerURL)
			if err != nil {
				s.dispatchError(w, "project", err)
				return first
			}
			if !pressed {
				return skipped()
			}
			space = tracker.RemoteID(press.SpaceID)
		}
		// The credential and the host's generation, taken together: the
		// press joins or retires a run by that generation, and a run it
		// starts lists with that credential.
		use, err := s.takeGitHub(ctx, repo)
		if err != nil {
			writeAPIError(w, trackerAnswer(err, repo))
			return first
		}
		gen := use.gen
		imports := true
		if quiet {
			// A quiet sync of a shared project imports only in the store
			// that shared it (SyncImports): another device's quiet sync, or
			// a restore's copy's, only refreshes; a press imports here.
			var err error
			if imports, err = ds.SyncImports(ctx, pv.Project.ID); err != nil {
				s.dispatchError(w, "project", err)
				return first
			}
		}
		target := syncTarget{key: pv.Project.Key, guard: firstGuard, imports: imports, quiet: quiet}
		rctx, rcancel := s.trackerContext(r, caps.syncList+caps.syncItems)
		run, how := s.external.sync.begin(target, repo, quiet, space, use, pv.Project.Rev, s.syncNow(), rctx, rcancel)
		if how == syncStarted {
			// The run is this request's from here: it ends whatever happens,
			// a panic too, before anything else is done.
			defer s.external.sync.end(run)
			s.syncAt("begun")
		} else {
			rcancel()
		}
		switch how {
		case syncWaits:
			if try+1 >= maxSyncTries {
				w.Header().Set("Retry-After", "5")
				writeAPIError(w, errSyncBusy)
				return first
			}
			s.syncAt("stale")
			// The run's target is the one no longer the project's (or the
			// press's own read was, and it reads again at once). A quiet
			// run, found by a press, is ended the same way: the press runs
			// its own, which keeps the press once its listing is read; and
			// so is one begun under an older generation of the host's token
			// (a token saved since): the press runs its own with the new one.
			var se syncStoreError
			stop := ""
			switch err := syncBound(ctx, ds, run.target); {
			case errors.Is(err, errSyncArchivedNow):
				// Archived while it ran: the run ends archived, and the press,
				// reading its project again, answers archived.
				stop = syncCodeArchived
			case err != nil && !errors.As(err, &se):
				stop = syncCodeProjectChanged
			case err == nil && (run.quiet || run.gen < gen):
				stop = syncCodePressed
			}
			if stop != "" {
				s.external.sync.retire(run, stop)
				select {
				case <-run.done:
				case <-wctx.Done():
					w.Header().Set("Retry-After", "5")
					writeAPIError(w, errSyncBusy)
					return first
				}
			}
			continue
		case syncSkipped:
			skipped()
		case syncJoined:
			s.syncAt("joined")
			select {
			case <-run.done:
			case <-ctx.Done():
				select {
				case <-run.done:
				default:
					w.Header().Set("Retry-After", "5")
					writeAPIError(w, errSyncBusy)
					return first
				}
			}
			s.syncAnswerRun(w, r, run)
		default:
			s.ownSync(run, ds, op, target, repo)
			s.syncAnswerRun(w, r, run)
		}
		return first
	}
}

// errSyncUnanswered is a run that ended with no answer of its own (its
// owner's request panicked, answered 500 by the server's own recovery):
// the presses that joined it are answered so.
var errSyncUnanswered = errors.New("the sync ended without an answer")

// ownSync runs run, whose owner this request is, and ends it whatever
// happens, a panic too: no run is left behind to hold the project's
// syncs, and every press that joined it is answered.
func (s *Server) ownSync(run *syncRun, ds *dispatch.Store, op dispatch.Op, target syncTarget, repo tracker.Ref) {
	run.err = errSyncUnanswered
	defer s.external.sync.end(run)
	s.syncAt("run")
	run.res, run.err = s.runSync(run, ds, op, target, repo)
}

// syncAnswerRun answers a press with its ended run's result, or its error
// as the listing's phase met it.
func (s *Server) syncAnswerRun(w http.ResponseWriter, r *http.Request, run *syncRun) {
	repo := run.repo
	if err := run.err; err != nil {
		var se syncStoreError
		switch {
		case errors.Is(err, errSyncUnanswered):
			writeError(w, http.StatusInternalServerError, "internal", "the sync ended without an answer: press Sync to see where things stand")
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
// its listed item, the one read longest ago first; the held tickets to
// read by themselves, the one read longest ago first; and the held open
// tickets whose snapshot names their repository by a name the listing does
// not (formers, by that name in lower case): the repository's former names,
// or another repository's (a ticket imported by its address), which a
// lookup tells apart.
type syncWork struct {
	imports []tracker.Item
	listed  []syncListed
	reads   []dispatch.HeldTicket
	formers map[string][]dispatch.HeldTicket
	// inListing is every identity the listing names.
	inListing map[string]bool
}

// syncListed is a held ticket the listing names, with its item and the
// moment, on the store's clock, the item's page was requested.
type syncListed struct {
	ticket   dispatch.HeldTicket
	item     tracker.Item
	listedAt time.Time
}

// runSync is the run's one sync of target with repo, within its context
// (the run's own deadline; its cancel ends it): the listing's phase (what
// the project holds, then the open issues, within the caps' syncList);
// then a press's run keeps the press (RecordSyncPress, under the whole
// guard, with the repository's id the listing read: a failure stops the
// sync before any item, store_failed), and a quiet run whose listing
// answers another repository than the press's does nothing (skipped: a
// press brings it back); then the items' phase (within syncItems): the
// imports and the refreshes from the listing, at most the caps'
// syncWrites; then the lookups of the names the listing does not hold
// (at most the caps' syncLookups, in a sub-budget of their own, taking
// none of the reads), then the project's own reads and the tickets the
// lookups found as theirs, together, the one tried longest ago first, at
// most syncReads; an own read GitHub answered not_found waits its backoff
// (syncState.gone), counted nowhere meanwhile. The listing reads with the
// credential its press took (run.use); each lookup and each own read
// takes one afresh, and finding none stops the sync (no_token,
// credentials_unusable). What the caps or
// the budget leave is counted as left. Every write checks target's guard
// inside its transaction, and a project that is no longer the one the
// sync began with stops the whole sync there (project_changed, or
// archived), as any stop does: nothing runs after it. An error is the
// listing phase's alone, nothing written.
func (s *Server) runSync(run *syncRun, ds *dispatch.Store, op dispatch.Op, target syncTarget, repo tracker.Ref) (syncResult, error) {
	ctx, end := run.ctx, run.cancel
	caps := s.trackerCaps()
	res := syncResult{Repository: repo.Space, Failures: []syncFailure{}}
	if run.quiet && run.space == "" {
		// A press kept with no repository's id: nothing to list by until a
		// press.
		return syncResult{Repository: repo.Space, Skipped: true, Failures: []syncFailure{}}, nil
	}
	lctx, lcancel := context.WithTimeout(ctx, caps.syncList)
	held, err := ds.SyncHeld(lctx, target.key, repo.System, repo.Host)
	if err != nil {
		lcancel()
		if errors.Is(err, dispatch.ErrNotFound) || isRefusal(err, dispatch.RefusalNotFound) {
			res.Stopped = syncCodeProjectChanged
			return res, nil
		}
		return res, syncStoreError{err}
	}
	if held.ProjectID != target.guard.ProjectID || held.TrackerURL != target.guard.TrackerURL {
		lcancel()
		res.Stopped = syncCodeProjectChanged
		return res, nil
	}
	var list tracker.IssueList
	// The listing reads with the credential the run's press took, under
	// its generation: a token saved or removed since makes nothing its
	// answer says a note. Each page takes its number in the reads' order,
	// and the store's time, as it is requested (pages): its items' answer
	// is judged by them.
	u := run.use
	pages := syncPages{at: map[int]syncPageMark{}, first: syncPageMark{n: s.external.sync.readNumber(), at: ds.Now()}}
	lctx = tracker.WithListPages(lctx, func(page int) {
		pages.mu.Lock()
		pages.at[page] = syncPageMark{n: s.external.sync.readNumber(), at: ds.Now()}
		pages.mu.Unlock()
	})
	// Each page accepted is an answer for every issue it holds, at that
	// page's number and under the listing's credential, told as the page is
	// accepted (an issue repeated at a page's edge at each page that holds
	// it): own reads of an issue begun before the page was asked are
	// superseded, and its not_found waits from such reads end, before the
	// next page is asked and before any record of the listing is written.
	lctx = tracker.WithListAccepted(lctx, func(page int, items []tracker.Item) {
		pages.mu.Lock()
		m, ok := pages.at[page]
		if !ok {
			m = pages.first
		}
		pages.mu.Unlock()
		for _, it := range items {
			s.external.sync.answered(dispatch.ExternalIdentity(it.Ref.System, it.Ref.Host, it.NodeID), m.n, s.current(u))
		}
	})
	err = s.withGitHub(u, func(ad tracker.Adapter, c tracker.Credential) error {
		var e error
		// A quiet sync lists only the repository its press listed, checked
		// by the listing's own lookup: a name that answers another one now
		// is ErrTargetChanged, no page asked.
		var want tracker.RemoteID
		if run.quiet {
			want = tracker.RemoteID(run.space)
		}
		list, e = ad.OpenIssues(lctx, c, repo.Host, repo.Space, want)
		return e
	})
	lcancel()
	switch {
	case run.quiet && errors.Is(err, tracker.ErrTargetChanged):
		// The name the press synced answers another repository now (the
		// name taken since): no page asked, nothing kept, nothing done
		// while it does; a name that comes back to the repository syncs
		// again.
		return syncResult{Repository: repo.Space, Skipped: true, Failures: []syncFailure{}}, nil
	case err != nil:
		return res, err
	}
	switch {
	case run.quiet && list.SpaceID != run.space:
		// Fail closed: the listing's own lookup checked the id already.
		return syncResult{Repository: repo.Space, Skipped: true, Failures: []syncFailure{}}, nil
	case !run.quiet && list.Pages > 0:
		// The press is kept now a page of its listing is read (an empty
		// first page too), before any item; a listing that read no page (a
		// rename followed to an answer naming no repository) keeps nothing
		// and leaves an earlier press's record as it was.
		wctx, wcancel := context.WithTimeout(ctx, caps.write)
		err := ds.RecordSyncPress(wctx, target.guard, string(list.SpaceID))
		wcancel()
		if code := syncStopOf(ctx, err); code != "" {
			if code == syncCodeStoreFailed {
				s.syncStoreFailed(target, "press", err)
			}
			res.Stopped = code
		} else if err != nil {
			res.Stopped = syncCodeStoreFailed
		}
	}
	res.Cut = list.Cut
	for range list.Unreadable {
		res.fail(repo.Space, "", syncCodeUnreadable)
	}
	work := s.syncPlan(&res, held, list, &pages, repo)

	ictx, icancel := context.WithTimeout(ctx, caps.syncItems)
	defer icancel()
	if s.external.syncPhase != nil {
		s.external.syncPhase(icancel, end)
	}
	writes := 0
	imports := target.imports
	for _, it := range work.imports {
		if !imports || writes >= caps.syncWrites || ictx.Err() != nil || res.Stopped != "" {
			res.Left++
			continue
		}
		writes++
		if !s.syncImport(ictx, ds, op, target, it, &res) {
			// A share completed during the listing: this store imports the
			// project quietly no more, and goes on refreshing.
			imports = false
		}
	}
	for _, l := range work.listed {
		if writes >= caps.syncWrites || ictx.Err() != nil || res.Stopped != "" {
			res.Left++
			continue
		}
		writes++
		item := l.item
		s.syncRefresh(ictx, ds, op, target, l.ticket, &item, l.listedAt, nil, &res)
	}
	// The lookups of the due former names, at most the caps' syncLookups
	// and none of the reads, within their own sub-budget (the lesser of
	// syncLookupTime and half the items' time left); the tickets a lookup
	// finds of the listing's repository then join the own reads, and all
	// are read the one never tried first, then the one tried longest ago,
	// so that a ticket found keeps its place.
	now := s.syncNow()
	due := s.syncFormerNames(&work, target, repo.Host, list.SpaceID, now)
	var found []dispatch.HeldTicket
	if len(due) > 0 {
		left, bounded := time.Duration(0), false
		if dl, ok := ictx.Deadline(); ok {
			left, bounded = time.Until(dl), true
		}
		lctx, lcancel := context.WithTimeout(ictx, lookupBudget(caps.syncLookupTime, left, bounded))
		if s.external.lookupPhase != nil {
			s.external.lookupPhase(lcancel)
		}
		found = s.syncLookups(lctx, due, work.formers, target, repo, list.SpaceID, caps.syncLookups, now, &res)
		lcancel()
	}
	own := s.syncWaiting(append(work.reads, found...), target, now)
	slices.SortFunc(own, syncByRead)
	// Each own read's lookup is bound to the listing's repository (its id):
	// a name that answers another is found foreign, and its other tickets
	// are left alone this press.
	press := &syncOwnReads{host: repo.Host, space: list.SpaceID, foreign: map[string]bool{}, failed: map[string]bool{}}
	reads := 0
	for _, ht := range own {
		// A name found another repository's, and an issue another ticket's
		// read already failed this press, are not read or counted again,
		// before anything is charged as left.
		if press.foreign[strings.ToLower(ht.Space)] || press.failed[ht.Identity] {
			continue
		}
		if reads >= caps.syncReads || ictx.Err() != nil || res.Stopped != "" {
			res.Left++
			continue
		}
		// The wait checked again before each try: another ticket of the
		// same issue may have met not_found in this press, which counts it
		// once.
		if s.external.sync.waits(target.guard.ProjectID, ht.Identity, s.syncNow()) {
			continue
		}
		reads++
		s.syncRefresh(ictx, ds, op, target, ht, nil, time.Time{}, press, &res)
	}
	return res, nil
}

// syncPageMark is a listing page as it was requested: its number in the
// reads' order (syncState.readNumber) and the store's time (dispatch.Store.Now).
type syncPageMark struct {
	n  uint64
	at time.Time
}

// syncPages is a listing's pages as they were requested, by page number
// (from 1); first is the listing's own mark, taken before its lookup, for
// an item whose page the listing did not say.
type syncPages struct {
	mu    sync.Mutex
	at    map[int]syncPageMark
	first syncPageMark
}

// of is the mark of the page list's i-th item was read on.
func (p *syncPages) of(list tracker.IssueList, i int) syncPageMark {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i < len(list.Page) {
		if m, ok := p.at[list.Page[i]]; ok {
			return m
		}
	}
	return p.first
}

// lookupBudget is the lookups' sub-budget: the lesser of their cap and
// half the items' time left (left, when the items' phase has a deadline).
func lookupBudget(limit, left time.Duration, bounded bool) time.Duration {
	if bounded {
		return min(limit, left/2)
	}
	return limit
}

// syncOwnReads is a press's own reads' state: the listing's repository
// (each read's lookup is bound to it, on its host) and the names a read
// found another repository's (their tickets left alone).
type syncOwnReads struct {
	host    string
	space   tracker.RemoteID
	foreign map[string]bool
	// failed is the issues whose own read failed not_found this press,
	// counted once: another ticket of the same issue is not read again.
	failed map[string]bool
}

// syncWaiting is the tickets but those whose own read GitHub answered
// not_found and that wait their backoff at now (syncState.gone), counted
// nowhere.
func (s *Server) syncWaiting(tks []dispatch.HeldTicket, target syncTarget, now time.Time) []dispatch.HeldTicket {
	return slices.DeleteFunc(slices.Clone(tks), func(ht dispatch.HeldTicket) bool {
		return s.external.sync.waits(target.guard.ProjectID, ht.Identity, now)
	})
}

// syncFormerNames is the names of the project's repository the listing
// does not hold (work.formers: a renamed repository's former names, or
// another repository's, a ticket imported by its address) as the server
// knows them: the tickets of one known as the listing's repository join
// the own reads; one known as another repository's, or whose last lookup
// failed and waits its backoff, is left alone, counted nowhere; the rest
// are due a lookup, in name order after the last name the project's
// previous press asked, wrapping (syncState.cursor), so that every name
// has its turn whatever the verdicts kept.
func (s *Server) syncFormerNames(work *syncWork, target syncTarget, host string, id tracker.RemoteID, now time.Time) []string {
	if len(work.formers) == 0 {
		return nil
	}
	var due []string
	for _, n := range s.external.sync.formerNames(host, target.guard.ProjectID, id, slices.Collect(maps.Keys(work.formers)), now) {
		switch n.verdict {
		case syncNameOurs:
			work.reads = append(work.reads, work.formers[n.name]...)
		case syncNameUnknown:
			due = append(due, n.name)
		}
	}
	slices.Sort(due)
	after := s.external.sync.lastAsked(host, target.guard.ProjectID, id)
	i, _ := slices.BinarySearch(due, after)
	if i < len(due) && due[i] == after {
		i++
	}
	return append(due[i:], due[:i]...)
}

// syncLookups looks up the names due (syncFormerNames), in their order,
// one request each, at most limit, within ctx (the lookups' own
// sub-budget), each name asked kept as the project's cursor; the tickets
// of the names GitHub answers with the listing's repository (its id,
// which a rename keeps: GitHub redirects a former name's lookup to the
// repository) are what it gives, to be read as the listing's own are. A
// name GitHub answers with another repository, or refuses (no such
// repository, or none this token may see), is another repository's, left
// alone for a day; a lookup that failed otherwise waits a backoff, and is
// counted nowhere: a person can do nothing about another repository. A
// name the cap or the sub-budget leaves (a lookup it cut off among them)
// is left, its tickets counted; a rate limit or a refused token stops the
// sync there, as an own read's does.
func (s *Server) syncLookups(ctx context.Context, due []string, formers map[string][]dispatch.HeldTicket, target syncTarget, repo tracker.Ref, id tracker.RemoteID, limit int, now time.Time, res *syncResult) []dispatch.HeldTicket {
	var found []dispatch.HeldTicket
	asked := 0
	for _, name := range due {
		tks := formers[name]
		if id == "" || asked >= limit || ctx.Err() != nil || res.Stopped != "" {
			res.Left += len(tks)
			continue
		}
		asked++
		s.external.sync.noteAsked(repo.Host, target.guard.ProjectID, id, name, now)
		space := tks[0].Space
		var got tracker.RemoteID
		// The host's generation, then the credential: the verdict is kept
		// only while the generation is still the one taken.
		u, err := s.takeGitHub(ctx, repo)
		if err == nil {
			err = s.withGitHub(u, func(ad tracker.Adapter, c tracker.Credential) error {
				var e error
				got, e = ad.Repository(ctx, c, repo.Host, space)
				return e
			})
		}
		current := s.current(u)
		var rl *tracker.ErrRateLimited
		switch code := s.syncTokenStop(ctx, repo, err); {
		case code != "":
			// The token gone, or its file unreadable: GitHub was not asked
			// with one, and the sync stops, its counts kept.
			res.Stopped, res.Left = code, res.Left+len(tks)
		case err == nil && got == id:
			s.external.sync.noteName(repo.Host, target.guard.ProjectID, id, name, syncNameOurs, now, current)
			found = append(found, tks...)
		case ctx.Err() != nil:
			// Cut off by the sub-budget (or the run's end): left, not failed.
			res.Left += len(tks)
		case err == nil, errors.Is(err, tracker.ErrNotFound), errors.Is(err, tracker.ErrForbidden):
			s.external.sync.noteName(repo.Host, target.guard.ProjectID, id, name, syncNameForeign, now, current)
		case errors.As(err, &rl):
			res.Stopped, res.Left = syncCodeRateLimited, res.Left+len(tks)
		case errors.Is(err, tracker.ErrUnauthorized):
			res.Stopped, res.Left = syncCodeTokenRefused, res.Left+len(tks)
		default:
			s.external.sync.noteName(repo.Host, target.guard.ProjectID, id, name, syncNameFailed, now, current)
		}
	}
	return found
}

// What a lookup said of a name (syncState.names): of the listing's
// repository, of another, failed.
const (
	syncNameUnknown = iota
	syncNameOurs
	syncNameForeign
	syncNameFailed
)

// How long the server keeps what a lookup said: a name of the listing's
// repository or of another's for a day (so that the tickets of one found
// the listing's keep their place among the own reads); a failed lookup,
// and an own read GitHub answered not_found, wait SyncQuiet, then twice
// that after each failure in a row, at most a day.
const (
	syncNameKeep  = 24 * time.Hour
	syncFailedMax = 24 * time.Hour
)

// syncName is a name's lookup as the server keeps it: its verdict, when,
// and the failures in a row (failed: the backoff's count); for a not_found
// wait (syncState.gone), n is the highest number of its failures' reads.
type syncName struct {
	n       uint64
	verdict int
	at      time.Time
	failed  int
}

// until is when the verdict lapses: the name is due a lookup again then.
func (n syncName) until() time.Time {
	if n.verdict == syncNameFailed {
		wait := SyncQuiet
		for i := 1; i < n.failed && wait < syncFailedMax; i++ {
			wait *= 2
		}
		return n.at.Add(min(wait, syncFailedMax))
	}
	return n.at.Add(syncNameKeep)
}

// syncNameAsked is a name as formerNames gives it: its verdict while it
// holds (a failed one's while it waits its backoff), unknown otherwise.
type syncNameAsked struct {
	name    string
	verdict int
	at      time.Time
}

// maxSyncNames bounds the names' lookups kept, across every project.
const maxSyncNames = 1024

// syncNameKey is a name's key in syncState.names: the host first, so that
// a token saved for the host forgets its verdicts (forgetHost).
func syncNameKey(host, project string, id tracker.RemoteID, name string) string {
	return host + "\x00" + project + "\x00" + string(id) + "\x00" + name
}

// syncCursorKey is a project's key in syncState.cursor.
func syncCursorKey(host, project string, id tracker.RemoteID) string {
	return host + "\x00" + project + "\x00" + string(id)
}

// formerNames is the names with what the server knows of them for the
// project's repository (its id): a verdict that holds at now, unknown
// otherwise, in name order.
func (x *syncState) formerNames(host, project string, id tracker.RemoteID, names []string, now time.Time) []syncNameAsked {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]syncNameAsked, 0, len(names))
	for _, n := range names {
		a := syncNameAsked{name: n}
		if k, ok := x.names[syncNameKey(host, project, id, n)]; ok {
			a.at = k.at
			if now.Before(k.until()) {
				a.verdict = k.verdict
			}
		}
		out = append(out, a)
	}
	slices.SortFunc(out, func(a, b syncNameAsked) int { return strings.Compare(a.name, b.name) })
	return out
}

// noteName keeps a name's lookup (a failure counted on the ones in a row
// before it), while current says the generation of the host's token its
// request took is the host's still; otherwise nothing is kept.
func (x *syncState) noteName(host, project string, id tracker.RemoteID, name string, verdict int, now time.Time, current func() bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !current() {
		return
	}
	if x.names == nil {
		x.names = map[string]syncName{}
	}
	keepName(x.names, syncNameKey(host, project, id, name), verdict, now)
}

// noteAsked keeps the name as the project's last asked (its cursor), the
// oldest cursor let go past maxSyncNames.
func (x *syncState) noteAsked(host, project string, id tracker.RemoteID, name string, now time.Time) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.cursor == nil {
		x.cursor = map[string]syncCursor{}
	}
	x.cursor[syncCursorKey(host, project, id)] = syncCursor{name: name, at: now}
	for len(x.cursor) > maxSyncNames {
		oldest := ""
		for k, v := range x.cursor {
			if oldest == "" || v.at.Before(x.cursor[oldest].at) {
				oldest = k
			}
		}
		delete(x.cursor, oldest)
	}
}

// lastAsked is the project's last name asked, "" for none.
func (x *syncState) lastAsked(host, project string, id tracker.RemoteID) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.cursor[syncCursorKey(host, project, id)].name
}

// forgetHost forgets what lookups and own reads said under the host's
// token, as a token saved for it is a new reason to ask: its names'
// verdicts (another repository's, a failed lookup's backoff) and its
// issues' not_found waits.
func (x *syncState) forgetHost(host string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for k := range x.names {
		if strings.HasPrefix(k, host+"\x00") {
			delete(x.names, k)
		}
	}
	issue := "\x00" + dispatch.ExternalIdentity(tracker.GitHub, host, "")
	for k := range x.gone {
		if strings.Contains(k, issue) {
			delete(x.gone, k)
		}
	}
}

// keepName keeps a verdict under key in m (a failure counted on the ones
// in a row before it), letting go of those lapsed a day since, and of the
// oldest past maxSyncNames; it gives what it kept.
func keepName(m map[string]syncName, key string, verdict int, now time.Time) syncName {
	n := syncName{verdict: verdict, at: now}
	if verdict == syncNameFailed {
		n.failed = 1
		if k, ok := m[key]; ok && k.verdict == syncNameFailed {
			n.failed = k.failed + 1
		}
	}
	m[key] = n
	for k, v := range m {
		if now.Sub(v.until()) >= syncNameKeep {
			delete(m, k)
		}
	}
	for len(m) > maxSyncNames {
		oldest := ""
		for k, v := range m {
			if oldest == "" || v.at.Before(m[oldest].at) {
				oldest = k
			}
		}
		delete(m, oldest)
	}
	return n
}

// syncGoneKey is a held ticket's own read's key in syncState.gone: the
// project and the ticket's linked issue.
func syncGoneKey(project, identity string) string { return project + "\x00" + identity }

// readNumber is a read's number in the reads' order (syncState.seq),
// taken as the read begins.
func (x *syncState) readNumber() uint64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.seq++
	return x.seq
}

// markRead registers an own read of the issue, before it is sent, with its
// number in the reads' order; its caller lets it go (unmarkRead) once what
// its answer decides is decided.
func (x *syncState) markRead(identity string) *ownReadMarker {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.markers == nil {
		x.markers = map[string]map[*ownReadMarker]struct{}{}
	}
	if x.markers[identity] == nil {
		x.markers[identity] = map[*ownReadMarker]struct{}{}
	}
	x.seq++
	m := &ownReadMarker{n: x.seq}
	x.markers[identity][m] = struct{}{}
	return m
}

// unmarkRead lets an own read's marker go.
func (x *syncState) unmarkRead(identity string, m *ownReadMarker) {
	x.mu.Lock()
	defer x.mu.Unlock()
	delete(x.markers[identity], m)
	if len(x.markers[identity]) == 0 {
		delete(x.markers, identity)
	}
}

// answered notes a read of the issue that GitHub answered (a sync's
// listing page or own read, a person's Refresh, the read on opening, an
// Import, a link's, a preview's, a link read's or a move's read, an
// image's read; a 304 too), n its number in the reads' order (taken as it
// began), while current says the generation of the host's token its
// request took is the host's still: every own read of the issue under way
// with a lower number is superseded, and every project's not_found wait
// for it whose failures all have lower numbers ends (each project still
// counts its own failures). Under an older generation it supersedes
// nothing and ends no wait.
func (x *syncState) answered(identity string, n uint64, current func() bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !current() {
		return
	}
	for m := range x.markers[identity] {
		if m.n < n {
			m.superseded = true
		}
	}
	end := "\x00" + identity
	for k, w := range x.gone {
		if strings.HasSuffix(k, end) && w.n < n {
			delete(x.gone, k)
		}
	}
}

// judge is what an own read's failure is worth as its record is made
// (inside the record's transaction, after its guards): a not_found whose
// read a success of the issue superseded is no evidence (superseded wins);
// a failure under an older generation of the host's token is stale;
// otherwise it is recorded.
func (x *syncState) judge(m *ownReadMarker, notFound bool, current func() bool) dispatch.ReadVerdict {
	x.mu.Lock()
	defer x.mu.Unlock()
	switch {
	case notFound && m != nil && m.superseded:
		return dispatch.ReadSuperseded
	case !current():
		return dispatch.ReadStale
	}
	return dispatch.ReadRecorded
}

// keepGone keeps, once its record has committed, that an own read of the
// issue was answered not_found at now, unless a success with a higher
// number came meanwhile (superseded: no wait) or the host's token changed
// (stale: no wait); the wait keeps the highest number of its failures. It
// gives the verdict and, recorded, the failures in a row: the first is
// counted, the next wait their backoff and are counted nowhere.
func (x *syncState) keepGone(project, identity string, m *ownReadMarker, now time.Time, current func() bool) (dispatch.ReadVerdict, int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	switch {
	case m != nil && m.superseded:
		return dispatch.ReadSuperseded, 0
	case !current():
		return dispatch.ReadStale, 0
	}
	if x.gone == nil {
		x.gone = map[string]syncName{}
	}
	key := syncGoneKey(project, identity)
	prev := x.gone[key].n
	kept := keepName(x.gone, key, syncNameFailed, now)
	if k, ok := x.gone[key]; ok && m != nil {
		k.n = max(prev, m.n)
		x.gone[key] = k
	}
	return dispatch.ReadRecorded, kept.failed
}

// waits reports whether the ticket's own read waits its backoff at now.
func (x *syncState) waits(project, identity string, now time.Time) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	n, ok := x.gone[syncGoneKey(project, identity)]
	return ok && now.Before(n.until())
}

// isRefusal reports whether err is the store's refusal with the code.
func isRefusal(err error, code string) bool {
	var ref *dispatch.Refusal
	return errors.As(err, &ref) && ref.Code == code
}

// syncByRead orders tickets by the one tried longest ago first: a read
// that failed counts as a try, so one that keeps failing never holds the
// others back.
func syncByRead(a, b dispatch.HeldTicket) int {
	return cmp.Or(a.TriedAt().Compare(b.TriedAt()), cmp.Compare(a.Number, b.Number))
}

// syncPlan sorts a listing into the sync's work, counting what is held
// elsewhere: an issue a ticket of the project once had and no longer has
// (deleted, unlinked) is left out and counted nowhere; one the project's
// tickets hold is counted held once, and each of its tickets (two machines
// that each imported it, their stores merged since, keep two) is refreshed
// from the listing when the listing's time is later than its last read's
// (or that read failed, or kept no time), or when the listing names it by
// another repository or number than its snapshot does, and counted
// unchanged otherwise; one another project's live ticket holds is that
// project's; the rest are imported. A held open issue's ticket the listing
// does not hold, when the listing is whole (a cut listing proves nothing of
// what it did not reach), is read by itself when its snapshot names the
// repository as the tracker address, GitHub's answer or a listed issue
// does, and is a former name's (formers) otherwise.
func (s *Server) syncPlan(res *syncResult, held dispatch.Held, list tracker.IssueList, pages *syncPages, repo tracker.Ref) syncWork {
	listed := map[string]bool{}
	work := syncWork{formers: map[string][]dispatch.HeldTicket{}, inListing: listed}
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
		switch hts, ok := held.Tickets[id]; {
		case held.Removed[id]:
		case ok:
			res.Held++
			for _, ht := range hts {
				// A listed item whose repository or number is not the
				// snapshot's (its repository renamed, the issue moved) is
				// refreshed whatever its time: GitHub keeps an issue's time
				// through a rename.
				moved := !strings.EqualFold(it.Ref.Space, ht.Space) || it.Ref.ID != ht.ID
				if moved || ht.ReadFailed || ht.ReadUpdate.IsZero() || it.UpdatedAt.After(ht.ReadUpdate) {
					work.listed = append(work.listed, syncListed{ticket: ht, item: it, listedAt: pages.of(list, i).at})
				} else {
					res.Unchanged++
				}
			}
		case held.Elsewhere[id] != "":
			res.HeldElsewhere++
		default:
			work.imports = append(work.imports, it)
		}
	}
	if list.Whole {
		for id, hts := range held.Tickets {
			if listed[id] {
				continue
			}
			for _, ht := range hts {
				switch name := strings.ToLower(ht.Space); {
				case ht.Kind != tracker.KindIssue || ht.State != tracker.StateOpen || name == "":
				case spaces[name]:
					work.reads = append(work.reads, ht)
				default:
					work.formers[name] = append(work.formers[name], ht)
				}
			}
		}
	}
	slices.SortStableFunc(work.listed, func(a, b syncListed) int { return syncByRead(a.ticket, b.ticket) })
	for _, tks := range work.formers {
		slices.SortFunc(tks, syncByRead)
	}
	return work
}

// syncImport imports one listed issue (ticket.import under
// DerivedOpID(op, "import", its node id), the listed item its read,
// target's guard checked inside it), its images left pending for the
// ticket's first open: an issue another live ticket holds already (a sync
// or an Import beside this one) is counted held, here or elsewhere by the
// ticket's project; one a ticket of the project had and no longer has
// (deleted or unlinked since the sync read what the project holds) is
// counted nowhere; a project that is no longer the one the sync read
// stops the sync (project_changed, or archived). A quiet sync's import is
// refused not_importer when the project became shared since the sync
// began and this store did not make it: counted left, and false, so that
// the sync imports no more and goes on refreshing.
func (s *Server) syncImport(ctx context.Context, ds *dispatch.Store, op dispatch.Op, target syncTarget, it tracker.Item, res *syncResult) bool {
	dop := dispatch.Op{Actor: op.Actor, ID: dispatch.DerivedOpID(op.ID, "import", it.NodeID), By: op.By}
	wctx, wcancel := context.WithTimeout(ctx, s.trackerCaps().write)
	guard := target.guard
	guard.Quiet = target.quiet
	rc, err := ds.ImportTicket(wctx, dop, dispatch.ImportArgs{Project: target.key, URL: it.URL, Sync: &guard}, externalOf(it))
	wcancel()
	switch {
	case err == nil && rc.Refusal == dispatch.RefusalNotImporter:
		res.Left++
		return false
	case err != nil && ctx.Err() != nil:
		res.Left++
	case err != nil:
		// The store could not write it: a failure of the store's, not of
		// GitHub's, which stops the sync.
		s.syncStoreFailed(target, "import", err)
		res.Stopped, res.Left = syncCodeStoreFailed, res.Left+1
	case rc.Status == dispatch.StatusDone:
		res.New++
	case rc.Refusal == dispatch.RefusalExternalRemoved:
	case rc.Refusal == dispatch.RefusalArchived:
		res.Stopped, res.Left = syncCodeArchived, res.Left+1
	case rc.Refusal == dispatch.RefusalProjectChanged, rc.Refusal == dispatch.RefusalNotFound:
		res.Stopped, res.Left = syncCodeProjectChanged, res.Left+1
	case rc.Refusal == dispatch.RefusalExternalLinked:
		if project, _, _ := dispatch.ParseKey(rc.Key); project == target.key {
			res.Held++
		} else {
			res.HeldElsewhere++
		}
	default:
		res.fail(it.Ref.String(), "", syncCodeInvalid)
	}
	return true
}

// errSyncChanged and errSyncArchivedNow are syncBound's: the key names
// another project now, or the project's tracker address changed; the
// project was archived.
var (
	errSyncChanged     = errors.New("the project's key or tracker address changed")
	errSyncArchivedNow = errors.New("the project was archived")
)

// syncBound is nil when the key still names the project target read, with
// the tracker address it read and not archived; errSyncChanged or
// errSyncArchivedNow when it does not, a syncStoreError when the store's
// read failed.
func syncBound(ctx context.Context, ds *dispatch.Store, target syncTarget) error {
	pv, err := ds.Project(ctx, target.key)
	switch {
	case errors.Is(err, dispatch.ErrNotFound):
		return errSyncChanged
	case err != nil:
		return syncStoreError{err}
	case pv.Project.ID != target.guard.ProjectID || pv.Project.TrackerURL != target.guard.TrackerURL:
		return errSyncChanged
	case !pv.Project.ArchivedAt.IsZero():
		return errSyncArchivedNow
	}
	return nil
}

// syncStopOf is the stop a store's answer (a write's, a read's, or
// syncBound's) makes of the sync within ctx, "" for none: project_changed,
// archived; store_failed for a store that could not be read or written,
// an error that is neither a refusal nor ErrNotFound (a ticket deleted or
// changed since is not the sync's any more, which is no failure), its own
// deadline's among them; none once ctx has ended (its work is left).
func syncStopOf(ctx context.Context, err error) string {
	var se syncStoreError
	var ref *dispatch.Refusal
	switch {
	case err == nil, ctx.Err() != nil:
		return ""
	case errors.Is(err, errSyncChanged), isRefusal(err, dispatch.RefusalProjectChanged):
		return syncCodeProjectChanged
	case errors.Is(err, errSyncArchivedNow), isRefusal(err, dispatch.RefusalArchived):
		return syncCodeArchived
	case errors.As(err, &se):
		return syncCodeStoreFailed
	case errors.As(err, &ref), errors.Is(err, dispatch.ErrNotFound):
		return ""
	}
	return syncCodeStoreFailed
}

// syncStoreFailed logs a store failure that stopped the project's sync:
// the step and the store's error, never a ticket's text.
func (s *Server) syncStoreFailed(target syncTarget, step string, err error) {
	s.log.Warn("dispatch sync: the store failed: the sync stopped", "project", target.guard.ProjectID, "step", step, "err", err)
}

// syncRefresh refreshes one held ticket (refreshTicket, under
// DerivedOpID(op, "refresh", its key), target's guard checked inside each
// write), from its listed item or by its own read, under the ticket's
// lock, never waited for: one another read holds is left. A project that
// is no longer the one the sync read stops the sync (project_changed, or
// archived), before the ticket is read or within any of its writes, a
// failed read's record among them, before what the read met; a store that
// cannot be read stops it too (store_failed); a rate limit or a refused
// token met by its own read stops it there, and so does a token removed,
// or a token file unreadable, since the sync began (no_token,
// credentials_unusable: the read takes its credential afresh, and finds
// none). A refresh from the listing writes nothing over a read of the
// ticket newer than the moment its page was requested (listedAt, counted
// unchanged). A ticket that could not be
// refreshed (no snapshot to read it by, a read the store refused) is
// noted as tried, so it goes after the others the next time. An own read
// (press, listed nil) is bound to the listing's repository: a name that
// answers another is found foreign (no read's error recorded, no wait
// noted), its other tickets left alone this press; and a not_found waits
// its backoff, counted on the first in a row.
func (s *Server) syncRefresh(ctx context.Context, ds *dispatch.Store, op dispatch.Op, target syncTarget, ht dispatch.HeldTicket, listed *tracker.Item, listedAt time.Time, press *syncOwnReads, res *syncResult) {
	stop := func(code string) { res.Stopped, res.Left = code, res.Left+1 }
	// stopOn stops the sync on the stop the store's answer makes (a store
	// failure logged), and says whether it did.
	stopOn := func(step string, err error) bool {
		code := syncStopOf(ctx, err)
		if code == "" {
			return false
		}
		if code == syncCodeStoreFailed {
			s.syncStoreFailed(target, step, err)
		}
		stop(code)
		return true
	}
	if err := syncBound(ctx, ds, target); err != nil {
		if ctx.Err() != nil {
			res.Left++
		} else if !stopOn("bound", err) {
			stop(syncCodeProjectChanged)
		}
		return
	}
	release, ok := s.external.lock(ctx, "ticket:"+ht.TicketID, 0)
	if !ok {
		res.Left++
		return
	}
	defer release()
	ref := tracker.Ref{System: tracker.GitHub, Space: ht.Space, Kind: ht.Kind, ID: ht.ID}.String()
	if listed != nil {
		ref = listed.Ref.String()
	}
	tv, err := ticketFor(ctx, ds, ht.Key)
	switch {
	case ctx.Err() != nil:
		res.Left++
		return
	case stopOn("ticket", err):
		return
	case err != nil || tv.ID != ht.TicketID || tv.ExternalID != ht.Identity || tv.ProjectID != target.guard.ProjectID:
		// Deleted, unlinked or linked again since the listing: not this
		// sync's any more.
		return
	}
	// tried notes the ticket as tried, and says whether its record's
	// answer stopped the sync.
	tried := func(words string) bool {
		return stopOn("record", ds.SyncRecordReadError(ctx, ht.Key, ht.Identity, words, target.guard, lockedExpect(ht.TicketID)))
	}
	dop := dispatch.Op{Actor: op.Actor, ID: dispatch.DerivedOpID(op.ID, "refresh", ht.Key), By: op.By}
	guard := target.guard
	// A refresh from the listing writes nothing over a read of the ticket
	// newer than the moment its page was requested (ImportSync.ListedAt).
	guard.ListedAt = listedAt
	o := refreshOpts{listed: listed, guard: &guard, locked: ht.TicketID}
	if press != nil {
		// An own read: its marker registered before it is sent and kept
		// until its wait is decided; its failure judged as it is recorded.
		o.space, o.judged = press.space, true
		o.marker = s.external.sync.markRead(ht.Identity)
		defer s.external.sync.unmarkRead(ht.Identity, o.marker)
	}
	out, err := s.refreshTicket(ctx, ctx, ds, dop, ht.Key, tv, o)
	switch out.stage {
	case "":
		switch {
		case out.changed && out.rc.Repeat:
			// The operation's receipt from an earlier send (a press resent
			// after a restart forgot it): this press refreshed nothing, and
			// the next one reads the ticket again.
			res.Left++
		case out.changed:
			res.Refreshed++
		default:
			res.Unchanged++
		}
	case refreshUnlinked:
		if tv.ExternalID != "" {
			tried("the ticket holds no snapshot of its linked issue to read it by")
		}
	case refreshRead:
		var rl *tracker.ErrRateLimited
		// tokenStopped asks syncTokenStop once (it may take a credential
		// again) and keeps its answer, which the stop uses: a token saved
		// between two asks never stops the sync with no reason.
		tokenStop := ""
		tokenStopped := func() bool {
			tokenStop = s.syncTokenStop(ctx, tracker.Ref{System: tracker.GitHub, Host: press.host, Space: ht.Space}, err)
			return tokenStop != ""
		}
		switch {
		case ctx.Err() != nil:
			res.Left++
		case stopOn("record", out.recordErr):
		case errors.As(err, &rl):
			stop(syncCodeRateLimited)
		case errors.Is(err, tracker.ErrUnauthorized):
			stop(syncCodeTokenRefused)
		case press != nil && tokenStopped():
			// The token gone, or its file unreadable: no ticket is counted
			// for it, and the sync stops on the one answer syncTokenStop gave,
			// its counts kept.
			stop(tokenStop)
		case out.recordErr != nil:
			// A guard refused the record (the ticket deleted, relinked or
			// rekeyed during the read): not this sync's any more, counted
			// nowhere, no wait kept.
		case press != nil && out.foreign:
			// The name the read asked about answers another repository now:
			// none of its tickets is read this press, and it is another's for
			// a day, kept only while the host's token is the one it read with.
			name := strings.ToLower(out.foreignName)
			press.foreign[name] = true
			s.external.sync.noteName(press.host, target.guard.ProjectID, press.space, name, syncNameForeign, s.syncNow(), s.current(out.use))
		case press != nil && syncReadCode(err) == syncCodeNotFound:
			// GitHub has it no more, or the token sees it no more: it waits
			// a backoff, as a lookup does, counted on the first in a row. A
			// read a success of the issue superseded is no evidence, counted
			// nowhere (superseded wins); one under a token replaced since
			// counts once as failed and keeps nothing (stale).
			verdict, n := out.verdict, 0
			if verdict == dispatch.ReadRecorded {
				verdict, n = s.external.sync.keepGone(target.guard.ProjectID, ht.Identity, o.marker, s.syncNow(), s.current(out.use))
			}
			switch {
			case verdict == dispatch.ReadSuperseded:
			case verdict == dispatch.ReadStale, n == 1:
				press.failed[ht.Identity] = true
				res.fail(ref, ht.Key, syncCodeNotFound)
			default:
				press.failed[ht.Identity] = true
			}
		default:
			res.fail(ref, ht.Key, syncReadCode(err))
		}
	case refreshWrite:
		switch {
		case ctx.Err() != nil:
			res.Left++
		case stopOn("refresh", err):
		case out.rc.Refusal == dispatch.RefusalProjectChanged:
			stop(syncCodeProjectChanged)
		case out.rc.Refusal == dispatch.RefusalArchived:
			stop(syncCodeArchived)
		case err == nil && out.rc.Refusal == dispatch.RefusalStaleRead:
			res.Unchanged++
		case out.rc.Refusal == dispatch.RefusalNotFound:
			// Deleted since: not this sync's any more.
		default:
			if !tried("the read could not be kept") {
				res.fail(ref, ht.Key, syncCodeInvalid)
			}
		}
	default:
		switch {
		case ctx.Err() != nil:
			res.Left++
		case stopOn("record", err):
		case isRefusal(err, dispatch.RefusalStaleRead):
			res.Unchanged++
		case isRefusal(err, dispatch.RefusalNotFound), errors.Is(err, dispatch.ErrNotFound):
			// Deleted since: not this sync's any more.
		default:
			if !tried("the read could not be kept") {
				res.fail(ref, ht.Key, syncCodeInvalid)
			}
		}
	}
}

// syncTokenStop is the stop a read's error makes of a sync when its
// credential is the cause: a take refused (no_token: the host's token
// removed while the sync ran, none from the environment;
// credentials_unusable: the token file unreadable), or an adapter's
// unsupported answer (an Enterprise host's token removed after the take,
// before the adapter read the hosts again) that a credential taken again
// shows was the token's going; "" otherwise.
func (s *Server) syncTokenStop(ctx context.Context, repo tracker.Ref, err error) string {
	var ae *apiError
	if errors.As(err, &ae) {
		switch ae.Code {
		case syncCodeNoToken:
			return syncCodeNoToken
		case syncCodeCredentialsUnusable:
			return syncCodeCredentialsUnusable
		}
		return ""
	}
	if !errors.Is(err, tracker.ErrUnsupported) {
		return ""
	}
	if _, terr := s.takeGitHub(ctx, repo); terr != nil && !errors.Is(terr, errItemBusy) {
		return s.syncTokenStop(ctx, repo, terr)
	}
	return ""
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
