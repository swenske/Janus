package settingscompat

import (
	"encoding"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"
)

// GoKeys lists every key of a document encoding/json reads into a value
// of type t: its fields' paths, by their json names (embedded structs'
// fields are their parent's), lists and maps transparent. A type that
// decodes itself (json.Unmarshaler, time.Time...) is a leaf.
func GoKeys(t reflect.Type) []string {
	var out []string
	var walk func(t reflect.Type, prefix string, seen []reflect.Type)
	walk = func(t reflect.Type, prefix string, seen []reflect.Type) {
		t = elem(t)
		if t.Kind() != reflect.Struct || leaf(t) || slices.Contains(seen, t) {
			return
		}
		seen = append(seen, t)
		for _, f := range jsonFields(t) {
			key := prefix + f.name
			out = append(out, key)
			walk(f.typ, key+".", seen)
		}
	}
	walk(t, "", nil)
	slices.Sort(out)
	return slices.Compact(out)
}

// GoUsed lists the keys a JSON document of type t uses: those whose
// value isn't the zero value (null, false, 0, "", [] or {}). A key t
// doesn't have - written by a newer release - is listed as it is.
func GoUsed(data []byte, t reflect.Type) ([]string, error) {
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	var out []string
	var walk func(v any, t reflect.Type, prefix string)
	walk = func(v any, t reflect.Type, prefix string) {
		for t != nil && t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		switch v := v.(type) {
		case []any:
			var it reflect.Type
			if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
				it = t.Elem()
			}
			for _, item := range v {
				walk(item, it, prefix)
			}
		case map[string]any:
			if t != nil && t.Kind() == reflect.Map && !leaf(t) { // its keys are data
				for _, item := range v {
					if !zero(item) {
						walk(item, t.Elem(), prefix)
					}
				}
				return
			}
			var fields []jsonField
			if t != nil && t.Kind() == reflect.Struct && !leaf(t) {
				fields = jsonFields(t)
			}
			for name, item := range v {
				if zero(item) {
					continue
				}
				// encoding/json matches a key case-insensitively.
				i := slices.IndexFunc(fields, func(f jsonField) bool { return strings.EqualFold(f.name, name) })
				var ft reflect.Type
				if i >= 0 {
					name, ft = fields[i].name, fields[i].typ
				}
				key := prefix + name
				out = append(out, key)
				if i >= 0 && leaf(elem(ft)) {
					continue
				}
				walk(item, ft, key+".")
			}
		}
	}
	walk(doc, t, "")
	slices.Sort(out)
	return slices.Compact(out), nil
}

type jsonField struct {
	name string
	typ  reflect.Type
}

// jsonFields are the fields encoding/json reads in struct t.
func jsonFields(t reflect.Type) []jsonField {
	var out []jsonField
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && elem(f.Type).Kind() == reflect.Struct {
			out = append(out, jsonFields(elem(f.Type))...)
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out = append(out, jsonField{name, f.Type})
	}
	return out
}

// elem is what t points to, or lists, or maps to: the type of the
// values a key's document holds.
func elem(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer || ((t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && t.Elem().Kind() != reflect.Uint8) || t.Kind() == reflect.Map {
		if leaf(t) {
			return t
		}
		t = t.Elem()
	}
	return t
}

var (
	unmarshaler     = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// leaf reports whether t decodes itself, or is time's.
func leaf(t reflect.Type) bool {
	if t == reflect.TypeFor[time.Time]() || t == reflect.TypeFor[time.Duration]() {
		return true
	}
	return t.Implements(unmarshaler) || reflect.PointerTo(t).Implements(unmarshaler) ||
		t.Implements(textUnmarshaler) || reflect.PointerTo(t).Implements(textUnmarshaler)
}

// zero reports whether a decoded JSON value is its type's zero value.
func zero(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case bool:
		return !v
	case float64:
		return v == 0
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}
