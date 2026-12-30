package session

import (
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rocksolidlabs/conductor/internal/catalog"
)

// A crew's short line (Submission.Row, #1302) on the screens of the three
// agents that take one, as each drew them in a terminal of 80 by 24 on
// 2026-12-22: Claude Code 2.1.355, Codex 0.179.0, Antigravity 1.6.2.

const rowLineText = "Handoff from lead: read .conductor/2fc67656/3.md"

// emptyBoxes are what each agent shows in its empty box.
var emptyBoxes = map[string]string{"codex": "Ask Codex to do anything", "agy": "Auto mode: edits & safe commands auto-approved (shift+tab to cycle)"}

// rowScreen is an agent's screen with its turn over, what it was told and
// said above its prompt, and row in its prompt's box ("" draws the box as it
// shows it empty).
func rowScreen(agent, row string) string {
	switch agent {
	case "claude":
		return screenRows("❯ Read .conductor/2fc67656/brief-builder.md", "", "● READY", "", "✻ Crunched for 1s · done 8:03 AM", "", rule80, "❯ "+row, rule80, "  ⏵⏵ bypass permissions on (shift+tab to cycle)")
	case "codex":
		// The footer names a key only while the box is empty.
		footer := "                                                      ⚠ 5 warnings · f2 to view"
		if row == "" {
			row, footer = emptyBoxes[agent], "  ← for agents · ? for shortcuts                      ⚠ 5 warnings · f2 to view"
		}
		return screenRows("› Read .conductor/2fc67656/brief-builder.md", "", "", "• READY", "", "  Worked for 3s • 08:02", "", rule80, "› "+row, rule80, "  GPT-6.3-Astra low · /tmp/c2 · master · No changes · Context 0%", "  used · 0 in · 0 out", footer)
	}
	footer := "                                                     auto · Gemini Carbon · high"
	if row == "" {
		row, footer = emptyBoxes[agent], "? for shortcuts"+footer[15:]
	}
	return screenRows(strings.Repeat("─", 60), "> Read .conductor/2fc67656/brief-builder.md", "", "  READY", "", rule80, "> "+row, rule80, footer)
}

// rowQuestion is a permission question of the agent's, its box gone while it
// shows and an Enter its Yes.
func rowQuestion(agent string) string {
	switch agent {
	case "claude":
		return screenRows(rule80, " Bash command", "", "   ls", "", " Do you want to proceed?", " ❯ 1. Yes", "   2. No", "", " Esc to cancel · Tab to amend")
	case "codex":
		return strings.ReplaceAll(codexApproval, "\r\n", "\n")
	}
	return screenRows("Command", rule80, "", "Requesting permission for:", "   date", "", "Run this command?", "> 1. Yes, run command", "  2. No, cancel", "", "  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command")
}

// dialogAbove is the agent's screen with choiceAboveTheBox's dialog drawn right
// above its prompt's box, the box intact and row in it: no question the
// catalog knows, and an Enter picks the choice it highlights.
func dialogAbove(agent, mark, row string) string {
	dialog, _, _ := strings.Cut(strings.ReplaceAll(choiceAboveTheBox, "\r\n", "\n"), "\n"+rule80+"\n❯ ")
	screen := rowScreen(agent, row)
	return strings.ReplaceAll(dialog, "❯", mark) + "\n" + screen[strings.Index(screen, rule80):]
}

// TestThePromptsRowIsReadOnTheAgentsScreens: what stands after the mark on the
// last row that begins with it, its spaces aside, and whether that row is a
// box's: the prompt's, not the agent's history of the same words above it;
// over a question, the choice it highlights, never boxed.
func TestThePromptsRowIsReadOnTheAgentsScreens(t *testing.T) {
	line := squeezed(rowLineText)
	marks := map[string]string{"claude": "❯", "codex": "›", "agy": ">"}
	for agent, mark := range marks {
		for name, tc := range map[string]struct {
			screen string
			text   string
			ruled  bool
		}{
			"the line alone":          {rowScreen(agent, rowLineText), line, true},
			"a person's word before":  {rowScreen(agent, "fix "+rowLineText), "fix" + line, true},
			"a person's word after":   {rowScreen(agent, rowLineText+" fix"), line + "fix", true},
			"a person's row under it": {rowScreen(agent, rowLineText+"\n  fix"), line + "fix", true},
			"wrapped, 44 columns":     {rowScreen(agent, "Handoff from lead: read .conductor/\n  2fc67656/3.md"), line, true},
			"a person's, a row blank": {rowScreen(agent, rowLineText+"\n\n  fix"), line + "fix", true},
			"a dialog above it":       {dialogAbove(agent, mark, rowLineText), line, true},
			"its history alone":       {rowScreen(agent, "") + "", squeezed(emptyBoxes[agent]), true},
			"a question":              {rowQuestion(agent), map[string]string{"claude": "1.Yes2.No", "codex": "1.Yes,proceed(y)2.Yes,anddon'taskagain(p)3.No,andtellCodexwhattododifferently(esc)", "agy": "1.Yes,runcommand2.No,cancel"}[agent], false},
		} {
			b, ok := promptRow(tc.screen, mark, nil)
			if choice := name == "a question" || name == "a dialog above it"; !ok || squeezed(b.text) != tc.text || b.ruled != tc.ruled || b.choice != choice {
				t.Errorf("%s, %s: %+v (found %v), want %q boxed %v, a choice beside it %v", agent, name, b, ok, tc.text, tc.ruled, choice)
			}
		}
	}
	// Codex's composer painted, where it draws no rules: the line reads the
	// same, its rows ended by the blank one over its footer, and so do a
	// person's words under a blank row of theirs.
	for words, want := range map[string]string{"": line, "\n\n  fix": line + "fix"} {
		b, ok := promptRow(screenRows("• READY", "", "› Handoff from lead: read .conductor/", "  2fc67656/3.md"+words, "", "  GPT-6.3-Astra low · /tmp/c2"), "›", nil)
		if !ok || squeezed(b.text) != want || b.ruled || b.choice {
			t.Errorf("Codex's painted composer: %+v (found %v), want %q", b, ok, want)
		}
	}
	if b, ok := promptRow("  You are not signed in.", "❯", nil); ok {
		t.Errorf("a prompt's row found on a screen with no mark: %+v", b)
	}
}

// rowAgent is an agent behind a session, drawn as its captured screens are:
// it shows what is typed in its box, takes a box that holds something at an
// Enter, and while it asks a question takes every key as the question's.
type rowAgent struct {
	t     *testing.T
	agent string
	s     *Local
	p     *fakeProc

	mu       sync.Mutex
	box      string
	asks     bool
	took     []string // the boxes entered
	answered string   // the keys a question took
	drops    int      // Enters it is still to drop
	still    bool     // draws nothing for now
	beside   bool     // the question is a dialog above its box (dialogAbove)
	typed    func()   // runs once text has come into the box, before it is drawn
}

func newRowAgent(t *testing.T, agent string, opts Options) *rowAgent {
	t.Helper()
	built, ok := catalog.Default().Get(agent)
	if !ok || built.Prompt == nil {
		t.Fatalf("the built-in %s has no prompt recipe", agent)
	}
	switch agent {
	case "claude":
		opts.PromptShape, opts.Questions = builtInShape(t, agent), claudeQuestions(t)
	case "codex":
		opts.PromptShape, opts.Questions = builtInShape(t, agent), approvalQuestions()
	}
	opts.PromptMark, opts.PromptEmpty = built.Prompt.Mark, built.Prompt.Empty
	a := &rowAgent{t: t, agent: agent}
	a.s, a.p = newLocalWith(t, quiet(opts))
	a.p.onBytes = a.keys
	a.draw()
	waitFor(10*time.Second, func() bool { _, at, _ := a.s.rowNow(); return at })
	return a
}

// keys is what the agent does with b, written to it.
func (a *rowAgent) keys(b []byte) {
	a.mu.Lock()
	switch {
	case a.asks:
		a.answered += string(b)
	case string(b) == "\r" && a.drops > 0:
		a.drops--
	case string(b) == "\r":
		if a.box != "" {
			a.took = append(a.took, a.box)
		}
		a.box = ""
	case string(b) == "\x15":
		a.box = ""
	case string(b) == "\x7f":
		_, n := utf8.DecodeLastRuneInString(a.box)
		a.box = a.box[:len(a.box)-n]
	case !strings.HasPrefix(string(b), "\x1b"):
		a.box += string(b)
	}
	typed := a.typed
	a.typed = nil
	a.mu.Unlock()
	if typed != nil {
		typed()
	}
	a.draw()
}

// draw draws the agent's screen as one frame.
func (a *rowAgent) draw() {
	a.mu.Lock()
	screen, still := rowScreen(a.agent, a.box), a.still
	switch {
	case a.asks && a.beside:
		screen = dialogAbove(a.agent, a.s.opts.PromptMark, a.box)
	case a.asks:
		screen = rowQuestion(a.agent)
	}
	a.mu.Unlock()
	if still {
		return
	}
	a.p.outW.Write([]byte("\x1b[?2026h\x1b[2J\x1b[H" + strings.ReplaceAll(screen, "\n", "\r\n") + "\x1b[?2026l"))
}

// ask shows the agent's question, or takes it away, and waits until the
// session knows it: it asks what an agent whose questions the catalog has
// asks, once the screen is quiet.
func (a *rowAgent) ask(on bool) {
	a.t.Helper()
	a.mu.Lock()
	a.asks = on
	a.mu.Unlock()
	a.draw()
	a.asked(on)
}

func (a *rowAgent) asked(on bool) {
	a.t.Helper()
	if !waitFor(10*time.Second, func() bool {
		text, _, _ := a.s.rowNow()
		return strings.HasPrefix(text, "1.") == on && (a.agent == "agy" || (a.s.AgentAttention().State == AttentionNeedsInput) == on)
	}) {
		a.t.Fatalf("the question never came or never went (%v): %+v", on, a.s.AgentAttention())
	}
}

// types is a person typing keys into the agent's terminal, which draws its
// box once it has them. It returns once the session has fed that drawing to
// its screen: the one made while a key was still being written says nothing
// of the key (inputBox.remark), so the box counts as undrawn until then.
func (a *rowAgent) types(sub *Subscription, keys ...string) {
	a.t.Helper()
	for _, k := range keys {
		if err := a.s.Input(sub, []byte(k)); err != nil {
			a.t.Error(err)
		}
	}
	untilIdle(a.t, a.s)
	a.draw()
	a.mu.Lock()
	still := a.still
	a.mu.Unlock()
	if !still && !waitFor(10*time.Second, func() bool { return !a.s.keyUndrawn() }) {
		a.t.Fatal("the box was never drawn after the keys")
	}
}

// send submits the line once and wants it entered or not, and err.
func (a *rowAgent) send(entered bool, err error, what string) SubmitResult {
	a.t.Helper()
	res, got := a.s.Submit(a.t.Context(), Submission{Text: rowLineText, ByName: "crew", UnlessWaiting: true, Row: true})
	if res.Entered != entered || !errors.Is(got, err) || (err == nil) != (got == nil) {
		a.t.Fatalf("%s: %+v %v, want entered %v and %v; the screen: %q", what, res, got, entered, err, a.s.ScreenLines(24))
	}
	if a.s.TurnHeld() {
		a.t.Fatalf("%s: the session's turn is held for a person", what)
	}
	return res
}

// wants is what the agent has taken and what its question was answered with.
func (a *rowAgent) wants(answered string, took ...string) {
	a.t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.Join(a.took, "|") != strings.Join(took, "|") || a.answered != answered {
		a.t.Fatalf("the agent took %q and its question %q, want %q and %q", a.took, a.answered, took, answered)
	}
}

// rowAgents are the agents a crew's short line is entered for.
func rowAgents(t *testing.T, f func(t *testing.T, agent string)) {
	for _, agent := range []string{"claude", "codex", "agy"} {
		t.Run(agent, func(t *testing.T) { f(t, agent) })
	}
}

// TestALineIsEnteredWhereItsRowShowsItAlone: an agent whose turn is over takes
// the line, each once, with no key of a person's: Codex among them, whose
// footer names no key while its box holds a line.
func TestALineIsEnteredWhereItsRowShowsItAlone(t *testing.T) {
	rowAgents(t, func(t *testing.T, agent string) {
		a := newRowAgent(t, agent, Options{})
		a.send(true, nil, "the first")
		a.send(true, nil, "the second")
		a.wants("", rowLineText, rowLineText)
	})
}

// TestALineWaitsWhileItsAgentAsks: over a question nothing is typed; one that
// comes as the line is typed keeps its Enter out, and nothing of it answers
// the question. Once it is gone the line, standing in the box, is entered and
// not typed again.
func TestALineWaitsWhileItsAgentAsks(t *testing.T) {
	rowAgents(t, func(t *testing.T, agent string) {
		a := newRowAgent(t, agent, Options{})
		a.ask(true)
		if res := a.send(false, nil, "over a question"); res.Typed {
			t.Fatalf("typed over a question: %+v", res)
		}
		a.wants("")
		a.ask(false)
		a.mu.Lock()
		a.typed = func() {
			a.draw()
			a.mu.Lock()
			a.asks = true
			a.mu.Unlock()
		}
		a.mu.Unlock()
		if res := a.send(false, nil, "a question as it is typed"); !res.Typed {
			t.Fatalf("not typed: %+v", res)
		}
		a.asked(true)
		a.wants("")
		a.ask(false)
		a.send(true, nil, "once the question is gone")
		a.wants("", rowLineText)
	})
}

// TestADialogBesideThePromptTakesNoEnter: a dialog drawn above the prompt's
// box as the line is typed, the line standing alone in the box, is not
// answered by its Enter; nor is anything typed while it shows.
func TestADialogBesideThePromptTakesNoEnter(t *testing.T) {
	rowAgents(t, func(t *testing.T, agent string) {
		a := newRowAgent(t, agent, Options{})
		dialog := func(on bool) {
			a.mu.Lock()
			a.asks, a.beside = on, on
			a.mu.Unlock()
		}
		a.mu.Lock()
		a.typed = func() { dialog(true) }
		a.mu.Unlock()
		if res := a.send(false, nil, "a dialog as it is typed"); !res.Typed {
			t.Fatalf("not typed: %+v", res)
		}
		if res, _ := a.s.Submit(t.Context(), Submission{Text: "another line", ByName: "crew", UnlessWaiting: true, Row: true}); res.Typed {
			t.Fatalf("typed beside a dialog: %+v", res)
		}
		a.wants("")
		dialog(false)
		a.draw()
		if !waitFor(10*time.Second, func() bool { return a.s.rowShows(rowLineText) }) {
			t.Fatal("the dialog never went")
		}
		a.send(true, nil, "once the dialog is gone")
		a.wants("", rowLineText)
	})
}

// TestADeletedDraftHoldsNoLine: a person types a word, moves about in it and
// deletes it: the box is empty, which Codex and Antigravity say under it and
// Claude Code shows, and the line goes. Before that it waits.
func TestADeletedDraftHoldsNoLine(t *testing.T) {
	rowAgents(t, func(t *testing.T, agent string) {
		a := newRowAgent(t, agent, Options{})
		sub := controller(t, a.s, "ann")
		a.types(sub, "pear", "\x1b[D", "\x1b[C", "\x7f")
		if res, _ := a.s.Submit(t.Context(), Submission{Text: rowLineText, ByName: "crew", UnlessWaiting: true, Row: true}); res.Typed {
			t.Fatalf("typed after what is left of the word: %+v", res)
		}
		a.types(sub, "\x7f", "\x7f", "\x7f")
		if !waitFor(10*time.Second, func() bool { text, at, _ := a.s.rowNow(); return at && text == squeezed(emptyBoxes[agent]) }) {
			t.Fatal("the word never left the box")
		}
		a.send(true, nil, "once the word is deleted")
		a.wants("", rowLineText)
	})
}

// TestALineWaitsBehindAPersonsTyping: while a person's words stand in the box
// nothing is typed after them, and once they are sent, edited or not, the line
// goes. Words typed beside the line as it goes in, before it or under a blank
// row, keep its Enter out until the person takes them back.
func TestALineWaitsBehindAPersonsTyping(t *testing.T) {
	rowAgents(t, func(t *testing.T, agent string) {
		a := newRowAgent(t, agent, Options{})
		sub := controller(t, a.s, "ann")
		for _, words := range [][]string{{"fix the bug"}, {"fix the bgu", "\x1b[D"}} {
			a.mu.Lock()
			a.took = nil
			a.mu.Unlock()
			a.types(sub, words...)
			for range 2 {
				// Codex's box holding text is no prompt by its shape, so
				// its line is refused before the box is asked.
				if res, _ := a.s.Submit(t.Context(), Submission{Text: rowLineText, ByName: "crew", UnlessWaiting: true, Row: true}); res.Typed {
					t.Fatalf("typed after a person's words: %+v", res)
				}
			}
			a.wants("")
			a.types(sub, "\r")
			if !waitFor(10*time.Second, func() bool { text, at, _ := a.s.rowNow(); return at && !strings.Contains(text, "fix") }) {
				t.Fatal("the person's words never left the box")
			}
			a.s.SetAttention(AttentionWorking, "", SourceAPI)
			a.s.SetAttention(AttentionDone, "fixed", SourceAPI)
			a.send(true, nil, "once they are sent")
			a.wants("", words[0], rowLineText)
		}

		for _, beside := range []string{"ok " + rowLineText, rowLineText + "\n\n  and fix"} {
			a.mu.Lock()
			a.took = nil
			a.typed = func() {
				a.mu.Lock()
				a.box = beside
				a.mu.Unlock()
			}
			a.mu.Unlock()
			if res := a.send(false, nil, "words beside it"); !res.Typed {
				t.Fatalf("not typed: %+v", res)
			}
			a.wants("")
			a.mu.Lock()
			a.box = rowLineText
			a.mu.Unlock()
			a.draw()
			if !waitFor(10*time.Second, func() bool { return a.s.rowShows(rowLineText) }) {
				t.Fatal("the line never stood alone")
			}
			a.send(true, nil, "once the words are gone")
			a.wants("", rowLineText)
		}
	})
}

// TestAKeyNotDrawnYetKeepsTheEnterOut: a person's key that goes in behind the
// line is not sent with it, though the row shows the line alone until the
// agent has drawn the key, whatever the window does and however long it takes.
// Once the person has cleared the box the line goes.
func TestAKeyNotDrawnYetKeepsTheEnterOut(t *testing.T) {
	rowAgents(t, func(t *testing.T, agent string) {
		a := newRowAgent(t, agent, Options{})
		sub := controller(t, a.s, "ann")
		still := func(on bool) {
			a.mu.Lock()
			a.still = on
			a.mu.Unlock()
		}
		behind := func() {
			a.s.beforeEnter.Store(nil)
			still(true)
			a.types(sub, "x")
		}
		a.s.beforeEnter.Store(&behind)
		if res := a.send(false, nil, "a key not drawn"); !res.Typed || !a.s.rowShows(rowLineText) {
			t.Fatalf("not typed, or the key is drawn: %+v", res)
		}
		a.wants("")
		// A window made larger draws nothing of the key, and neither does time.
		if err := a.s.Resize(sub, 100, 30); err != nil {
			t.Fatal(err)
		}
		a.s.box.mu.Lock()
		a.s.box.keyAt = time.Now().Add(-time.Hour)
		a.s.box.mu.Unlock()
		a.send(false, nil, "the window made larger")
		a.wants("")
		still(false)
		a.draw()
		if !waitFor(10*time.Second, func() bool { return !a.s.rowShows(rowLineText) }) {
			t.Fatal("the key never showed")
		}
		// Codex's box holding text is no prompt by its shape: refused before
		// the box is asked.
		if res, _ := a.s.Submit(t.Context(), Submission{Text: rowLineText, ByName: "crew", UnlessWaiting: true, Row: true}); res.Typed || res.Entered {
			t.Fatalf("beside the key: %+v", res)
		}
		a.wants("")
		a.types(sub, "\x15")
		if !waitFor(10*time.Second, func() bool { text, at, _ := a.s.rowNow(); return at && !strings.Contains(text, "Handoff") }) {
			t.Fatal("the box was never cleared")
		}
		a.send(true, nil, "once the box is clear")
		a.wants("", rowLineText)
	})
}

// TestALineStandingIsNotTypedTwice: beside words that came into the box by no
// key the session wrote (the agent put them back itself), the line is typed
// once, however often it is looked at.
func TestALineStandingIsNotTypedTwice(t *testing.T) {
	a := newRowAgent(t, "agy", Options{})
	a.mu.Lock()
	a.box = "fix "
	a.mu.Unlock()
	a.draw()
	if !waitFor(10*time.Second, func() bool { text, _, _ := a.s.rowNow(); return text == "fix" }) {
		t.Fatal("the person's words never showed")
	}
	a.send(false, nil, "beside a person's words")
	for range 3 {
		a.send(false, ErrBoxHoldsText, "looked at again")
	}
	if text, _, _ := a.s.rowNow(); text != "fix"+squeezed(rowLineText) {
		t.Fatalf("the box: %q", text)
	}
	a.wants("")
}

// TestALineItsAgentDidNotTakeIsEnteredAgain: an Enter the agent dropped leaves
// the line in its row, which is said after ConfirmWait, and the next look
// presses Enter alone.
func TestALineItsAgentDidNotTakeIsEnteredAgain(t *testing.T) {
	a := newRowAgent(t, "claude", Options{ConfirmWait: 50 * time.Millisecond})
	a.mu.Lock()
	a.drops = 1
	a.mu.Unlock()
	if res := a.send(false, nil, "dropped"); !res.Typed {
		t.Fatalf("not typed: %+v", res)
	}
	a.wants("")
	a.send(true, nil, "again")
	a.wants("", rowLineText)
}

// TestALineReachesAnAgentPastItsStartup: the startup questions' watch, in which
// any numbered row may be a question's choice, ends at an Enter of Conductor's.
// An agent launched with its prompt gets none, and neither does one whose
// first prompt a person entered in its terminal: the first word of the given
// prompt's turn ends the watch, for people's lines too; the other's ends as a
// crew's line comes. The agent's own numbered answer then keeps none out.
func TestALineReachesAnAgentPastItsStartup(t *testing.T) {
	for _, given := range []string{"Read the brief", ""} {
		a := newRowAgent(t, "claude", Options{GivenPrompt: given, TrustPattern: regexp.MustCompile(`Trust\s*this\s*folder\?`)})
		a.p.outW.Write([]byte("\x1b[?2026h\x1b[2J\x1b[H" + strings.ReplaceAll(strings.Replace(rowScreen("claude", ""), "● READY", "● 1. Read it\n  2. Did it", 1), "\n", "\r\n") + "\x1b[?2026l"))
		if !waitFor(10*time.Second, func() bool { frame, _, _, _, _ := a.s.shot.Frame(); return strings.Contains(frame, "2. Did it") }) {
			t.Fatal("the numbered answer never showed")
		}
		if res := a.send(false, nil, "before any turn"); res.Typed {
			t.Fatalf("typed: %+v", res)
		}
		if err := a.s.TrySetAttentionFull(AttentionWorking, "", SourceAPI, "", nil); err != nil {
			t.Fatal(err)
		}
		if a.s.trust.Watching() != (given == "") {
			t.Fatalf("the startup watch goes on: %v, given %q", a.s.trust.Watching(), given)
		}
		a.send(true, nil, "once a turn began")
		a.wants("", rowLineText)
	}
}
