package catalog

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"strings"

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
	ID      string `json:"id"`
	Program string `json:"program"`
	Adapter string `json:"adapter,omitempty"`
	// As is the digest of the agent in SavedFile it was kept with. One that
	// person changed since has another, and what is kept is still its.
	As string `json:"as"`

	Vendor    string        `json:"vendor,omitempty"`
	Prompt    *PromptRecipe `json:"prompt,omitempty"`
	Questions []Question    `json:"questions,omitempty"` // all of them, when SavedFile leaves one out
	// Protocol is in SavedFile too: the Agents page of v0.7.0-rc.27 saves a
	// copy of an agent without it.
	Protocol *ProtocolRecipe `json:"protocol,omitempty"`
}

type moreFile struct {
	Agents []more `json:"agents"`
}

// program is what the command of a runs: its first element, and with it the
// one after when that is no flag, the script of an interpreter.
func (a Agent) program() string {
	if len(a.Command) > 1 && !strings.HasPrefix(a.Command[1], "-") {
		return a.Command[0] + " " + a.Command[1]
	}
	return strings.Join(a.Command[:min(1, len(a.Command))], "")
}

// digest is a, as SavedFile holds it, in one word.
func (a Agent) digest() string {
	b, _ := store.Encode(a) // plain data: it always encodes
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// of reports whether m was kept of the agent a is.
func (m more) of(a Agent) bool {
	return m.ID == a.ID && m.Adapter == a.Adapter && m.Program == a.program()
}

// find is what f keeps of a, read from SavedFile: what was kept with a as it
// is, else the first kept of it, the newest.
func (f moreFile) find(a Agent) (more, bool) {
	as, first := a.digest(), -1
	for i, m := range f.Agents {
		switch {
		case !m.of(a):
		case m.As == as:
			return m, true
		case first < 0:
			first = i
		}
	}
	if first < 0 {
		return more{}, false
	}
	return f.Agents[first], true
}

// split is a as SavedFile holds it and what MoreFile keeps of it, and whether
// that is anything. A question answered in its terminal alone goes whole: a
// Conductor without the field would offer answers for it.
func (a Agent) split() (Agent, more, bool) {
	m := more{ID: a.ID, Program: a.program(), Adapter: a.Adapter, Vendor: a.Vendor, Prompt: a.Prompt, Protocol: a.Protocol}
	if old := olderQuestions(a.Questions); len(old) < len(a.Questions) {
		m.Questions, a.Questions = a.Questions, old
	}
	a.Vendor, a.Prompt = "", nil
	m.As = a.digest()
	return a, m, m.Vendor != "" || m.Prompt != nil || m.Questions != nil || m.Protocol != nil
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
	if a.Protocol == nil {
		a.Protocol = m.Protocol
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
		if m, ok := kept.find(a); ok {
			o.Agents[i] = a.with(m)
		}
	}
	return o, true, nil
}

// WriteSaved saves o in st, MoreFile first. The agents are the ones SavedFile
// has until it is replaced, so what is kept of those stays beside for this
// save, and one that stops between the two documents changes no agent.
func WriteSaved(st *store.Store, o Overlay) error {
	var was Overlay
	var had, keep moreFile
	if _, err := st.Load(SavedFile, &was); err != nil {
		return err
	}
	if _, err := st.Load(MoreFile, &had); err != nil {
		return err
	}
	var there []more
	for _, a := range was.Agents {
		if m, ok := had.find(a); ok {
			m.As = a.digest()
			there = append(there, m)
		}
	}
	o.Agents = slices.Clone(o.Agents)
	for i, a := range o.Agents {
		plain, m, some := a.split()
		o.Agents[i] = plain
		// One SavedFile goes on holding as it is has what is kept of it
		// changed here and now; nothing kept of one is said, while what was
		// is still beside it.
		there = slices.DeleteFunc(there, func(t more) bool { return t.of(plain) && t.As == m.As })
		if some || slices.ContainsFunc(there, func(t more) bool { return t.of(plain) }) {
			keep.Agents = append(keep.Agents, m)
		}
	}
	if keep.Agents = append(keep.Agents, there...); len(keep.Agents)+len(had.Agents) > 0 {
		if keep.Agents == nil {
			keep.Agents = []more{}
		}
		if err := st.Save(MoreFile, keep); err != nil {
			return err
		}
	}
	return st.Save(SavedFile, o)
}
