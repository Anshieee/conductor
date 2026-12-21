package dispatch

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
)

// expectEnv is a store with two projects, AAA and BBB, each with an
// imported ticket of its own issue, and AAA's key given to BBB since (AAA
// rekeyed to CCC, then BBB to AAA): AAA-1 names BBB's ticket now, CCC-1
// AAA's. It gives the two tickets' ids: x (CCC-1 now), y (AAA-1 now).
func expectEnv(t *testing.T) (s *Store, x, y Ticket) {
	t.Helper()
	ctx := context.Background()
	s = linkedStore(t)
	newProject(t, s, "AAA")
	newProject(t, s, "BBB")
	mustImport(t, s, "ix", "AAA", ghRead("I_x", 0, "X", "Body"))
	other := ghRead("I_y", 0, "Y", "Body")
	other.Snapshot.ID, other.Snapshot.URL = "613", "https://github.com/rocksolidlabs/conductor/issues/613"
	mustImport(t, s, "iy", "BBB", other)
	for i, r := range [][2]string{{"AAA", "CCC"}, {"BBB", "AAA"}} {
		rc, err := s.RekeyProject(ctx, testOp("rk"+string(rune('0'+i))), r[0], r[1])
		want(t, rc, err, StatusDone, "")
	}
	return s, ticketOf(t, s, "CCC-1"), ticketOf(t, s, "AAA-1")
}

// A write that follows a ticket's lock (Expect) is refused ticket_changed
// inside its transaction, writing nothing but its receipt, when its key
// names another ticket now, or none where it named one, or the ticket
// holds another linked issue or is in another project; the check comes
// before the write's own refusals (a key that names no ticket, the
// attachment's own checks). The ticket it expects passes; a deleted one
// is the write's own not_found; a key that named none and names none is
// the write's own not_found too.
func TestAnExpectedTicketBindsTheWrite(t *testing.T) {
	ctx := context.Background()
	s, x, y := expectEnv(t)
	bound := func(id string) Expect { return Expect{Bound: true, TicketID: id} }
	png := []byte("\x89PNG\r\n\x1a\n image")
	upload := ImageUpload{Name: "github-1.png", ContentType: "image/png", Body: bytes.NewReader(png)}
	changes := countOf(t, s, "SELECT COUNT(*) FROM changes")
	for _, c := range []struct {
		name string
		do   func() (Receipt, error)
	}{
		{"a refresh", func() (Receipt, error) {
			return s.RefreshExternal(ctx, testOp("r1"), "AAA-1", ghRead("I_x", 9, "X2", "Body"), bound(x.ID))
		}},
		{"a quiet refresh", func() (Receipt, error) {
			return s.QuietRefresh(ctx, testOp("r2"), "AAA-1", ghRead("I_x", 9, "X2", "Body"), bound(x.ID))
		}},
		{"an unlink", func() (Receipt, error) { return s.UnlinkExternal(ctx, testOp("u1"), "AAA-1", bound(x.ID)) }},
		{"an authority move", func() (Receipt, error) {
			return s.SetAuthority(ctx, testOp("a1"), AuthorityArgs{Key: "AAA-1", Field: FieldTitle, Owner: OwnerDispatch}, nil, bound(x.ID))
		}},
		{"an image's skip", func() (Receipt, error) {
			return s.ImportImage(ctx, testOp("s1"), "AAA-1", "https://github.com/user-attachments/assets/a1", ImageUpload{Skipped: SkippedType}, bound(x.ID))
		}},
		{"an image's upload", func() (Receipt, error) {
			return s.ImportImage(ctx, testOp("s2"), "AAA-1", "https://github.com/user-attachments/assets/a1", upload, bound(x.ID))
		}},
		{"an image of the expected ticket, its issue another", func() (Receipt, error) {
			return s.ImportImage(ctx, testOp("s3"), "AAA-1", "https://github.com/user-attachments/assets/a1", ImageUpload{Skipped: SkippedType},
				Expect{Bound: true, TicketID: y.ID, Identity: x.ExternalID})
		}},
		{"a link in another project", func() (Receipt, error) {
			if rc, err := s.UnlinkExternal(ctx, testOp("u0"), "CCC-1"); err != nil || rc.Status != StatusDone {
				t.Fatalf("the unlink: %+v %v", rc, err)
			}
			changes = countOf(t, s, "SELECT COUNT(*) FROM changes")
			return s.LinkExternal(ctx, testOp("l1"), LinkArgs{Key: "CCC-1", URL: x.ExternalURL}, ghRead("I_x", 9, "X", "Body"), Expect{Bound: true, TicketID: x.ID, ProjectID: y.ProjectID})
		}},
		{"a key that names none now", func() (Receipt, error) {
			return s.RefreshExternal(ctx, testOp("r3"), "BBB-1", ghRead("I_y", 9, "Y2", "Body"), bound(y.ID))
		}},
		{"a key that named none and names one", func() (Receipt, error) { return s.UnlinkExternal(ctx, testOp("u2"), "AAA-1", bound("")) }},
	} {
		rc, err := c.do()
		if err != nil || rc.Status != StatusFailed || rc.Refusal != RefusalTicketChanged {
			t.Fatalf("%s: %+v %v", c.name, rc, err)
		}
		if n := countOf(t, s, "SELECT COUNT(*) FROM changes"); n != changes {
			t.Fatalf("%s wrote %d rows", c.name, n-changes)
		}
	}
	if n := countOf(t, s, "SELECT COUNT(*) FROM attachments"); n != 0 {
		t.Fatalf("%d attachments", n)
	}
	if err := s.RecordTicketRead(ctx, "AAA-1", x.ExternalID, TicketRead{ReadBy: "t"}, bound(x.ID)); !isRefusal(err, RefusalTicketChanged) {
		t.Fatalf("a read's record: %v", err)
	}
	if err := s.RecordTicketReadError(ctx, "AAA-1", y.ExternalID, "gone", bound(x.ID)); !isRefusal(err, RefusalTicketChanged) {
		t.Fatalf("a failed read's record: %v", err)
	}
	// The ticket expected passes.
	rc, err := s.SetAuthority(ctx, testOp("a2"), AuthorityArgs{Key: "AAA-1", Field: FieldTitle, Owner: OwnerDispatch}, nil, bound(y.ID))
	want(t, rc, err, StatusDone, "")
	// None expected and none named: the write's own not_found.
	rc, err = s.UnlinkExternal(ctx, testOp("u3"), "ZZZ-9", bound(""))
	want(t, rc, err, StatusFailed, RefusalNotFound)
	// The ticket expected, deleted: not_found.
	rc, err = s.DeleteTicket(ctx, testOp("d1"), "AAA-1")
	want(t, rc, err, StatusDone, "")
	rc, err = s.RefreshExternal(ctx, testOp("r4"), "AAA-1", ghRead("I_y", 9, "Y2", "Body"), bound(y.ID))
	want(t, rc, err, StatusFailed, RefusalNotFound)
}

// A judged read's record writes nothing and tells no OnRead listener when
// its judgement says superseded or stale, and answers that verdict, never
// an error; recorded, it writes as RecordTicketReadError does. The
// judgement runs after the guards: a refused guard is the guard's error.
func TestAJudgedReadRecordsOnlyWhatHolds(t *testing.T) {
	ctx := context.Background()
	s, x, _ := expectEnv(t)
	var told atomic.Int32
	s.OnRead(func(ReadNotice) { told.Add(1) })
	for _, v := range []ReadVerdict{ReadSuperseded, ReadStale} {
		got, err := s.JudgedReadError(ctx, "CCC-1", x.ExternalID, "gone", nil, Expect{}, func() ReadVerdict { return v })
		if err != nil || got != v || ticketOf(t, s, "CCC-1").ID != x.ID || told.Load() != 0 {
			t.Fatalf("judged %v: %v %v, told %d", v, got, err, told.Load())
		}
		if n := countOf(t, s, "SELECT COUNT(*) FROM ticket_reads WHERE error != ''"); n != 0 {
			t.Fatalf("judged %v: %d errors kept", v, n)
		}
	}
	judged := false
	if _, err := s.JudgedReadError(ctx, "AAA-1", x.ExternalID, "gone", nil, Expect{Bound: true, TicketID: x.ID}, func() ReadVerdict { judged = true; return ReadRecorded }); !isRefusal(err, RefusalTicketChanged) || judged {
		t.Fatalf("a guard's refusal: %v, judged %v", err, judged)
	}
	got, err := s.JudgedReadError(ctx, "CCC-1", x.ExternalID, "gone", nil, Expect{}, func() ReadVerdict { return ReadRecorded })
	if err != nil || got != ReadRecorded || told.Load() != 1 || countOf(t, s, "SELECT COUNT(*) FROM ticket_reads WHERE error != ''") != 1 {
		t.Fatalf("recorded: %v %v, told %d", got, err, told.Load())
	}
}

// An operation's binding is the ticket its first change row names, by its
// id, after a rekey and after its receipt is pruned (kept false then);
// LinkedSinceByID asks by that id.
func TestAnOperationIsBoundToItsTicket(t *testing.T) {
	ctx := context.Background()
	s, x, _ := expectEnv(t)
	rc, err := s.RefreshExternal(ctx, testOp("r1"), "CCC-1", ghRead("I_x", 9, "X2", "Body"))
	want(t, rc, err, StatusDone, "")
	if id, kept, err := s.OpBinding(ctx, testOp("r1")); err != nil || id != x.ID || !kept {
		t.Fatalf("the binding: %q %v %v", id, kept, err)
	}
	if since, err := s.LinkedSinceByID(ctx, testOp("r1"), x.ID); err != nil || since {
		t.Fatalf("linked since: %v %v", since, err)
	}
	rc, err = s.UnlinkExternal(ctx, testOp("u1"), "CCC-1")
	want(t, rc, err, StatusDone, "")
	if since, err := s.LinkedSinceByID(ctx, testOp("r1"), x.ID); err != nil || !since {
		t.Fatalf("linked since, after an unlink: %v %v", since, err)
	}
	if _, err := s.db.Exec("DELETE FROM ops"); err != nil {
		t.Fatal(err)
	}
	if id, kept, err := s.OpBinding(ctx, testOp("r1")); err != nil || id != x.ID || kept {
		t.Fatalf("the binding once pruned: %q %v %v", id, kept, err)
	}
	if id, kept, err := s.OpBinding(ctx, testOp("never")); err != nil || id != "" || kept {
		t.Fatalf("no operation: %q %v %v", id, kept, err)
	}
}
