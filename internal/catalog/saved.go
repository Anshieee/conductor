package catalog

import (
	"reflect"
	"slices"

	"github.com/rocksolidlabs/conductor/internal/store"
)

// The saved agents are two documents. SavedFile is the overlay as
// v0.7.0-rc.27 and every Conductor before read it: one member they do not know
// in it, and none of them starts (#1347). MoreFile beside it keeps what it
// leaves out, so a person who goes back finds the agents they saved, and on
// their return all there is of them. From v0.7.0-rc.35 on a new field may go
// into SavedFile itself: store.Store.Load passes over what it does not know and
// Save keeps it.
const (
	SavedFile = "catalog.json"
	MoreFile  = "catalog-more.json"
)

// more is what MoreFile keeps of a saved agent, and which agent that is: the
// id, and the program and the adapter its recipes are of, since a person who
// went back may have made another agent under the id.
type more struct {
	ID        string        `json:"id"`
	Program   string        `json:"program"`
	Adapter   string        `json:"adapter,omitempty"`
	Vendor    string        `json:"vendor,omitempty"`
	Prompt    *PromptRecipe `json:"prompt,omitempty"`
	Questions []Question    `json:"questions,omitempty"` // all of them, when SavedFile leaves one out
}

type moreFile struct {
	Agents []more `json:"agents"`
}

// of reports whether m is what is kept of a.
func (m more) of(a Agent) bool {
	return m.ID == a.ID && m.Adapter == a.Adapter && len(a.Command) > 0 && m.Program == a.Command[0]
}

// split is a as SavedFile holds it and what MoreFile keeps of it, if anything. A
// question answered in its terminal alone goes whole: a Conductor without
// the field would offer answers for it.
func (a Agent) split() (Agent, more, bool) {
	m := more{ID: a.ID, Adapter: a.Adapter, Vendor: a.Vendor, Prompt: a.Prompt}
	if len(a.Command) > 0 {
		m.Program = a.Command[0]
	}
	if old := olderQuestions(a.Questions); len(old) < len(a.Questions) {
		m.Questions, a.Questions = a.Questions, old
	}
	a.Vendor, a.Prompt = "", nil
	return a, m, m.Vendor != "" || m.Prompt != nil || m.Questions != nil
}

// olderQuestions is the questions SavedFile holds of qs, nil for none.
func olderQuestions(qs []Question) []Question {
	var out []Question
	for _, q := range qs {
		if !q.InTerminal && len(q.ActiveForms) == 0 {
			out = append(out, q)
		}
	}
	return out
}

// with is a, read from SavedFile, with what m keeps of it. What a has itself is
// its own (an export's archive holds it whole), and so are questions that are
// no longer those m's were.
func (a Agent) with(m more) Agent {
	if a.Vendor == "" {
		a.Vendor = m.Vendor
	}
	if a.Prompt == nil {
		a.Prompt = m.Prompt
	}
	if m.Questions != nil && reflect.DeepEqual(a.Questions, olderQuestions(m.Questions)) {
		a.Questions = m.Questions
	}
	return a
}

// ReadSaved is the saved agents, false when none were ever saved, each
// document read by read (store.Store.Load, or one like it).
func ReadSaved(read func(name string, v any) (bool, error)) (Overlay, bool, error) {
	var o Overlay
	var kept moreFile
	if ok, err := read(SavedFile, &o); err != nil || !ok {
		return Overlay{}, false, err
	}
	if _, err := read(MoreFile, &kept); err != nil {
		return Overlay{}, false, err
	}
	for i, a := range o.Agents {
		if j := slices.IndexFunc(kept.Agents, func(m more) bool { return m.of(a) }); j >= 0 {
			o.Agents[i] = a.with(kept.Agents[j])
		}
	}
	return o, true, nil
}

// WriteSaved saves o in st, MoreFile first. Until SavedFile is replaced the agents
// are the ones it has, so what is kept of one that o has no more stays for
// this save, and a save that stops between the two leaves them whole.
func WriteSaved(st *store.Store, o Overlay) error {
	var was Overlay
	var had, keep moreFile
	if _, err := st.Load(SavedFile, &was); err != nil {
		return err
	}
	if _, err := st.Load(MoreFile, &had); err != nil {
		return err
	}
	o.Agents = slices.Clone(o.Agents)
	for i, a := range o.Agents {
		plain, m, some := a.split()
		if o.Agents[i] = plain; some {
			keep.Agents = append(keep.Agents, m)
		}
	}
	for _, m := range had.Agents {
		if slices.ContainsFunc(was.Agents, m.of) && !slices.ContainsFunc(o.Agents, m.of) {
			keep.Agents = append(keep.Agents, m)
		}
	}
	if len(keep.Agents)+len(had.Agents) > 0 {
		if keep.Agents == nil {
			keep.Agents = []more{}
		}
		if err := st.Save(MoreFile, keep); err != nil {
			return err
		}
	}
	return st.Save(SavedFile, o)
}
