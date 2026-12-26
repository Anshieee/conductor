package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/dispatch"
)

// Approve and start (#1358): one request approves a builder-and-checker
// plan and starts its run, and a plan approved with no run stays in the
// decision inbox until it has one.

// startPlan sends a start of the revision and fails t unless it answers the
// status and code.
func (p *planTest) startPlan(t *testing.T, id, op string, status int, code string) map[string]any {
	t.Helper()
	return p.expect(t, "POST", "/api/dispatch/plans/"+id+"/start", map[string]any{"opId": op}, status, code)
}

// One request approves the proposed revision and starts its run; the same
// operation again answers the same launch, and another is refused for the
// crew the ticket has.
func TestStartPlanApprovesAndLaunchesInOneAct(t *testing.T) {
	p := newPlanTest(t, nil, made("one", "Acme"), made("two", "Other"))
	t.Cleanup(func() { stopEveryRun(p.srv) })
	id := p.ready(t, map[string]any{}, nil)["id"].(string)
	it := p.itemOf(t, planRef(1))
	start := actionOf(t, it, "start")
	if !slices.Equal(actionNames(it), []string{"start", "withdraw"}) || start.Label != "Approve and start" || start.Route != "POST /api/dispatch/plans/"+id+"/start" ||
		start.TicketRev == 0 || strings.Contains(start.Scope, "separate step") {
		t.Fatalf("the item's actions: %+v", it.Actions)
	}
	if c := it.Plan; c == nil || c.Ticket != "CND-1" || c.Done != "It does not." || c.Builder != "one" || c.Checker != "two" || c.Yolo {
		t.Fatalf("the item's card: %+v", it.Plan)
	}
	out := p.startPlan(t, id, "go-1", http.StatusCreated, "")
	launch, run := entityOf(t, out, "launch"), entityOf(t, out, "run")
	if launch["state"] != dispatch.LaunchStarted || launch["planId"] != id || run["id"] != launch["runId"] {
		t.Fatalf("the start: %v", out)
	}
	if got := p.plansOf(t, "CND-1")[id]["state"]; got != dispatch.PlanApproved {
		t.Fatalf("the revision is %v", got)
	}
	again := p.startPlan(t, id, "go-1", http.StatusOK, "")
	if entityOf(t, again, "launch")["id"] != launch["id"] {
		t.Fatalf("the same operation again: %v", again)
	}
	p.startPlan(t, id, "go-2", http.StatusConflict, dispatch.RefusalCrewAtWork)
	if page, _ := p.inboxList(t, ""); page.Total != 0 {
		t.Fatalf("a plan with its run: %+v", page)
	}
}

// A run that cannot start leaves the revision approved and in the inbox,
// with why and a Start; started then, it leaves.
func TestStartPlanThatCannotLaunchStaysInTheInbox(t *testing.T) {
	p := newPlanTest(t, nil, made("one", "Acme"), made("two", "Other"))
	t.Cleanup(func() { stopEveryRun(p.srv) })
	id := p.ready(t, map[string]any{}, nil)["id"].(string)
	p.srv.launches.setSeams(func(g *launchGate) { g.closed = true })
	out := p.startPlan(t, id, "no-1", http.StatusConflict, "launch_failed")
	why := out["error"].(map[string]any)["message"].(string)
	if !strings.Contains(why, "shutting down") {
		t.Fatalf("why: %v", out)
	}
	page, _ := p.inboxList(t, "")
	if page.Total != 1 || !listed(page, planRef(1)) || !slices.Equal(page.Items[0].Actions, []string{"Start", "Withdraw"}) {
		t.Fatalf("approved with no run: %+v", page)
	}
	it := p.itemOf(t, planRef(1))
	if start := actionOf(t, it, "start"); start.Label != "Start" || !strings.Contains(it.Now, why) || it.Plan == nil || !it.Plan.Approved {
		t.Fatalf("its item: %+v", it)
	}
	p.srv.launches.setSeams(func(g *launchGate) { g.closed = false })
	p.startPlan(t, id, "no-2", http.StatusCreated, "")
	if page, _ := p.inboxList(t, ""); page.Total != 0 {
		t.Fatalf("started: %+v", page)
	}
	if it := p.itemOf(t, planRef(1)); len(it.Actions) != 0 {
		t.Fatalf("started, read: %+v", it.Actions)
	}
}

// A plan approved alone, with no run yet, is in the inbox with a Start; one
// of another crew's shape is not, and is not started by this route.
func TestApprovedPairWithNoRunNeedsYou(t *testing.T) {
	p := newPlanTest(t, nil, made("one", "Acme"), made("two", "Other"))
	id := p.ready(t, map[string]any{}, nil)["id"].(string)
	p.expect(t, "POST", "/api/dispatch/plans/"+id+"/approve", map[string]any{"opId": opID()}, http.StatusOK, "")
	page, _ := p.inboxList(t, "")
	if page.Total != 1 || !listed(page, planRef(1)) {
		t.Fatalf("approved, not started: %+v", page)
	}
	if it := p.itemOf(t, planRef(1)); !slices.Equal(actionNames(it), []string{"start", "withdraw"}) || !strings.Contains(it.Brief, "approved and not started") {
		t.Fatalf("its item: %+v", it)
	}
	p.expect(t, "POST", "/api/dispatch/plans/"+id+"/withdraw", map[string]any{"opId": opID()}, http.StatusOK, "")
	team := p.proposed(t, p.saveCrew(t, teamCrew("Team", "cat")).ID, nil)
	if it := p.itemOf(t, planRef(2)); !slices.Equal(actionNames(it), []string{"approve", "withdraw"}) || it.Plan != nil {
		t.Fatalf("another shape's item: %+v", it)
	}
	p.startPlan(t, team, opID(), http.StatusConflict, dispatch.RefusalInvalid)
	if got := p.plansOf(t, "CND-1")[team]["state"]; got != dispatch.PlanProposed {
		t.Fatalf("the refused start approved it: %v", got)
	}
	p.expect(t, "POST", "/api/dispatch/plans/0123456789abcdef/start", map[string]any{"opId": opID()}, http.StatusNotFound, "not_found")
}

// Approved again after its run, for a ticket edited since, a revision whose
// new start fails is in the inbox with why and a Start: the run of the
// approval before does not hide it. Started then, it leaves. A revision
// superseded is approved and started by the one act too.
func TestStartPlanApprovedAgainStaysInTheInboxUntilItsOwnRun(t *testing.T) {
	p := newPlanTest(t, nil, made("one", "Acme"), made("two", "Other"))
	t.Cleanup(func() { stopEveryRun(p.srv) })
	id := p.ready(t, map[string]any{}, nil)["id"].(string)
	p.startPlan(t, id, "first-1", http.StatusCreated, "")
	stopEveryRun(p.srv)
	p.editTicket(t, map[string]any{"acceptance": "It never does."})
	if it := p.itemOf(t, planRef(1)); actionOf(t, it, "start").Label != "Approve and start" {
		t.Fatalf("edited since its approval: %+v", it.Actions)
	}
	p.srv.launches.setSeams(func(g *launchGate) { g.closed = true })
	out := p.startPlan(t, id, "again-1", http.StatusConflict, "launch_failed")
	why := out["error"].(map[string]any)["message"].(string)
	page, _ := p.inboxList(t, "")
	if page.Total != 1 || !listed(page, planRef(1)) || !slices.Equal(page.Items[0].Actions, []string{"Start", "Withdraw"}) {
		t.Fatalf("approved again with no run of its own: %+v", page)
	}
	if it := p.itemOf(t, planRef(1)); actionOf(t, it, "start").Label != "Start" || !strings.Contains(it.Now, why) {
		t.Fatalf("its item: %+v", it)
	}
	p.srv.launches.setSeams(func(g *launchGate) { g.closed = false })
	p.startPlan(t, id, "again-2", http.StatusCreated, "")
	if page, _ := p.inboxList(t, ""); page.Total != 0 {
		t.Fatalf("started: %+v", page)
	}
	stopEveryRun(p.srv)

	// Another revision approved supersedes it; the one act approves it again
	// and starts it.
	other := p.ready(t, map[string]any{}, nil)["id"].(string)
	p.expect(t, "POST", "/api/dispatch/plans/"+other+"/approve", map[string]any{"opId": opID()}, http.StatusOK, "")
	if got := p.plansOf(t, "CND-1")[id]["state"]; got != dispatch.PlanSuperseded {
		t.Fatalf("the first revision is %v", got)
	}
	p.startPlan(t, id, "back-1", http.StatusCreated, "")
	if plans := p.plansOf(t, "CND-1"); plans[id]["state"] != dispatch.PlanApproved || plans[other]["state"] != dispatch.PlanSuperseded {
		t.Fatalf("after the start: %v, %v", plans[id]["state"], plans[other]["state"])
	}
}
