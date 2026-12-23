package crew

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rocksolidlabs/conductor/internal/crew/ledger"
)

// A ticket's acceptance criteria are read as lines (#1333): the items of a
// list, each with what continues it, and the paragraphs, in their order.
func TestDoneLines(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want []string
	}{
		"nothing":            {" \n\n", nil},
		"one paragraph":      {"It logs in.", []string{"It logs in."}},
		"paragraphs":         {"# Done\n\nIt logs\nin.\r\n\r\nIt stays.\n\n---\n", []string{"It logs in.", "It stays."}},
		"numbers":            {"1. **Start.** One press.\n2) The plan.\n", []string{"**Start.** One press.", "The plan."}},
		"bullets, boxes":     {"- [ ] one\n* [x] two\n+ three", []string{"one", "two", "three"}},
		"continued, nested":  {"- one\n  goes on\n  - a part\n\n  and more\n- two\nlazily\n\nAn afterword.", []string{"one goes on - a part and more", "two lazily", "An afterword."}},
		"a sentence, a list": {"It is fast.\n- It is small.\n- It is kept.\n\nIt is\nquiet.\n\n1. It ends.", []string{"It is fast.", "It is small.", "It is kept.", "It is quiet.", "It ends."}},
		"a fence":            {"- run\n  ```\n  - not an item\n  ```\n- two", []string{"run ``` - not an item ```", "two"}},
		"indented list":      {"  - one\n  - two", []string{"one", "two"}},
		"not a list":         {"-5 degrees\n\n1.5 seconds", []string{"-5 degrees", "1.5 seconds"}},
	} {
		if got := doneLines(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	long := doneLines("- " + strings.Repeat("é", 2*maxDoneLine))
	if len(long) != 1 || utf8.RuneCountInString(long[0]) != maxDoneLine+1 || !strings.HasSuffix(long[0], "…") {
		t.Errorf("a long line: %q", long)
	}
	var many strings.Builder
	for i := range MaxDoneLines + 5 {
		fmt.Fprintf(&many, "- line %d\n", i+1)
	}
	got := doneLines(many.String())
	if len(got) != MaxDoneLines || got[MaxDoneLines-2] != "line 49" || got[MaxDoneLines-1] != "line 50 (and the 5 lines after it in ticket.md, answered together)" {
		t.Errorf("past the bound: %d, last %q", len(got), got[len(got)-1])
	}
}

// What a review of a ticket's run may submit: an answer for each done
// line, and needs_changes only with something that blocks.
func TestReviewAnswersDoneLines(t *testing.T) {
	lines := []string{"It logs in.", "It stays."}
	both := []LineAnswer{{N: 1, Met: true, How: "logged in"}, {N: 2, Met: true, How: "waited"}}
	failed := []LineAnswer{{N: 1, Met: true, How: "logged in"}, {N: 2, How: "it logged out"}}
	remark := []Finding{{Severity: "major", Message: "a long function"}}
	for name, tc := range map[string]struct {
		lines []string
		r     Result
		bad   string // "" for taken
	}{
		"approved, every line met":    {lines, Result{Verdict: VerdictApproved, DoneLines: both, Findings: remark}, ""},
		"approved, a line not met":    {lines, Result{Verdict: VerdictApproved, DoneLines: failed}, ""},
		"a line that fails":           {lines, Result{Verdict: VerdictNeedsChanges, DoneLines: failed}, ""},
		"a break":                     {lines, Result{Verdict: VerdictNeedsChanges, DoneLines: both, Findings: []Finding{{Severity: "major", Message: "m", Blocks: BlocksBreak}}}, ""},
		"a security hole":             {lines, Result{Verdict: VerdictNeedsChanges, DoneLines: both, Findings: []Finding{{Severity: "major", Message: "m", Blocks: BlocksSecurity}}}, ""},
		"remarks alone":               {lines, Result{Verdict: VerdictNeedsChanges, DoneLines: both, Findings: remark}, "submit approved and keep your remarks as its findings"},
		"no answer":                   {lines, Result{Verdict: VerdictApproved}, "lines 1, 2 have no answer"},
		"one answer missing":          {lines, Result{Verdict: VerdictApproved, DoneLines: both[:1]}, "line 2 has no answer"},
		"a line twice":                {lines, Result{Verdict: VerdictApproved, DoneLines: append(both[:2:2], both[0])}, "line 1 is answered twice"},
		"no such line":                {lines, Result{Verdict: VerdictApproved, DoneLines: append(both[:2:2], LineAnswer{N: 3, How: "x"})}, "there is no line 3"},
		"not how":                     {lines, Result{Verdict: VerdictApproved, DoneLines: []LineAnswer{{N: 1, Met: true, How: " "}, both[1]}}, "how it was tried"},
		"how, too long":               {lines, Result{Verdict: VerdictApproved, DoneLines: []LineAnswer{{N: 1, Met: true, How: strings.Repeat("h", maxLineHow+1)}, both[1]}}, "how it was tried"},
		"approved with a break":       {lines, Result{Verdict: VerdictApproved, DoneLines: both, Findings: []Finding{{Severity: "nit", Message: "m", Blocks: BlocksBreak}}}, "goes with needs_changes"},
		"blocks nothing known":        {lines, Result{Verdict: VerdictNeedsChanges, DoneLines: both, Findings: []Finding{{Severity: "nit", Message: "m", Blocks: "style"}}}, "blocks is break or security"},
		"no ticket, as before":        {nil, Result{Verdict: VerdictNeedsChanges, Findings: remark}, ""},
		"no ticket, no finding":       {nil, Result{Verdict: VerdictNeedsChanges}, "needs at least one finding"},
		"no ticket, a line answered":  {nil, Result{Verdict: VerdictApproved, DoneLines: both}, "no done lines"},
		"no ticket, simply approved":  {nil, Result{Verdict: VerdictApproved}, ""},
		"no ticket, a break approved": {nil, Result{Verdict: VerdictApproved, Findings: []Finding{{Severity: "nit", Message: "m", Blocks: BlocksBreak}}}, ""},
	} {
		err := tc.r.validate(TaskReview, tc.lines)
		if tc.bad == "" && err != nil || tc.bad != "" && (!errors.Is(err, ErrBadResult) || !strings.Contains(err.Error(), tc.bad)) {
			t.Errorf("%s: %v, want %q", name, err, tc.bad)
		}
	}
	if err := (Result{DoneLines: both}).validate(TaskWork, lines); !errors.Is(err, ErrBadResult) {
		t.Errorf("a work task's answers: %v", err)
	}
}

// The review of a run a ticket launched is asked for each done line and
// its answers are kept with the lines' words; a line that fails sends the
// work back with that line as the repair's first finding.
func TestATicketsReviewAnswersEachLine(t *testing.T) {
	dir := newRepo(t)
	base := head(t, dir)
	e, ld := sqlEngine(t)
	c := repoCrew(dir, work("build", "lead"), review("check", "critic", "build"))
	runID := "api-sweep-0000d0d0"
	var p Package
	if err := json.Unmarshal(testPackage(t, runID, base), &p); err != nil {
		t.Fatal(err)
	}
	p.Attachments = nil
	p.Ticket.Acceptance = "1. It logs in.\n2. It stays."
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	launchPlanned(t, e, c, Planned{RunID: runID, Base: base, Digest: packageDigest(raw), Package: raw})

	running := func(task string, n int) TaskState {
		return waitTaskWhere(t, e, runID, task, fmt.Sprintf("attempt %d running", n), func(ts TaskState) bool {
			return ts.Attempt != nil && ts.Attempt.N == n && ts.Attempt.State == ledger.AttemptRunning
		})
	}
	taskMD := func(ts TaskState) string {
		b, err := os.ReadFile(filepath.Join(ts.Attempt.Worktree, taskDir, "task.md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	b := running("build", 1)
	writeFile(t, b.Attempt.Worktree+"/built.txt", "one\n")
	commitAll(t, b.Attempt.Worktree, "build")
	submit(t, e, b.Attempt.SessionID, Result{Summary: "built"})
	rv := running("check", 1)
	md := taskMD(rv)
	for _, want := range []string{"## The ticket's done lines", "1. It logs in.\n2. It stays.\n", "--line \"1:met HOW\""} {
		if !strings.Contains(md, want) {
			t.Errorf("task.md has no %q:\n%s", want, md)
		}
	}
	if work := taskMD(b); strings.Contains(work, "done lines") {
		t.Errorf("a work task is asked for the lines:\n%s", work)
	}
	if _, err := e.SubmitResult(context.Background(), rv.Attempt.SessionID, Result{Verdict: VerdictApproved}); !errors.Is(err, ErrBadResult) {
		t.Fatalf("a review with no answers: %v", err)
	}
	submit(t, e, rv.Attempt.SessionID, Result{Verdict: VerdictNeedsChanges, Summary: "one line",
		DoneLines: []LineAnswer{{N: 2, How: "it logged out after a minute", Text: "mine"}, {N: 1, Met: true, How: "logged in"}},
		Findings:  []Finding{{Severity: "nit", Message: "a name"}}})
	b2 := running("build", 2)
	md = taskMD(b2)
	if want := "- blocker: Done line 2 is not met: It stays. (how it was tried: it logged out after a minute)\n- nit: a name\n"; !strings.Contains(md, want) {
		t.Errorf("the repair's findings have no %q:\n%s", want, md)
	}
	rows, err := ld.Attempts(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range rows {
		if a.TaskID != "check" || a.State != ledger.AttemptSucceeded {
			continue
		}
		want := []LineAnswer{{N: 1, Met: true, How: "logged in", Text: "It logs in."}, {N: 2, How: "it logged out after a minute", Text: "It stays."}}
		if got := decodeResult(a.Result).DoneLines; !reflect.DeepEqual(got, want) {
			t.Errorf("the answers kept: %+v, want %+v", got, want)
		}
		return
	}
	t.Errorf("no review kept: %+v", rows)
}

// The lines go whole into task-more.json only when nothing else is left to
// cut, and task.md still asks for them.
func TestDoneLinesCutToFit(t *testing.T) {
	var lines []DoneLine
	for i := range MaxDoneLines {
		lines = append(lines, DoneLine{N: i + 1, Text: strings.Repeat("\U0001F682", maxDoneLine+1)})
	}
	f := TaskFile{Task: "check", Attempt: 1, MaxAttempts: 3, Member: "critic", Kind: TaskReview, Goal: strings.Repeat("<", maxGoal), Instructions: strings.Repeat("<", maxInstructions), Start: strings.Repeat("b", 40), DoneLines: lines}
	md, _, more, err := fitTaskFile(f)
	if err != nil {
		t.Fatal(err)
	}
	var m TaskMore
	if err := json.Unmarshal(more, &m); err != nil || len(m.DoneLines) != MaxDoneLines {
		t.Fatalf("task-more.json: %v, %d lines", err, len(m.DoneLines))
	}
	if !strings.Contains(string(md), "the 50 done lines") || !strings.Contains(string(md), "--line \"1:met HOW\"") {
		t.Errorf("task.md does not ask for them:\n%s", md[len(md)-2000:])
	}
	// How strictly a line is read is said beside them (#1342).
	if !strings.Contains(string(md), "A line that holds in ordinary use is met") {
		t.Errorf("task.md does not say how a line is judged:\n%s", md[len(md)-2000:])
	}
}
