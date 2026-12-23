package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type keptAgent struct {
	ID   string            `json:"id"`
	Env  map[string]string `json:"env,omitempty"`
	Yolo *struct {
		Args []string `json:"args,omitempty"`
	} `json:"yolo,omitempty"`
}

type keptStamp struct {
	Rev int       `json:"rev"`
	At  time.Time `json:"at,omitzero"`
}

type keptDoc struct {
	keptStamp
	Agents  []keptAgent          `json:"agents"`
	Members []*keptMember        `json:"members,omitempty"`
	ByID    map[string]keptAgent `json:"byId,omitempty"`
	Answers []struct {
		Keys string `json:"keys"`
	} `json:"answers,omitempty"`
	Raw  json.RawMessage `json:"raw,omitempty"`
	Note string          `json:"note,omitempty"`
}

type keptMember struct {
	Name string `json:"name"`
	Goal string `json:"goal,omitempty"`
}

// tree is the document name as any JSON, for a comparison of the whole.
func tree(t *testing.T, s *Store, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.Dir(), name))
	if err != nil {
		t.Fatal(err)
	}
	return normal(t, string(b))
}

func normal(t *testing.T, doc string) string {
	t.Helper()
	var v any
	if err := decodeTree([]byte(doc), &v); err != nil {
		t.Fatalf("%v: %s", err, doc)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// What a newer Conductor wrote and this one has no field for is passed over
// by a load and still in the document after a save, at the top, in an entry
// of a list by its id or name or, where nothing names it, while it is
// unchanged, in a map's entry and in an object below them, a number as it was
// written. What this one changed is as it changed it, and
// what it removed takes with it what it held.
func TestWhatANewerConductorWroteIsKept(t *testing.T) {
	s, _ := Open(t.TempDir())
	writeRaw(t, s, "c.json", `{
		"theme": {"dark": true}, "big": 12345678901234567890, "rev": 1, "at": "2026-12-23T07:00:00Z", "note": "gone",
		"agents": [
			{"id": "a", "vendor": "Aider", "env": {"K": "v"}, "yolo": {"args": ["-y"], "ask": "never"}},
			{"id": "b", "vendor": "removed with b"},
			{"id": "c", "yolo": {"ask": "gone with yolo"}}],
		"members": [{"name": "lead", "goal": "ship", "place": "top"}],
		"byId": {"x": {"id": "x", "vendor": "X"}, "y": {"id": "y", "vendor": "removed with y"}},
		"answers": [{"keys": "1", "hint": "one"}, {"keys": "2", "hint": "changed here"}, {"keys": "3", "hint": "three"}],
		"raw": {"was": 1}
	}`)
	var d keptDoc
	if ok, err := s.Load("c.json", &d); !ok || err != nil || d.Rev != 1 || len(d.Agents) != 3 || d.Agents[0].Yolo.Args[0] != "-y" {
		t.Fatalf("the load: %v %v %+v", ok, err, d)
	}
	d.Rev, d.Note = 2, ""
	d.Agents = []keptAgent{{ID: "new"}, d.Agents[2], d.Agents[0]}
	d.Agents[1].Yolo = nil
	d.Agents[2].Env = map[string]string{"K": "changed"}
	d.Members[0].Goal = "rest"
	delete(d.ByID, "y")
	d.Answers[1].Keys = "9" // nothing names it: it is no longer the one it was
	d.Raw = json.RawMessage(`{"now":2}`)
	if err := s.Save("c.json", d); err != nil {
		t.Fatal(err)
	}
	want := normal(t, `{
		"theme": {"dark": true}, "big": 12345678901234567890, "rev": 2, "at": "2026-12-23T07:00:00Z",
		"agents": [
			{"id": "new"},
			{"id": "c"},
			{"id": "a", "vendor": "Aider", "env": {"K": "changed"}, "yolo": {"args": ["-y"], "ask": "never"}}],
		"members": [{"name": "lead", "goal": "rest", "place": "top"}],
		"byId": {"x": {"id": "x", "vendor": "X"}},
		"answers": [{"keys": "1", "hint": "one"}, {"keys": "9"}, {"keys": "3", "hint": "three"}],
		"raw": {"now": 2}
	}`)
	if got := tree(t, s, "c.json"); got != want {
		t.Fatalf("after a save\n got %s\nwant %s", got, want)
	}
}

// A document with nothing of a newer Conductor's is written as it always
// was, byte for byte; a name in other letters is the field it is read as,
// never kept beside it; and one that does not read is replaced.
func TestASaveWithNothingToKeep(t *testing.T) {
	d := keptDoc{keptStamp: keptStamp{Rev: 3}, Agents: []keptAgent{{ID: "a"}}, Note: "<new>"}
	want, err := Encode(d)
	if err != nil {
		t.Fatal(err)
	}
	for name, was := range map[string]string{
		"none":          "",
		"ours":          `{"rev":1,"agents":[{"id":"a"}],"note":"old"}`,
		"other letters": `{"rev":1,"agents":[],"Note":"old"}`,
		"no document":   `{"rev":1,"theme":`,
		"another shape": `["theme"]`,
	} {
		s, _ := Open(t.TempDir())
		if was != "" {
			writeRaw(t, s, "c.json", was)
		}
		if err := s.Save("c.json", d); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, err := os.ReadFile(filepath.Join(s.Dir(), "c.json")); err != nil || string(got) != string(want) {
			t.Errorf("%s: %v\n got %s\nwant %s", name, err, got, want)
		}
	}
}

// What a newer Conductor wrote of one entry never lands on another: pins of
// one name are each their session's, entries of one id are told by all that
// is known of them, and an entry taken out takes its own along.
func TestWhatIsKeptStaysOnItsEntry(t *testing.T) {
	type pin struct {
		Session string `json:"session"`
		Name    string `json:"name"`
	}
	type step struct {
		ID string `json:"id"`
		At int    `json:"at"`
	}
	type doc struct {
		Pins  []pin      `json:"pins"`
		Steps []step     `json:"steps"`
		Notes [][]string `json:"notes,omitempty"`
	}
	s, _ := Open(t.TempDir())
	writeRaw(t, s, "c.json", `{
		"pins": [{"session": "s1", "name": "build", "colour": "red"}, {"session": "s2", "name": "build", "colour": "blue"}, {"session": "s3", "name": "", "colour": "teal"}],
		"steps": [{"id": "x", "at": 1, "by": "one"}, {"id": "x", "at": 2, "by": "two"}, {"id": "y", "at": 3, "by": "three"}]
	}`)
	if err := s.Save("c.json", doc{Pins: []pin{{"s3", "renamed"}, {"s1", "build"}}, Steps: []step{{"x", 2}, {"y", 4}}}); err != nil {
		t.Fatal(err)
	}
	want := normal(t, `{
		"pins": [{"session": "s3", "name": "renamed", "colour": "teal"}, {"session": "s1", "name": "build", "colour": "red"}],
		"steps": [{"id": "x", "at": 2, "by": "two"}, {"id": "y", "at": 4}]
	}`)
	if got := tree(t, s, "c.json"); got != want {
		t.Fatalf("after a save\n got %s\nwant %s", got, want)
	}
}

// A document that only what a newer Conductor wrote takes past its reader's
// limit is refused, and the one there left as it was: written, nothing would
// read it, and without that, it would be lost.
func TestASavePastTheReadersLimitIsRefused(t *testing.T) {
	s, _ := Open(t.TempDir())
	was := `{"rev":1,"agents":[],"theme":"` + strings.Repeat("x", 300) + `"}`
	writeRaw(t, s, "c.json", was)
	next := keptDoc{keptStamp: keptStamp{Rev: 2}, Agents: []keptAgent{}}
	if err := s.SaveWithin("c.json", next, 200); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("past the limit: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Dir(), "c.json")); string(b) != was {
		t.Fatalf("the document there: %s", b)
	}
	if err := s.SaveWithin("c.json", next, 1000); err != nil || !strings.Contains(tree(t, s, "c.json"), "xxx") {
		t.Fatalf("within the limit: %v", err)
	}
}
