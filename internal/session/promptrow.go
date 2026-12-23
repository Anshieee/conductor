package session

import (
	"context"
	"slices"
	"strings"
	"time"
)

// A crew's short line (Submission.Row, #1302): who wrote a member and where
// to read it, never the message itself, short enough for one row of the
// agent's prompt at 80 columns. Its text is typed where any line's is, and
// never into a box that holds what a person typed. Its Enter has one rule:
// the agent's own prompt (Options.PromptMark), read to its closing rule or
// its footer, holds exactly that line and nothing else, no dialog's choice
// beside it. A person's typing makes the prompt differ, once it is drawn
// (keyUndrawn). Anywhere else the line is left as it stands, the session's
// turn given back; whoever sent it submits it again a little later, and
// nothing is typed then while the prompt holds it, nor ever again once its
// Enter was written (Submission.Pressed).

// rowWait bounds how long a Row line's Enter waits for its agent to draw the
// line: past it the line is taken for one its agent never got (a dialog drawn
// as it was typed takes a paste and drops it).
const rowWait = 10 * time.Second

// promptBox is the agent's prompt as a frame shows it.
type promptBox struct {
	text   string // what its input region holds after the mark (regionAt)
	ruled  bool   // it stands between two rules, as no choice of a dialog's does
	choice bool   // a dialog's choice shows beside it (choiceBeside)
}

// promptRow reads frame, a screen's rows, for the last row that begins with
// mark: the agent's prompt, or the choice a dialog highlights. What it holds is
// read to its closing rule or its footer, blank rows within it too. own is
// choiceBeside's. ok is false where no row has the mark.
func promptRow(frame, mark string, own func(row string) bool) (b promptBox, ok bool) {
	text := plainSpaces(frame)
	rows := strings.Split(text, "\n")
	rule := func(row string) bool { return strings.HasPrefix(strings.TrimSpace(row), "───") }
	for i := len(rows) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(rows[i]), mark) {
			return promptBox{
				text:   regionAt(text, i),
				ruled:  i > 0 && rule(rows[i-1]) && slices.ContainsFunc(rows[i+1:], rule),
				choice: choiceBeside(strings.Join(rows[:i], "\n"), strings.Join(rows[i:], "\n"), own),
			}, true
		}
	}
	return promptBox{}, false
}

// squeezed is text without its spaces, so that a line reads the same wrapped.
func squeezed(text string) string { return strings.Join(strings.Fields(text), "") }

// TakesRow reports whether a crew's short line is entered by its row here
// (Submission.Row): the session runs in its terminal, and its agent's prompt
// mark is known.
func (s *Local) TakesRow() bool { return s.opts.PromptMark != "" && s.way.Load() == nil }

// GivenPrompt is the first prompt the session's agent was given at launch
// (Options.GivenPrompt), "" for one with none or whose prompt is typed.
func (s *Local) GivenPrompt() string { return s.opts.GivenPrompt }

// rowNow reads the screen as it is for the agent's prompt. at: a whole frame
// shows it, no dialog's choice beside it and, for an agent with no prompt
// shape, between its rules. text is what it holds then, squeezed. dialog: the
// row with the mark is a dialog's, or stands under one.
func (s *Local) rowNow() (text string, at, dialog bool) {
	frame, _, uncut, _, _ := s.shot.Frame()
	b, ok := promptRow(frame, s.opts.PromptMark, s.enteredRow)
	at = uncut && ok && !b.choice && (b.ruled || s.opts.PromptShape != nil)
	return squeezed(b.text), at, uncut && ok && !at
}

// rowShows is the one rule of a Row line's Enter: the agent's prompt shows
// line and nothing else.
func (s *Local) rowShows(line string) bool {
	text, at, _ := s.rowNow()
	return at && line != "" && text == squeezed(line)
}

// rowGone reports whether the agent's prompt shows and does not hold line: one
// whose Enter was written, the agent has taken.
func (s *Local) rowGone(line string) bool {
	text, at, _ := s.rowNow()
	return at && !strings.Contains(text, squeezed(line)) && (s.opts.PromptShape == nil || s.atPrompt())
}

// keyUndrawn reports whether the last key into the agent's box is a person's
// that the screen cannot show yet, nothing drawn since it: what the row shows
// is not all an Enter would send.
func (s *Local) keyUndrawn() bool {
	st := s.box.state()
	return st.person && s.shot.Drawn() <= st.mark
}

// rowRefusal is why line, a Row line, is not typed on the screen as it is
// now: it is not the agent's prompt (errWaitingScreen), or its box holds the
// line already, a person's words around it, or what a person typed
// (ErrBoxHoldsText).
func (s *Local) rowRefusal(line string) error {
	switch text, at, _ := s.rowNow(); {
	case !at:
		return errWaitingScreen
	case strings.Contains(text, squeezed(line)):
		return ErrBoxHoldsText
	}
	return s.boxHeld()
}

// awaitRow waits for the agent to have drawn line, a Row line just typed, in
// its prompt, alone or with a person's words around it. A dialog, or a
// question raised meanwhile, ends the wait.
func (s *Local) awaitRow(ctx context.Context, line string) {
	s.rowUntil(ctx, rowWait, func() bool {
		text, at, dialog := s.rowNow()
		return at && strings.Contains(text, squeezed(line)) || dialog || s.AgentAttention().State == AttentionNeedsInput
	})
}

// rowTaken waits, up to Options.ConfirmWait, for the agent to have taken
// line, entered at enterAt: its prompt no longer holds it, or its turn began.
// False: nothing says so yet.
func (s *Local) rowTaken(ctx context.Context, line string, enterAt time.Time) bool {
	return s.rowUntil(ctx, s.opts.ConfirmWait, func() bool {
		att := s.AgentAttention()
		return s.rowGone(line) || att.State == AttentionWorking && att.Since != nil && att.Since.After(enterAt)
	})
}

// rowUntil looks until seen holds, and reports whether it did: not within d,
// or before ctx or the session ended.
func (s *Local) rowUntil(ctx context.Context, d time.Duration, seen func() bool) bool {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !seen() {
		select {
		case <-deadline.C:
			return false
		case <-ctx.Done():
			return false
		case <-s.ended:
			return false
		case <-tick.C:
		}
	}
	return true
}
