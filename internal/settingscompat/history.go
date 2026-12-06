package settingscompat

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"

	"github.com/swenske/Janus/internal/calver"
)

// history.json: what the releases from before image.json said its
// settings knew of the proto documents - generated from each release
// tag's protos by hack/settingshistory, then frozen: every later release
// says it itself.
//
//go:embed history.json
var historyJSON []byte

// History is history.json.
type History struct {
	// Releases are the releases it covers, oldest first.
	Releases []string `json:"releases"`
	// Documents are, by document, when each key was known: from the
	// release Since to Until (the newest release when empty).
	Documents map[string]map[string]Span `json:"documents"`
	// LenientSince is, by document, the first release that read it
	// leniently - leaving out what it didn't know; a release before it
	// reads none of the document when one key is unknown.
	LenientSince map[string]string `json:"lenient_since,omitempty"`
}

// Span is the releases a key was known in.
type Span struct {
	Since string `json:"since"`
	Until string `json:"until,omitempty"`
}

var history = func() *History {
	var h History
	if err := json.Unmarshal(historyJSON, &h); err != nil {
		panic("settingscompat: history.json: " + err.Error())
	}
	return &h
}()

// TheHistory is the history embedded in this build.
func TheHistory() *History { return history }

// At is what release v knew of the proto documents - v a release, or a
// build after one (taken for that release); the oldest release for an
// older or unknown one. ok is false for a v that can't be placed: no
// version at all, or one that isn't Janus's.
func (h *History) At(v string) (s Schema, ok bool) {
	base, ok := baseRelease(v)
	if !ok || len(h.Releases) == 0 {
		return nil, false
	}
	if compare(base, h.Releases[0]) < 0 {
		base = h.Releases[0]
	}
	s = Schema{}
	for doc, keys := range h.Documents {
		known := []string{}
		for key, span := range keys {
			if compare(span.Since, base) <= 0 && (span.Until == "" || compare(base, span.Until) <= 0) {
				known = append(known, key)
			}
		}
		slices.Sort(known)
		s[doc] = known
	}
	return s, true
}

// Oldest is what the oldest release knew: what an image that doesn't
// say what it is (no image.json - before v2026.10.06-3) is taken to know.
func (h *History) Oldest() Schema {
	s, _ := h.At(h.Releases[0])
	return s
}

// Strict reports whether release v reads document doc strictly - a key
// it doesn't know and it reads none of the document. Releases that say
// their settings read every document leniently.
func (h *History) Strict(doc, v string) bool {
	if _, ok := h.Documents[doc]; !ok {
		return false
	}
	base, ok := baseRelease(v)
	if !ok {
		return true
	}
	since, lenient := h.LenientSince[doc]
	return !lenient || compare(base, since) < 0
}

// Known is what a release knows: what it says (image.json's settings, a
// node's VersionResponse.settings) when it does, else the history at its
// version. nil when neither tells.
func Known(version string, declared Schema) Schema {
	if len(declared) > 0 {
		return declared
	}
	s, _ := history.At(version)
	return s
}

var calverRE = regexp.MustCompile(`^v(\d{4})\.(\d{2})\.(\d{2})(?:-(\d+))?(?:-\d+-g[0-9a-f]+)?(?:-dirty)?$`)

// baseRelease is the release v is, or comes after (git describe's
// vYYYY.MM.DD[-N]-K-g<sha>).
func baseRelease(v string) (string, bool) {
	m := calverRE.FindStringSubmatch(v)
	if m == nil {
		return "", false
	}
	r := "v" + m[1] + "." + m[2] + "." + m[3]
	if m[4] != "" {
		r += "-" + m[4]
	}
	return r, true
}

// compare orders two releases.
func compare(a, b string) int {
	c, _ := calver.Compare(a, b)
	return c
}

// Loss is Loss for release v as the history knows it: ok is false when
// the history can't tell - v isn't a release, or comes after the
// history: such a release says what it knows only in its image
// (image.json), which a client asking for an update doesn't have yet.
func (h *History) Loss(used map[string][]string, v, whose string) (loss string, ok bool) {
	base, ok := baseRelease(v)
	if !ok || base != v || len(h.Releases) == 0 || compare(v, h.Releases[len(h.Releases)-1]) > 0 {
		return "", false
	}
	known, _ := h.At(v)
	return Loss(used, known, func(doc string) bool { return h.Strict(doc, v) }, whose), true
}

// NodeMisses is, by document, the keys used that a node doesn't know -
// version and declared being what its VersionResponse says (its version,
// its settings); nil when it knows them all, or can't be told. What a
// client checks before sending a node a document: gRPC would drop a
// field the node doesn't know, and the node misread the rest.
func NodeMisses(version string, declared []string, used map[string][]string) map[string][]string {
	known := Known(version, Unflatten(declared))
	if known == nil {
		return nil
	}
	if m := Missing(used, known); len(m) > 0 {
		return m
	}
	return nil
}

// NodeRefusal says a node - running version - doesn't know missing.
func NodeRefusal(version string, missing map[string][]string) string {
	what := "Janus " + version
	if version == "" {
		what = "a release"
	}
	return fmt.Sprintf("this node runs %s, which doesn't know %s - update it first", what, Describe(missing, What))
}
