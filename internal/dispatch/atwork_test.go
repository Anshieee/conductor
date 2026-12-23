package dispatch

import (
	"context"
	"testing"
)

// A ticket has one crew at a time (#1333): a launch while another of the
// ticket's is starting, or a run of the ticket is at work, is refused with
// that run's id and makes nothing; once it has ended the next is made.
func TestATicketHasOneCrewAtATime(t *testing.T) {
	s, tid, key := planTicket(t)
	ctx := context.Background()
	plan := simplePlan(t, s, key)
	working := map[string]string{}
	s.SetRunAtWork(func(ticket string) string { return working[ticket] })
	refused := func(op, run string) {
		t.Helper()
		rc, err := s.Launch(ctx, testOp(op), key, plan, "")
		want(t, rc, err, StatusFailed, RefusalCrewAtWork)
		if rc.Key != run {
			t.Fatalf("%s names the run %q, want %q", op, rc.Key, run)
		}
	}

	first := mustLaunch(t, s, "l1", key, plan, "")
	refused("l2", first.RunID) // starting
	rc, err := s.StartedLaunch(ctx, Op{}, first.ID, nil)
	want(t, rc, err, StatusDone, "")
	working[tid] = first.RunID
	refused("l3", first.RunID) // running
	working[tid] = "crew-c0117111"
	refused("l4", "crew-c0117111") // continued: another run of the ticket

	// Another ticket's crew is its own.
	_, other := makeTicket(t, s, NewTicket{Project: "CND", Title: "Another"})
	mustLaunch(t, s, "o1", other, simplePlan(t, s, other), "")

	delete(working, tid)
	refused("l3", first.RunID) // the same press again: the same answer
	second := mustLaunch(t, s, "l5", key, plan, "")
	rc, err = s.FailedLaunch(ctx, Op{}, second.ID, "no agent")
	want(t, rc, err, StatusDone, "")
	mustLaunch(t, s, "l6", key, plan, "")
	if all, err := s.Launches(ctx, key, 0); err != nil || len(all) != 3 {
		t.Fatalf("launches: %d %v", len(all), err)
	}
}
