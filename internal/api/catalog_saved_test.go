package api

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rocksolidlabs/conductor/internal/catalog"
	"github.com/rocksolidlabs/conductor/internal/store"
)

// What v0.7.0-rc.27 refuses to read in catalog.json, and would not start
// for, is saved beside it and read back with it, so a person who goes back
// finds the agents they saved, and on their return what that Conductor does
// not know, over what they changed there; an agent they removed there takes
// its own with it at the next save (#1347).
func TestTheSavedAgentsAreReadByTheConductorBefore(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mine := catalog.Agent{ID: "mine", Name: "Mine", Command: []string{"mine"}, Vendor: "Me", Prompt: &catalog.PromptRecipe{Args: []string{"--ask", catalog.PromptArg}}}
	gone := catalog.Agent{ID: "gone", Name: "Gone", Command: []string{"gone"}, Vendor: "Them"}
	if err := saveOverlay(st, catalog.Overlay{Agents: []catalog.Agent{mine, gone}, Hidden: []string{"aider"}}); err != nil {
		t.Fatal(err)
	}
	file := func(name string) string {
		b, err := os.ReadFile(filepath.Join(st.Dir(), name))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(b)
	}
	saved := file(catalogFile)
	if strings.Contains(saved, "vendor") || strings.Contains(saved, "prompt") || !strings.Contains(saved, `"hidden"`) {
		t.Fatalf("catalog.json: %s", saved)
	}
	// There: one agent changed, one removed, the file beside untouched.
	if err := os.WriteFile(filepath.Join(st.Dir(), catalogFile), []byte(`{"agents":[{"id":"mine","name":"Renamed there","command":["mine"],"allowArgs":false}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mine.Name = "Renamed there"
	_, ov, err := loadCatalog(st, catalog.Catalog{}.Clone())
	if err != nil || !reflect.DeepEqual(ov.Agents, []catalog.Agent{mine}) {
		t.Fatalf("read back: %v %+v", err, ov)
	}
	if err := saveOverlay(st, ov); err != nil {
		t.Fatal(err)
	}
	if more := file(catalog.MoreFile); strings.Contains(more, "gone") || !strings.Contains(more, "Me") {
		t.Fatalf("beside it: %s", more)
	}
	// Nothing to keep beside it: no file.
	mine.Vendor, mine.Prompt = "", nil
	if err := saveOverlay(st, catalog.Overlay{Agents: []catalog.Agent{mine}}); err != nil {
		t.Fatal(err)
	}
	if more := file(catalog.MoreFile); more != "" {
		t.Fatalf("left beside it: %s", more)
	}
}
