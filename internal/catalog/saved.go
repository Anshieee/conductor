package catalog

import "slices"

// MoreFile is the document beside catalog.json that keeps what the saved
// agents have and v0.7.0-rc.27 and every Conductor before it refuse to read:
// one agent saved with a vendor in catalog.json, and none of them starts
// (#1347). So a person who goes back finds the agents they saved, and what
// those Conductors do not know is here when the person returns. From
// v0.7.0-rc.35 on a field may go into catalog.json itself: store.Store.Load
// passes over what it does not know, and Save keeps it.
const MoreFile = "catalog-more.json"

// More is MoreFile's document: by the agent's id, its vendor and its prompt
// recipe.
type More map[string]struct {
	Vendor string        `json:"vendor,omitempty"`
	Prompt *PromptRecipe `json:"prompt,omitempty"`
}

// Split is o as its two documents hold it: without what goes to MoreFile,
// and that. o is not changed.
func (o Overlay) Split() (Overlay, More) {
	more := More{}
	o.Agents = slices.Clone(o.Agents)
	for i, a := range o.Agents {
		m := more[a.ID]
		if m.Vendor, m.Prompt = a.Vendor, a.Prompt; m.Vendor != "" || m.Prompt != nil {
			more[a.ID] = m
		}
		o.Agents[i].Vendor, o.Agents[i].Prompt = "", nil
	}
	return o, more
}

// With is o with what m keeps of its agents. What an agent has itself, as
// the archive of an export writes it, is its own. o is not changed.
func (o Overlay) With(m More) Overlay {
	o.Agents = slices.Clone(o.Agents)
	for i, a := range o.Agents {
		if a.Vendor == "" {
			o.Agents[i].Vendor = m[a.ID].Vendor
		}
		if a.Prompt == nil {
			o.Agents[i].Prompt = m[a.ID].Prompt.clone()
		}
	}
	return o
}
