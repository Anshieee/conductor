package dispatch

import (
	"context"
	"testing"
)

// Start keeps a ticket to one crew at a time (#1333): a press while another
// launch of the ticket's is starting, or a run of the ticket is at work, is
// refused with that run's id and makes nothing; once it has ended the next is
// made. A launch that is not Start's may put another run on the ticket.
func TestStartKeepsATicketToOneCrew(t *testing.T) {
	s, tid, key := planTicket(t)
	ctx := context.Background()
	plan := simplePlan(t, s, key)
	working := map[string]string{}
	s.SetRunAtWork(func(ticket string) string { return working[ticket] })
	refused := func(op, run string) {
		t.Helper()
		rc, err := s.LaunchWith(ctx, testOp(op), LaunchArgs{Key: key, Plan: plan, Start: true}, nil)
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

	// The plan's own Launch asks for another run beside it, and gets one.
	second := mustLaunch(t, s, "l5", key, plan, "")
	rc, err = s.FailedLaunch(ctx, Op{}, second.ID, "no agent")
	want(t, rc, err, StatusDone, "")

	delete(working, tid)
	refused("l3", first.RunID) // the same press again: the same answer
	rc, err = s.LaunchWith(ctx, testOp("l6"), LaunchArgs{Key: key, Plan: plan, Start: true}, nil)
	want(t, rc, err, StatusDone, "")
	if all, err := s.Launches(ctx, key, 0); err != nil || len(all) != 3 {
		t.Fatalf("launches: %d %v", len(all), err)
	}
}
