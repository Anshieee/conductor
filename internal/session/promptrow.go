package session

import (
	"context"
	"errors"
	"strings"
	"time"
)

// A crew's short line (Submission.Row, #1302): who wrote a member and where
// to read it, never the message itself, short enough for one row of the
// agent's prompt at 80 columns. Its text is typed where any line's is, and
// never into a box that holds what a person typed. Its Enter has one rule:
// the screen shows the agent's own prompt mark (Options.PromptMark) with
// exactly that line after it and nothing else. A question's row cannot hold
// the line, and a person's typing makes the row differ, once it is drawn
// (keyUndrawn). Anywhere else it is left as it stands, the session's turn
// given back; whoever sent it submits it again a little later, and nothing is
// typed then while the row shows it.

// rowWait bounds how long a Row line's Enter waits for its agent to draw the
// line: past it the line is taken for one its agent never got (a dialog drawn
// as it was typed takes a paste and drops it).
const rowWait = 10 * time.Second

// promptRow reads frame, a screen's rows, for the last row that begins with
// mark: the agent's prompt, or the choice a dialog highlights. rows is what
// stands after the mark there, then the rows under it to the first that is
// blank or a rule (a line a narrow window wraps), none where no row has the
// mark. ruled says they stand between two rules, as the prompt's box does and
// no choice of a dialog's.
func promptRow(frame, mark string) (rows []string, ruled bool) {
	all := strings.Split(plainSpaces(frame), "\n")
	rule := func(i int) bool {
		return i >= 0 && i < len(all) && strings.HasPrefix(strings.TrimSpace(all[i]), "───")
	}
	for i := len(all) - 1; i >= 0; i-- {
		after, found := strings.CutPrefix(strings.TrimSpace(all[i]), mark)
		if !found {
			continue
		}
		rows = append(rows, strings.TrimSpace(after))
		end := i + 1
		for ; end < len(all) && strings.TrimSpace(all[end]) != "" && !rule(end); end++ {
			rows = append(rows, all[end])
		}
		return rows, rule(i-1) && rule(end)
	}
	return nil, false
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

// rowNow is promptRow of the screen as it is now, its rows as one squeezed
// text, ok only where the screen shows everything the program drew.
func (s *Local) rowNow() (text string, ruled, ok bool) {
	frame, _, uncut, _, _ := s.shot.Frame()
	rows, ruled := promptRow(frame, s.opts.PromptMark)
	return squeezed(strings.Join(rows, " ")), ruled, uncut && rows != nil
}

// rowShows is the one rule of a Row line's Enter: the agent's prompt shows
// line and nothing else.
func (s *Local) rowShows(line string) bool {
	text, _, ok := s.rowNow()
	return ok && line != "" && text == squeezed(line)
}

// keyUndrawn reports whether the last key into the agent's box is a person's
// that the screen cannot show yet, nothing drawn since it: what the row shows
// is not all an Enter would send. One its agent draws nothing for is let go
// after rowWait.
func (s *Local) keyUndrawn() bool {
	st := s.box.state()
	return st.person && s.shot.Fed() <= st.mark && time.Since(s.PersonKeyAt()) < rowWait
}

// rowRefusal is why line, a Row line, is not typed on the screen as it is
// now: no prompt shows, for an agent with no prompt shape to tell it by
// (errWaitingScreen), or its box holds the line already, a person's words
// around it, or what a person typed (ErrBoxHoldsText). Text edited with keys
// the box's model does not follow counts as sent once an Enter came after it
// and its agent has spoken of a turn since the last key: what Codex draws in
// its empty box cannot be told from text there.
func (s *Local) rowRefusal(line string) error {
	text, ruled, ok := s.rowNow()
	switch {
	case !ok || s.opts.PromptShape == nil && !ruled:
		return errWaitingScreen
	case strings.Contains(text, squeezed(line)):
		return ErrBoxHoldsText
	}
	err := s.boxHeld()
	if att := s.AgentAttention(); errors.Is(err, ErrBoxHoldsEditedText) && s.box.state().entered &&
		ReportsTurn(att.State, att.Source) && att.Since != nil && att.Since.After(s.PersonKeyAt()) {
		return nil
	}
	return err
}

// awaitRow waits for the agent to have drawn line, a Row line just typed, on
// its prompt's row, alone or with a person's words around it. A question
// raised meanwhile, or, for an agent with none known, a screen that is no
// longer its prompt's box, ends the wait: it covers the row.
func (s *Local) awaitRow(ctx context.Context, line string) {
	s.rowUntil(ctx, rowWait, func() bool {
		text, ruled, ok := s.rowNow()
		return ok && (strings.Contains(text, squeezed(line)) || s.opts.PromptShape == nil && !ruled) || s.AgentAttention().State == AttentionNeedsInput
	})
}

// rowTaken waits, up to Options.ConfirmWait, for the agent to have taken
// line, entered at enterAt: its row no longer shows it, or its turn began.
// False: the line stands there still, for another Enter.
func (s *Local) rowTaken(ctx context.Context, line string, enterAt time.Time) bool {
	return s.rowUntil(ctx, s.opts.ConfirmWait, func() bool {
		att := s.AgentAttention()
		return !s.rowShows(line) || att.State == AttentionWorking && att.Since != nil && att.Since.After(enterAt)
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
