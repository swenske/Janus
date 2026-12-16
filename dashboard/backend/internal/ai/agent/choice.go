package agent

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/provider"
)

// Whether a round of a turn must call a tool, may, or must answer, and
// with which tools.
//
// A small model answers a question about Janus from what it believes
// when nothing makes it look: gpt-oss-20b and qwen3-30b gave a made-up
// API port, update and rescue steps with no search, though the prompt
// says to search first. Made to call a tool, any, gpt-oss-20b listed
// the nodes and answered from memory all the same; LM Studio takes no
// named tool_choice. So the first round of a turn whose question names
// no node - nor comes from a node's page - offers only the tools that
// look things up (lookupTools), one of which it must call; the next
// rounds offer every tool. One that names a node gets read anyway.
// Claude searches unasked, its thinking takes no forced call and its
// cache would lose the tools' prefix: its rounds are left as they are.
//
// And a model that keeps sending a call already refused (qwen3-30b:
// the same search 29 times, until its context overflowed) is told to
// answer with what it has.
func choice(round, refused int, overLimit bool, kind provider.Kind, t Turn, nodes []string) provider.Choice {
	switch {
	case overLimit || refused >= maxRefused:
		return provider.ChoiceNone
	case round == 0 && kind != provider.Anthropic && !namesNode(t.Question, nodes) && !nodePage.MatchString(t.Page):
		return provider.ChoiceTool
	}
	return provider.ChoiceAuto
}

// lookupTools are what a turn's first round offers when it must call
// one: the documentation, the HAProxy manual, the releases.
var lookupTools = []string{"docs_search", "docs_read", "haproxy_keyword", "janus_releases", "janus_release_notes"}

// skipLookup is offered beside the lookups: a question about the
// assistant itself, or small talk, has nothing to look up. A server
// that holds its model to tool_choice "required" with a grammar
// (llama.cpp) doesn't let it end its turn without a call: asked which
// model it was, qwen3-30b wrote 12,000 tokens of made-up turns before
// it called one. Called, the round doesn't count - nothing is kept of
// it - and the next one offers every tool, the model's choice.
const skipLookup = "nothing_to_look_up"

var skipLookupTool = provider.Tool{
	Name: skipLookup,
	Description: "Call this instead of a search only when the question needs nothing looked up: it asks which model you are, " +
		"it is small talk (a greeting, thanks), or what you already read in this conversation answers it. Never for a new " +
		"question about Janus, HAProxy, the nodes, the fleet, the releases or the documentation: search for those.",
	Schema: json.RawMessage(`{"type":"object","properties":{}}`),
}

// roundTools are the tools a round offers: the lookups alone, and
// skipLookup, when it must call one (all of them if the conversation
// has none of those).
func roundTools(c provider.Choice, defs []provider.Tool) []provider.Tool {
	if c != provider.ChoiceTool {
		return defs
	}
	var out []provider.Tool
	for _, d := range defs {
		if contains(lookupTools, d.Name) {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return defs
	}
	return append(out, skipLookupTool)
}

// forcedTextLimit is how much text a round that must call a tool may
// write before it is cut: a call written out as text (TextCalls) takes
// a few hundred bytes.
const forcedTextLimit = 2000

// withoutSkip takes skipLookup's calls out of a round's calls, and says
// whether there was one.
func withoutSkip(calls []provider.Call) ([]provider.Call, bool) {
	var rest []provider.Call
	skipped := false
	for _, c := range calls {
		if c.Name == skipLookup {
			skipped = true
			continue
		}
		rest = append(rest, c)
	}
	return rest, skipped
}

// nodePage is a node's page in the Controller (#/nodes/<id>...).
var nodePage = regexp.MustCompile(`^#?/nodes/[^/]+`)

// maxRefused is how many calls of a turn may be refused as repeats
// before the model must answer.
const maxRefused = 2

// namesNode says whether the question names one of the nodes, as a
// whole word, case and dashes aside.
func namesNode(question string, nodes []string) bool {
	q := strings.ToLower(dashes.Replace(question))
	for _, n := range nodes {
		n = strings.ToLower(dashes.Replace(strings.TrimSpace(n)))
		if n == "" {
			continue
		}
		for i := 0; ; {
			j := strings.Index(q[i:], n)
			if j < 0 {
				break
			}
			at := i + j
			end := at + len(n)
			if (at == 0 || !nameByte(q[at-1])) && (end == len(q) || !nameByte(q[end])) {
				return true
			}
			i = at + 1
		}
	}
	return false
}

var dashes = strings.NewReplacer("‐", "-", "‑", "-", "‒", "-", "–", "-", "—", "-", "−", "-")

func nameByte(b byte) bool {
	// A dot ends a name: "edge-1." at a sentence's end names edge-1.
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '_'
}
