// Package settingscompat tells whether a release can read the settings a
// node keeps on STATE - which both A/B slots share - and which options it
// would miss (#771): before Rollback or Upgrade boots a release that
// doesn't know an option the node uses, before the Controller or janusctl
// sends a node an option it doesn't know.
//
// An option is a key of a stored settings document: the path of a field
// from the document's root, lists and maps transparent
// ("interfaces.dummy"), and, for an enum field, each value it may take
// ("interfaces.mode=ADDRESSING_MODE_STATIC"). Keys come from the types
// themselves (protoreflect, Go reflection over json tags) - never a list
// kept by hand: adding a field to a stored document adds its key.
//
// A document uses a key when its value isn't the zero value: a set proto
// field, a non-zero JSON value. A new option's zero value must therefore
// mean what its absence means - what an older release does without it.
//
// What a release knows: what its image says (image.json's "settings",
// written by hack/extpack from the same tree), else - a release from
// before that - the history of the proto documents' fields
// (history.json, hack/settingshistory), by its version. The Go-struct
// documents of such a release aren't known: its readers drop what they
// don't know, the rest of the document still read.
package settingscompat

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// whats say what each settings document is (internal/settingscompat/
// stored lists them).
var whats = map[string]string{
	"network":        "the network configuration",
	"letsencrypt":    "the Let's Encrypt settings",
	"acme-path":      "the path to Let's Encrypt",
	"metrics":        "the Janus exporter's settings",
	"node-exporter":  "node_exporter's settings",
	"console":        "the console budget",
	"log-forwarding": "the log forwarding",
	"cluster":        "the cluster membership",
	"sysctl":         "the kernel parameters",
	"security":       "the security policy",
	"waf":            "the waf policy",
}

// What says what settings document doc is, for a person: "the network
// configuration".
func What(doc string) string {
	if w, ok := whats[doc]; ok {
		return w
	}
	return doc
}

// Schema is, by document, the keys a release reads in it. A document
// that isn't there is one whose keys aren't known: nothing in it is
// checked.
type Schema map[string][]string

// Flatten lists s as "document:key" strings, sorted (VersionResponse.
// settings).
func (s Schema) Flatten() []string {
	var out []string
	for doc, keys := range s {
		for _, k := range keys {
			out = append(out, doc+":"+k)
		}
	}
	slices.Sort(out)
	return out
}

// Unflatten is Flatten's inverse; nil for an empty list - a node that
// doesn't say.
func Unflatten(flat []string) Schema {
	if len(flat) == 0 {
		return nil
	}
	s := Schema{}
	for _, f := range flat {
		doc, key, ok := strings.Cut(f, ":")
		if ok && doc != "" && key != "" {
			s[doc] = append(s[doc], key)
		}
	}
	for doc := range s {
		slices.Sort(s[doc])
		s[doc] = slices.Compact(s[doc])
	}
	return s
}

// Knows reports whether s knows key of document doc; ok is false when s
// doesn't say anything of doc.
func (s Schema) Knows(doc, key string) (known, ok bool) {
	keys, ok := s[doc]
	if !ok {
		return false, false
	}
	_, found := slices.BinarySearch(keys, key)
	return found, true
}

// Missing is, by document, the keys used that known doesn't know -
// documents known says nothing of left out. A key whose parent is
// missing too isn't listed: "interfaces.vlan" says "interfaces.vlan.id"
// as well.
func Missing(used map[string][]string, known Schema) map[string][]string {
	out := map[string][]string{}
	for doc, keys := range used {
		knownKeys, ok := known[doc]
		if !ok {
			continue
		}
		have := map[string]bool{}
		for _, k := range knownKeys {
			have[k] = true
		}
		var miss []string
		for _, k := range keys {
			if !have[k] {
				miss = append(miss, k)
			}
		}
		if miss = topmost(miss); len(miss) > 0 {
			out[doc] = miss
		}
	}
	return out
}

// topmost keeps the keys none of whose parents is in keys.
func topmost(keys []string) []string {
	set := map[string]bool{}
	for _, k := range keys {
		set[k] = true
	}
	var out []string
	for _, k := range keys {
		if !set[k] {
			continue
		}
		parent := false
		for p := range parents(k) {
			if set[p] {
				parent = true
				break
			}
		}
		if !parent {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// parents yields key's ancestors: "a.b=X" has "a.b" and "a", "a.b.c" has
// "a.b" and "a".
func parents(key string) func(func(string) bool) {
	return func(yield func(string) bool) {
		k := key
		if i := strings.IndexByte(k, '='); i >= 0 {
			k = k[:i]
			if !yield(k) {
				return
			}
		}
		for {
			i := strings.LastIndexByte(k, '.')
			if i < 0 {
				return
			}
			k = k[:i]
			if !yield(k) {
				return
			}
		}
	}
}

// ProtoKeys lists every key of the proto message md: its fields'
// paths, and each enum value of its enum fields. Well-known types
// (google.protobuf.*) are leaves.
func ProtoKeys(md protoreflect.MessageDescriptor) []string {
	var out []string
	var walk func(md protoreflect.MessageDescriptor, prefix string, seen []protoreflect.FullName)
	walk = func(md protoreflect.MessageDescriptor, prefix string, seen []protoreflect.FullName) {
		if slices.Contains(seen, md.FullName()) { // recursive: once
			return
		}
		seen = append(seen, md.FullName())
		fields := md.Fields()
		for i := range fields.Len() {
			fd := fields.Get(i)
			key := prefix + string(fd.Name())
			out = append(out, key)
			if fd.IsMap() {
				fd = fd.MapValue()
			}
			switch fd.Kind() {
			case protoreflect.EnumKind:
				values := fd.Enum().Values()
				for j := range values.Len() {
					if v := values.Get(j); v.Number() != 0 { // 0: the field unset
						out = append(out, key+"="+string(v.Name()))
					}
				}
			case protoreflect.MessageKind, protoreflect.GroupKind:
				if !wellKnown(fd.Message()) {
					walk(fd.Message(), key+".", seen)
				}
			}
		}
	}
	walk(md, "", nil)
	slices.Sort(out)
	return slices.Compact(out)
}

// ProtoUsed lists the keys message m uses: its set fields, and the
// values of its set enum fields - a number the type doesn't name as
// "path=<number>".
func ProtoUsed(m protoreflect.Message) []string {
	var out []string
	var walk func(m protoreflect.Message, prefix string)
	value := func(fd protoreflect.FieldDescriptor, key string, v protoreflect.Value) {
		switch fd.Kind() {
		case protoreflect.EnumKind:
			if n := v.Enum(); n != 0 {
				name := fmt.Sprint(int32(n))
				if ev := fd.Enum().Values().ByNumber(n); ev != nil {
					name = string(ev.Name())
				}
				out = append(out, key+"="+name)
			}
		case protoreflect.MessageKind, protoreflect.GroupKind:
			if !wellKnown(fd.Message()) {
				walk(v.Message(), key+".")
			}
		}
	}
	walk = func(m protoreflect.Message, prefix string) {
		m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			key := prefix + string(fd.Name())
			out = append(out, key)
			switch {
			case fd.IsList():
				l := v.List()
				for i := range l.Len() {
					value(fd, key, l.Get(i))
				}
			case fd.IsMap():
				v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
					value(fd.MapValue(), key, mv)
					return true
				})
			default:
				value(fd, key, v)
			}
			return true
		})
	}
	walk(m, "")
	slices.Sort(out)
	return slices.Compact(out)
}

func wellKnown(md protoreflect.MessageDescriptor) bool {
	return md.ParentFile().Package() == "google.protobuf"
}

// Describe says missing, by document - "the network configuration's
// interfaces.dummy; the metrics settings' address" - each document named
// by what, sorted by name.
func Describe(missing map[string][]string, what func(doc string) string) string {
	docs := make([]string, 0, len(missing))
	for doc := range missing {
		docs = append(docs, doc)
	}
	slices.SortFunc(docs, func(a, b string) int { return cmp.Compare(a, b) })
	parts := make([]string, 0, len(docs))
	for _, doc := range docs {
		parts = append(parts, fmt.Sprintf("%s: %s", what(doc), strings.Join(missing[doc], ", ")))
	}
	return strings.Join(parts, "; ")
}

// Loss says what a release that knows known would lose of the settings
// used, for a person - "settings this node uses (the network
// configuration: interfaces.dummy): it would boot without them, and
// without the rest of the network configuration - it reads it whole or
// not at all" -, whose saying whose they are ("this node uses") and
// strict which documents the release reads whole or not at all. "" when
// it knows them all.
func Loss(used map[string][]string, known Schema, strict func(doc string) bool, whose string) string {
	missing := Missing(used, known)
	if len(missing) == 0 {
		return ""
	}
	var whole []string
	for doc := range missing {
		if strict(doc) {
			whole = append(whole, What(doc))
		}
	}
	slices.Sort(whole)
	consequence := "it would boot without them"
	if len(whole) > 0 {
		pronoun := "it"
		if len(whole) > 1 {
			pronoun = "each"
		}
		consequence = fmt.Sprintf("it would boot without them, and without the rest of %s - it reads %s whole or not at all", strings.Join(whole, " and "), pronoun)
	}
	return fmt.Sprintf("settings %s (%s): %s", whose, Describe(missing, What), consequence)
}
