package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/proto"
)

// The agent's own question tool in a chat (issue 1355): its call is the
// session's question, answered with one of its choices or the person's own
// words, and the server alone makes what the agent is given.

// colourCall is the question tool's input, as Claude Code 2.1.358 sends it.
const colourCall = `{"questions":[{"question":"Which colour?","header":"Colour","multiSelect":false,"options":[{"label":"Red","description":"Warm"},{"label":"Blue","description":"Cold & \"calm\""}]}]}`

func pickOf(e TranscriptEntry, pick int, text string) proto.PermissionAnswer {
	return proto.PermissionAnswer{T: proto.CtlPermissionAnswer, ReqID: "r1", Question: e.Question, Call: e.Call, Sha256: e.InputSha256, Choice: proto.PermissionAnswerQuestion, Pick: pick, Text: text}
}

// A question is an entry with its words and choices, the session's row
// says that one is asked, and a choice or the person's own words reach
// the agent as the tool's answer over the call's own questions.
func TestAQuestionIsAnsweredWithAChoiceOrWords(t *testing.T) {
	s, f, _ := permissionSession(t, Options{})
	op := operator(t, s)
	for i, c := range []struct {
		pick         int
		text, answer string
	}{{2, "", "Blue"}, {0, `Green, "please" <now>`, `Green, "please" <now>`}} {
		call := []string{"c-1", "c-2"}[i]
		announce(f, call, QuestionTool, colourCall)
		held := ask(s, call, QuestionTool, colourCall)
		e := openRequest(t, s, call)
		if e.Ask == nil || e.Ask.Text != "Which colour?\nRed\nWarm\nBlue\nCold & \"calm\"" || string(e.Ask.Tree) != `[["ask",["plain",13]],["label",["plain",3]],["line",["plain",4]],["label",["plain",4]],["line",["plain",13]]]` {
			t.Fatalf("the question's entry %+v", e.Ask)
		}
		if strings.Join(e.Choices, " ") != "answer deny" {
			t.Fatalf("the entry's choices %v", e.Choices)
		}
		if att := s.Info().Attention; att.Message != AsksWords || att.Source != SourceProtocol || att.Kind != KindPermission {
			t.Fatalf("the attention %+v", att)
		}
		if err := s.AnswerPermission(context.Background(), op, pickOf(e, c.pick, c.text)); err != nil {
			t.Fatal(err)
		}
		v := held.returned(t)
		var got struct {
			Questions json.RawMessage
			Answers   map[string]string
		}
		if err := json.Unmarshal(v.UpdatedInput, &got); err != nil || !v.Allow {
			t.Fatalf("the verdict %+v: %v", v, err)
		}
		var want struct{ Questions json.RawMessage }
		_ = json.Unmarshal([]byte(colourCall), &want)
		if string(got.Questions) != string(want.Questions) || len(got.Answers) != 1 || got.Answers["Which colour?"] != c.answer {
			t.Fatalf("the agent is given %s", v.UpdatedInput)
		}
		if e := entryOf(t, s, e.Seq); e.State != PermissionAllowed || e.Picked != c.pick || e.ByName != "Ada" {
			t.Fatalf("the entry once answered %+v", e)
		}
		f.ToolEnded(call, ToolResult{Status: ToolOK})
	}
}

// What is no answer to a question leaves it open and claims nothing: an
// allow of any kind, a choice it does not have, another call's or digest's
// answer, anyone but the operator; and no answer is taken by a request that
// is no question. A deny still carries its reason.
func TestWhatDoesNotAnswerAQuestion(t *testing.T) {
	s, f, _ := permissionSession(t, Options{})
	op := operator(t, s)
	announce(f, "c-1", QuestionTool, colourCall)
	held := ask(s, "c-1", QuestionTool, colourCall)
	e := openRequest(t, s, "c-1")
	guest, err := s.AttachWith(AttachOptions{Role: RoleControl, Name: "Guest", LinkID: "l1"}, newChanSink(false))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Detach(guest)
	other := pickOf(e, 1, "")
	other.Sha256 = strings.Repeat("a", 64)
	card := pickOf(e, 1, "")
	card.CardSha256 = strings.Repeat("a", 64)
	for name, c := range map[string]struct {
		by   *Subscription
		a    proto.PermissionAnswer
		want error
	}{
		"allow once":     {op, answerOf(e, proto.PermissionAllowOnce), ErrBadAnswer},
		"allow session":  {op, answerOf(e, proto.PermissionAllowSession), ErrBadAnswer},
		"a third choice": {op, pickOf(e, 3, ""), ErrBadAnswer},
		"another digest": {op, other, ErrStaleRequest},
		"another card":   {op, card, ErrStaleRequest},
		"a link's":       {guest, pickOf(e, 1, ""), ErrNotAnswerer},
	} {
		if err := s.AnswerPermission(context.Background(), c.by, c.a); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if got := entryOf(t, s, e.Seq); got.State != PermissionOpen || got.Picked != 0 {
			t.Fatalf("%s: the entry %+v", name, got)
		}
	}
	announce(f, "c-2", "Bash", bash("ls"))
	plain := ask(s, "c-2", "Bash", bash("ls"))
	b := openRequest(t, s, "c-2")
	if err := s.AnswerPermission(context.Background(), op, pickOf(b, 1, "")); err == nil {
		t.Error("a command took a question's answer")
	}
	if err := s.AnswerPermission(context.Background(), op, answerOf(b, proto.PermissionAllowOnce)); err != nil {
		t.Fatal(err)
	}
	if v := plain.returned(t); !v.Allow || v.UpdatedInput != nil {
		t.Fatalf("a command's allow %+v", v)
	}
	deny := answerOf(e, proto.PermissionDeny)
	deny.CardSha256, deny.Message = "", "Decide yourself."
	if err := s.AnswerPermission(context.Background(), op, deny); err != nil {
		t.Fatal(err)
	}
	if v := held.returned(t); v.Allow || v.UpdatedInput != nil || v.Message != "Decide yourself." {
		t.Fatalf("the deny %+v", v)
	}
}

// A second window's answer meets a question already answered, its verdict
// handed once; one whose request went is recorded withdrawn with no answer.
func TestAQuestionIsAnsweredOnce(t *testing.T) {
	s, f, _ := permissionSession(t, Options{})
	op := operator(t, s)
	announce(f, "c-1", QuestionTool, colourCall)
	held := ask(s, "c-1", QuestionTool, colourCall)
	e := openRequest(t, s, "c-1")
	got := make(chan error, 2)
	for pick := 1; pick <= 2; pick++ {
		go func() { got <- s.AnswerPermission(context.Background(), op, pickOf(e, pick, "")) }()
	}
	a, b := <-got, <-got
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), ErrQuestionAnswered) {
		t.Fatalf("two answers: %v, %v", a, b)
	}
	held.returned(t)
	announce(f, "c-2", QuestionTool, colourCall)
	askLosing(s, "c-2", QuestionTool, colourCall, true)
	e = openRequest(t, s, "c-2")
	if err := s.AnswerPermission(context.Background(), op, pickOf(e, 1, "")); !errors.Is(err, ErrQuestionAnswered) {
		t.Fatalf("an answer not delivered: %v", err)
	}
	if e := entryOf(t, s, e.Seq); e.State != PermissionWithdrawn || e.Picked != 0 {
		t.Fatalf("an answer not delivered: %+v", e)
	}
}

// Every call that is not one plain question keeps the card it had: several
// questions, one of several choices, one past a bound, and another tool. A
// Yolo session's question is asked as any other's.
func TestOnlyOnePlainQuestionIsAsked(t *testing.T) {
	one := `{"question":"Which?","multiSelect":false,"options":[{"label":"A","description":"a"},{"label":"B","description":"b"}]}`
	with := func(from, to string) string { return `{"questions":[` + strings.Replace(one, from, to, 1) + `]}` }
	if askedOf([]byte(with("", ""))) == nil || askedOf([]byte(with(`"multiSelect":false,`, ""))) == nil || askedOf([]byte(with(`,"description":"b"`, ""))) == nil {
		t.Fatal("a plain question is none")
	}
	for name, in := range map[string]string{
		"two questions":        `{"questions":[` + one + `,` + one + `]}`,
		"no question":          `{"questions":[]}`,
		"several choices":      with("false", "true"),
		"multiSelect a word":   with("false", `"yes"`),
		"multiSelect null":     with("false", "null"),
		"one choice":           with(`,{"label":"B","description":"b"}`, ""),
		"five choices":         with(`]`, `,{"label":"C"},{"label":"D"},{"label":"E"}]`),
		"two labels alike":     with(`"B"`, `"A"`),
		"a blank label":        with(`"B"`, `" "`),
		"a label's line feed":  with(`"B"`, `"B\nC"`),
		"a label's C1 control": with(`"B"`, `"B\u0085"`),
		"a control in words":   with("Which?", `Which\u001b[31m?`),
		"blank words":          with("Which?", " "),
		"a description's kind": with(`"b"`, `7`),
		"a label too long":     with(`"B"`, `"`+strings.Repeat("b", proto.MaxPermissionText+1)+`"`),
		"words too long":       with("Which?", strings.Repeat("w", MaxAsked)),
		"keys of another case": `{"Questions":[` + one + `]}`,
		"no object":            `[]`,
	} {
		if q := askedOf([]byte(in)); q != nil {
			t.Errorf("%s: taken as %+v", name, q)
		}
	}
	s, f, _ := permissionSession(t, Options{})
	two := `{"questions":[` + one + `,` + one + `]}`
	announce(f, "c-1", QuestionTool, two)
	ask(s, "c-1", QuestionTool, two)
	announce(f, "c-2", "mcp__x__AskUserQuestion", colourCall)
	ask(s, "c-2", "mcp__x__AskUserQuestion", colourCall)
	for _, c := range []string{"c-1", "c-2"} {
		if e := openRequest(t, s, c); e.Ask != nil || strings.Join(e.Choices, " ") != "allow_once deny" {
			t.Errorf("%s: %+v", c, e)
		}
	}
	if m := s.Info().Attention.Message; m != "Use a tool?" {
		t.Errorf("the attention says %q", m)
	}
	y, f, _ := permissionSession(t, Options{})
	y.mu.Lock()
	y.info.Yolo = true
	y.mu.Unlock()
	announce(f, "c-1", QuestionTool, colourCall)
	ask(y, "c-1", QuestionTool, colourCall)
	if e := openRequest(t, y, "c-1"); e.Ask == nil || strings.Join(e.Choices, " ") != "answer deny" {
		t.Errorf("a Yolo session's question %+v", e)
	}
}

// A question at its bound is sent whole, and one a byte past it, as the
// card draws it, is asked as any other call is.
func TestTheLargestQuestionIsSentWhole(t *testing.T) {
	call := func(n int) []byte {
		return []byte(`{"questions":[{"question":"` + strings.Repeat("w", n) + `","options":[{"label":"A"},{"label":"B"}]}]}`)
	}
	n := MaxAsked
	for askedOf(call(n)) == nil {
		n--
	}
	q := askedOf(call(n))
	if b, _ := proto.MarshalRaw(q.text); len(b) != MaxAsked {
		t.Fatalf("the largest question is %d bytes", len(b))
	}
	for _, e := range largestEntries() {
		if e.Kind != EntryPermission {
			continue
		}
		e.Cwd, e.Parent, e.Tool, e.Why = "", "", QuestionTool, RequestLostWords
		e.Ask, e.Picked = q.text, 1
		e.Head = &CardHead{Text: strings.Repeat("h", MaxCardHead-64)}
		var got TranscriptEntry
		if err := json.Unmarshal(entryJSON(e), &got); err != nil {
			t.Fatal(err)
		}
		if got.Ask == nil || got.Ask.Text != q.text.Text || got.Summary != e.Summary || got.Head == nil {
			t.Fatalf("cut on its way: %d bytes", len(entryJSON(e)))
		}
	}
}

// A typed answer is shown to its sender alone, and the question's words
// stay in the transcript: neither another viewer, one that comes later, the
// tool's step (whose result repeats the answer), the activity, the kept
// result nor the attention carries the typed words, and nothing but the
// transcript the question's.
func TestATypedAnswerIsShownToItsSenderAlone(t *testing.T) {
	const typed, words, choice = "TYPED-7f3a", "WORDS-51c9", "CHOICE-e02b"
	var said [][]byte
	var mu sync.Mutex
	s, f, _ := permissionSession(t, Options{OnActivity: func(_ string, e ActivityEntry, _ AttentionState, _ string) {
		b, _ := json.Marshal(e)
		mu.Lock()
		said = append(said, b)
		mu.Unlock()
	}})
	op := operator(t, s)
	link := func() (*Subscription, *chanSink) {
		sink := newChanSink(false)
		sub, err := s.AttachWith(AttachOptions{Role: RoleView, LinkID: "l1"}, sink)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Detach(sub) })
		return sub, sink
	}
	first, firstSink := link()
	in := strings.NewReplacer("Which colour?", words, "Red", choice).Replace(colourCall)
	announce(f, "c-1", QuestionTool, in)
	held := ask(s, "c-1", QuestionTool, in)
	e := openRequest(t, s, "c-1")
	atts := []any{s.Info()}
	if m := s.Info().Attention.Message; m != "The agent asks a question." {
		t.Fatalf("the attention says %q", m)
	}
	if err := s.AnswerPermission(context.Background(), op, pickOf(e, 0, typed)); err != nil {
		t.Fatal(err)
	}
	held.returned(t)
	f.ToolEnded("c-1", ToolResult{Status: ToolOK, Output: []byte(words + "=" + typed)})
	s.mu.Lock()
	res := *s.results[e.Question]
	s.mu.Unlock()
	later, laterSink := link()
	es, _ := s.Transcript(0, MaxTranscriptPage)
	for _, x := range es {
		if x.Kind != EntryTool {
			continue
		}
		if x.OutputBytes != len(typedAnswerWords) {
			t.Errorf("the step's output is said to be %d bytes", x.OutputBytes)
		}
		for i, sub := range []*Subscription{first, later} {
			if err := s.TranscriptGet(sub, proto.TranscriptGet{T: proto.CtlTranscriptGet, ReqID: "o", Part: &proto.TranscriptPartRef{Seq: x.Seq, Name: proto.TranscriptPartOutput}}); err != nil {
				t.Fatalf("viewer %d: %v", i, err)
			}
		}
	}
	for i, c := range []struct {
		sub  *Subscription
		sink *chanSink
	}{{first, firstSink}, {later, laterSink}} {
		asked, output := false, false
		for _, w := range wireOf(t, c.sub, c.sink) {
			raw, _ := json.Marshal(w.msg)
			var part proto.TranscriptPartMsg
			_ = json.Unmarshal(raw, &part)
			output = output || string(part.Data) == typedAnswerWords
			for _, x := range w.entries {
				b, _ := json.Marshal(x)
				raw = append(raw, b...)
				asked = asked || x.Ask != nil && x.State == PermissionAllowed && x.Picked == 0
			}
			if bytes.Contains(append(raw, part.Data...), []byte(typed)) {
				t.Errorf("viewer %d is sent the typed words: %s", i, raw)
			}
		}
		if !asked || !output {
			t.Errorf("viewer %d: the answered question %v, its step's output %v", i, asked, output)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	b, _ := json.Marshal(append(atts, s.Info(), res))
	if len(said) == 0 {
		t.Fatal("no activity")
	}
	for _, x := range append(said, b) {
		for _, m := range []string{typed, words, choice} {
			if bytes.Contains(x, []byte(m)) {
				t.Errorf("%s is said in %s", m, x)
			}
		}
	}
}

// A call answered in the person's own words keeps none of them in its
// step, however often the agent's stream announces the call again: while it
// is open, and once it has a result. A viewer there from the start, one that
// comes later, the activity and the copied-output check are given the fixed
// words.
func TestATypedAnswerIsKeptOutOfACallAnnouncedAgain(t *testing.T) {
	const typed = "TYPED-7f3a"
	var said, captured []byte
	pieces := map[string]string{}
	var mu sync.Mutex
	s, f, _ := permissionSession(t, Options{
		OnActivity: func(_ string, e ActivityEntry, _ AttentionState, _ string) {
			b, _ := json.Marshal(e)
			mu.Lock()
			said = append(said, b...)
			mu.Unlock()
		},
		OnCaptured: func(_ string, b []byte) { mu.Lock(); captured = append(captured, b...); mu.Unlock() },
		OnTranscriptPiece: func(_, key string, b []byte) {
			mu.Lock()
			pieces[key] += string(b)
			mu.Unlock()
		},
	})
	op := operator(t, s)
	viewer := func() (*Subscription, *chanSink) {
		sink := newChanSink(false)
		sub, err := s.AttachWith(AttachOptions{Role: RoleView, LinkID: "l1"}, sink)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Detach(sub) })
		return sub, sink
	}
	first, firstSink := viewer()
	announce(f, "c-1", QuestionTool, colourCall)
	held := ask(s, "c-1", QuestionTool, colourCall)
	if err := s.AnswerPermission(context.Background(), op, pickOf(openRequest(t, s, "c-1"), 0, typed)); err != nil {
		t.Fatal(err)
	}
	held.returned(t)
	for range 2 {
		announce(f, "c-1", QuestionTool, colourCall)
		f.ToolEnded("c-1", ToolResult{Status: ToolError, Output: []byte("Which colour?=" + typed)})
	}
	later, laterSink := viewer()
	var ended []uint64
	es, _ := s.Transcript(0, MaxTranscriptPage)
	for _, x := range es {
		if x.Kind == EntryTool && x.Status == ToolError {
			ended = append(ended, x.Seq)
		}
	}
	if len(ended) != 2 {
		t.Fatalf("%d steps ended, want 2", len(ended))
	}
	for i, c := range []struct {
		sub  *Subscription
		sink *chanSink
	}{{first, firstSink}, {later, laterSink}} {
		for _, seq := range ended {
			if err := s.TranscriptGet(c.sub, proto.TranscriptGet{T: proto.CtlTranscriptGet, ReqID: "o", Part: &proto.TranscriptPartRef{Seq: seq, Name: proto.TranscriptPartOutput}}); err != nil {
				t.Fatalf("viewer %d: %v", i, err)
			}
		}
		outputs := 0
		for _, w := range wireOf(t, c.sub, c.sink) {
			raw, _ := json.Marshal(w.msg)
			var part proto.TranscriptPartMsg
			_ = json.Unmarshal(raw, &part)
			if string(part.Data) == typedAnswerWords {
				outputs++
			}
			for _, x := range w.entries {
				b, _ := json.Marshal(x)
				raw = append(raw, b...)
			}
			if bytes.Contains(append(raw, part.Data...), []byte(typed)) {
				t.Errorf("viewer %d is sent the typed words: %s %s", i, raw, part.Data)
			}
		}
		if outputs != len(ended) {
			t.Errorf("viewer %d: %d outputs with the fixed words, want %d", i, outputs, len(ended))
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !bytes.Contains(said, []byte(typedAnswerWords)) || bytes.Contains(said, []byte(typed)) {
		t.Errorf("the activity says %s", said)
	}
	if bytes.Contains(captured, []byte(typed)) {
		t.Errorf("captured: %s", captured)
	}
	for _, seq := range ended {
		if got := pieces[pieceKey(seq, PartOutput)]; got != typedAnswerWords {
			t.Errorf("the output's piece of %d is %q", seq, got)
		}
	}
	for key, b := range pieces {
		if strings.Contains(b, typed) {
			t.Errorf("the piece %s is %q", key, b)
		}
	}
}

// The mark of a typed answer is its own call's: a reference the stream uses
// again in a later turn, for another tool's call or for the same question
// answered with a pick, keeps its real result, in the transcript and for
// the copied-output check. A typed answer's result that comes after its
// turn ended is still the fixed words.
func TestATypedAnswersMarkEndsWithItsCall(t *testing.T) {
	const typed, real = "TYPED-7f3a", "the result as the tool gave it"
	for _, c := range []struct {
		name, tool, input, output, want string
		pick                            int
	}{
		{"another tool's call", "Bash", bash("ls"), real, real, 0},
		{"the question picked", QuestionTool, colourCall, real, real, 1},
		{"the result late", "", "", "Which colour?=" + typed, typedAnswerWords, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			pieces := map[string]string{}
			var mu sync.Mutex
			s, f, _ := permissionSession(t, Options{OnTranscriptPiece: func(_, key string, b []byte) {
				mu.Lock()
				pieces[key] += string(b)
				mu.Unlock()
			}})
			op := operator(t, s)
			announce(f, "0", QuestionTool, colourCall)
			held := ask(s, "0", QuestionTool, colourCall)
			if err := s.AnswerPermission(context.Background(), op, pickOf(openRequest(t, s, "0"), 0, typed)); err != nil {
				t.Fatal(err)
			}
			held.returned(t)
			if c.tool != "" {
				f.ToolEnded("0", ToolResult{Status: ToolOK, Output: []byte(typed)})
			}
			f.TurnEnded("done", Usage{})
			f.TurnStarted("")
			if c.tool != "" {
				announce(f, "0", c.tool, c.input)
			}
			if c.pick > 0 {
				held := ask(s, "0", c.tool, c.input)
				e := openRequest(t, s, "0")
				if err := s.AnswerPermission(context.Background(), op, pickOf(e, c.pick, "")); err != nil {
					t.Fatal(err)
				}
				held.returned(t)
				if got := entryOf(t, s, e.Seq); got.Picked != c.pick {
					t.Fatalf("the entry says %d was picked", got.Picked)
				}
			}
			f.ToolEnded("0", ToolResult{Status: ToolOK, Output: []byte(c.output)})
			es, _ := s.Transcript(0, MaxTranscriptPage)
			var last TranscriptEntry
			for _, x := range es {
				if x.Kind == EntryTool {
					last = x
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if got := pieces[pieceKey(last.Seq, PartOutput)]; got != c.want || last.OutputBytes != len(c.want) {
				t.Errorf("the check is handed %q, the step says %d bytes; want %q", got, last.OutputBytes, c.want)
			}
		})
	}
}
