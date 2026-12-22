package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
	"github.com/rocksolidlabs/conductor/internal/tracker"
)

// A ticket's GitHub item (docs/plans/tracker-linking.md, PR-4): the
// preview, the import with its images, the link and the unlink, the
// refresh, the field owners, a link's read, the read after a link's add
// and the close's reads for merged. Every request to GitHub is made in one
// place, atGitHub: the credential from credentialFor, then the adapter's
// call with it, which alone opens it; no handler here builds a request, a
// header or an address. The token reaches only its own host's API, in one
// header, through the adapter's transport (internal/tracker), whose every
// request is made on a connection of its own. Nothing GitHub answers is
// logged: a line names the route, the item's reference and the answer's
// status. A refusal is in fixed words (trackerAnswer), naming an item only
// in the form its parse accepted. What an item gives (its title, body,
// labels, people and images) is content from outside: it goes into
// Dispatch through the store's own operations and bounds, read within the
// adapter's bounds, and nothing is made of it (no command, path, address
// or template): an image is fetched only by the adapter, from the hosts
// its rule admits, under the address the read named.

// The bounds of a route that reads GitHub: each route's deadline is the
// sum of its steps' caps (trackerCaps).
const (
	// TrackerReadTimeout bounds the preview, a link, an unlink, a field
	// given back and a link's read: the lock, the reads, one write.
	TrackerReadTimeout = trackerBusyWait + trackerReadsBudget + dispatchWriteTimeout
	// ImportTimeout bounds an import and a refresh: the lock, the reads,
	// the ticket's write, the images (their downloads and their commits).
	ImportTimeout = trackerBusyWait + trackerReadsBudget + dispatchWriteTimeout + trackerImagesBudget
	// MergedCloseTimeout bounds a ticket's edit to done when its project
	// requires merged: the links' locks and their reads, at most
	// maxCloseReads at once, in one phase; the reads' records, each
	// within a write's cap of its own; the edit.
	MergedCloseTimeout = trackerBusyWait + mergedReadsBudget + dispatchWriteTimeout + dispatchWriteTimeout

	// trackerBusyWait bounds a wait for a ticket's or a link's lock (the
	// plan's trackerLockWait, a name trackers.go's file lock holds).
	trackerBusyWait = 15 * time.Second
	// trackerReadsBudget bounds a phase's requests to GitHub (an item's
	// two, a refresh's second read, a link's checks), each still within
	// the adapter's own RequestTimeout.
	trackerReadsBudget = 45 * time.Second
	// trackerImagesBudget bounds an import's or a refresh's images: their
	// downloads (each within the adapter's ImageTimeout) and commits.
	trackerImagesBudget = 60 * time.Second
	// mergedReadsBudget bounds each of the close's reads of its delivery
	// links: an item's read in the first pass, its checks in the second.
	mergedReadsBudget = 30 * time.Second
	// maxCloseReads is the close's reads made at once, in each pass.
	maxCloseReads = 4
)

// trackerCaps is the caps of a route's steps; the product's are
// defaultTrackerCaps, a test's scaled down through externalState.caps.
type trackerCaps struct {
	busy, reads, images, merged, write, post, syncList, syncItems time.Duration
	// syncWrites, syncReads and syncLookups are a sync's press's bounds
	// (MaxSyncWrites, MaxSyncReads, MaxSyncLookups), syncLookupTime its
	// lookups' longest sub-budget (syncLookupBudget).
	syncWrites, syncReads, syncLookups int
	syncLookupTime                     time.Duration
}

var defaultTrackerCaps = trackerCaps{busy: trackerBusyWait, reads: trackerReadsBudget, images: trackerImagesBudget, merged: mergedReadsBudget, write: dispatchWriteTimeout,
	post: publishPostBudget, syncList: syncListBudget, syncItems: syncItemsBudget, syncWrites: MaxSyncWrites, syncReads: MaxSyncReads,
	syncLookups: MaxSyncLookups, syncLookupTime: syncLookupBudget}

// externalState is the server's part of this file: the locks of a
// ticket's and a link's reads, held from the request to GitHub to the
// commit (never a database transaction across the call), and the tests'
// seams (caps, cut, waiting), unset in the product.
type externalState struct {
	mu   sync.Mutex
	held map[string]chan struct{}
	caps *trackerCaps
	// cut, when set, is asked after an import's ticket ("ticket") and after
	// each image's commit ("image"): true ends the route there, as a crash
	// would, so a resend is what completes it.
	cut func(at string) bool
	// waiting, when set, is told of a lock found held, before its wait.
	waiting func(key string)
	// stop ends as the server begins to stop (end): every request this
	// file makes to GitHub is made under a context made of it; once it has
	// ended, no call enters atGitHub, and a request already inside is
	// ended by its context.
	stop    context.Context
	stopped context.CancelFunc
	// now, when set, is the publications' clock (dispatch_publish.go);
	// publishStep, when set, is told of a publication route's points
	// (publishSeam).
	now         func() time.Time
	publishStep func(ctx context.Context, at, id string)
	// closePhase, when set, is handed a close's phase as its reads begin
	// (readForClose): the func ends the phase as its cap would.
	closePhase func(end func())
	// syncPhase, when set, is handed a sync's items' phase as it begins
	// (runSync): endItems ends the phase as its budget would, endRun the
	// whole run's deadline as it would.
	syncPhase func(endItems, endRun func())
	// lookupPhase, when set, is handed the lookups' sub-budget as it begins
	// (runSync): the func ends it as its deadline would, the items' phase
	// going on.
	lookupPhase func(end func())
	// syncAt, when set, is told of a press's steps (handleDispatchSync):
	// "reserved" once its op is its own, "read" after each read of its
	// project (syncPressed), "stale" before it waits for a run
	// of its project for another target, "resend" before a resend waits
	// for its first send's answer, "run" as the run its press owns begins,
	// "joined" as a press joins a run under way.
	syncAt func(at string)
	// sync is the projects' syncs (dispatch_sync.go); quiet the quiet
	// refresh's notes (dispatch_quiet.go); gens the hosts' token
	// generations those notes are kept under (dispatch_gens.go).
	sync  syncState
	quiet quietState
	gens  hostGens
	// beforeImport, when set, runs before each image's import, after its
	// download; locked, once lockTicket holds a ticket's lock, with its
	// name, before its caller reads the ticket; tookCredential, once
	// takeGitHub has read a credential, before its caller uses it;
	// refusedCredential, once takeGitHub's read of a credential failed,
	// before its caller is answered (tests' seams).
	beforeImport      func(image string)
	locked            func(name string)
	tookCredential    func(host string)
	refusedCredential func(host string)
	// tokens is the server's token lock (dispatch_gens.go): the token
	// file's read and write, the generation's raise and the forgetting of
	// the host's notes, together. forgetting, when set, runs inside a
	// token's change between the raise and the forgetting, admitting,
	// before a download's admission (tests' seams).
	tokens     sync.Mutex
	forgetting func(host string)
	admitting  func(image string)
	// pinRead, when set, is handed what an operation's read of its ticket's
	// id by its key answered (pinOf), and answers in its place (a test's
	// store failure).
	pinRead func(key, id string, err error) (string, error)
}

// stopping is the context that ends as the server begins to stop.
func (x *externalState) stopping() context.Context {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.stop == nil {
		x.stop, x.stopped = context.WithCancel(context.Background())
	}
	return x.stop
}

// end ends stopping's context, at WaitBackground and Shutdown, where the
// server marks its own work done.
func (x *externalState) end() {
	x.stopping()
	x.mu.Lock()
	end := x.stopped
	x.mu.Unlock()
	end()
}

func (s *Server) trackerCaps() trackerCaps {
	if c := s.external.caps; c != nil {
		return *c
	}
	return defaultTrackerCaps
}

// lock takes the lock named key within wait: false when another holds it
// past wait or ctx ends; the func lets it go.
func (x *externalState) lock(ctx context.Context, key string, wait time.Duration) (func(), bool) {
	release, got := x.lockWithin(ctx, key, wait)
	return release, got == lockTaken
}

// How a lock's wait ended (lockWithin): taken, past its wait, or its
// context ended (a server's stop, the request's end).
const (
	lockTaken = iota
	lockTimedOut
	lockEnded
)

// lockWithin is lock, saying how its wait ended.
func (x *externalState) lockWithin(ctx context.Context, key string, wait time.Duration) (func(), int) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		x.mu.Lock()
		if x.held == nil {
			x.held = map[string]chan struct{}{}
		}
		ch, busy := x.held[key]
		if !busy {
			ch = make(chan struct{})
			x.held[key] = ch
			x.mu.Unlock()
			return func() {
				x.mu.Lock()
				delete(x.held, key)
				x.mu.Unlock()
				close(ch)
			}, lockTaken
		}
		x.mu.Unlock()
		if x.waiting != nil {
			x.waiting(key)
		}
		select {
		case <-ch:
		case <-timer.C:
			return nil, lockTimedOut
		case <-ctx.Done():
			return nil, lockEnded
		}
	}
}

// An operation on a ticket by its key (a refresh, a link, an unlink, a
// field's owner, a prepare) is pinned to the ticket its key names when the
// operation first resolves it, before any wait for the ticket's lock, and
// never follows the key after: a rekey during the wait (or after it, before
// the ticket is read) that gives the key to another ticket, or leaves it
// naming none, refuses the operation ticket_changed, kept under its id
// (refuseChanged), so a resend gets the same refusal. The pin is the
// operation's: a send reserves its op (its actor and id, reserveOp) before
// it resolves the key, and holds it while it is alive, so another send of
// the same operation on this server waits for it to end, then looks for
// its receipt (its replay) and only then resolves the key. After a send
// that ended with no receipt (tracker_busy, a GitHub failure, a refresh
// that changed nothing), a resend resolves the key afresh. The server's
// memory: two servers writing one store each keep their own, and a
// restart forgets them.

// opLockName is the name of an operation's reservation: its actor and id.
func opLockName(op dispatch.Op) string { return "op:" + op.Actor + "\x00" + op.ID }

// reserveOp takes the operation's reservation (opLockName) until the
// deadline: a send of the same operation alive on this server holds it
// until it ends. The func lets it go; how its wait ended (lockWithin).
func (s *Server) reserveOp(ctx context.Context, op dispatch.Op, deadline time.Time) (func(), int) {
	return s.external.lockWithin(ctx, opLockName(op), max(0, time.Until(deadline)))
}

// reserveOpFor is reserveOp, answering 503 tracker_busy (Retry-After)
// when it could not: false once it answered.
func (s *Server) reserveOpFor(ctx context.Context, w http.ResponseWriter, op dispatch.Op, deadline time.Time) (func(), bool) {
	release, got := s.reserveOp(ctx, op, deadline)
	if got != lockTaken {
		busy(w)
		return nil, false
	}
	return release, true
}

// ticketLockName is the name of the lock of the ticket with the id: its
// id, which a rekey keeps, so that reads of one ticket under its key
// before a rekey and after it are made one at a time; a pin of no ticket
// locks by the key (the read that follows answers it).
func ticketLockName(id, key string) string {
	if id == "" {
		return "ticket-key:" + key
	}
	return "ticket:" + id
}

// lockTicket takes the lock of the ticket the operation pinned (pin, or
// key for a pin of none: ticketLockName) until the deadline, never named
// from the key again; how its wait ended. Its caller reads the ticket
// after the lock (pinnedTicket) and refuses the operation when the key names
// another, and every write it then makes takes the pin (lockedExpect),
// which the store checks inside the write.
func (s *Server) lockTicket(ctx context.Context, key, pin string, deadline time.Time) (func(), int) {
	name := ticketLockName(pin, key)
	release, got := s.external.lockWithin(ctx, name, max(0, time.Until(deadline)))
	if got == lockTaken && s.external.locked != nil {
		s.external.locked(name)
	}
	return release, got
}

// lockedExpect is what a write made under the lock of the ticket with the
// id expects (dispatch.Expect): that the key names it still.
func lockedExpect(id string) dispatch.Expect { return dispatch.Expect{Bound: true, TicketID: id} }

// lockTicketFor is lockTicket, answering 503 tracker_busy (Retry-After)
// when it could not: false once it answered.
func (s *Server) lockTicketFor(ctx context.Context, w http.ResponseWriter, key, pin string, deadline time.Time) (func(), bool) {
	release, got := s.lockTicket(ctx, key, pin, deadline)
	if got != lockTaken {
		busy(w)
		return nil, false
	}
	return release, true
}

// pinnedTicket is key's ticket read under the lock of the ticket the
// operation pinned (ticketFor): changed when the key names another ticket
// than the pin now, none where it named one, or one where it named none.
// A store's failure is no change.
func pinnedTicket(ctx context.Context, ds *dispatch.Store, key, pin string) (tv dispatch.TicketView, changed bool, err error) {
	tv, err = ticketFor(ctx, ds, key)
	switch {
	case errors.Is(err, dispatch.ErrNotFound):
		return tv, pin != "", err
	case err != nil && tv.ID == "":
		return tv, false, err
	}
	return tv, tv.ID != pin, err
}

// refuseChanged refuses the operation (its intent and args, as its write
// takes them) ticket_changed, kept under its id (dispatch.RefuseChanged):
// its key names another ticket than the one it pinned, or none. A key
// that names the pinned ticket again by then is answered as a lock not
// taken, nothing written.
func (s *Server) refuseChanged(ctx context.Context, w http.ResponseWriter, ds *dispatch.Store, op dispatch.Op, intent string, args any, key, pin string) {
	rc, err := ds.RefuseChanged(ctx, op, intent, args, key, lockedExpect(pin))
	if errors.Is(err, dispatch.ErrPinHolds) {
		busy(w)
		return
	}
	s.writeOp(w, "ticket", rc, err, false, "ticket", ticketAfter(ctx, ds, key))
}

// pinOf is the pin of an operation on key's ticket: the id of the ticket
// the key names now, "" when it names none (dispatch.ErrNotFound alone). A
// store's failure pins nothing and fails the operation, answered as the
// store's failures are: false once it answered.
func (s *Server) pinOf(ctx context.Context, w http.ResponseWriter, ds *dispatch.Store, key string) (string, bool) {
	id, err := ds.TicketIDByKey(ctx, key)
	if s.external.pinRead != nil {
		id, err = s.external.pinRead(key, id, err)
	}
	switch {
	case errors.Is(err, dispatch.ErrNotFound):
		return "", true
	case err != nil:
		s.dispatchError(w, "ticket", err)
		return "", false
	}
	return id, true
}

// busy answers 503 tracker_busy (Retry-After): a lock not taken, or a
// ticket that is not the one locked (a rekey after the lock gave its key
// to another).
func busy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeAPIError(w, errItemBusy)
}

// errItemBusy answers a lock not taken within its wait: nothing read or
// written.
var errItemBusy = newAPIError(http.StatusServiceUnavailable, "tracker_busy", "another read of this item is under way: try again")

// lockFor takes key's lock within the caps' wait, answering 503
// tracker_busy (Retry-After) when it could not: false once it answered.
func (s *Server) lockFor(ctx context.Context, w http.ResponseWriter, key string) (func(), bool) {
	release, ok := s.external.lock(ctx, key, s.trackerCaps().busy)
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeAPIError(w, errItemBusy)
	}
	return release, ok
}

// atGitHub is the one door of this file to GitHub: once the server has
// begun to stop, none (errItemBusy, nothing asked); else the credential
// for ref (credentialFor, 412 no_token without one), then fn with the
// adapter, which alone opens it and makes every request.
func (s *Server) atGitHub(ctx context.Context, ref tracker.Ref, fn func(tracker.Adapter, tracker.Credential) error) error {
	if s.external.stopping().Err() != nil {
		return errItemBusy
	}
	c, err := s.credentialFor(ctx, ref)
	if err != nil {
		return err
	}
	return fn(s.trackers.gh, c)
}

// errNotAnItem answers what no adapter parses, quoting nothing of it.
var errNotAnItem = newAPIError(http.StatusBadRequest, "not_a_tracker_url", "not a GitHub issue or pull request this server reads: https://github.com/<owner>/<repo>/issues/<n> or …/pull/<n> (or a GitHub Enterprise Server's host with a saved token), owner/repo#n, or #n in the project's repository")

// parseItem reads raw as an item's reference, the repository of a short
// form space's (a repository's URL or a git remote).
func (s *Server) parseItem(raw, space string) (tracker.Ref, *apiError) {
	ref, err := s.trackers.gh.Parse(raw, space)
	if err != nil {
		return tracker.Ref{}, errNotAnItem
	}
	return ref, nil
}

// errNoTracker answers #n in a project with no tracker address, and
// errNoDefault a short form in one whose tracker address is set and is no
// repository this server reads; neither quotes the address.
var (
	errNoTracker = newAPIError(http.StatusBadRequest, "not_a_tracker_url", "#n needs the project's tracker address, and the project has none: give the item's whole address (https://github.com/<owner>/<repo>/issues/<n>), or set the project's tracker address")
	errNoDefault = newAPIError(http.StatusBadRequest, "not_a_tracker_url", "the project's tracker address is not a GitHub repository this server reads: give the item's whole address (https://github.com/<owner>/<repo>/issues/<n>), or set the project's tracker address")
)

// projectItem reads raw as an item's reference in project p, for the
// preview, the import and the link alike. A whole address is read as it
// is. A short form's default repository is the project's tracker address
// and nothing else (the project's folder is never read): with none, there
// is no default (#n is errNoTracker, owner/repo#n read on github.com); one
// naming a repository on a host the parser admits is the default; one set
// and unusable (in no form the parser reads, or on a host it does not
// admit) refuses every short form (errNoDefault), none read on another
// host. A short form whose parse names another host than the address's
// first parse is refused the same way (the hosts are read at each parse).
func (s *Server) projectItem(raw string, p dispatch.Project) (tracker.Ref, *apiError) {
	switch {
	case strings.Contains(raw, "://"):
		return s.parseItem(raw, "")
	case p.TrackerURL == "":
		if space, _, ok := strings.Cut(strings.TrimSpace(raw), "#"); ok && space == "" {
			return tracker.Ref{}, errNoTracker
		}
		return s.parseItem(raw, "")
	}
	// The address read as #n's repository: the parser refuses one it does
	// not read or whose host it does not admit.
	d, err := s.trackers.gh.Parse("#1", p.TrackerURL)
	if err != nil {
		return tracker.Ref{}, errNoDefault
	}
	ref, ae := s.parseItem(raw, p.TrackerURL)
	if ae == nil && ref.Host != d.Host {
		return tracker.Ref{}, errNoDefault
	}
	return ref, ae
}

// snapshotRef is the item a ticket's snapshot names, and its validators'
// node id.
func snapshotRef(raw []byte) (tracker.Ref, string, bool) {
	sn, ok := dispatch.ParseSnapshot(string(raw))
	return tracker.Ref{System: sn.System, Host: sn.Host, Space: sn.Space, Kind: sn.Kind, ID: sn.ID}, sn.NodeID, ok
}

// etag is a validator as the store keeps one, or none: printable ASCII,
// at most dispatch.MaxValidator bytes, with no address or query in it.
func etag(v string) string {
	if len(v) > dispatch.MaxValidator || strings.ContainsAny(v, "?") || strings.Contains(v, "://") || strings.ContainsFunc(v, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		return ""
	}
	return v
}

// externalOf is a read as the store's operations take it: the snapshot
// with the body's images as the manifest's ids and its steps to reproduce,
// the body, the validators. Every text GitHub wrote is made storable here
// (dispatch.Storable: the title, the labels, the assignees, the author,
// the milestone and the base branch as one line each, the body as lines);
// the rest is of a fixed form the adapter made (the place, the ids, the
// state, the times, the commits) or the store admits (the page, the
// images' ids). The store cuts and digests it.
func externalOf(it tracker.Item) dispatch.ExternalRead {
	line := func(s string, n int) string { return dispatch.Storable(s, n, false) }
	lines := func(l []string, n int) []string {
		out := make([]string, 0, len(l))
		for _, s := range l {
			out = append(out, line(s, n))
		}
		return out
	}
	body := dispatch.Storable(it.Body, tracker.MaxBody, true)
	repro, _ := tracker.Repro(body)
	sn := dispatch.ExternalSnapshot{V: dispatch.SnapshotVersion, System: it.Ref.System, Host: it.Ref.Host, Space: it.Ref.Space, Kind: it.Ref.Kind, ID: it.Ref.ID,
		NodeID: it.NodeID, DatabaseID: string(it.DatabaseID), URL: it.URL, Title: line(it.Title, dispatch.MaxSnapshotTitle), BodyTruncated: it.BodyTruncated,
		State: it.State, StateReason: it.StateReason, Merged: it.Merged, MergedAt: it.MergedAt, MergeSha: it.MergeSHA, HeadSha: it.HeadSHA,
		BaseRef: line(it.BaseRef, dispatch.MaxSnapshotName), Labels: lines(it.Labels, dispatch.MaxSnapshotLabel), LabelsTotal: max(it.LabelsTotal, len(it.Labels)),
		Assignees: lines(it.Assignees, dispatch.MaxSnapshotLogin), Milestone: line(it.Milestone, dispatch.MaxSnapshotName), Author: line(it.Author, dispatch.MaxSnapshotLogin),
		AuthorID: string(it.AuthorID), CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt, ClosedAt: it.ClosedAt, Repro: repro}
	for _, im := range it.Images {
		sn.Images = append(sn.Images, dispatch.SnapshotImage{ID: im.ID})
	}
	return dispatch.ExternalRead{Snapshot: sn, Body: body, IssueETag: etag(it.Validators.Issue), PullETag: etag(it.Validators.Pull)}
}

// checkWord is a check's status or conclusion as a read keeps it: the
// system's word (lower-case letters and '_', at most 40), "" for none, and
// "other" for anything else, which the store counts as other.
func checkWord(s string) string {
	if s == "" || len(s) <= 40 && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz_") == "" {
		return s
	}
	return "other"
}

// trackerAnswer is a GitHub path's failure as its answer, in fixed words
// (never a word GitHub sent, a header or an address), naming the item only
// as its parse accepted it: an *apiError (credentialFor's: 412 no_token,
// 400 invalid_host) as it is; 404 external_not_found; 422 token_refused
// for a token GitHub refuses (never 401, which the app reads as its own
// token refused); 403 token_permission; 429 rate_limited; 409 moved for an
// item that is another than the one held, or a repository's name that now
// names another; 502 tracker_bound past an answer's bound; 502
// tracker_unavailable for the rest (a network failure, a timeout, a 5xx,
// an answer the adapter cannot read, the request's end).
func trackerAnswer(err error, ref tracker.Ref) *apiError {
	var ae *apiError
	var rl *tracker.ErrRateLimited
	var mv *tracker.ErrMoved
	item := "the item " + ref.String()
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.As(err, &rl):
		return newAPIError(http.StatusTooManyRequests, "rate_limited", "GitHub is limiting this token's requests: try again later")
	case errors.As(err, &mv):
		return newAPIError(http.StatusConflict, "moved", item+" is now another item, "+mv.To.String()+": unlink it and link that one")
	case errors.Is(err, tracker.ErrTargetChanged):
		return newAPIError(http.StatusConflict, "moved", "the repository of "+item+" now names another repository")
	case errors.Is(err, tracker.ErrNotFound):
		return newAPIError(http.StatusNotFound, "external_not_found", "GitHub has no item "+ref.String()+", or the token cannot see it")
	case errors.Is(err, tracker.ErrUnauthorized):
		return newAPIError(http.StatusUnprocessableEntity, "token_refused", "GitHub refused the token saved for "+ref.Host+": save a new one in Settings")
	case errors.Is(err, tracker.ErrForbidden):
		return newAPIError(http.StatusForbidden, "token_permission", "the token saved for "+ref.Host+" lacks a permission this read needs")
	case errors.Is(err, tracker.ErrBound):
		return newAPIError(http.StatusBadGateway, "tracker_bound", "GitHub's answer for "+item+" was past its bound")
	}
	return newAPIError(http.StatusBadGateway, "tracker_unavailable", "GitHub could not be reached for "+item+", or its answer could not be read")
}

// trackerFail answers a GitHub path's failure (trackerAnswer), Retry-After
// beside a rate limit, and logs it: the route, the reference, the status.
func (s *Server) trackerFail(w http.ResponseWriter, r *http.Request, ref tracker.Ref, err error) {
	ae := trackerAnswer(err, ref)
	if s.external.stopping().Err() != nil {
		// The server's stop ended it: a busy route's answer.
		ae = errItemBusy
		w.Header().Set("Retry-After", "5")
	}
	var rl *tracker.ErrRateLimited
	if errors.As(err, &rl) {
		wait := 60
		if !rl.Reset.IsZero() {
			wait = max(1, int(time.Until(rl.Reset).Seconds()+0.999))
		}
		w.Header().Set("Retry-After", strconv.Itoa(wait))
	}
	s.trackerLog(r, ref, ae.status)
	writeAPIError(w, ae)
}

// trackerLog is a GitHub path's one line: the route, the reference (as its
// parse accepted it), the status answered.
func (s *Server) trackerLog(r *http.Request, ref tracker.Ref, status int) {
	s.log.Info("tracker read", "route", r.Pattern, "ref", ref.Key(), "status", status)
}

// trackerContext is a route's context: the request's values, not its end
// (a client gone mid-way leaves the operation whole, its resend answered
// by the receipt), bounded by its deadline, and made of the server's stop
// (externalState.stopping), so it has ended already when the stop began
// before it, and ends with the stop for a route begun before.
func (s *Server) trackerContext(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(stopValues{s.external.stopping(), r.Context()}, d)
}

// stopValues is the server's stop with a request's values. The stop's own
// values are asked first, so the context package finds the stop as the
// parent it cancels with (the stop ends it in its own cancel, not from a
// goroutine after), and the request's after.
type stopValues struct {
	context.Context
	values context.Context
}

func (c stopValues) Value(key any) any {
	if v := c.Context.Value(key); v != nil {
		return v
	}
	return c.values.Value(key)
}

// The bodies of this file's writes.
type (
	externalPreviewBody struct {
		URL     string `json:"url"`
		Project string `json:"project,omitempty"`
	}
	externalImportBody struct {
		dispatchOp
		URL       string   `json:"url"`
		Status    string   `json:"status,omitempty"`
		Priority  int      `json:"priority,omitempty"`
		Horizon   string   `json:"horizon,omitempty"`
		Owner     string   `json:"owner,omitempty"`
		Assignees []string `json:"assignees,omitempty"`
		Labels    []string `json:"labels,omitempty"`
		Milestone string   `json:"milestone,omitempty"`
		// Images false leaves the manifest's images pending.
		Images *bool `json:"images,omitempty"`
	}
	externalLinkBody struct {
		dispatchOp
		URL string `json:"url"`
	}
	externalRefreshBody struct {
		dispatchOp
		Images *bool `json:"images,omitempty"`
		// Quiet is the page's read on opening (dispatch_quiet.go).
		Quiet bool `json:"quiet,omitempty"`
	}
	externalAuthorityBody struct {
		dispatchOp
		Field string `json:"field"`
		Owner string `json:"owner"`
	}
	linkReadBody struct{}
)

// decodeExternal decodes a body of this file's routes into v, at most
// maxBody, first of all (before the path's key and id are read): 413
// bound past it, 400 invalid_request in the decoder's words; op, when
// given, is checked as readOp checks it. False once it answered.
func decodeExternal(w http.ResponseWriter, r *http.Request, v any, op *dispatchOp) bool {
	if op != nil {
		return readOp(w, r, v, op, maxBody)
	}
	if err := decodeJSONLimit(w, r, v, maxBody); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "bound", fmt.Sprintf("the body is more than %d KiB", maxBody>>10))
		} else {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		}
		return false
	}
	return true
}

// externalStart begins one of this file's writes: its body decoded first
// (decodeExternal), the store for a write, the path's key (keyOf); false
// once it answered.
func (s *Server) externalStart(w http.ResponseWriter, r *http.Request, v any, op *dispatchOp, keyOf func(http.ResponseWriter, *http.Request) (string, bool)) (*dispatch.Store, string, bool) {
	if !decodeExternal(w, r, v, op) {
		return nil, "", false
	}
	ds, ok := s.dispatchWriter(w)
	if !ok {
		return nil, "", false
	}
	key, ok := keyOf(w, r)
	return ds, key, ok
}

// replayed answers an operation sent again from its receipt (Replay): true
// once it answered. A route asks it first, a shortcut, and again once it
// holds the ticket's lock, which a first send holds from its read of
// GitHub through its commit: that answer decides, so a resend that waited
// for its first send answers what the first did and asks GitHub nothing.
func (s *Server) replayed(ctx context.Context, w http.ResponseWriter, ds *dispatch.Store, op dispatch.Op, intent string, args any, key string) bool {
	rc, found, err := ds.Replay(ctx, op, intent, args)
	if err != nil || found {
		s.writeOp(w, "ticket", rc, err, false, "ticket", ticketAfter(ctx, ds, key))
		return true
	}
	return false
}

// externalPreview is what an import of an item would make, from the
// import's own projection (dispatch.Projection): the title and the
// description (the description's first maxPreviewDescription bytes and
// its length), the manifest's images by id with their alternative texts
// in the same order (imageAlts), the steps to reproduce,
// GitHub's state, labels and assignees as the snapshot keeps them (shown,
// never mapped), the owners an import gives (the item's system for both),
// and the live ticket that has it as its linked issue already, if any.
type externalPreview struct {
	Ref               tracker.Ref     `json:"ref"`
	URL               string          `json:"url"`
	Title             string          `json:"title"`
	Description       string          `json:"description"`
	DescriptionLength int             `json:"descriptionLength"`
	Images            []string        `json:"images"`
	ImageAlts         []string        `json:"imageAlts"`
	Repro             string          `json:"repro,omitempty"`
	State             string          `json:"state"`
	StateReason       string          `json:"stateReason,omitempty"`
	Labels            []string        `json:"labels"`
	Assignees         []string        `json:"assignees"`
	Owners            dispatch.Owners `json:"owners"`
	Linked            string          `json:"linked,omitempty"`
}

// maxPreviewDescription bounds the description a preview shows.
const maxPreviewDescription = 2 << 10

// maxPreviewImageAlt bounds an image's alternative text a preview gives,
// in bytes.
const maxPreviewImageAlt = 250

// handleDispatchExternalPreview reads an item and answers what its import
// would make (externalPreview); it writes nothing, and a store that takes
// no import (read-only) answers it as an import's 503.
func (s *Server) handleDispatchExternalPreview(w http.ResponseWriter, r *http.Request) {
	var body externalPreviewBody
	if !decodeExternal(w, r, &body, nil) {
		return
	}
	ds, ok := s.dispatchWriter(w)
	if !ok {
		return
	}
	ctx, cancel := s.trackerContext(r, TrackerReadTimeout)
	defer cancel()
	var project dispatch.Project
	if body.Project != "" && !strings.Contains(body.URL, "://") {
		pv, err := ds.Project(ctx, body.Project)
		if err != nil {
			s.dispatchError(w, "project", err)
			return
		}
		project = pv.Project
	}
	ref, ae := s.projectItem(body.URL, project)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	rctx, rcancel := context.WithTimeout(ctx, s.trackerCaps().reads)
	u, err := s.takeGitHub(rctx, ref)
	var it tracker.Item
	n := s.external.sync.readNumber()
	if err == nil {
		it, _, err = s.readItemWith(rctx, u, ref, tracker.Validators{})
	}
	rcancel()
	if err != nil {
		s.trackerFail(w, r, ref, err)
		return
	}
	// A read GitHub answered: what own reads of the issue begun before it
	// said is superseded, and so are the waits from such reads, in every
	// project (syncState.answered).
	s.external.sync.answered(dispatch.ExternalIdentity(it.Ref.System, it.Ref.Host, it.NodeID), n, s.current(u))
	// What the import keeps, made by the import's own projection.
	sn, title, description, err := dispatch.Projection(externalOf(it))
	if err != nil {
		s.refusal(w, err)
		return
	}
	p := externalPreview{Ref: it.Ref, URL: sn.URL, Title: title, DescriptionLength: len(description), Repro: sn.Repro, State: sn.State,
		StateReason: sn.StateReason, Labels: sn.Labels, Assignees: sn.Assignees, Owners: dispatch.Owners{Title: it.Ref.System, Description: it.Ref.System}, Images: []string{}}
	p.Description, _ = tracker.CutBytes(description, maxPreviewDescription)
	// Each image's alternative text as the item's body gives it (#989),
	// "" for none: what a screen reader says of it in the preview, one
	// line made storable, cut to maxPreviewImageAlt.
	p.ImageAlts = []string{}
	for _, im := range sn.Images {
		p.Images = append(p.Images, im.ID)
		alt := ""
		if i := slices.IndexFunc(it.Images, func(r tracker.ImageRef) bool { return r.ID == im.ID }); i >= 0 {
			alt = strings.TrimSpace(dispatch.Storable(it.Images[i].Alt, maxPreviewImageAlt, false))
		}
		p.ImageAlts = append(p.ImageAlts, alt)
	}
	// The live ticket whose linked issue it is, looked up by the item's
	// identity as the store holds one item to one ticket.
	p.Linked, _ = ds.LinkedTicket(ctx, sn.System, sn.Host, sn.NodeID)
	s.trackerLog(r, ref, http.StatusOK)
	writeDispatch(w, http.StatusOK, map[string]any{"preview": p})
}

// imageState is a manifest's image as a route answers it: done with its
// attachment, skipped (type, size), or pending (neither).
type imageState struct {
	ID           string `json:"id"`
	AttachmentID string `json:"attachmentId,omitempty"`
	Skipped      string `json:"skipped,omitempty"`
	Pending      bool   `json:"pending,omitempty"`
}

// manifestOf is the ticket's import manifest as a route answers it.
func manifestOf(tk dispatch.Ticket) []imageState {
	out := []imageState{}
	sn, _ := dispatch.ParseSnapshot(string(tk.ExternalSnapshot))
	for _, im := range sn.Images {
		out = append(out, imageState{ID: im.ID, AttachmentID: im.AttachmentID, Skipped: im.Skipped, Pending: im.AttachmentID == "" && im.Skipped == ""})
	}
	return out
}

// imageExt names an image's attachment by its sniffed type.
var imageExt = map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp"}

// completeImages makes done what the manifest of the ticket p names (by
// its id, read again by it, never by a key: p.ticketID with the linked
// issue p.identity, both from one read under the ticket's lock) says is
// pending, from the images a read found (p.images, called only when an
// entry is pending: the import's own read, a refresh's, or one more read),
// matched by image id and never by position, within ctx (the images'
// budget): each one downloaded by the adapter, with the credential of the
// read that listed it (p.use, or one taken for the one more read), from
// the address the read named, at most dispatch.MaxAttachmentSize, its type
// sniffed from its bytes, and made the ticket's attachment with its
// manifest entry in one operation (ticket.import_image under
// DerivedOpID(parent, "image", id, its bytes' SHA-256), bound to the
// ticket and its linked issue: dispatch.Expect), or its skip recorded (a
// type the store does not take, a size past the bound) so it is never
// fetched again. An entry the read does not name, or whose download
// fails, stays pending, for a resend or the next refresh; an image whose
// own operation was refused before stays pending for the import's resends
// (its derived op id answers that refusal again, a repeat: that image is
// skipped and the pass goes on), and the next refresh completes it; an
// image the budget cuts commits nothing. A refusal made now that says the
// ticket is not the one (ticket_changed: its key names another, or its
// linked issue is another; not_found: deleted) stops the pass: no later
// image is downloaded. So does a change of the host's token (its
// generation moved since the read that listed the images): no download
// starts under it. The manifest is the record of what is left to do, so a
// resend never repeats a done image. With compare (every import, a
// refresh's resend), it completes only what its own operation left:
// nothing, read or attached, once the ticket was unlinked or linked to an
// item since that operation (dispatch.LinkedSinceByID). With o.due (a
// quiet refresh), only the pending entries it says are due are tried,
// chosen before images is called, and o.before runs just before it (after
// LinkedSince): false stops the pass. Each download notes its image as it
// starts (quietState.noteDownload), and so does a pending entry the read
// (always one GitHub answered with a body) no longer names, each while the
// generation of that read is current.
func (s *Server) completeImages(ctx context.Context, ds *dispatch.Store, p imagePass, o imageOpts) {
	key, err := ds.TicketKeyByID(ctx, p.ticketID)
	if err != nil {
		return
	}
	tv, err := ticketFor(ctx, ds, key)
	if err != nil || tv.ID != p.ticketID || tv.ExternalID != p.identity {
		return
	}
	if p.compare {
		if since, err := ds.LinkedSinceByID(ctx, p.parent, p.ticketID); err != nil || since {
			return
		}
	}
	var pending []imageState
	for _, im := range manifestOf(tv.Ticket) {
		if im.Pending && (o.due == nil || o.due(im)) {
			pending = append(pending, im)
		}
	}
	if len(pending) == 0 {
		return
	}
	u := p.use
	if u == nil {
		took, err := s.takeGitHub(ctx, p.ref)
		if err != nil {
			return
		}
		u = &took
	}
	if o.before != nil && !o.before(*u) {
		return
	}
	var found []tracker.ImageRef
	if p.images != nil {
		found = p.images
	} else {
		n := s.external.sync.readNumber()
		it, _, err := s.readItemWith(ctx, *u, p.ref, tracker.Validators{NodeID: p.node})
		if err != nil {
			return
		}
		// A read GitHub answered: what own reads of the issue begun before
		// it said is superseded (syncState.answered).
		s.external.sync.answered(tv.ExternalID, n, s.current(*u))
		found = it.Images
	}
	current := s.current(*u)
	x := dispatch.Expect{Bound: true, TicketID: p.ticketID, Identity: p.identity}
	for _, entry := range pending {
		i := slices.IndexFunc(found, func(im tracker.ImageRef) bool { return im.ID == entry.ID })
		if i < 0 {
			if !s.external.quiet.noteDownload(tv.ID, tv.ExternalID, entry.ID, s.syncNow(), current) {
				// The host's token changed since the read: the pass stops.
				return
			}
			continue
		}
		if ctx.Err() != nil {
			continue
		}
		if s.external.admitting != nil {
			s.external.admitting(entry.ID)
		}
		// The download admitted under the generation check, in one step
		// with its note: a token saved or removed since the read that listed
		// it refuses it, and no download starts under the old token.
		if !s.external.quiet.noteDownload(tv.ID, tv.ExternalID, entry.ID, s.syncNow(), current) {
			return
		}
		data, up, ok := s.downloadImage(ctx, *u, found[i])
		if !ok {
			continue
		}
		digest := "skipped:" + up.Skipped
		if data != nil {
			sum := sha256.Sum256(data)
			digest = hex.EncodeToString(sum[:])
			n := slices.IndexFunc(manifestOf(tv.Ticket), func(im imageState) bool { return im.ID == entry.ID }) + 1
			up.Name, up.Body = "github-"+strconv.Itoa(n)+"."+imageExt[up.ContentType], bytes.NewReader(data)
		}
		if s.external.beforeImport != nil {
			s.external.beforeImport(entry.ID)
		}
		op := dispatch.Op{Actor: p.parent.Actor, ID: dispatch.DerivedOpID(p.parent.ID, "image", entry.ID, digest), By: p.parent.By}
		rc, err := ds.ImportImage(ctx, op, key, entry.ID, up, x)
		if err != nil {
			continue
		}
		if !rc.Repeat && (rc.Refusal == dispatch.RefusalTicketChanged || rc.Refusal == dispatch.RefusalNotFound) {
			// The ticket is not the one the pass was for (rekeyed, relinked,
			// deleted): nothing more is downloaded for it.
			return
		}
		if s.external.cut != nil && s.external.cut("image") {
			return
		}
	}
}

// imagePass is the ticket an image pass completes (completeImages), read
// once under its lock: its id, its linked issue, the item's ref and node
// as its snapshot names them; the operation the images derive from
// (parent) and compare (completeImages); and the read that listed the
// images, if one did: its use of GitHub (the credential and the host's
// generation it took) and the images it found (nil: one more read, made
// only when an entry is pending).
type imagePass struct {
	parent   dispatch.Op
	ticketID string
	identity string
	ref      tracker.Ref
	node     string
	compare  bool
	use      *ghUse
	images   []tracker.ImageRef
}

// passOf is the image pass of the ticket tv as read under its lock.
func passOf(parent dispatch.Op, tv dispatch.TicketView, compare bool) imagePass {
	ref, node, _ := snapshotRef(tv.ExternalSnapshot)
	return imagePass{parent: parent, ticketID: tv.ID, identity: tv.ExternalID, ref: ref, node: node, compare: compare}
}

// imageOpts is what a quiet refresh gives completeImages: due, which of
// the pending entries it tries; before, run just before the images are
// read, with the use of GitHub they are read with: false stops the pass.
type imageOpts struct {
	due    func(imageState) bool
	before func(ghUse) bool
}

// downloadImage downloads one image (the adapter's Image, with the use's
// credential: withGitHub): its
// bytes and sniffed type, or its skip (type, size) with no bytes; false
// for a download that failed, which stays pending.
func (s *Server) downloadImage(ctx context.Context, u ghUse, img tracker.ImageRef) ([]byte, dispatch.ImageUpload, bool) {
	var data []byte
	err := s.withGitHub(u, func(ad tracker.Adapter, c tracker.Credential) error {
		rc, _, err := ad.Image(ctx, c, img, dispatch.MaxAttachmentSize)
		if err != nil {
			return err
		}
		defer rc.Close()
		data, err = io.ReadAll(rc)
		return err
	})
	switch {
	case errors.Is(err, tracker.ErrBound):
		return nil, dispatch.ImageUpload{Skipped: dispatch.SkippedSize}, true
	case err != nil:
		return nil, dispatch.ImageUpload{}, false
	}
	ct := http.DetectContentType(data)
	if !slices.Contains(dispatch.ImageTypes, ct) {
		return nil, dispatch.ImageUpload{Skipped: dispatch.SkippedType}, true
	}
	return data, dispatch.ImageUpload{ContentType: ct}, true
}

// externalReplyOf answers an operation of this file that is done: its
// receipt, the ticket after it, and the manifest's images; 201 for an
// import made now. The ticket is named by its id when id is given (an
// import's answer and its replay: the ticket it made, under its key now),
// and never by a key then; by key otherwise.
func (s *Server) externalReplyOf(ctx context.Context, w http.ResponseWriter, ds *dispatch.Store, rc dispatch.Receipt, key, id string, created bool, extra map[string]any) {
	reply := map[string]any{"receipt": rc}
	for k, v := range extra {
		reply[k] = v
	}
	if id != "" {
		if k, err := ds.TicketKeyByID(ctx, id); err == nil {
			if tv, err := ds.Ticket(ctx, k); err == nil && tv.ID == id {
				reply["ticket"], reply["images"] = tv, manifestOf(tv.Ticket)
			}
		}
	} else if tv, err := ds.Ticket(ctx, cmp.Or(key, rc.Key)); err == nil {
		reply["ticket"], reply["images"] = tv, manifestOf(tv.Ticket)
	}
	status := http.StatusOK
	if created && !rc.Repeat {
		status = http.StatusCreated
	}
	writeDispatch(w, status, reply)
}

// handleDispatchImport imports an item as a ticket of the project
// (ticket.import): body externalImportBody. It replays the operation
// first, before any request to GitHub. A first send reads the item once
// and runs the import, its snapshot holding the image manifest; then,
// within the images' budget, it completes the manifest (completeImages).
// A resend is answered from the replay and from the stored manifest, never
// from a receipt: only the entries without an attachment or a skip are
// fetched again, with fresh addresses from one read, by id; with GitHub
// unreachable it answers its receipt with those images pending. An image
// whose own operation was refused stays pending for the resends; the next
// refresh completes it. A first send and a resend alike complete images
// only while the ticket has not been unlinked or linked since the import
// (completeImages' comparison). 201
// {receipt, ticket, images}; 200 for a resend; the store's refusals as
// writeOp answers them (409 external_linked naming the ticket); GitHub's
// failures as trackerAnswer says, nothing written.
func (s *Server) handleDispatchImport(w http.ResponseWriter, r *http.Request) {
	var body externalImportBody
	ds, key, ok := s.externalStart(w, r, &body, &body.dispatchOp, projectKey)
	if !ok {
		return
	}
	caps := s.trackerCaps()
	ctx, cancel := s.trackerContext(r, caps.busy+caps.reads+caps.write+caps.images)
	defer cancel()
	op := body.op(r)
	args := dispatch.ImportArgs{Project: key, URL: body.URL, Status: body.Status, Priority: body.Priority, Horizon: body.Horizon, Owner: body.Owner,
		Assignees: body.Assignees, Labels: body.Labels, Milestone: body.Milestone}
	rctx, rcancel := context.WithTimeout(ctx, caps.reads)
	defer rcancel()
	rc, found, err := ds.Replay(ctx, op, dispatch.IntentTicketImport, args)
	if err != nil || found && rc.Status != dispatch.StatusDone {
		s.writeOp(w, "ticket", rc, err, true, "ticket", ticketAfter(ctx, ds, ""))
		return
	}
	wantImages := body.Images == nil || *body.Images
	if found {
		// A resend: bound to the ticket its operation made (the first row of
		// its changes, which outlives the receipt), answered with that
		// ticket under its key now, never with whatever ticket the receipt's
		// key names now. A receipt pruned keeps no fingerprint: no image
		// work. A kept one completes the images still pending, the item read
		// again only for them, under the ticket's lock and only while the
		// receipt's key names it still (lockTicket) and it was not linked
		// since: after a rekey, nothing.
		id, kept, err := ds.OpBinding(ctx, op)
		if err != nil {
			s.dispatchError(w, "ticket", err)
			return
		}
		if kept && id != "" && wantImages {
			s.importImagesOf(ctx, ds, op, rc.Key, id, nil, caps)
		}
		s.externalReplyOf(ctx, w, ds, rc, "", id, true, nil)
		return
	}
	pv, err := ds.Project(ctx, key)
	if err != nil {
		s.dispatchError(w, "project", err)
		return
	}
	ref, ae := s.projectItem(body.URL, pv.Project)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	u, err := s.takeGitHub(rctx, ref)
	if err != nil {
		s.trackerFail(w, r, ref, err)
		return
	}
	n := s.external.sync.readNumber()
	it, _, err := s.readItemWith(rctx, u, ref, tracker.Validators{})
	if err != nil {
		s.trackerFail(w, r, ref, err)
		return
	}
	s.external.sync.answered(dispatch.ExternalIdentity(it.Ref.System, it.Ref.Host, it.NodeID), n, s.current(u))
	wctx, wcancel := context.WithTimeout(ctx, caps.write)
	rc, err = ds.ImportTicket(wctx, op, args, externalOf(it))
	wcancel()
	if err != nil || rc.Status != dispatch.StatusDone {
		s.writeOp(w, "ticket", rc, err, true, "ticket", ticketAfter(ctx, ds, ""))
		return
	}
	if s.external.cut != nil && s.external.cut("ticket") {
		return
	}
	if wantImages && rc.ID != "" {
		// The import committed: its answer stands whatever its images meet
		// (a lock not taken, a rekey of the ticket).
		s.importImagesOf(ctx, ds, op, rc.Key, rc.ID, &imageRead{use: u, images: it.Images}, caps)
	}
	s.trackerLog(r, ref, http.StatusOK)
	s.externalReplyOf(ctx, w, ds, rc, "", rc.ID, true, nil)
}

// imageRead is the read that listed an import's images: its use of
// GitHub and what it found.
type imageRead struct {
	use    ghUse
	images []tracker.ImageRef
}

// importImagesOf completes the images of the ticket an import made (by
// its id), under that ticket's lock (the pass is pinned to it), within
// the caps' wait, from the import's own read (read) or one more read:
// nothing when the lock is not taken or its receipt's key names another
// ticket than the import's after the wait (a rekey since: no image work,
// and the import's answer stands), or the ticket was linked since
// (completeImages' comparison).
func (s *Server) importImagesOf(ctx context.Context, ds *dispatch.Store, op dispatch.Op, key, id string, read *imageRead, caps trackerCaps) {
	if key == "" || id == "" {
		return
	}
	release, got := s.lockTicket(ctx, key, id, time.Now().Add(caps.busy))
	if got != lockTaken {
		return
	}
	defer release()
	tv, changed, err := pinnedTicket(ctx, ds, key, id)
	if err != nil || changed {
		return
	}
	p := passOf(op, tv, true)
	if read != nil {
		p.use, p.images = &read.use, read.images
		if p.images == nil {
			p.images = []tracker.ImageRef{}
		}
	}
	ictx, icancel := context.WithTimeout(ctx, caps.images)
	defer icancel()
	s.completeImages(ictx, ds, p, imageOpts{})
}

// linkedTicket reads key's ticket for an operation on its linked issue
// (ticketFor), answering a store's failure and a deleted ticket's 404:
// false once it answered.
func (s *Server) linkedTicket(ctx context.Context, w http.ResponseWriter, ds *dispatch.Store, key string) (dispatch.TicketView, bool) {
	tv, err := ticketFor(ctx, ds, key)
	if err != nil {
		s.refusal(w, err)
		return tv, false
	}
	return tv, true
}

// handleDispatchLinkExternal sets a ticket's linked issue to the item at
// url (ticket.link_external), every field staying Dispatch's: the
// operation reserved (reserveOp) and replayed (replayed, again under the
// ticket's lock), its ticket pinned and locked by its id, a key that
// names another after the wait refused (refuseChanged), then the item read
// and the operation run with the read. {receipt, ticket}; the store's
// refusals (409 external_linked, invalid for a ticket linked already,
// ticket_changed).
func (s *Server) handleDispatchLinkExternal(w http.ResponseWriter, r *http.Request) {
	var body externalLinkBody
	ds, key, ok := s.externalStart(w, r, &body, &body.dispatchOp, ticketKey)
	if !ok {
		return
	}
	caps := s.trackerCaps()
	ctx, cancel := s.trackerContext(r, caps.busy+caps.reads+caps.write)
	defer cancel()
	op, args := body.op(r), dispatch.LinkArgs{Key: key, URL: body.URL}
	deadline := time.Now().Add(caps.busy)
	releaseOp, ok := s.reserveOpFor(ctx, w, op, deadline)
	if !ok {
		return
	}
	defer releaseOp()
	if s.replayed(ctx, w, ds, op, dispatch.IntentLinkExternal, args, key) {
		return
	}
	project, _, _ := dispatch.ParseKey(key)
	pv, err := ds.Project(ctx, project)
	if err != nil {
		s.dispatchError(w, "project", err)
		return
	}
	ref, ae := s.projectItem(body.URL, pv.Project)
	if ae != nil {
		writeAPIError(w, ae)
		return
	}
	pin, ok := s.pinOf(ctx, w, ds, key)
	if !ok {
		return
	}
	release, ok := s.lockTicketFor(ctx, w, key, pin, deadline)
	if !ok {
		return
	}
	defer release()
	if s.replayed(ctx, w, ds, op, dispatch.IntentLinkExternal, args, key) {
		return
	}
	_, changed, err := pinnedTicket(ctx, ds, key, pin)
	switch {
	case changed:
		s.refuseChanged(ctx, w, ds, op, dispatch.IntentLinkExternal, args, key, pin)
		return
	case err != nil:
		s.refusal(w, err)
		return
	}
	rctx, rcancel := context.WithTimeout(ctx, caps.reads)
	u, err := s.takeGitHub(rctx, ref)
	var it tracker.Item
	n := s.external.sync.readNumber()
	if err == nil {
		it, _, err = s.readItemWith(rctx, u, ref, tracker.Validators{})
	}
	rcancel()
	if err != nil {
		s.trackerFail(w, r, ref, err)
		return
	}
	s.external.sync.answered(dispatch.ExternalIdentity(it.Ref.System, it.Ref.Host, it.NodeID), n, s.current(u))
	wctx, wcancel := context.WithTimeout(ctx, caps.write)
	defer wcancel()
	// The link is for the ticket pinned, in the project its reference was
	// resolved in: the store refuses another (ticket_changed).
	x := lockedExpect(pin)
	x.ProjectID = pv.Project.ID
	rc, err := ds.LinkExternal(wctx, op, args, externalOf(it), x)
	s.trackerLog(r, ref, http.StatusOK)
	s.writeOp(w, "ticket", rc, err, false, "ticket", ticketAfter(wctx, ds, key))
}

// handleDispatchUnlinkExternal empties a ticket's linked issue
// (ticket.unlink_external) under the ticket's lock, so it never lands
// inside a refresh or a link of the same ticket: the operation reserved
// (reserveOp), its ticket pinned and locked by its id, and the write, which
// replays a kept receipt and refuses a key that names another ticket than
// the pin (ticket_changed, kept), made under it. {receipt, ticket}.
func (s *Server) handleDispatchUnlinkExternal(w http.ResponseWriter, r *http.Request) {
	var body dispatchOp
	ds, key, ok := s.externalStart(w, r, &body, &body, ticketKey)
	if !ok {
		return
	}
	caps := s.trackerCaps()
	ctx, cancel := s.trackerContext(r, caps.busy+caps.write)
	defer cancel()
	op := body.op(r)
	deadline := time.Now().Add(caps.busy)
	releaseOp, ok := s.reserveOpFor(ctx, w, op, deadline)
	if !ok {
		return
	}
	defer releaseOp()
	// The receipt first, before the key is resolved and before any lock: a
	// resend answers what the first did, whatever ticket the key names now
	// and whoever holds its lock.
	if s.replayed(ctx, w, ds, op, dispatch.IntentUnlinkExternal, dispatch.UnlinkArgs{Key: key}, key) {
		return
	}
	pin, ok := s.pinOf(ctx, w, ds, key)
	if !ok {
		return
	}
	release, ok := s.lockTicketFor(ctx, w, key, pin, deadline)
	if !ok {
		return
	}
	defer release()
	// The write looks for its receipt again (another server's send), then
	// refuses a key that names another ticket than the pin (ticket_changed,
	// kept).
	rc, err := ds.UnlinkExternal(ctx, op, key, lockedExpect(pin))
	s.writeOp(w, "ticket", rc, err, false, "ticket", ticketAfter(ctx, ds, key))
}

// handleDispatchRefresh reads a ticket's linked item again under the
// ticket's lock, with the validators its last read kept: an item that is
// another than the one held is 409 moved, its words kept as the read's
// failure; a 304, or a 200 that changes nothing (dispatch.RefreshNeeded),
// is recorded alone (RecordTicketRead: no change, no receipt); anything
// else runs ticket.refresh with the read. Then, whatever the read found,
// unless images is false, the manifest's pending entries are completed
// (completeImages) from this read's images, or after a 304 from one more
// read without validators, made only when an entry is pending. 200
// {changed, receipt?, ticket, images}, receipt only when ticket.refresh
// ran. The operation is reserved (reserveOp) and its receipt looked for
// before the key is resolved and before any ticket's lock: a resend
// answers its receipt (a refusal kept, as it was given), and one of a
// refresh that changed a ticket takes only the lock of the ticket its
// operation's first change row names (OpBinding, a receipt kept), never
// the one the key names now; a wait for that lock that runs out answers
// the receipt all the same. Under that lock it completes the images its
// first send left pending (completeImages, one more read of the item, and
// its downloads, made only when an entry is pending, only while the key
// names that ticket, and none once the ticket was unlinked or linked
// since), and answers {changed: true, receipt, ticket, images}; so is a
// write that returns another send's receipt of the operation (one on
// another server). A refresh that changed nothing keeps no receipt, so its
// resend is a new read: the ticket is pinned and locked by its id, and a
// key that names another after the wait is refused ticket_changed, kept
// (refuseChanged).
//
// With quiet (the page's read on opening, its op's fingerprint saying so),
// the server decides whether to read at all, under the ticket's lock,
// which is taken by the ticket's id: GitHub is read only when no quiet
// read of the ticket's issue was admitted within quietReadAge and either
// its stored read time is due or a pending image of it is due
// (quietDue); the read is admitted (noted) once a credential is found,
// and tries only the due images. Otherwise, and when the lock's wait runs
// out (another read of the ticket holds it), it answers {changed: false,
// skipped: true, ticket, images}, GitHub not asked. Its every answer
// names a ticket only when it is the operation's own (the pin, or for a
// replay the receipt's binding) and the key names it still: otherwise it
// answers {changed: false, skipped: true}, no ticket, no receipt, never a
// 404 or 409 for it (quietReply). That covers a key that named no ticket
// as it came, the reservation's wait run out (no pin yet), a rekey met
// during any wait or during the read (a refusal ticket_changed, its
// record's too, and a resend whose receipt is that refusal), and the
// answer after the images. A resend of a quiet refresh that changed the
// ticket completes its due images as above.
func (s *Server) handleDispatchRefresh(w http.ResponseWriter, r *http.Request) {
	var body externalRefreshBody
	ds, key, ok := s.externalStart(w, r, &body, &body.dispatchOp, ticketKey)
	if !ok {
		return
	}
	caps := s.trackerCaps()
	ctx, cancel := s.trackerContext(r, caps.busy+caps.reads+caps.write+caps.images)
	defer cancel()
	op := body.op(r)
	wantImages := body.Images == nil || *body.Images
	// skip is the read on opening's answer that it read nothing and names
	// no ticket.
	skip := func() { writeDispatch(w, http.StatusOK, map[string]any{"changed": false, "skipped": true}) }
	// reply answers with extra and the ticket the key names: a person's
	// Refresh as it is (refreshReply), the read on opening only when that
	// ticket is own, else skip.
	reply := func(own string, extra map[string]any) {
		if !body.Quiet {
			s.refreshReply(ctx, w, ds, key, extra)
			return
		}
		s.quietReply(ctx, w, ds, key, own, extra)
	}
	// quietImages is what the read on opening gives completeImages for the
	// ticket tv at now: only its due images, the read admitted (noted) with
	// the host's generation it took, under the quiet state's lock and only
	// while that generation is current (a save meanwhile admits nothing).
	quietImages := func(tv dispatch.TicketView, now time.Time) imageOpts {
		admit := func(u ghUse) bool {
			return s.external.quiet.admit(tv.ID, tv.ExternalID, now, u.gen, s.current(u))
		}
		return imageOpts{due: func(im imageState) bool { return s.external.quiet.imageDue(tv.ID, tv.ExternalID, im.ID, now) }, before: admit}
	}
	// The operation's reservation, then the receipt, then the ticket pinned
	// and its lock, by its id, within one wait: a request or a server that
	// ended answers tracker_busy.
	deadline := time.Now().Add(caps.busy)
	releaseOp, got := s.reserveOp(ctx, op, deadline)
	switch {
	case got == lockTimedOut && body.Quiet:
		// Another send of the operation holds it: nothing is pinned yet, so
		// no ticket is the read's own.
		skip()
		return
	case got != lockTaken:
		busy(w)
		return
	}
	defer releaseOp()
	// The receipt is looked for once no other send of the operation is
	// alive here, before the key is resolved and before any lock: a resend
	// answers what the first did.
	args := dispatch.RefreshArgs{Key: key, Quiet: body.Quiet}
	rc, found, err := ds.Replay(ctx, op, dispatch.IntentRefresh, args)
	switch {
	case err == nil && found && rc.Status != dispatch.StatusDone && body.Quiet && rc.Refusal == dispatch.RefusalTicketChanged:
		skip()
		return
	case err != nil || found && rc.Status != dispatch.StatusDone:
		s.writeOp(w, "ticket", rc, err, false, "ticket", ticketAfter(ctx, ds, key))
		return
	case found:
		s.refreshReplay(ctx, w, ds, op, key, rc, wantImages, deadline, body.Quiet, quietImages)
		return
	}
	pin, ok := s.pinOf(ctx, w, ds, key)
	if !ok {
		return
	}
	if body.Quiet && pin == "" {
		// The key named no ticket as the read came: none is its own.
		skip()
		return
	}
	release, got := s.lockTicket(ctx, key, pin, deadline)
	switch {
	case got == lockTimedOut && body.Quiet:
		// Another read of the ticket holds its lock: the read on opening
		// reads nothing, and names the ticket only while the key names it.
		s.quietReply(ctx, w, ds, key, pin, map[string]any{"changed": false, "skipped": true})
		return
	case got != lockTaken:
		busy(w)
		return
	}
	defer release()
	tv, changed, err := pinnedTicket(ctx, ds, key, pin)
	switch {
	case changed && body.Quiet:
		// A rekey gave the key to another ticket, or left it naming none: the
		// read on opening reads nothing and names no ticket, unrecorded.
		skip()
		return
	case changed:
		s.refuseChanged(ctx, w, ds, op, dispatch.IntentRefresh, args, key, pin)
		return
	case err != nil:
		s.refusal(w, err)
		return
	}
	ref, _, linked := snapshotRef(tv.ExternalSnapshot)
	rctx, rcancel := context.WithTimeout(ctx, caps.reads)
	defer rcancel()
	var imgs imageOpts
	var use *ghUse
	if body.Quiet {
		now := s.syncNow()
		imgs = quietImages(tv, now)
		if !linked || !s.quietDue(tv, ref.Host, now) {
			reply(pin, map[string]any{"changed": false, "skipped": true})
			return
		}
		// One generation and one credential for the read, its image read and
		// its downloads.
		u, err := s.takeGitHub(rctx, ref)
		if err != nil {
			s.trackerFail(w, r, ref, err)
			return
		}
		if !imgs.before(u) {
			reply(pin, map[string]any{"changed": false, "skipped": true})
			return
		}
		use = &u
		imgs.before = nil
	}
	var m *ownReadMarker
	if body.Quiet {
		// The read on opening is judged as a sync's own read is: a failure
		// under a token replaced since, or a not_found a success of the
		// issue superseded, records nothing.
		m = s.external.sync.markRead(tv.ExternalID)
		defer s.external.sync.unmarkRead(tv.ExternalID, m)
	}
	out, err := s.refreshTicket(ctx, rctx, ds, op, key, tv, refreshOpts{quiet: body.Quiet, use: use, marker: m, judged: body.Quiet, locked: pin})
	// A rekey met during the read (its write's refusal, or its record's)
	// leaves the read on opening with no ticket of its own: skipped.
	if body.Quiet && (isRefusal(out.recordErr, dispatch.RefusalTicketChanged) || isRefusal(err, dispatch.RefusalTicketChanged) ||
		out.stage == refreshWrite && err == nil && out.rc.Refusal == dispatch.RefusalTicketChanged) {
		skip()
		return
	}
	switch out.stage {
	case refreshUnlinked:
		writeDispatch(w, http.StatusConflict, map[string]any{"error": apiError{Code: dispatch.RefusalInvalid, Message: key + " has no linked issue"}})
		return
	case refreshRead:
		s.trackerFail(w, r, ref, err)
		return
	case refreshCompare, refreshRecord:
		s.refusal(w, err)
		return
	case refreshWrite:
		s.writeOp(w, "ticket", out.rc, err, false, "ticket", ticketAfter(ctx, ds, key))
		return
	}
	if out.changed && out.rc.Repeat {
		// The write returned another send's receipt of the operation (one
		// that committed first, on another server over the store): judged
		// as a replay found before the read is, under the pin's lock held.
		own := s.repeatImages(ctx, ds, op, tv, pin, linked && wantImages, imgs)
		reply(own, map[string]any{"changed": true, "receipt": out.rc})
		return
	}
	extra := map[string]any{"changed": out.changed}
	if out.changed {
		extra["receipt"] = out.rc
		if s.external.cut != nil && s.external.cut("ticket") {
			return
		}
	}
	if wantImages {
		p := passOf(op, tv, false)
		p.use = &out.use
		if !out.notModified {
			// The read's own images; after a 304 (no body, and no signed
			// address is ever kept) one more read, with the read's
			// credential, made only when an entry is pending.
			p.images = out.it.Images
			if p.images == nil {
				p.images = []tracker.ImageRef{}
			}
		}
		ictx, icancel := context.WithTimeout(ctx, caps.images)
		s.completeImages(ictx, ds, p, imgs)
		icancel()
	}
	s.trackerLog(r, ref, http.StatusOK)
	reply(pin, extra)
}

// refreshReplay answers a refresh sent again whose receipt is done (rc),
// before its key is resolved: the ticket its operation's first change row
// names (OpBinding, while its receipt is kept) is its own, and only that
// ticket's lock is taken; under it, while the key names that ticket, the
// images its first send left pending are completed (a quiet one's, those
// due). A receipt pruned, or one that names no ticket, takes no lock and
// does no image work; a wait for the lock that runs out answers the
// receipt all the same, no image work. A person's Refresh answers with the
// ticket the key names (refreshReply); the read on opening names a ticket
// only when it is the operation's own (quietReply).
func (s *Server) refreshReplay(ctx context.Context, w http.ResponseWriter, ds *dispatch.Store, op dispatch.Op, key string, rc dispatch.Receipt, wantImages bool, deadline time.Time, quiet bool, quietImages func(dispatch.TicketView, time.Time) imageOpts) {
	extra := map[string]any{"changed": true, "receipt": rc}
	own := ""
	if id, kept, err := ds.OpBinding(ctx, op); err == nil && kept && id != "" {
		own = id
		release, got := s.lockTicket(ctx, key, id, deadline)
		switch got {
		case lockTaken:
			defer release()
			if tv, err := ticketFor(ctx, ds, key); err == nil && tv.ID == id && wantImages {
				if _, _, linked := snapshotRef(tv.ExternalSnapshot); linked {
					var imgs imageOpts
					if quiet {
						imgs = quietImages(tv, s.syncNow())
					}
					ictx, icancel := context.WithTimeout(ctx, s.trackerCaps().images)
					s.completeImages(ictx, ds, passOf(op, tv, true), imgs)
					icancel()
				}
			}
		case lockEnded:
			busy(w)
			return
		}
	}
	if quiet {
		s.quietReply(ctx, w, ds, key, own, extra)
		return
	}
	s.refreshReply(ctx, w, ds, key, extra)
}

// repeatImages completes, for a write that returned another send's
// receipt of the operation, its ticket's pending images (imgs) only when
// the operation's first change row names the ticket pinned (pin, whose
// lock the caller holds) and its receipt is kept, the key naming it still
// (tv, read under that lock); it gives the operation's own ticket (its
// binding, "" for none).
func (s *Server) repeatImages(ctx context.Context, ds *dispatch.Store, op dispatch.Op, tv dispatch.TicketView, pin string, images bool, imgs imageOpts) string {
	id, kept, err := ds.OpBinding(ctx, op)
	if err != nil || !kept {
		return ""
	}
	if images && id == pin && tv.ID == pin {
		ictx, icancel := context.WithTimeout(ctx, s.trackerCaps().images)
		s.completeImages(ictx, ds, passOf(op, tv, true), imgs)
		icancel()
	}
	return id
}

// quietReply answers the read on opening with extra and the ticket the key
// names, its manifest, only when that ticket is the operation's own (own,
// its pin or its replay's binding): a key that names another ticket, or
// none, answers {changed: false, skipped: true}, no ticket and no receipt.
func (s *Server) quietReply(ctx context.Context, w http.ResponseWriter, ds *dispatch.Store, key, own string, extra map[string]any) {
	tv, err := ds.Ticket(ctx, key)
	switch {
	case errors.Is(err, dispatch.ErrNotFound), err == nil && (own == "" || tv.ID != own):
		writeDispatch(w, http.StatusOK, map[string]any{"changed": false, "skipped": true})
		return
	case err != nil:
		s.dispatchError(w, "ticket", err)
		return
	}
	extra["ticket"], extra["images"] = tv, manifestOf(tv.Ticket)
	writeDispatch(w, http.StatusOK, extra)
}

// Where a refresh stopped short (refreshTicket): the ticket has no linked
// issue; GitHub's read failed (its words kept as the read's, unless it was
// refused before GitHub was asked); the store's comparison refused;
// ticket.refresh failed or was refused; the read's record failed.
const (
	refreshUnlinked = "unlinked"
	refreshRead     = "read"
	refreshCompare  = "compare"
	refreshWrite    = "write"
	refreshRecord   = "record"
)

// refreshOutcome is what refreshTicket did: changed when ticket.refresh ran
// (rc its receipt), notModified for a 304, the item read, stage where it
// stopped short ("" for a refresh done), recordErr the failed read's
// record's error (a sync's guard refusing it: the project changed while
// the read was made), verdict what the record of a judged failure did
// (refreshOpts.judged: recorded, superseded, stale), use the read's use of
// GitHub (its credential and the host's generation it took: the image
// pass's, and what a note from its answer is judged by), and foreign for
// a read bound to a repository (refreshOpts.space) whose name answers
// another one, foreignName the name the read asked GitHub about: nothing
// recorded.
type refreshOutcome struct {
	changed, notModified, foreign bool
	rc                            dispatch.Receipt
	it                            tracker.Item
	stage                         string
	recordErr                     error
	verdict                       dispatch.ReadVerdict
	use                           ghUse
	foreignName                   string
}

// refreshOpts is what a refresh's caller gives beside the ticket: listed,
// the item a sync's listing holds (no request made); guard, a sync's
// guard, checked inside each write; space, the repository's id a sync's
// own read is bound to (its lookup refuses another before the issue is
// asked).
type refreshOpts struct {
	listed *tracker.Item
	guard  *dispatch.ImportSync
	space  tracker.RemoteID
	// quiet is the page's read on opening: its write says so
	// (dispatch.QuietRefresh).
	quiet bool
	// use is the use of GitHub the read is made with (a quiet refresh's,
	// taken once for its read and its images); nil, one taken for it.
	use *ghUse
	// judged is a read whose failure is judged as it is recorded (a sync's
	// own read, the read on opening): one made under a token replaced
	// since (stale), or a not_found that a success of the issue answered
	// after it was sent superseded (marker), records nothing.
	judged bool
	marker *ownReadMarker
	// locked is the id of the ticket whose lock the caller holds: every
	// write of the refresh names it to the store (lockedExpect), refused
	// ticket_changed when the key names another ticket by then.
	locked string
}

// refreshTicket is a refresh of key's ticket tv, its caller holding the
// ticket's lock: the item read (with the validators its last read kept,
// within rctx), or listed when the caller has the item already (a sync's
// listing: no request made, and no validator kept, a listing's page
// having an ETag of its own and never the issue's); then compared with
// what the ticket holds (dispatch.RefreshNeeded): ticket.refresh with the
// read when something GitHub owns changed, else the read recorded alone
// (RecordTicketRead: no change, no receipt). Only the fields GitHub owns,
// the snapshot and the shown state are written, never the ticket's
// status. A failed read keeps GitHub's failure as the read's words; one
// refused before GitHub was asked (no token, a host out of form) keeps
// nothing; one bound to a repository (o.space) whose name answers another
// keeps nothing either. A read GitHub answered (a 304 too) supersedes the
// issue's reads begun before it and ends their not_found waits, in every
// project (syncState.answered, by the number the read took as it began:
// an own read's marker's, or readNumber's). Its images are its caller's
// (completeImages).
func (s *Server) refreshTicket(ctx, rctx context.Context, ds *dispatch.Store, op dispatch.Op, key string, tv dispatch.TicketView, o refreshOpts) (refreshOutcome, error) {
	listed, guard := o.listed, o.guard
	var out refreshOutcome
	ref, node, linked := snapshotRef(tv.ExternalSnapshot)
	// A ticket with no snapshot (one another machine shared: the snapshot
	// never leaves a machine) is read by nothing of its own; a listed item
	// whose identity is the ticket's makes its snapshot, as a refresh would.
	if tv.ExternalID == "" || !linked && listed == nil {
		out.stage = refreshUnlinked
		return out, nil
	}
	v := tracker.Validators{NodeID: node}
	x := lockedExpect(o.locked)
	var err error
	if listed != nil {
		out.it = *listed
	} else {
		if er := tv.ExternalRead; er != nil && er.ExternalID == tv.ExternalID && er.Error == "" {
			v.Issue, v.Pull = er.IssueETag, er.PullETag
		}
		bound := ref
		bound.SpaceID = o.space
		if o.use != nil {
			out.use = *o.use
		} else if out.use, err = s.takeGitHub(rctx, bound); err != nil {
			out.stage = refreshRead
			return out, err
		}
		// The read's number in the reads' order: an own read's is its
		// marker's, taken as it was registered.
		var n uint64
		if o.marker != nil {
			n = o.marker.n
		} else {
			n = s.external.sync.readNumber()
		}
		if out.it, out.notModified, err = s.readItemWith(rctx, out.use, bound, v); err != nil {
			out.foreign = o.space != "" && errors.Is(err, tracker.ErrTargetChanged)
			if out.foreign {
				// The name the read asked GitHub about, which a Refresh may
				// have moved since the press planned it.
				out.foreignName = bound.Space
			}
			if ae := (*apiError)(nil); !errors.As(err, &ae) && !out.foreign {
				words := trackerAnswer(err, ref).Message
				var judge func() dispatch.ReadVerdict
				if o.judged {
					notFound, current := syncReadCode(err) == syncCodeNotFound, s.current(out.use)
					judge = func() dispatch.ReadVerdict { return s.external.sync.judge(o.marker, notFound, current) }
				}
				out.verdict, out.recordErr = ds.JudgedReadError(ctx, key, tv.ExternalID, words, guard, x, judge)
			}
			out.stage = refreshRead
			return out, err
		}
		// A read GitHub answered (a 304 too): own reads of the issue begun
		// before it are superseded and the not_found waits from such reads
		// end, before its record is written, while the host's generation is
		// the one it took.
		s.external.sync.answered(tv.ExternalID, n, s.current(out.use))
	}
	read := dispatch.TicketRead{ReadBy: cmp.Or(op.By, op.Actor), IssueETag: v.Issue, PullETag: v.Pull}
	need := false
	if !out.notModified {
		ext := externalOf(out.it)
		read.UpdatedAt, read.IssueETag, read.PullETag = out.it.UpdatedAt, ext.IssueETag, ext.PullETag
		if need, err = dispatch.RefreshNeeded(tv.Ticket, ext); err != nil {
			out.stage = refreshCompare
			return out, err
		}
		if need {
			wctx, wcancel := context.WithTimeout(ctx, s.trackerCaps().write)
			switch {
			case guard != nil:
				out.rc, err = ds.SyncRefresh(wctx, op, key, ext, *guard, x)
			case o.quiet:
				out.rc, err = ds.QuietRefresh(wctx, op, key, ext, x)
			default:
				out.rc, err = ds.RefreshExternal(wctx, op, key, ext, x)
			}
			wcancel()
			if err != nil || out.rc.Status != dispatch.StatusDone {
				out.stage = refreshWrite
				return out, err
			}
			out.changed = true
		}
	}
	if !need {
		var err error
		if guard != nil {
			err = ds.SyncRecordRead(ctx, key, tv.ExternalID, read, *guard, x)
		} else {
			err = ds.RecordTicketRead(ctx, key, tv.ExternalID, read, x)
		}
		if err != nil {
			out.stage = refreshRecord
			return out, err
		}
	}
	return out, nil
}

// refreshReply answers a refresh: extra, the ticket and its manifest.
func (s *Server) refreshReply(ctx context.Context, w http.ResponseWriter, ds *dispatch.Store, key string, extra map[string]any) {
	tv, err := ds.Ticket(ctx, key)
	if err != nil {
		s.dispatchError(w, "ticket", err)
		return
	}
	extra["ticket"], extra["images"] = tv, manifestOf(tv.Ticket)
	writeDispatch(w, http.StatusOK, extra)
}

// refusal answers an error of a read's record: a store's refusal as 409
// {error} with its code (stale_read, invalid), anything else as
// dispatchError does.
func (s *Server) refusal(w http.ResponseWriter, err error) {
	var ref *dispatch.Refusal
	if errors.As(err, &ref) {
		status := http.StatusConflict
		if ref.Code == dispatch.RefusalNotFound {
			status = http.StatusNotFound
		}
		writeDispatch(w, status, map[string]any{"error": apiError{Code: ref.Code, Message: ref.Words}})
		return
	}
	s.dispatchError(w, "ticket", err)
}

// handleDispatchAuthority moves a field of a ticket between Dispatch and
// its linked item's system (ticket.authority): replayed (replayed, again
// under the ticket's lock); to
// Dispatch, run as it is; to the system, under the ticket's lock, the item
// read first and handed to the operation, which writes the snapshot, the
// owner and the field from it. The operation is reserved (reserveOp), its
// ticket pinned and locked by its id, and a key that names another after
// the wait is refused (refuseChanged). {receipt, ticket}.
func (s *Server) handleDispatchAuthority(w http.ResponseWriter, r *http.Request) {
	var body externalAuthorityBody
	ds, key, ok := s.externalStart(w, r, &body, &body.dispatchOp, ticketKey)
	if !ok {
		return
	}
	caps := s.trackerCaps()
	ctx, cancel := s.trackerContext(r, caps.busy+caps.reads+caps.write)
	defer cancel()
	op, args := body.op(r), dispatch.AuthorityArgs{Key: key, Field: body.Field, Owner: body.Owner}
	deadline := time.Now().Add(caps.busy)
	releaseOp, ok := s.reserveOpFor(ctx, w, op, deadline)
	if !ok {
		return
	}
	defer releaseOp()
	if s.replayed(ctx, w, ds, op, dispatch.IntentAuthority, args, key) {
		return
	}
	pin, ok := s.pinOf(ctx, w, ds, key)
	if !ok {
		return
	}
	release, ok := s.lockTicketFor(ctx, w, key, pin, deadline)
	if !ok {
		return
	}
	defer release()
	if s.replayed(ctx, w, ds, op, dispatch.IntentAuthority, args, key) {
		return
	}
	tv, changed, err := pinnedTicket(ctx, ds, key, pin)
	switch {
	case changed:
		s.refuseChanged(ctx, w, ds, op, dispatch.IntentAuthority, args, key, pin)
		return
	case err != nil:
		s.refusal(w, err)
		return
	}
	var read *dispatch.ExternalRead
	ref, node, linked := snapshotRef(tv.ExternalSnapshot)
	if body.Owner != dispatch.OwnerDispatch && tv.ExternalID != "" && linked {
		rctx, rcancel := context.WithTimeout(ctx, caps.reads)
		u, err := s.takeGitHub(rctx, ref)
		var it tracker.Item
		n := s.external.sync.readNumber()
		if err == nil {
			it, _, err = s.readItemWith(rctx, u, ref, tracker.Validators{NodeID: node})
		}
		rcancel()
		if err != nil {
			s.trackerFail(w, r, ref, err)
			return
		}
		s.external.sync.answered(tv.ExternalID, n, s.current(u))
		ext := externalOf(it)
		read = &ext
		s.trackerLog(r, ref, http.StatusOK)
	}
	wctx, wcancel := context.WithTimeout(ctx, caps.write)
	defer wcancel()
	rc, err := ds.SetAuthority(wctx, op, args, read, lockedExpect(pin))
	s.writeOp(w, "ticket", rc, err, false, "ticket", ticketAfter(wctx, ds, key))
}

// readableLink is the ticket's live delivery or external link with the
// id and the item its URL names, answering why not (404 not_found for a
// link that is not the ticket's live one, 400 not_a_tracker_url for one
// no adapter reads): false once it answered.
func (s *Server) readableLink(ctx context.Context, w http.ResponseWriter, ds *dispatch.Store, key, id string) (tracker.Ref, bool) {
	tv, ok := s.linkedTicket(ctx, w, ds, key)
	if !ok {
		return tracker.Ref{}, false
	}
	ref, ae := s.linkRef(tv, id)
	if ae != nil {
		writeAPIError(w, ae)
		return tracker.Ref{}, false
	}
	return ref, true
}

// linkRef is the item tv's live delivery or external link with the id
// names (readableLink's answers otherwise).
func (s *Server) linkRef(tv dispatch.TicketView, id string) (tracker.Ref, *apiError) {
	i := slices.IndexFunc(tv.Links, func(l dispatch.Link) bool { return l.ID == id && l.DeletedAt.IsZero() })
	if i < 0 || tv.Links[i].Kind != dispatch.LinkDelivery && tv.Links[i].Kind != dispatch.LinkExternal {
		return tracker.Ref{}, newAPIError(http.StatusNotFound, "not_found", "no such live delivery or external link of "+tv.Key)
	}
	return s.parseItem(tv.Links[i].URL, "")
}

// readLink reads the item a link names and records it (RecordRead): its
// state, a pull request's merge and head, and, withChecks, its checks at
// the head commit (a cut set saying so). Checks that could not be read,
// or not read at all (a publication's read), keep the last read's when
// the head is the same, with the time they were read and why
// (dispatch.KeptChecks), and are said not read otherwise; the state is
// recorded either way. A failure, GitHub's or the store's check of what was read
// (a read older than the one kept and a removed link's aside, which record
// nothing), is recorded as the read's words (RecordReadError) and
// returned. Every request is made through atGitHub, within ctx; once the
// server has begun to stop, no call enters it and nothing is recorded. Its
// caller holds the link's lock; key's ticket is loaded under it (ticketFor) before any
// request, so a ticket deleted by then is asked nothing (ticketFor's
// refusal returned).
func (s *Server) readLink(ctx context.Context, ds *dispatch.Store, key, linkID string, ref tracker.Ref, withChecks bool) error {
	rctx, rcancel := context.WithTimeout(ctx, s.trackerCaps().reads)
	defer rcancel()
	return s.readLinkIn(rctx, ctx, ds, key, linkID, ref, withChecks)
}

// readLinkIn is readLink with its reads made within rctx and its record
// within a write's cap of its own taken from ctx, so a read that used all
// of its time leaves the record its own.
func (s *Server) readLinkIn(rctx, ctx context.Context, ds *dispatch.Store, key, linkID string, ref tracker.Ref, withChecks bool) error {
	caps := s.trackerCaps()
	stop := s.external.stopping()
	if stop.Err() != nil {
		return stop.Err()
	}
	if _, err := ticketFor(ctx, ds, key); err != nil {
		return err
	}
	prior, _, err := ds.LinkReadOf(ctx, linkID)
	if err != nil {
		return err
	}
	var it tracker.Item
	var set tracker.CheckSet
	var checksErr error
	// The credential and its generation taken together, and the read's
	// number in the reads' order: a read GitHub answered supersedes what
	// own reads of the item begun before it said (syncState.answered).
	u, err := s.takeGitHub(rctx, ref)
	n := s.external.sync.readNumber()
	if err == nil {
		err = s.withGitHub(u, func(ad tracker.Adapter, c tracker.Credential) error {
			var e error
			if it, _, e = ad.Read(rctx, c, ref, tracker.Validators{NodeID: prior.NodeID}); e != nil {
				return e
			}
			if withChecks && it.Ref.Kind == tracker.KindChange && it.HeadSHA != "" {
				set, checksErr = ad.Checks(rctx, c, it.Ref, it.HeadSHA)
			}
			return nil
		})
	}
	if err == nil {
		s.external.sync.answered(dispatch.ExternalIdentity(it.Ref.System, it.Ref.Host, it.NodeID), n, s.current(u))
	}
	wctx, wcancel := context.WithTimeout(ctx, caps.write)
	defer wcancel()
	var ae *apiError
	switch {
	case stop.Err() != nil:
		return stop.Err()
	case errors.As(err, &ae):
		// No token, or a host out of form: GitHub was not asked.
		return err
	case err != nil:
		_ = ds.RecordReadError(wctx, linkID, trackerAnswer(err, ref).Message)
		return err
	}
	lr := dispatch.LinkRead{System: it.Ref.System, Host: it.Ref.Host, Kind: it.Ref.Kind, NodeID: it.NodeID, State: it.State, Merged: it.Merged,
		MergedAt: it.MergedAt, MergeSha: it.MergeSHA, HeadSha: it.HeadSHA, Checks: []dispatch.LinkCheck{}, UpdatedAt: it.UpdatedAt,
		IssueETag: etag(it.Validators.Issue), PullETag: etag(it.Validators.Pull)}
	switch {
	case it.Ref.Kind != tracker.KindChange:
	case !withChecks || checksErr != nil:
		// The checks not read (a publication's read reads none) or their
		// read failed: the last read's are kept when they are of this head
		// commit and some read read them (ChecksRead), with the time they
		// were read and why (KeptChecks), never under this read's time
		// alone; none otherwise.
		why := "the checks at this head commit were not read with this read"
		if checksErr != nil {
			why = "the checks could not be read: " + trackerAnswer(checksErr, ref).Code
		}
		if prior.HeadSha == it.HeadSHA && prior.ChecksRead() {
			lr.Checks, lr.Incomplete = dispatch.KeptChecks(prior, why)
			break
		}
		if checksErr == nil {
			why += ": read the link again"
		}
		// No read read them: marked so, so a later read keeps nothing of
		// this set, and never dates it.
		lr.Incomplete = &dispatch.ChecksIncomplete{Words: []string{why}, NotRead: true}
	default:
		lr.Checks, lr.Incomplete = linkChecks(set)
	}
	err = ds.RecordRead(wctx, linkID, lr)
	if ref := (*dispatch.Refusal)(nil); errors.As(err, &ref) && ref.Code != dispatch.RefusalNotFound && ref.Code != dispatch.RefusalStaleRead {
		// The store's check refused what was read: a failed read, as
		// GitHub's failures are.
		_ = ds.RecordReadError(wctx, linkID, "GitHub's answer for the item could not be kept: "+ref.Code)
	}
	return err
}

// linkChecks is a read set of checks as a link's read keeps it: every
// text GitHub wrote made storable (dispatch.Storable), each state one of
// the system's words (checkWord), the checks and the reasons cut to what
// the store keeps, measured as the store measures them.
func linkChecks(set tracker.CheckSet) ([]dispatch.LinkCheck, *dispatch.ChecksIncomplete) {
	checks := []dispatch.LinkCheck{}
	for _, c := range set.Checks {
		checks = append(checks, dispatch.LinkCheck{ID: c.ID, Name: dispatch.Storable(c.Name, dispatch.MaxCheckName, false), Status: checkWord(c.Status),
			Conclusion: checkWord(c.Conclusion), URL: c.URL, App: dispatch.Storable(c.App, dispatch.MaxCheckName, false), HasLog: c.HasLog, CompletedAt: c.CompletedAt})
	}
	return dispatch.FitChecks(checks, set.Incomplete, set.Omitted)
}

// readChecksIn is the close's second pass for one link: it reads the
// checks of the pull request the link's last read recorded, at that
// read's head commit, within rctx, and records them on that read
// (RecordRead of it with its checks replaced, within a write's cap of its
// own taken from ctx). It is best effort and never a failure: it records
// nothing when the link has no read of a pull request at a head commit,
// a failed read after it, or a token; when the checks cannot be read or
// rctx ends before they are whole (the read's own checks then stand: kept
// with the time they were read, or said not read); and once the server
// has begun to stop. Its caller holds the link's lock.
func (s *Server) readChecksIn(rctx, ctx context.Context, ds *dispatch.Store, linkID string, ref tracker.Ref) {
	stop := s.external.stopping()
	prior, found, err := ds.LinkReadOf(ctx, linkID)
	if err != nil || !found || prior.ReadAt.IsZero() || prior.Kind != dispatch.ExternalChange || prior.HeadSha == "" || prior.Error != "" && prior.ErrorAt.After(prior.ReadAt) {
		return
	}
	var set tracker.CheckSet
	err = s.atGitHub(rctx, ref, func(ad tracker.Adapter, c tracker.Credential) error {
		var e error
		set, e = ad.Checks(rctx, c, ref, prior.HeadSha)
		return e
	})
	if err != nil || rctx.Err() != nil || stop.Err() != nil {
		return
	}
	lr := prior
	lr.Checks, lr.Incomplete = linkChecks(set)
	wctx, wcancel := context.WithTimeout(ctx, s.trackerCaps().write)
	defer wcancel()
	_ = ds.RecordRead(wctx, linkID, lr)
}

// handleDispatchReadLink reads the GitHub item a ticket's live delivery or
// external link names, and for a pull request its checks at its head
// commit, under the link's lock, and records it: 200 {read}, the link's
// read whole; GitHub's failures as trackerAnswer says, their words kept
// on the link's read.
func (s *Server) handleDispatchReadLink(w http.ResponseWriter, r *http.Request) {
	var body linkReadBody
	ds, key, ok := s.externalStart(w, r, &body, nil, ticketKey)
	if !ok {
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	caps := s.trackerCaps()
	ctx, cancel := s.trackerContext(r, caps.busy+caps.reads+caps.write)
	defer cancel()
	ref, ok := s.readableLink(ctx, w, ds, key, id)
	if !ok {
		return
	}
	release, ok := s.lockFor(ctx, w, "link:"+id)
	if !ok {
		return
	}
	defer release()
	if err := s.readLink(ctx, ds, key, id, ref, true); err != nil {
		var refused *dispatch.Refusal
		if errors.As(err, &refused) {
			s.refusal(w, err)
			return
		}
		s.trackerFail(w, r, ref, err)
		return
	}
	s.trackerLog(r, ref, http.StatusOK)
	read, _, err := ds.LinkReadOf(ctx, id)
	if err != nil {
		s.dispatchError(w, "link", err)
		return
	}
	writeDispatch(w, http.StatusOK, map[string]any{"read": read})
}

// handleDispatchLinkRead answers a ticket's link's last read whole, its
// checks included: {read}, null when it was never read; 404 for a link
// that is not the ticket's.
func (s *Server) handleDispatchLinkRead(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.dispatchStore(w)
	if !ok {
		return
	}
	key, ok := ticketKey(w, r)
	if !ok || !noQuery(w, r) {
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	tv, err := ds.Ticket(r.Context(), key)
	if err != nil {
		s.dispatchError(w, "ticket", err)
		return
	}
	if !slices.ContainsFunc(tv.Links, func(l dispatch.Link) bool { return l.ID == id }) {
		writeError(w, http.StatusNotFound, "not_found", "no such link of "+key)
		return
	}
	read, found, err := ds.LinkReadOf(r.Context(), id)
	if err != nil {
		s.dispatchError(w, "link", err)
		return
	}
	reply := map[string]any{"read": nil}
	if found {
		reply["read"] = read
	}
	writeDispatch(w, http.StatusOK, reply)
}

// readAddedLink reads, once, the GitHub item a delivery or external link
// just added names, when a token is kept for its host (asked on the
// request, credentialFor): in the background, bounded by
// TrackerReadTimeout and ended as the server begins to stop (none begun
// after), one at a time per ticket and per link, its read recorded as the
// link's (readLink). A host with no token, a link no adapter reads and a
// resend record nothing: the link is as DS1 made it.
func (s *Server) readAddedLink(ds *dispatch.Store, key string, l dispatch.NewLink, rc dispatch.Receipt, err error) {
	if err != nil || rc.Status != dispatch.StatusDone || rc.Repeat || rc.ID == "" || l.Kind != dispatch.LinkDelivery && l.Kind != dispatch.LinkExternal {
		return
	}
	ref, perr := s.trackers.gh.Parse(l.URL, "")
	if perr != nil {
		return
	}
	if _, err := s.credentialFor(context.Background(), ref); err != nil {
		return
	}
	s.track(func() {
		caps := s.trackerCaps()
		ctx, cancel := context.WithTimeout(s.external.stopping(), caps.busy+caps.reads+caps.write)
		defer cancel()
		if ctx.Err() != nil {
			return
		}
		release, ok := s.external.lock(ctx, "added:"+key, caps.busy)
		if !ok {
			return
		}
		defer release()
		if release, ok := s.external.lock(ctx, "link:"+rc.ID, caps.busy); ok {
			_ = s.readLink(ctx, ds, key, rc.ID, ref, true)
			release()
		}
	})
}

// readForClose reads, before a ticket's edit to done that it sees is a
// close under merged, every live delivery link to a GitHub item again (at
// most maxCloseReads at once, each under its link's lock, the waits and
// the reads within one phase, each read within the merged reads' cap),
// recording each within a write's cap of its own: a read that failed
// (GitHub's answer, or the store's check of what was read, other than a
// read older than the one kept or one of a link removed meanwhile, which
// record nothing) is recorded as failed, one it could not make (no token
// kept for the link's host, the link's wait or the phase ended, an address
// the parser no longer reads for a link read before, the ticket deleted
// meanwhile) records nothing, and either refuses the edit, 409
// close_policy naming the link, nothing closed; once the server has begun
// to stop, a close whose reads it ended answers 503 tracker_busy, nothing
// closed. Those reads read the items alone (their checks kept from the
// last read with their time); once every link is read, a second pass
// reads each one's checks (readChecksIn) in what is left of the phase,
// at most maxCloseReads at once, best effort: it never refuses the close
// and records no failure. The store decides every close under merged: it closes only
// while a live delivery link's latest read was made within
// dispatch.MaxMergedReadAge (five minutes), says merged, and has no failed
// read recorded after it. Where the route does not
// read, the store's rule alone decides: an edit answered from its receipt;
// a ticket done, deleted or at another revision when the route looked;
// the route's own look at the project, the receipt or the ticket failed
// (once the server has begun to stop, a busy route's 503, nothing
// closed); or the ticket or its policy changed between the route's look
// and the store's edit. The project is read under the request's values
// and not its end, within the route's budget, and before the stop's
// context is taken, so an edit to done in a project without merged goes
// to the store as any edit does, and a client that leaves before that
// read leaves the route's reads as they are for one that stays; the
// stop's context is taken once merged is found. False once it answered.
func (s *Server) readForClose(w http.ResponseWriter, r *http.Request, ds *dispatch.Store, key string, op dispatch.Op, e dispatch.TicketEdit) bool {
	if e.Set.Status == nil || *e.Set.Status != dispatch.TicketDone {
		return true
	}
	running := func() bool {
		if s.external.stopping().Err() == nil {
			return true
		}
		w.Header().Set("Retry-After", "5")
		writeAPIError(w, errItemBusy)
		return false
	}
	project, _, _ := dispatch.ParseKey(key)
	caps := s.trackerCaps()
	// The route's budget from here, the look at the project in it: that
	// look keeps the request's values and not its end, so a client that
	// leaves does not keep the route from reading.
	deadline := time.Now().Add(caps.busy + caps.merged + caps.write)
	lctx, lcancel := context.WithDeadline(context.WithoutCancel(r.Context()), deadline)
	pv, err := ds.Project(lctx, project)
	lcancel()
	switch {
	case err != nil:
		return running()
	case !slices.Contains(pv.Project.CloseRequires, dispatch.RequireMerged):
		return true
	}
	ctx, cancel := s.trackerContext(r, time.Until(deadline))
	defer cancel()
	// The locks' waits and the reads in one phase, each read within the
	// merged reads' cap; each record within a write's cap of its own after.
	pctx, pcancel := context.WithTimeout(ctx, caps.busy+caps.merged)
	defer pcancel()
	if f := s.external.closePhase; f != nil {
		f(pcancel)
	}
	// The edit's content as EditTicket hands it to Apply.
	args := struct {
		Key string `json:"key"`
		dispatch.TicketEdit
	}{key, e}
	_, found, err := ds.Replay(ctx, op, "ticket.edit", args)
	if err != nil {
		return running()
	}
	tv, err := ticketFor(ctx, ds, key)
	var refused *dispatch.Refusal
	switch {
	case found, errors.As(err, &refused), err == nil && (tv.Status == dispatch.TicketDone || op.ExpectedRev != 0 && op.ExpectedRev != tv.Rev):
		return true
	case err != nil:
		return running()
	}
	var wg sync.WaitGroup
	at := make(chan struct{}, maxCloseReads)
	failed := make([]string, len(tv.Links))
	// The links pass one read, by their place, and their references.
	readOK := make([]bool, len(tv.Links))
	refs := make([]tracker.Ref, len(tv.Links))
	for i, l := range tv.Links {
		if l.Kind != dispatch.LinkDelivery || !l.DeletedAt.IsZero() {
			continue
		}
		ref, ae := s.parseItem(l.URL, "")
		if ae != nil {
			// Not a GitHub item the parser reads now: needed only when a
			// read of it is kept, which the policy could count.
			if _, kept, _ := ds.LinkReadOf(ctx, l.ID); kept {
				failed[i] = "link " + l.ID
			}
			continue
		}
		wg.Go(func() {
			failed[i] = ref.String()
			select {
			case at <- struct{}{}:
			case <-pctx.Done():
				return
			}
			defer func() { <-at }()
			release, ok := s.external.lock(pctx, "link:"+l.ID, caps.busy)
			if !ok {
				return
			}
			defer release()
			rctx, rcancel := context.WithTimeout(pctx, caps.merged)
			defer rcancel()
			// Pass one: the item alone, which decides the close; its
			// checks are kept from the last read with their time.
			if err := s.readLinkIn(rctx, ctx, ds, key, l.ID, ref, false); err != nil {
				s.log.Info("tracker read", "route", r.Pattern, "ref", ref.Key(), "status", trackerAnswer(err, ref).status)
				return
			}
			failed[i], readOK[i], refs[i] = "", true, ref
		})
	}
	wg.Wait()
	if !running() {
		return false
	}
	for _, name := range failed {
		if name != "" {
			writeAPIError(w, newAPIError(http.StatusConflict, "close_policy", "the delivery "+name+" could not be read for the close, so the ticket is not closed: read it again"))
			return false
		}
	}
	// Pass two, once every link was read: each link's checks at the head
	// commit pass one read (readChecksIn), so the row shows what GitHub
	// says now, at most maxCloseReads at once within what is left of the
	// phase. Best effort: it never refuses the close nor records a
	// failure, and a link it does not reach keeps pass one's read.
	for i, l := range tv.Links {
		if !readOK[i] {
			continue
		}
		wg.Go(func() {
			select {
			case at <- struct{}{}:
			case <-pctx.Done():
				return
			}
			defer func() { <-at }()
			release, ok := s.external.lock(pctx, "link:"+l.ID, caps.busy)
			if !ok {
				return
			}
			defer release()
			rctx, rcancel := context.WithTimeout(pctx, caps.merged)
			defer rcancel()
			s.readChecksIn(rctx, ctx, ds, l.ID, refs[i])
		})
	}
	wg.Wait()
	return true
}

// ticketFor reads key's ticket for a route that reads GitHub: a deleted
// one is refused (a *dispatch.Refusal not_found, as the store refuses an
// operation on it), so it is asked nothing.
func ticketFor(ctx context.Context, ds *dispatch.Store, key string) (dispatch.TicketView, error) {
	tv, err := ds.Ticket(ctx, key)
	if err == nil && !tv.DeletedAt.IsZero() {
		err = &dispatch.Refusal{Code: dispatch.RefusalNotFound, Words: key + " is deleted"}
	}
	return tv, err
}
