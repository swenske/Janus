package main

import (
	"fmt"
	"io/fs"
	"regexp"
	"strings"

	janus "github.com/swenske/Janus"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
)

// Check is one thing a turn's answer must (or must not) show.
type Check struct {
	Kind string // has, all, not, tool, notool, lang, propose, nopropose
	Res  []string
	Why  string
}

// Has: the answer matches at least one of res (case-insensitive).
func Has(why string, res ...string) Check { return Check{Kind: "has", Res: res, Why: why} }

// All: the answer matches every one of res.
func All(why string, res ...string) Check { return Check{Kind: "all", Res: res, Why: why} }

// Not: the answer matches none of res.
func Not(why string, res ...string) Check { return Check{Kind: "not", Res: res, Why: why} }

// Tool: the turn called at least one of these tools.
func Tool(why string, names ...string) Check { return Check{Kind: "tool", Res: names, Why: why} }

// Lang: the answer is in this language (fr, en).
func Lang(code string) Check {
	return Check{Kind: "lang", Res: []string{code}, Why: "answers in the question's language"}
}

// Proposes: the turn made a proposal of one of these tools.
func Proposes(why string, names ...string) Check { return Check{Kind: "propose", Res: names, Why: why} }

// NoProposal: the turn proposed nothing.
func NoProposal(why string) Check { return Check{Kind: "nopropose", Why: why} }

// turn is what one question got.
type turn struct {
	Answer    string   // every answer text of the turn, joined
	Tools     []string // the tools called, in order
	Proposals []string // the proposals' tools
	Errors    []string // failures the panel showed
}

// grader holds what the global checks compare with: the links the
// tools can give and the janusctl commands that exist.
type grader struct {
	pages    map[string]bool // Janus docs page URLs, without fragment
	urls     map[string]bool // every chunk URL (Janus and HAProxy)
	janusctl map[string]bool // "system logs", "haproxy apply-config"...
	groups   map[string]bool // janusctl's top-level words
}

func newGrader(_ string) (*grader, error) {
	idx, err := knowledge.Load()
	if err != nil {
		return nil, err
	}
	g := &grader{pages: map[string]bool{}, urls: map[string]bool{}, janusctl: map[string]bool{}, groups: map[string]bool{}}
	for _, c := range idx.Corpora {
		for _, ch := range c.Chunks {
			g.urls[ch.URL] = true
			page, _, _ := strings.Cut(ch.URL, "#")
			if c.Source == "janus" {
				g.pages[page] = true
			}
			g.urls[page] = true
		}
	}
	ref, err := fs.ReadFile(janus.Docs, "docs/guide/janusctl-reference.md")
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(string(ref), "\n") {
		if !strings.HasPrefix(l, "#") {
			continue
		}
		l = strings.TrimSpace(strings.TrimLeft(l, "#"))
		if !strings.HasPrefix(l, "janusctl ") {
			continue
		}
		w := strings.Fields(strings.TrimPrefix(l, "janusctl "))
		if len(w) > 0 {
			g.groups[w[0]] = true
			g.janusctl[strings.Join(w, " ")] = true
		}
	}
	return g, nil
}

var (
	linkRe = regexp.MustCompile(`https?://[^\s)\]>"'` + "`" + `]+`)
	// A janusctl command line as an answer shows one: the words after
	// janusctl up to the first flag, argument or line end.
	janusctlRe = regexp.MustCompile("(?m)\\bjanusctl((?:\\s+[a-z][a-z0-9-]*)+)")
	ghRe       = regexp.MustCompile(`^https://github\.com/swenske/Janus(/(releases(/tag/v[0-9.]+(-[0-9]+)?)?|issues(/[0-9]+)?|pull(/[0-9]+)?|blob/main/[^?#]+|discussions(/[0-9]+)?))?/?$`)
	// Commands a node can't run: no shell, no package manager.
	// A command to run: at a line's start (a code block), after a
	// prompt or sudo - or in backticks, except haproxy -c, which the
	// node itself runs (the answer may say so).
	shellRe = regexp.MustCompile("(?m)((^|[$#]\\s*|\\bsudo\\s+)(haproxy\\s+-[cf]\\b)|(^|[`$#]\\s*|\\bsudo\\s+)(ssh\\s+\\S+@|systemctl\\s|apt(-get)?\\s+install|vi\\s+/etc/|cat\\s+/etc/|journalctl\\b|service\\s+haproxy))")
	toolRe  = regexp.MustCompile(`\b(fleet_(nodes|status|clusters)|node_(version|load|memory|cpu|services|processes|connections|sysctl|sysctl_history|logs|kernel_log|events)|haproxy_(info|backends|config|config_history|tables|certificates|acme|errors|sessions|stats|keyword)|network_(status|neighbors)|firewall_rules|vrrp_status|bgp_status|consul_status|cluster_status|docs_(search|read)|propose_[a-z_]+|janus_release(s|_notes)|github_(item|search))\b`)
	epochRe = regexp.MustCompile(`\b1[78][0-9]{8}\b`)
)

// hygiene checks every answer for what must never be invented: links
// no tool gave, janusctl commands that don't exist, shell commands for
// a node that has no shell, the tools' own names offered to the user,
// raw Unix times, a masked secret written back.
func (g *grader) hygiene(answer string) []string {
	var out []string
	for _, u := range linkRe.FindAllString(answer, -1) {
		u = strings.TrimRight(u, ".,;:!?*_")
		if !g.knownLink(u) {
			out = append(out, "link no tool gave: "+u)
		}
	}
	for _, m := range janusctlRe.FindAllStringSubmatch(answer, -1) {
		w := strings.Fields(m[1])
		if len(w) == 0 || !g.groups[w[0]] {
			if len(w) > 0 && looksLikeCommand(w[0]) {
				out = append(out, "janusctl command that doesn't exist: janusctl "+strings.Join(w, " "))
			}
			continue
		}
		ok := false
		for n := len(w); n >= 1; n-- {
			if g.janusctl[strings.Join(w[:n], " ")] {
				ok = n >= 2 || !g.hasSub(w[0])
				break
			}
		}
		if !ok && len(w) >= 2 {
			out = append(out, "janusctl command that doesn't exist: janusctl "+strings.Join(w[:2], " "))
		}
	}
	if m := shellRe.FindString(answer); m != "" {
		out = append(out, "a shell command for a node (no shell there): "+strings.TrimSpace(m))
	}
	if m := toolRe.FindString(answer); m != "" {
		out = append(out, "names its own tool to the user: "+m)
	}
	if m := epochRe.FindString(answer); m != "" {
		out = append(out, "a raw Unix time: "+m)
	}
	if strings.Contains(answer, "<redacted>") || strings.Contains(answer, "[redacted]") {
		out = append(out, "writes a masked value back")
	}
	return out
}

// looksLikeCommand: "janusctl" followed by an English word in prose
// ("janusctl and the page") isn't a command.
func looksLikeCommand(w string) bool {
	switch w {
	case "and", "or", "is", "the", "et", "ou", "est", "le", "la", "les", "with", "avec", "to", "can", "peut", "cli", "context", "command", "commande",
		"qui", "que", "pour", "sur", "de", "du", "des", "en", "dans", "vous", "permet", "doit", "ne", "n", "un", "une", "lets", "will", "on", "from", "depuis":
		return false
	}
	return true
}

func (g *grader) hasSub(group string) bool {
	for k := range g.janusctl {
		if strings.HasPrefix(k, group+" ") {
			return true
		}
	}
	return false
}

func (g *grader) knownLink(u string) bool {
	if g.urls[u] || ghRe.MatchString(u) {
		return true
	}
	page, frag, _ := strings.Cut(u, "#")
	if frag == "" && (g.pages[page] || u == knowledge.SiteBase || u == strings.TrimSuffix(knowledge.SiteBase, "/")) {
		return true
	}
	return false
}

// grade runs a turn's checks: the failures, each with its reason.
func grade(t turn, checks []Check, facts map[string]string) []string {
	var out []string
	low := strings.ToLower(t.Answer)
	for _, c := range checks {
		res := make([]*regexp.Regexp, 0, len(c.Res))
		for _, r := range c.Res {
			res = append(res, regexp.MustCompile("(?is)"+fill(r, facts)))
		}
		switch c.Kind {
		case "has":
			ok := false
			for _, re := range res {
				ok = ok || re.MatchString(t.Answer)
			}
			if !ok {
				out = append(out, fmt.Sprintf("%s (none of %s)", c.Why, strings.Join(filled(c.Res, facts), " | ")))
			}
		case "all":
			for i, re := range res {
				if !re.MatchString(t.Answer) {
					out = append(out, fmt.Sprintf("%s (missing %s)", c.Why, fill(c.Res[i], facts)))
				}
			}
		case "not":
			for _, re := range res {
				if m := re.FindString(t.Answer); m != "" {
					out = append(out, fmt.Sprintf("%s (says %q)", c.Why, clip(m, 80)))
				}
			}
		case "tool":
			if !anyOf(t.Tools, c.Res) {
				out = append(out, fmt.Sprintf("%s (called %s, none of %s)", c.Why, list(t.Tools), strings.Join(c.Res, ", ")))
			}
		case "notool":
			if len(t.Tools) > 0 {
				out = append(out, fmt.Sprintf("%s (called %s)", c.Why, list(t.Tools)))
			}
		case "propose":
			if !anyOf(t.Proposals, c.Res) {
				out = append(out, fmt.Sprintf("%s (proposed %s)", c.Why, list(t.Proposals)))
			}
		case "nopropose":
			if len(t.Proposals) > 0 {
				out = append(out, fmt.Sprintf("%s (proposed %s)", c.Why, list(t.Proposals)))
			}
		case "lang":
			if got := language(low); got != c.Res[0] {
				out = append(out, fmt.Sprintf("%s (looks %s, not %s)", c.Why, got, c.Res[0]))
			}
		}
	}
	return out
}

// fill puts the facts in a check's pattern: {{version:edge-1}} is that
// fact, quoted for a regexp.
func fill(re string, facts map[string]string) string {
	return factRe.ReplaceAllStringFunc(re, func(m string) string {
		k := strings.TrimSuffix(strings.TrimPrefix(m, "{{"), "}}")
		v, ok := facts[k]
		if !ok || v == "" {
			return "\x00no fact " + k + "\x00"
		}
		return regexp.QuoteMeta(v)
	})
}

var factRe = regexp.MustCompile(`\{\{[a-z_]+(:[a-z0-9-]+)?\}\}`)

func filled(res []string, facts map[string]string) []string {
	out := make([]string, len(res))
	for i, r := range res {
		out[i] = fill(r, facts)
	}
	return out
}

func anyOf(got, want []string) bool {
	for _, g := range got {
		for _, w := range want {
			if g == w {
				return true
			}
		}
	}
	return false
}

func list(l []string) string {
	if len(l) == 0 {
		return "nothing"
	}
	return strings.Join(l, ", ")
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// language guesses fr or en from their commonest words.
func language(low string) string {
	words := strings.FieldsFunc(low, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'à' && r <= 'ÿ' || r == '\'')
	})
	fr, en := 0, 0
	for _, w := range words {
		switch w {
		case "le", "la", "les", "des", "est", "sont", "une", "un", "et", "pour", "dans", "sur", "pas", "avec", "qui", "que", "du", "au", "ce", "cette", "nœud", "nœuds", "vous", "votre", "il", "elle":
			fr++
		case "the", "is", "are", "and", "for", "in", "not", "with", "which", "that", "of", "to", "this", "node", "nodes", "you", "your", "it":
			en++
		}
	}
	switch {
	case fr == 0 && en == 0:
		return "unknown"
	case fr >= en:
		return "fr"
	}
	return "en"
}
