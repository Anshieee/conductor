package store

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// A document may hold what this Conductor has no field for: a newer one
// wrote it, and the person went back to this one (#1347). Load passes over
// it and Save puts it back into the document it writes (WithNewer), so this
// Conductor starts, and the newer one finds its own again when the person
// returns.
//
// So a new field needs no new version of its document, on two conditions,
// both of the Conductor that adds it: it takes a document whose other fields
// an older one changed since, and the older one does no harm by ignoring it.

// DecodeStored decodes the one JSON value of a document Conductor keeps,
// into v: DecodeStrict, but a field v has no place for is passed over.
func DecodeStored(b []byte, v any) error { return decode(b, v, false) }

// maxReplaced bounds what Save reads of the document it replaces.
const maxReplaced = 64 << 20

// replaced is the document a save is about to replace, nil when there is
// none that can be read. The caller holds s.mu.
func (s *Store) replaced(name string) []byte {
	path := filepath.Join(s.dir, name)
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() || fi.Size() > maxReplaced {
		return nil
	}
	old, _ := os.ReadFile(path)
	return old
}

// WithNewer is doc, which holds v as Encode writes it, with what old, the
// document it is to replace, holds and v's type has no field for. An old
// that is no document has nothing to keep.
func WithNewer(old, doc []byte, v any) []byte {
	t := reflect.TypeOf(v)
	if len(old) == 0 || t == nil || DecodeStrict(old, reflect.New(t).Interface()) == nil {
		return doc // nothing of a newer Conductor's, as nearly always
	}
	var was, is any
	if decodeTree(old, &was) != nil || decodeTree(doc, &is) != nil || !keepNewer(t, was, is) {
		return doc
	}
	if kept, err := Encode(is); err == nil {
		return kept
	}
	return doc
}

func decodeTree(b []byte, v *any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // a number stays as it is written
	return dec.Decode(v)
}

// keepNewer puts into is, a value of type t as it is about to be written,
// the members of was, the same value in the document replaced, that t has no
// field for, at every depth, and reports whether there was one. The entries
// of a map are matched by key and those of a list by entryNames: an entry
// removed takes what it held with it.
func keepNewer(t reflect.Type, was, is any) (kept bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if ownJSON(t) {
		return false
	}
	switch t.Kind() {
	case reflect.Struct:
		was, _ := was.(map[string]any)
		is, ok := is.(map[string]any)
		if !ok {
			return false
		}
		fields := jsonFields(t)
		for name, old := range was {
			ft, known := fields[strings.ToLower(name)] // as encoding/json matches a name
			switch now, there := is[name]; {
			case !known:
				is[name], kept = old, true
			case there:
				kept = keepNewer(ft, old, now) || kept
			}
		}
	case reflect.Map:
		was, _ := was.(map[string]any)
		is, _ := is.(map[string]any)
		for key, now := range is {
			if old, there := was[key]; there {
				kept = keepNewer(t.Elem(), old, now) || kept
			}
		}
	case reflect.Slice, reflect.Array:
		was, _ := was.([]any)
		is, _ := is.([]any)
		name := entryNames(t.Elem(), was, is)
		if name == nil {
			return false
		}
		named := map[string][]any{}
		for _, old := range was {
			named[name(old)] = append(named[name(old)], old)
		}
		for _, now := range is {
			if old := named[name(now)]; len(old) > 0 {
				named[name(now)] = old[1:]
				kept = keepNewer(t.Elem(), old[0], now) || kept
			}
		}
	}
	return kept
}

// identities are the members that say which entry of a list one is, the first
// that its type has and that every entry of both lists has a value of its own
// for: a pin is its session's, whatever its name.
var identities = []string{"id", "session", "crew", "name"}

// entryNames is how an entry of a list of t is told from the others, in the
// list as it was and as it is to be: by its identity or, for want of one, by
// all this Conductor knows of it, so an entry nobody changed is found. nil for
// a t that holds no member at any depth (a list of strings).
func entryNames(t reflect.Type, was, is []any) func(any) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if k := t.Kind(); ownJSON(t) || k != reflect.Struct && k != reflect.Map && k != reflect.Slice {
		return nil
	}
	if t.Kind() == reflect.Struct {
		fields := jsonFields(t)
		for _, key := range identities {
			if _, ok := fields[key]; ok && distinct(was, key) && distinct(is, key) {
				return func(v any) string { return fmt.Sprint(v.(map[string]any)[key]) }
			}
		}
	}
	return func(v any) string {
		b, err := json.Marshal(v)
		known := reflect.New(t)
		if err != nil || json.Unmarshal(b, known.Interface()) != nil {
			return ""
		}
		b, _ = json.Marshal(known.Interface())
		return string(b)
	}
}

// distinct reports whether every entry of the list has a value of its own for
// the member.
func distinct(list []any, key string) bool {
	seen := map[any]bool{}
	for _, v := range list {
		m, _ := v.(map[string]any)
		id := m[key]
		switch id.(type) {
		case string, json.Number:
		default:
			return false
		}
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

var (
	jsonMarshaler   = reflect.TypeFor[json.Marshaler]()
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textMarshaler   = reflect.TypeFor[encoding.TextMarshaler]()
)

// ownJSON reports whether t reads or writes its JSON itself, so its fields
// do not say what it knows (json.RawMessage, time.Time).
func ownJSON(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(jsonMarshaler) || p.Implements(jsonUnmarshaler) || p.Implements(textMarshaler)
}

// jsonFields is the types of the struct t's members in JSON, by lower-case
// name, an embedded struct's among them.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		in := f.Type
		if in.Kind() == reflect.Pointer {
			in = in.Elem()
		}
		switch {
		case tag == "-":
		case f.Anonymous && name == "" && in.Kind() == reflect.Struct:
			for n, ft := range jsonFields(in) {
				if _, own := fields[n]; !own {
					fields[n] = ft
				}
			}
		case f.IsExported():
			if name == "" {
				name = f.Name
			}
			fields[strings.ToLower(name)] = f.Type
		}
	}
	return fields
}
