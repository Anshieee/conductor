package dispatch

import (
	"context"
	"fmt"
	"testing"
)

// ghReadOn is ghRead for the issue n with the node, on host.
func ghReadOn(host, node string, n, m int) ExternalRead {
	r := ghRead(node, m, "Issue", "Body")
	r.Snapshot.Host, r.Snapshot.ID = host, fmt.Sprint(n)
	r.Snapshot.URL = fmt.Sprintf("https://%s/rocksolidlabs/conductor/issues/%d", host, n)
	return r
}

// What a sync is told a project holds: its live tickets linked to an item
// on the host, with their snapshot's state and their read's times; the
// identities a deleted ticket keeps and an unlinked one's history keeps
// (removed), never one a live ticket of the project holds again; another
// project's live tickets apart (elsewhere), its deleted ones not; another
// host's items in none of them.
func TestSyncHeld(t *testing.T) {
	ctx := context.Background()
	s := linkedStore(t)
	newProject(t, s, "CND")
	newProject(t, s, "OTH")
	live := mustImport(t, s, "i1", "CND", ghReadOn("github.com", "I_live", 1, 5))
	deleted := mustImport(t, s, "i2", "CND", ghReadOn("github.com", "I_deleted", 2, 0))
	unlinked := mustImport(t, s, "i3", "CND", ghReadOn("github.com", "I_unlinked", 3, 0))
	mustImport(t, s, "i4", "CND", ghReadOn("ghe.example.test", "I_otherhost", 4, 0))
	again := mustImport(t, s, "i5", "CND", ghReadOn("github.com", "I_again", 5, 0))
	mustImport(t, s, "i6", "OTH", ghReadOn("github.com", "I_elsewhere", 6, 0))
	gone := mustImport(t, s, "i7", "OTH", ghReadOn("github.com", "I_gone_elsewhere", 7, 0))
	_, native := newTicket(t, s, "CND", "Native")
	for _, step := range []func() (Receipt, error){
		func() (Receipt, error) { return s.DeleteTicket(ctx, testOp("d1"), deleted) },
		func() (Receipt, error) { return s.UnlinkExternal(ctx, testOp("u1"), unlinked) },
		func() (Receipt, error) { return s.UnlinkExternal(ctx, testOp("u2"), again) },
		func() (Receipt, error) {
			return s.LinkExternal(ctx, testOp("l1"), LinkArgs{Key: native, URL: "x"}, ghReadOn("github.com", "I_again", 5, 1))
		},
		func() (Receipt, error) { return s.DeleteTicket(ctx, testOp("d2"), gone) },
	} {
		rc, err := step()
		want(t, rc, err, StatusDone, "")
	}
	if err := s.RecordTicketReadError(ctx, live, "github:github.com:I_live", "GitHub could not be reached"); err != nil {
		t.Fatal(err)
	}
	h, err := s.SyncHeld(ctx, "CND", "github", "github.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Tickets) != 2 {
		t.Fatalf("held %v", h.Tickets)
	}
	lt := h.Tickets["github:github.com:I_live"]
	if lt.Key != live || lt.Space != "rocksolidlabs/conductor" || lt.ID != "1" || lt.Kind != ExternalIssue || lt.State != "open" || !lt.UpdatedAt.Equal(day0.Add(5*60e9)) || !lt.ReadUpdate.Equal(day0.Add(5*60e9)) ||
		lt.ReadAt.IsZero() || !lt.ReadFailed {
		t.Fatalf("the live ticket %+v", lt)
	}
	if at := h.Tickets["github:github.com:I_again"]; at.Key != native || at.ReadFailed {
		t.Fatalf("the ticket linked again %+v", at)
	}
	if len(h.Removed) != 2 || !h.Removed["github:github.com:I_deleted"] || !h.Removed["github:github.com:I_unlinked"] {
		t.Fatalf("removed %v", h.Removed)
	}
	if len(h.Elsewhere) != 1 || h.Elsewhere["github:github.com:I_elsewhere"] == "" {
		t.Fatalf("elsewhere %v", h.Elsewhere)
	}
	other, err := s.SyncHeld(ctx, "CND", "github", "ghe.example.test")
	if err != nil || len(other.Tickets) != 1 || len(other.Removed) != 0 || len(other.Elsewhere) != 0 {
		t.Fatalf("the other host: %+v, %v", other, err)
	}
	if _, err := s.SyncHeld(ctx, "NOPE", "github", "github.com"); !isRefusal(err, RefusalNotFound) {
		t.Fatalf("a project not found: %v", err)
	}
}
