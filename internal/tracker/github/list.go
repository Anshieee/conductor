package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/rocksolidlabs/conductor/internal/tracker"
)

// MaxIssuesPage bounds a page of a repository's issues (OpenIssues), their
// rendered bodies included: a single item's answer is MaxItemAnswer, and a
// page of a hundred typical issues is under it.
const MaxIssuesPage = 8 << 20

// listedJSON is an entry of GET /repositories/{id}/issues: an issue's
// answer, with its number.
type listedJSON struct {
	issueJSON
	Number json.Number `json:"number"`
}

// OpenIssues reads a repository's open issues: the repository's lookup by
// its name (lookupRepo, following a rename within the API host), then, by
// the identity it read, GET /repositories/{id}/issues?state=open&sort=created&direction=desc&per_page=100&page=N
// with the full media type (body and body_html), page after page while the
// Link header names a next one, at most tracker.MaxListPages. Each page's
// request is built here, never taken from the Link header's address. An
// entry that is a pull request is left out; an issue listed on two pages
// (pushed down past a page's edge by one opened meanwhile) is taken once,
// by its number. Each issue is the Item Read makes of an issue's answer
// (item: its place from its own html_url, its images from its body_html by
// the image rule), its Ref holding the repository's identity, and no
// validator: a page's ETag is the listing's, never the issue's. An entry
// whose place is not the repository's or that has no node id is counted
// in Unreadable and left out; a lookup that followed a rename to an answer
// naming no repository leaves the listing unread, one Unreadable. Newest first, so a repository past the pages'
// bound still has its newest issues read; the oldest are what the bound
// leaves (tracker.ListCutPages). A failure of the lookup or of the first
// page is the call's error; a later page's ends the listing there, the
// pages read kept, Cut saying why. Nothing is retried. want, when set,
// is the repository's id the caller expects, checked by the listing's own
// lookup (lookupHeld): a name that answers another repository is
// tracker.ErrTargetChanged and no page is asked. The page hook ctx
// carries (tracker.WithListPages) is called with each page's number just
// before its request, and each item's page is kept (IssueList.Page).
func (a *Adapter) OpenIssues(ctx context.Context, c tracker.Credential, host, space string, want tracker.RemoteID) (tracker.IssueList, error) {
	var out tracker.IssueList
	// The space held to the reference's own rule, before any of it goes
	// into a path.
	r := tracker.Ref{System: tracker.GitHub, Host: host, Space: space, Kind: tracker.KindIssue, ID: "1"}
	if err := r.Check(); err != nil {
		return out, &tracker.RequestError{System: tracker.GitHub, Method: "-", Path: "-", Err: tracker.ErrUnsupported, Words: "not a GitHub repository"}
	}
	ep, err := a.endpointFor(c, host)
	if err != nil {
		return out, err
	}
	// One lookup serves the check and the listing: the name cannot change
	// hands between them.
	held := r
	held.SpaceID = want
	rp, err := a.lookupHeld(ctx, c, ep, held)
	if err != nil {
		return out, err
	}
	out.Space, out.SpaceID = space, rp.id
	if rp.name != "" {
		out.Space = rp.name
	}
	// A rename followed to an answer that names no repository: no entry can
	// be held to the repository's name, and none is taken from another, so
	// the listing is refused unread, one Unreadable, nothing whole.
	if rp.moved && rp.name == "" {
		out.Unreadable = 1
		return out, nil
	}
	path := rp.path("/issues")
	seen := map[string]bool{}
	hook, accepted := tracker.ListPagesOf(ctx), tracker.ListAcceptedOf(ctx)
	for p := 1; p <= tracker.MaxListPages; p++ {
		q := url.Values{"state": {"open"}, "sort": {"created"}, "direction": {"desc"}, "per_page": {strconv.Itoa(tracker.ListPageSize)}, "page": {strconv.Itoa(p)}}
		req := request{method: http.MethodGet, path: path, query: q, accept: issueAccept, max: MaxIssuesPage}
		if hook != nil {
			hook(p)
		}
		ans, err := a.do(ctx, c, ep, req)
		var list []listedJSON
		if err == nil {
			list, err = decodePage(ep, req, ans)
		}
		if err != nil {
			if p == 1 {
				return tracker.IssueList{}, err
			}
			out.Cut = listCut(err)
			return out, nil
		}
		out.Pages = p
		// Every issue the page holds, before the listing's own check of an
		// issue taken already: the page's answer is told whole.
		var issues []tracker.Item
		for _, e := range list {
			if e.PullRequest != nil {
				continue
			}
			n := e.Number.String()
			it, ok := a.listed(r, rp, e, n)
			if !ok {
				out.Unreadable++
				continue
			}
			issues = append(issues, it)
			if seen[n] {
				continue
			}
			seen[n] = true
			out.Items = append(out.Items, it)
			out.Page = append(out.Page, p)
		}
		if accepted != nil {
			accepted(p, issues)
		}
		// The last page: no next named, and either a short page or a Link
		// that names the others (a full page with no Link at all may have a
		// next; it is read), as FindComment's listing reads one.
		if !hasNext(ans) && (len(list) < tracker.ListPageSize || ans.header.Get("Link") != "") {
			out.Whole = true
			return out, nil
		}
	}
	out.Cut = tracker.ListCutPages
	return out, nil
}

// decodePage reads a page of the listing (within the byte bound the
// request's max set) entry by entry: a list (null is none) of at most the
// entries asked, a longer one past the listing's bound whatever sent it,
// its decoding stopped at the entry past the bound, what follows unread;
// anything else, or JSON Conductor cannot read, is an answer it cannot
// read.
func decodePage(ep endpoint, req request, ans answer) ([]listedJSON, error) {
	unread := func(words string) error {
		return &tracker.RequestError{System: tracker.GitHub, Method: req.method, Path: ep.errPath(req), Status: ans.status, Err: tracker.ErrUnsupported, Words: words}
	}
	dec := json.NewDecoder(bytes.NewReader(ans.body))
	tok, err := dec.Token()
	switch {
	case err != nil:
		return nil, unread("an answer Conductor cannot read")
	case tok == nil:
		if _, err := dec.Token(); err != io.EOF {
			return nil, unread("an answer Conductor cannot read")
		}
		return nil, unread("an answer Conductor cannot read: not a list")
	case tok != json.Delim('['):
		return nil, unread("an answer Conductor cannot read: not a list")
	}
	list := []listedJSON{}
	for dec.More() {
		if len(list) == tracker.ListPageSize {
			return nil, &tracker.RequestError{System: tracker.GitHub, Method: req.method, Path: ep.errPath(req), Status: ans.status, Err: tracker.ErrBound, Words: "a page longer than asked"}
		}
		var e listedJSON
		if err := dec.Decode(&e); err != nil {
			return nil, unread("an answer Conductor cannot read")
		}
		list = append(list, e)
	}
	if _, err := dec.Token(); err != nil {
		return nil, unread("an answer Conductor cannot read")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, unread("an answer Conductor cannot read")
	}
	return list, nil
}

// listed is a listed entry as an Item (item), when it reads as an issue of
// the repository listed: its number a reference's, its place on the host
// with that number, in the repository as the lookup named it (its name in
// any capitals, as GitHub compares names; the name asked when the lookup
// gave none and followed no rename: OpenIssues refuses a listing whose
// rename named none), and a node id.
func (a *Adapter) listed(r tracker.Ref, rp repo, e listedJSON, n string) (tracker.Item, bool) {
	r.ID = n
	if r.Check() != nil || e.NodeID == "" {
		return tracker.Item{}, false
	}
	want := r.Space
	if rp.name != "" {
		want = rp.name
	}
	place, ok := placeOf(r, e.issueJSON)
	if !ok || place.ID != n || place.Kind != tracker.KindIssue || !strings.EqualFold(place.Space, want) {
		return tracker.Item{}, false
	}
	it := a.item(r, e.issueJSON, "")
	it.Ref.SpaceID = rp.id
	it.Validators = tracker.Validators{NodeID: e.NodeID}
	return it, true
}

// listCut is a later page's failure as the listing's Cut.
func listCut(err error) string {
	var rl *tracker.ErrRateLimited
	switch {
	case errors.As(err, &rl):
		return tracker.ListCutRateLimited
	case errors.Is(err, tracker.ErrBound):
		return tracker.ListCutBound
	}
	return tracker.ListCutUnavailable
}

// Repository reads a repository's identity from its owner and name
// (lookupRepo: GET /repos/{owner}/{name}, following a renamed repository's
// redirect within the API host), one request: a former name's answer is
// the repository it names now, by the id a rename keeps.
func (a *Adapter) Repository(ctx context.Context, c tracker.Credential, host, space string) (tracker.RemoteID, error) {
	r := tracker.Ref{System: tracker.GitHub, Host: host, Space: space, Kind: tracker.KindIssue, ID: "1"}
	if err := r.Check(); err != nil {
		return "", &tracker.RequestError{System: tracker.GitHub, Method: "-", Path: "-", Err: tracker.ErrUnsupported, Words: "not a GitHub repository"}
	}
	ep, err := a.endpointFor(c, host)
	if err != nil {
		return "", err
	}
	rp, err := a.lookupRepo(ctx, c, ep, space)
	if err != nil {
		return "", err
	}
	return rp.id, nil
}
