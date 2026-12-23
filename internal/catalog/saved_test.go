package catalog

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/store"
)

// agent27 and what is in it are the saved agent's members as v0.7.0-rc.27
// has them, the last Conductor to refuse one it does not know.
type agent27 struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	Command        []string          `json:"command"`
	AllowArgs      bool              `json:"allowArgs"`
	Env            map[string]string `json:"env,omitempty"`
	Cwd            string            `json:"cwd,omitempty"`
	Icon           string            `json:"icon,omitempty"`
	Site           string            `json:"site,omitempty"`
	EnvPassthrough []string          `json:"envPassthrough,omitempty"`
	Adapter        string            `json:"adapter,omitempty"`
	Signal         *struct {
		Kind         string `json:"kind"`
		Pattern      string `json:"pattern,omitempty"`
		ToolEvents   bool   `json:"toolEvents,omitempty"`
		WorkingTitle string `json:"workingTitle,omitempty"`
	} `json:"signal,omitempty"`
	Yolo *struct {
		Args []string          `json:"args,omitempty"`
		Env  map[string]string `json:"env,omitempty"`
	} `json:"yolo,omitempty"`
	TrustPrompt  string     `json:"trustPrompt,omitempty"`
	PromptShape  string     `json:"promptShape,omitempty"`
	TrustAnswers []answer27 `json:"trustAnswers,omitempty"`
	Questions    []struct {
		Prompt            string     `json:"prompt"`
		Words             string     `json:"words,omitempty"`
		Anytime           bool       `json:"anytime,omitempty"`
		Answers           []answer27 `json:"answers,omitempty"`
		AnswersFromScreen bool       `json:"answersFromScreen,omitempty"`
		ModeAnswers       string     `json:"modeAnswers,omitempty"`
		TypedAnswers      string     `json:"typedAnswers,omitempty"`
	} `json:"questions,omitempty"`
	Session *struct {
		StartArgs      []string `json:"startArgs,omitempty"`
		NewID          string   `json:"newId,omitempty"`
		IDFrom         string   `json:"idFrom,omitempty"`
		IDPolicy       string   `json:"idPolicy,omitempty"`
		ResumeArgs     []string `json:"resumeArgs,omitempty"`
		IDPattern      string   `json:"idPattern,omitempty"`
		ResumeNeedsCwd bool     `json:"resumeNeedsCwd,omitempty"`
	} `json:"session,omitempty"`
	Probe    *bool          `json:"probe,omitempty"`
	Browser  map[string]any `json:"browser,omitempty"`
	Protocol *struct {
		Name string   `json:"name,omitempty"`
		Args []string `json:"args,omitempty"`
	} `json:"protocol,omitempty"`
}

type answer27 struct {
	Label string `json:"label"`
	Input string `json:"input"`
}

type file27 struct {
	Agents []agent27 `json:"agents"`
	Hidden []string  `json:"hidden,omitempty"`
}

// strictly27 is catalog.json in dir as v0.7.0-rc.27 reads it: a member it
// does not know fails the test.
func strictly27(t *testing.T, dir string) file27 {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, SavedFile))
	if err != nil {
		t.Fatal(err)
	}
	var f file27
	if err := store.DecodeStrict(b, &f); err != nil {
		t.Fatalf("v0.7.0-rc.27 would not start: %v", err)
	}
	return f
}

func openSaved(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func readSaved(t *testing.T, st *store.Store) []Agent {
	t.Helper()
	o, _, err := ReadSaved(st.Load)
	if err != nil {
		t.Fatal(err)
	}
	return o.Agents
}

// Every built-in agent as the Agents page saves it (whole, all it was given
// sent back), a clone of each under an id of its own, and one of a person's
// own: the Conductor before reads each, the questions only the terminal
// answers left out, and all of it is read back here.
func TestEverySavedAgentIsReadByTheConductorBefore(t *testing.T) {
	st := openSaved(t)
	o := Overlay{Hidden: []string{"goose"}}
	for _, a := range defaults() {
		clone := a.clone()
		clone.ID += "-copy"
		o.Agents = append(o.Agents, a, clone)
	}
	o.Agents = append(o.Agents, Agent{ID: "mine", Name: "Mine", Command: []string{"mine"}, Vendor: "Me", Prompt: &PromptRecipe{Args: []string{"--ask", PromptArg}}})
	if err := WriteSaved(st, o); err != nil {
		t.Fatal(err)
	}
	then := strictly27(t, st.Dir())
	if len(then.Agents) != len(o.Agents) || !slices.Equal(then.Hidden, o.Hidden) {
		t.Fatalf("%d agents of %d, hidden %v", len(then.Agents), len(o.Agents), then.Hidden)
	}
	for _, a := range then.Agents {
		for _, q := range a.Questions {
			if strings.Contains(q.Prompt, "MCP") && !q.Anytime {
				t.Errorf("%s: the question %q goes without what says the terminal alone answers it", a.ID, q.Prompt)
			}
		}
	}
	if got := readSaved(t, st); !reflect.DeepEqual(got, o.Agents) {
		t.Fatalf("read back:\n%+v\nwant\n%+v", got, o.Agents)
	}
}

// What the person does there with an agent saved here: one changed keeps what
// that Conductor does not know, and its chat, which that one's Agents page
// saves a copy without; one made anew under the id of another, of another
// program or another script of its interpreter, takes nothing of it.
func TestAnAgentChangedByTheConductorBefore(t *testing.T) {
	st := openSaved(t)
	recipe := &PromptRecipe{Args: []string{"-i", PromptArg}}
	own := []Question{{Prompt: "ready"}, {Prompt: "servers", InTerminal: true}}
	chat := &ProtocolRecipe{Name: "claude-stream-json"}
	if err := WriteSaved(st, Overlay{Agents: []Agent{
		{ID: "kept", Name: "Kept", Command: []string{"one", "--fast"}, Vendor: "Me", Prompt: recipe, Questions: own, Protocol: chat},
		{ID: "again", Name: "Again", Command: []string{"two"}, Vendor: "Them", Prompt: recipe},
		{ID: "script", Name: "Script", Command: []string{"python3", "first.py"}, Vendor: "Them", Prompt: recipe},
	}}); err != nil {
		t.Fatal(err)
	}
	strictly27(t, st.Dir())
	if err := st.Save(SavedFile, map[string]any{"agents": []any{
		map[string]any{"id": "kept", "name": "Renamed there", "command": []string{"one"}, "allowArgs": true, "questions": []any{map[string]any{"prompt": "ready"}}},
		map[string]any{"id": "again", "name": "Another", "command": []string{"three"}, "allowArgs": false},
		map[string]any{"id": "script", "name": "Another", "command": []string{"python3", "second.py"}, "allowArgs": false},
	}}); err != nil {
		t.Fatal(err)
	}
	want := []Agent{
		{ID: "kept", Name: "Renamed there", Command: []string{"one"}, AllowArgs: true, Vendor: "Me", Prompt: recipe, Questions: own, Protocol: chat},
		{ID: "again", Name: "Another", Command: []string{"three"}},
		{ID: "script", Name: "Another", Command: []string{"python3", "second.py"}},
	}
	if got := readSaved(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("on the return:\n%+v\nwant\n%+v", got, want)
	}
	// A vendor taken away here stays away, though it was kept beside.
	want[0].Vendor = ""
	for range 2 {
		if err := WriteSaved(st, Overlay{Agents: want}); err != nil {
			t.Fatal(err)
		}
		if got := readSaved(t, st); !reflect.DeepEqual(got, want) {
			t.Fatalf("saved without it:\n%+v\nwant\n%+v", got, want)
		}
	}
}

// A save that stops between the two documents leaves every agent as it was,
// whatever it changed: the program, the name and the recipe together, the
// recipe taken away with the name, an agent removed; also where a Conductor
// before had changed the agent since. A whole save has all of it.
func TestASaveCutShortChangesNoAgent(t *testing.T) {
	recipe := func(arg string) *PromptRecipe { return &PromptRecipe{Args: []string{arg, PromptArg}} }
	before := []Agent{
		{ID: "a", Name: "A", Command: []string{"one"}, Vendor: "First", Prompt: recipe("-p")},
		{ID: "b", Name: "B", Command: []string{"two"}, Vendor: "Second"},
	}
	for name, after := range map[string][]Agent{
		"another program":        {{ID: "a", Name: "A", Command: []string{"three"}, Vendor: "Third", Prompt: recipe("-q")}, before[1]},
		"the name and recipe":    {{ID: "a", Name: "Renamed", Command: []string{"one"}, Vendor: "First", Prompt: recipe("-q")}, before[1]},
		"the name, recipe gone":  {{ID: "a", Name: "Renamed", Command: []string{"one"}}, before[1]},
		"both removed, one made": {{ID: "c", Name: "C", Command: []string{"four"}, Vendor: "Fourth"}},
		"all removed":            {},
	} {
		for _, there := range []bool{false, true} {
			st := openSaved(t)
			if err := WriteSaved(st, Overlay{Agents: before}); err != nil {
				t.Fatal(err)
			}
			if there { // renamed by a Conductor before, MoreFile as it was
				then := strictly27(t, st.Dir())
				then.Agents[0].Name = "There"
				if err := st.Save(SavedFile, then); err != nil {
					t.Fatal(err)
				}
			}
			was, err := os.ReadFile(filepath.Join(st.Dir(), SavedFile))
			if err != nil {
				t.Fatal(err)
			}
			start := readSaved(t, st)
			if start[0].Vendor != "First" || !reflect.DeepEqual(start[0].Prompt, recipe("-p")) {
				t.Fatalf("%s, there %v: read at the start %+v", name, there, start[0])
			}
			if err := WriteSaved(st, Overlay{Agents: after}); err != nil {
				t.Fatal(err)
			}
			if got := readSaved(t, st); !reflect.DeepEqual(got, after) {
				t.Errorf("%s, there %v: a whole save:\n%+v\nwant\n%+v", name, there, got, after)
			}
			// catalog.json as it was: the save ended after the first document.
			if err := os.WriteFile(filepath.Join(st.Dir(), SavedFile), was, 0o600); err != nil {
				t.Fatal(err)
			}
			if got := readSaved(t, st); !reflect.DeepEqual(got, start) {
				t.Errorf("%s, there %v: a save cut short:\n%+v\nwant\n%+v", name, there, got, start)
			}
		}
	}
}

// The recipe alone changed, or taken away: catalog.json stays byte for byte,
// so what is kept beside it is the save.
func TestARecipeChangedAlone(t *testing.T) {
	st := openSaved(t)
	a := Agent{ID: "a", Name: "A", Command: []string{"one"}, Vendor: "First"}
	for _, vendor := range []string{"First", "Second", "", "Third"} {
		a.Vendor = vendor
		if err := WriteSaved(st, Overlay{Agents: []Agent{a}}); err != nil {
			t.Fatal(err)
		}
		if got := readSaved(t, st); len(got) != 1 || got[0].Vendor != vendor {
			t.Fatalf("vendor %q: %+v", vendor, got)
		}
	}
}

// Nothing kept beside makes no second document, and one that does not read
// is an error, never an agent short of what it had.
func TestTheSecondDocumentOnlyWhenNeeded(t *testing.T) {
	st := openSaved(t)
	if _, ok, err := ReadSaved(st.Load); ok || err != nil {
		t.Fatalf("nothing saved: %v %v", ok, err)
	}
	if err := WriteSaved(st, Overlay{Agents: []Agent{{ID: "a", Name: "A", Command: []string{"a"}}}}); err != nil {
		t.Fatal(err)
	}
	beside := filepath.Join(st.Dir(), MoreFile)
	if _, err := os.Stat(beside); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a second document for nothing: %v", err)
	}
	if err := os.WriteFile(beside, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadSaved(st.Load); err == nil || !strings.Contains(err.Error(), MoreFile) {
		t.Fatalf("a second document cut short: %v", err)
	}
}
