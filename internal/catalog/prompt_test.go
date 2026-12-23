package catalog

import (
	"slices"
	"strings"
	"testing"
)

// An agent's prompt recipe (#1302): Claude Code, Codex and Antigravity have
// one, and no other built-in agent, whose first prompt is typed. It holds
// "{prompt}" once, a whole argument, a mark of one character that is no
// letter, digit or space, and one row's sign of an empty prompt. A saved override that says nothing takes the
// replaced agent's, {} turns it off, and a copy of a built-in agent saved
// before there was a recipe, the same program under its own id, has it.
func TestCatalogPromptRecipe(t *testing.T) {
	cat := Default()
	want := map[string][]string{"claude": {"claude", "do it", "❯", ""}, "codex": {"codex", "do it", "›", "? for shortcuts"}, "agy": {"agy", "-i", "do it", ">", "? for shortcuts"}}
	for _, a := range cat.List() {
		var got []string
		if a.Prompt != nil {
			got = append(append(slices.Clone(a.Command), a.Prompt.AtLaunch("do it")...), a.Prompt.Mark, a.Prompt.Empty)
		}
		if !slices.Equal(got, want[a.ID]) || a.ChangedPrompt() != nil || validate(a) != nil {
			t.Errorf("%s: %q, want %q (changed %+v)", a.ID, got, want[a.ID], a.ChangedPrompt())
		}
	}

	agent := func(id string, r *PromptRecipe) Agent {
		return Agent{ID: id, Name: id, Command: []string{"/opt/claude"}, Adapter: "claude", Prompt: r}
	}
	for _, r := range []*PromptRecipe{nil, {}, {Args: []string{PromptArg}}, {Mark: "›"}, {Args: []string{"--say", PromptArg}, Mark: "$", Empty: "no text"}} {
		if err := validate(agent("a", r)); err != nil {
			t.Errorf("%+v refused: %v", r, err)
		}
	}
	for _, r := range []*PromptRecipe{
		{Args: []string{"-i"}}, {Args: []string{PromptArg, PromptArg}}, {Args: []string{"-i=" + PromptArg}}, {Args: []string{"", PromptArg}},
		{Mark: "x"}, {Mark: "1"}, {Mark: " "}, {Mark: " "}, {Mark: ">>"}, {Mark: "\x1b"}, {Mark: "\xff"},
		{Empty: strings.Repeat("?", 201)}, {Empty: "two\nrows"},
	} {
		if err := validate(agent("a", r)); err == nil || !strings.Contains(err.Error(), "agent a: prompt:") {
			t.Errorf("%+v taken: %v", r, err)
		}
	}

	other := &PromptRecipe{Args: []string{"-p", PromptArg}, Empty: "no text"}
	stand := agent("stand-in", nil)
	stand.Command = []string{"/bin/cat"}
	if err := cat.ApplyOverlay(Overlay{Agents: []Agent{agent("claude", nil), agent("codex", &PromptRecipe{}), agent("claude-work", nil), agent("claude-own", other), stand}}); err != nil {
		t.Fatal(err)
	}
	for id, args := range map[string][]string{"claude": {"do it"}, "codex": nil, "claude-work": {"do it"}, "claude-own": {"-p", "do it"}, "stand-in": nil} {
		if a, _ := cat.Get(id); !slices.Equal(a.Prompt.AtLaunch("do it"), args) || (a.ChangedPrompt() != nil) != (id == "claude-own" || id == "codex") {
			t.Errorf("%s: %+v, want %q", id, a.Prompt, args)
		}
	}
	own, _ := cat.Get("claude-own")
	own.Copy().Prompt.Args[0] = "--changed"
	if other.Args[0] != "-p" || own.Prompt.Args[0] != "-p" || own.Copy().Prompt.Empty != "no text" {
		t.Fatal("a copy shares its arguments with the agent")
	}
}
