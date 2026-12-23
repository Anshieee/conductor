package export_test

import (
	"testing"

	"github.com/rocksolidlabs/conductor/internal/catalog"
	"github.com/rocksolidlabs/conductor/internal/export"
	"github.com/rocksolidlabs/conductor/internal/store"
)

// An archive holds each saved agent as it launches here, a hidden one and
// one only a newer Conductor can use (#1347) as they were saved, the last
// under the built-in's id too, and no agent keeps an export from being made.
func TestResolveCatalogKeepsWhatItCannotUse(t *testing.T) {
	base, err := catalog.Load(catalog.File{DisableDefaults: true, Agents: []catalog.Agent{{ID: "sh", Name: "Shell", Command: []string{"sh"}, Site: "https://example.com"}, {ID: "cat", Name: "Cat", Command: []string{"cat"}, Site: "https://example.org"}}})
	if err != nil {
		t.Fatal(err)
	}
	newer := catalog.Agent{ID: "sh", Name: "Newer", Command: []string{"sh"}, Signal: &catalog.Signal{Kind: "smoke"}}
	b, err := export.ResolveCatalog(catalog.Overlay{Agents: []catalog.Agent{newer, {ID: "cat", Name: "Mine", Command: []string{"cat"}}, {ID: "gone", Name: "Gone", Command: []string{"gone"}}}, Hidden: []string{"gone"}}, base)
	if err != nil {
		t.Fatal(err)
	}
	var got catalog.Overlay
	if err := store.DecodeStrict(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Agents) != 3 || got.Agents[0].Name != "Newer" || got.Agents[0].Signal.Kind != "smoke" || got.Agents[0].Site != "" ||
		got.Agents[1].Name != "Mine" || got.Agents[1].Site != "https://example.org" || got.Agents[2].Name != "Gone" || len(got.Hidden) != 1 {
		t.Fatalf("the archive's catalog: %s", b)
	}
}
