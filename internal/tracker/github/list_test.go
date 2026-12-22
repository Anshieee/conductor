package github_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/tracker"
	"github.com/rocksolidlabs/conductor/internal/tracker/github"
	"github.com/rocksolidlabs/conductor/internal/tracker/github/githubtest"
)

// The tests of a repository's listing (OpenIssues), against the fake.

// listedIssue is entry n of octo-example/widgets' issues listing as GitHub
// gives it: an issue, or a pull request with pull.
func listedIssue(n int, pull bool) map[string]any {
	kind := "issues"
	if pull {
		kind = "pull"
	}
	e := map[string]any{"id": 5300000000 + n, "node_id": fmt.Sprintf("I_kwDOList%d", n), "number": n,
		"html_url": fmt.Sprintf("https://github.com/octo-example/widgets/%s/%d", kind, n), "title": fmt.Sprintf("Issue %d", n),
		"body": "It breaks.", "body_html": fmt.Sprintf(`<p><img src="https://private-user-images.githubusercontent.com/9000001/%d-a.png?jwt=SIGNED" alt="shot"></p>`, n),
		"state": "open", "labels": []any{map[string]any{"name": "bug"}}, "user": map[string]any{"login": "mona-example", "id": 9000001},
		"created_at": fmt.Sprintf("2026-10-%02dT10:00:00Z", 1+n%28), "updated_at": "2026-11-01T10:00:00Z"}
	if pull {
		e["pull_request"] = map[string]any{"url": fmt.Sprintf("https://api.github.com/repos/octo-example/widgets/pulls/%d", n)}
	}
	return e
}

// listing serves widgets' issues listing from pages, its pages given by a
// function of the page asked (1 on), the Link header naming the next page
// at an address of another host while there is one: the adapter must
// build that page's request itself.
func (r *rig) listing(pages func(p int) (entries []map[string]any, last bool, status int)) {
	r.fake.Handle(http.MethodGet, api, widgets+"/issues", func(w http.ResponseWriter, req *http.Request) {
		p, _ := strconv.Atoi(req.URL.Query().Get("page"))
		entries, last, status := pages(p)
		if status != 0 {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"refused"}`)
			return
		}
		links := `<https://elsewhere.example/listing?page=1>; rel="first"`
		if !last {
			links = fmt.Sprintf(`<https://elsewhere.example/listing?page=%d>; rel="next", %s`, p+1, links)
		}
		w.Header().Set("Link", links)
		w.Header().Set("ETag", `W/"the-listing-page"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(mustJSON(entries)))
	})
}

func mustJSON(v []map[string]any) string {
	if v == nil {
		return "[]"
	}
	return string(githubtest.Body(v))
}

// descending is the open entries from hi down to lo, as GitHub lists them
// newest first.
func descending(hi, lo int, pull func(n int) bool) []map[string]any {
	var out []map[string]any
	for n := hi; n >= lo; n-- {
		out = append(out, listedIssue(n, pull(n)))
	}
	return out
}

// pagesOf cuts all into pages of 100.
func pagesOf(all []map[string]any) func(p int) ([]map[string]any, bool, int) {
	return func(p int) ([]map[string]any, bool, int) {
		start := (p - 1) * 100
		if p < 1 || start >= len(all) {
			return nil, true, 0
		}
		end := min(start+100, len(all))
		return all[start:end], end == len(all), 0
	}
}

// The listing reads every page while Link names a next one, each page's
// request built by the adapter (the same query, page=N) and asked of the
// API host alone, never at the Link's address; pull requests are left out;
// each issue is the Item a read makes, with the repository's identity and
// no validator (the page's ETag is the listing's).
func TestOpenIssues(t *testing.T) {
	r := newRig(t)
	all := descending(203, 1, func(n int) bool { return n%50 == 0 })
	r.listing(pagesOf(all))
	list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/widgets", "")
	if err != nil || !list.Whole || list.Cut != "" || list.Pages != 3 || list.Unreadable != 0 {
		t.Fatalf("OpenIssues: %+v, %v", list, err)
	}
	if len(list.Items) != 203-4 {
		t.Fatalf("%d items, want %d (the four pull requests left out)", len(list.Items), 203-4)
	}
	want := 203
	for _, it := range list.Items {
		for want%50 == 0 {
			want--
		}
		if it.Ref.ID != strconv.Itoa(want) {
			t.Fatalf("item %s where %d was due (newest first)", it.Ref.ID, want)
		}
		want--
		if it.Ref.Kind != tracker.KindIssue || it.Ref.Space != "octo-example/widgets" || it.Ref.SpaceID != "4000001" || it.NodeID != "I_kwDOList"+it.Ref.ID {
			t.Fatalf("identity %+v", it)
		}
		if it.Validators.Issue != "" || it.Validators.Pull != "" || it.Validators.NodeID != it.NodeID {
			t.Fatalf("validators %+v: a page's ETag is never an issue's", it.Validators)
		}
		if it.Title != "Issue "+it.Ref.ID || it.State != tracker.StateOpen || len(it.Images) != 1 || strings.Contains(it.Images[0].ID, "?") {
			t.Fatalf("fields %+v", it)
		}
	}
	var pages []string
	for _, q := range r.fake.Requests() {
		if q.Host != api {
			t.Fatalf("asked %s %s: only the API host is asked", q.Host, q.Path)
		}
		if q.Path == widgets+"/issues" {
			pages = append(pages, q.RawQuery)
			if q.Header.Get("Accept") != "application/vnd.github.full+json" {
				t.Fatalf("Accept %q", q.Header.Get("Accept"))
			}
		}
	}
	if len(pages) != 3 || pages[1] != "direction=desc&page=2&per_page=100&sort=created&state=open" {
		t.Fatalf("pages asked %v", pages)
	}
}

// The page hook the context carries is called with each page's number
// before that page is asked, and each item names its page: a sync numbers
// each page's read as it begins (tracker.WithListPages).
func TestOpenIssuesTellsEachPage(t *testing.T) {
	r := newRig(t)
	r.listing(pagesOf(descending(203, 1, func(int) bool { return false })))
	var told []string
	hctx := tracker.WithListPages(ctx, func(page int) {
		asked := 0
		for _, q := range r.fake.Requests() {
			if q.Path == widgets+"/issues" {
				asked++
			}
		}
		told = append(told, fmt.Sprintf("page %d told, %d asked", page, asked))
	})
	list, err := r.a.OpenIssues(hctx, r.cred, "github.com", "octo-example/widgets", "")
	if err != nil || list.Pages != 3 {
		t.Fatalf("OpenIssues: %+v, %v", list, err)
	}
	if want := []string{"page 1 told, 0 asked", "page 2 told, 1 asked", "page 3 told, 2 asked"}; !slices.Equal(told, want) {
		t.Fatalf("the hook: %v", told)
	}
	if len(list.Page) != len(list.Items) || list.Page[0] != 1 || list.Page[99] != 1 || list.Page[100] != 2 || list.Page[len(list.Page)-1] != 3 {
		t.Fatalf("the items' pages: %d of %d, %v", len(list.Page), len(list.Items), list.Page[:3])
	}
}

// The listing tells each page as it is accepted, before the next is
// asked, with every issue it holds: an issue repeated at a page's edge
// (pushed down by one opened meanwhile) is told on both pages, though the
// listing takes it once; a pull request and an entry that is no issue of
// the repository are not told; a page that fails is not told.
func TestOpenIssuesTellsEachAcceptedPage(t *testing.T) {
	r := newRig(t)
	var mu sync.Mutex
	hi := 150
	r.listing(func(p int) ([]map[string]any, bool, int) {
		mu.Lock()
		defer mu.Unlock()
		all := descending(hi, 1, func(n int) bool { return n == 3 })
		if p == 1 {
			all[1]["node_id"] = ""
			defer func() { hi = 151 }()
		}
		return pagesOf(all)(p)
	})
	type told struct {
		page, asked int
		first, last string
		n           int
	}
	var got []told
	asked := func() int {
		n := 0
		for _, q := range r.fake.Requests() {
			if q.Path == widgets+"/issues" {
				n++
			}
		}
		return n
	}
	hctx := tracker.WithListAccepted(ctx, func(page int, items []tracker.Item) {
		got = append(got, told{page, asked(), items[0].Ref.ID, items[len(items)-1].Ref.ID, len(items)})
	})
	list, err := r.a.OpenIssues(hctx, r.cred, "github.com", "octo-example/widgets", "")
	if err != nil || !list.Whole || len(list.Items) != 148 {
		t.Fatalf("OpenIssues: whole %v, %d items, %v", list.Whole, len(list.Items), err)
	}
	if want := []told{{1, 1, "150", "51", 99}, {2, 2, "51", "1", 50}}; !slices.Equal(got, want) {
		t.Fatalf("the pages told: %+v", got)
	}

	failing := newRig(t)
	failing.listing(func(p int) ([]map[string]any, bool, int) {
		if p == 2 {
			return nil, false, http.StatusInternalServerError
		}
		return pagesOf(descending(150, 1, func(int) bool { return false }))(p)
	})
	var pages []int
	fctx := tracker.WithListAccepted(ctx, func(page int, _ []tracker.Item) { pages = append(pages, page) })
	if list, err := failing.a.OpenIssues(fctx, failing.cred, "github.com", "octo-example/widgets", ""); err != nil || list.Cut == "" || !slices.Equal(pages, []int{1}) {
		t.Fatalf("a page that fails: %+v, %v, told %v", list.Cut, err, pages)
	}
}

// A renamed repository's lookup is followed, and its listing read by its
// identity; the listing names the repository as GitHub names it now, even
// when it holds no issue, and an entry whose place is a third repository
// is not the repository's.
func TestOpenIssuesRenamed(t *testing.T) {
	r := newRig(t)
	r.listing(pagesOf(descending(3, 1, func(int) bool { return false })))
	list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/old-widgets", "")
	if err != nil || !list.Whole || len(list.Items) != 3 || list.Items[0].Ref.Space != "octo-example/widgets" || list.Space != "octo-example/widgets" || list.SpaceID != "4000001" {
		t.Fatalf("OpenIssues: %+v, %v", list, err)
	}
	// The id the caller expects: the listing read when the lookup
	// answers it, and unread when it answers another (no page asked).
	pages := func() int {
		n := 0
		for _, q := range r.fake.Requests() {
			if q.Path == widgets+"/issues" {
				n++
			}
		}
		return n
	}
	asked := pages()
	if list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/old-widgets", "4000001"); err != nil || len(list.Items) != 3 || pages() != asked+1 {
		t.Fatalf("the id expected: %+v, %v, %d pages", list, err, pages()-asked)
	}
	if list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/old-widgets", "4000002"); !errors.Is(err, tracker.ErrTargetChanged) || len(list.Items) != 0 || pages() != asked+1 {
		t.Fatalf("another id expected: %+v, %v, %d pages", list, err, pages()-asked)
	}
	if _, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/old-widgets", "not an id"); !errors.Is(err, tracker.ErrUnsupported) || pages() != asked+1 {
		t.Fatalf("an id out of form: %v", err)
	}
	// The former name's lookup answers the repository it names now, by
	// the id a rename keeps; a name no repository has is not found.
	if id, err := r.a.Repository(ctx, r.cred, "github.com", "octo-example/old-widgets"); err != nil || id != "4000001" {
		t.Fatalf("Repository: %q, %v", id, err)
	}
	if id, err := r.a.Repository(ctx, r.cred, "github.com", "octo-example/none"); !errors.Is(err, tracker.ErrNotFound) || id != "" {
		t.Fatalf("Repository of no repository: %q, %v", id, err)
	}
	if _, err := r.a.Repository(ctx, r.cred, "github.com", "not a name"); !errors.Is(err, tracker.ErrUnsupported) {
		t.Fatalf("Repository of a name out of form: %v", err)
	}
	r = newRig(t)
	r.listing(func(int) ([]map[string]any, bool, int) { return nil, true, 0 })
	if list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/old-widgets", ""); err != nil || !list.Whole || len(list.Items) != 0 || list.Space != "octo-example/widgets" {
		t.Fatalf("an empty listing: %+v, %v", list, err)
	}
	r = newRig(t)
	r.listing(func(int) ([]map[string]any, bool, int) {
		e := listedIssue(7, false)
		e["html_url"] = "https://github.com/octo-example/gadgets/issues/7"
		return []map[string]any{e, listedIssue(6, false)}, true, 0
	})
	if list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/old-widgets", ""); err != nil || len(list.Items) != 1 || list.Unreadable != 1 {
		t.Fatalf("a third repository's entry: %d items, %d unreadable, %v", len(list.Items), list.Unreadable, err)
	}
	// A rename followed to an answer that names no repository: the listing
	// is refused unread, never taking another repository's entries.
	for name, answer := range map[string]map[string]any{"no name": {"id": 4000001}, "a name out of form": repoAnswer(4000001, "not a name")} {
		r = newRig(t)
		r.reply(http.MethodGet, widgets, 200, answer)
		r.listing(func(int) ([]map[string]any, bool, int) {
			e := listedIssue(7, false)
			e["html_url"] = "https://github.com/octo-example/gadgets/issues/7"
			return []map[string]any{e}, true, 0
		})
		list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/old-widgets", "")
		if err != nil || len(list.Items) != 0 || list.Unreadable != 1 || list.Whole || list.Pages != 0 {
			t.Fatalf("%s: %+v, %v", name, list, err)
		}
		for _, q := range r.fake.Requests() {
			if q.Path == widgets+"/issues" {
				t.Fatalf("%s: the listing was asked", name)
			}
		}
	}
}

// The listing's bounds: past ten pages the newest 1,000 are read, the
// oldest is not, and the cut says so; a later page past its bound, or
// refused, or rate limited, ends the listing there with the pages before
// it kept; the lookup's and the first page's failures are the call's
// errors, which carry no query.
func TestOpenIssuesCut(t *testing.T) {
	t.Run("pages", func(t *testing.T) {
		r := newRig(t)
		r.listing(pagesOf(descending(1001, 1, func(int) bool { return false })))
		list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/widgets", "")
		if err != nil || list.Whole || list.Cut != tracker.ListCutPages || list.Pages != 10 || len(list.Items) != 1000 {
			t.Fatalf("OpenIssues: whole %v cut %q pages %d items %d, %v", list.Whole, list.Cut, list.Pages, len(list.Items), err)
		}
		if list.Items[0].Ref.ID != "1001" || list.Items[999].Ref.ID != "2" {
			t.Fatalf("read %s to %s: the newest 1,000 are read", list.Items[0].Ref.ID, list.Items[999].Ref.ID)
		}
		if n := r.fake.Requests(); strings.Contains(n[len(n)-1].RawQuery, "page=11") {
			t.Fatal("an eleventh page asked")
		}
		if w := tracker.ListCutWords(list.Cut); !strings.Contains(w, "the newest 1,000 read") || !strings.Contains(w, "by their address") {
			t.Fatalf("words %q", w)
		}
	})
	later := func(t *testing.T, status int, body string, cut string, header ...string) {
		t.Helper()
		r := newRig(t)
		first := descending(150, 51, func(int) bool { return false })
		r.fake.Handle(http.MethodGet, api, widgets+"/issues", func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", `<https://api.github.com/x?page=2>; rel="next"`)
				_, _ = w.Write([]byte(mustJSON(first)))
				return
			}
			for i := 0; i+1 < len(header); i += 2 {
				w.Header().Set(header[i], header[i+1])
			}
			if body != "" {
				_, _ = w.Write([]byte(body))
				return
			}
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"no"}`)
		})
		list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/widgets", "")
		if err != nil || list.Whole || list.Cut != cut || list.Pages != 1 || len(list.Items) != 100 {
			t.Fatalf("whole %v cut %q pages %d items %d, %v", list.Whole, list.Cut, list.Pages, len(list.Items), err)
		}
	}
	huge := `[{"body":"` + strings.Repeat("x", github.MaxIssuesPage) + `"}]`
	// A page of more entries than asked, each well within its bound.
	long := mustJSON(descending(251, 151, func(int) bool { return false }))
	// The same, what follows the entry past the bound no JSON at all: the
	// page's decoding stops at that entry, so the page is past the bound,
	// never an answer Conductor cannot read.
	cutShort := strings.TrimSuffix(long, "]") + `, {"number": oops`
	t.Run("bound", func(t *testing.T) { later(t, 0, huge, tracker.ListCutBound) })
	t.Run("a page longer than asked", func(t *testing.T) { later(t, 0, long, tracker.ListCutBound) })
	t.Run("a page longer than asked, unreadable past it", func(t *testing.T) { later(t, 0, cutShort, tracker.ListCutBound) })
	t.Run("a page that is no list", func(t *testing.T) { later(t, 0, "null", tracker.ListCutUnavailable) })
	t.Run("unavailable", func(t *testing.T) { later(t, http.StatusBadGateway, "", tracker.ListCutUnavailable) })
	t.Run("rate limited", func(t *testing.T) {
		later(t, http.StatusForbidden, "", tracker.ListCutRateLimited, "X-RateLimit-Remaining", "0")
	})
	// The same answers as the first page: the call's error, nothing listed.
	for name, c := range map[string]struct {
		body string
		err  error
	}{"longer than asked": {long, tracker.ErrBound}, "longer than asked, unreadable past it": {cutShort, tracker.ErrBound},
		"no list": {"null", tracker.ErrUnsupported}, "unreadable": {`[{"number": oops`, tracker.ErrUnsupported},
		"a list and more": {"[] []", tracker.ErrUnsupported}} {
		t.Run("a first page "+name, func(t *testing.T) {
			r := newRig(t)
			r.fake.Handle(http.MethodGet, api, widgets+"/issues", func(w http.ResponseWriter, req *http.Request) {
				_, _ = w.Write([]byte(c.body))
			})
			list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/widgets", "")
			if !errors.Is(err, c.err) || list.Whole || len(list.Items) != 0 {
				t.Fatalf("whole %v items %d, %v", list.Whole, len(list.Items), err)
			}
		})
	}
	t.Run("first page", func(t *testing.T) {
		r := newRig(t)
		r.listing(func(int) ([]map[string]any, bool, int) { return nil, true, http.StatusInternalServerError })
		_, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/widgets", "")
		if !errors.Is(err, tracker.ErrUnavailable) || strings.Contains(err.Error(), "?") || strings.Contains(err.Error(), "page=") {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("lookup", func(t *testing.T) {
		r := newRig(t)
		_, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/nowhere", "")
		if !errors.Is(err, tracker.ErrNotFound) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("a space out of form", func(t *testing.T) {
		r := newRig(t)
		for _, space := range []string{"octo-example", "octo-example/widgets/issues", "../x", "octo_example/widgets"} {
			if _, err := r.a.OpenIssues(ctx, r.cred, "github.com", space, ""); !errors.Is(err, tracker.ErrUnsupported) {
				t.Fatalf("%q: %v", space, err)
			}
		}
		if n := len(r.fake.Requests()); n != 0 {
			t.Fatalf("%d requests for spaces out of form", n)
		}
	})
}

// Page edges, newest first: an issue opened while the pages are read
// pushes the entries down, so the last of page 1 is listed again at the
// top of page 2 and taken once, and nothing older is missed; the issue
// opened meanwhile is read by the next listing. An entry that is not an
// issue of the repository (no node id, another repository's place) is
// counted and left out.
func TestOpenIssuesPageEdges(t *testing.T) {
	r := newRig(t)
	var mu sync.Mutex
	hi := 150
	r.listing(func(p int) ([]map[string]any, bool, int) {
		mu.Lock()
		defer mu.Unlock()
		all := descending(hi, 1, func(int) bool { return false })
		if p == 1 {
			// An issue is opened once page 1 has been read.
			defer func() { hi = 151 }()
		}
		return pagesOf(all)(p)
	})
	list, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/widgets", "")
	if err != nil || !list.Whole || len(list.Items) != 150 {
		t.Fatalf("OpenIssues: whole %v, %d items, %v", list.Whole, len(list.Items), err)
	}
	seen := map[string]bool{}
	for _, it := range list.Items {
		if seen[it.Ref.ID] {
			t.Fatalf("#%s taken twice", it.Ref.ID)
		}
		seen[it.Ref.ID] = true
	}
	for n := 1; n <= 150; n++ {
		if !seen[strconv.Itoa(n)] {
			t.Fatalf("#%d missed", n)
		}
	}
	again, err := r.a.OpenIssues(ctx, r.cred, "github.com", "octo-example/widgets", "")
	if err != nil || len(again.Items) != 151 || again.Items[0].Ref.ID != "151" {
		t.Fatalf("the next listing: %d items, first %v, %v", len(again.Items), again.Items[0].Ref, err)
	}

	odd := newRig(t)
	entries := descending(5, 1, func(int) bool { return false })
	entries[0]["node_id"] = ""
	entries[1]["html_url"] = "https://github.com/octo-example/other/issues/4"
	entries[2]["html_url"] = "https://github.com/octo-example/widgets/issues/99"
	entries[3]["html_url"] = "https://elsewhere.example/octo-example/widgets/issues/2"
	entries[4]["html_url"] = "https://github.com/Octo-Example/Widgets/issues/1"
	odd.listing(func(int) ([]map[string]any, bool, int) { return entries, true, 0 })
	list, err = odd.a.OpenIssues(ctx, odd.cred, "github.com", "octo-example/widgets", "")
	// An entry with no node id, another repository's place, another
	// number's or another host's is no issue of this listing; a place
	// written in other capitals is the repository's own.
	if err != nil || list.Unreadable != 4 || len(list.Items) != 1 || list.Items[0].Ref.ID != "1" {
		t.Fatalf("OpenIssues: %+v, %v", list, err)
	}
}
