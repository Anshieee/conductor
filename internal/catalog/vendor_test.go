package catalog

import "testing"

// Every built-in agent names its vendor, the shell none, and an agent that
// names none is its built-in's (the same adapter's), so a stand-in for
// Claude Code is Anthropic's.
func TestEachAgentNamesItsVendor(t *testing.T) {
	want := map[string]string{"claude": "Anthropic", "codex": "OpenAI", "agy": "Google", "copilot": "GitHub"}
	for _, a := range Default().List() {
		switch {
		case a.ID == ShellID:
			if a.Vendor != "" || a.MadeBy() != "" {
				t.Errorf("the shell has a vendor: %q", a.MadeBy())
			}
		case a.Vendor == "":
			t.Errorf("%s names no vendor", a.ID)
		case want[a.ID] != "" && a.Vendor != want[a.ID]:
			t.Errorf("%s: vendor %q, want %q", a.ID, a.Vendor, want[a.ID])
		}
	}
	if got := (Agent{ID: "mine", Adapter: "claude"}).MadeBy(); got != "Anthropic" {
		t.Errorf("an agent of the claude adapter: %q", got)
	}
	if got := (Agent{ID: "mine", Adapter: "claude", Vendor: "Ours"}).MadeBy(); got != "Ours" {
		t.Errorf("a vendor of its own: %q", got)
	}
	if got := (Agent{ID: "mine"}).MadeBy(); got != "" {
		t.Errorf("an agent nothing is known of: %q", got)
	}
}

func TestVendorIsOneShortLine(t *testing.T) {
	for _, bad := range []string{"a\nb", " Acme", string(make([]byte, 61))} {
		if _, err := Load(File{DisableDefaults: true, Agents: []Agent{{ID: "x", Name: "x", Command: []string{"x"}, Vendor: bad}}}); err == nil {
			t.Errorf("vendor %q taken", bad)
		}
	}
}
