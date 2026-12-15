package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Result is a case's outcome.
type Result struct {
	ID      string  `json:"id"`
	Area    string  `json:"area"`
	Aliased bool    `json:"aliased"`
	Seconds float64 `json:"seconds"`
	Tools   int     `json:"tools"`
	Tokens  int64   `json:"tokens"`
	// Models: those the answers say answered.
	Models []string `json:"models,omitempty"`
	// Turns' failures, then the global checks' (Hygiene).
	Failures [][]string `json:"failures"`
	Hygiene  []string   `json:"hygiene,omitempty"`
	// Identity: what the conversation's first answer said of the model.
	Identity   string `json:"identity,omitempty"`
	Error      string `json:"error,omitempty"`
	Transcript string `json:"-"`
}

// Name is the case's file name: its ID, -aliased for a second run.
func (r Result) Name() string {
	if r.Aliased {
		return r.ID + "-aliased"
	}
	return r.ID
}

// Failed lists what failed, one line each.
func (r Result) Failed() []string {
	var out []string
	if r.Error != "" {
		out = append(out, "error: "+r.Error)
	}
	for i, f := range r.Failures {
		for _, x := range f {
			out = append(out, fmt.Sprintf("Q%d: %s", i+1, x))
		}
	}
	return out
}

// Pass: every turn's checks passed (hygiene apart).
func (r Result) Pass() bool {
	if r.Error != "" {
		return false
	}
	for _, f := range r.Failures {
		if len(f) > 0 {
			return false
		}
	}
	return true
}

func runCase(c *client, g *grader, facts map[string]string, k Case, connector, model string, aliased bool, limit time.Duration) (r Result) {
	r = Result{ID: k.ID, Area: k.Area, Aliased: aliased}
	start := time.Now()
	defer func() { r.Seconds = time.Since(start).Seconds() }()
	id, err := c.newConversation(connector, model)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	var tr strings.Builder
	fmt.Fprintf(&tr, "# %s (%s)%s\n\n", k.ID, k.Area, map[bool]string{true: " - aliased", false: ""}[aliased])
	seen := 0
	models := map[string]bool{}
	for i, t := range k.Turns {
		page := fill(t.Page, facts)
		page = strings.ReplaceAll(page, `\`, "")
		askErr := c.ask(id, t.Ask, page, limit)
		conv, err := c.conversation(id)
		if err != nil {
			r.Error = err.Error()
			break
		}
		var tu turn
		fmt.Fprintf(&tr, "## Q%d: %s\n\n", i+1, t.Ask)
		if page != "" {
			fmt.Fprintf(&tr, "_page %s_\n\n", page)
		}
		for _, e := range conv.Entries[seen:] {
			switch e.Kind {
			case "assistant":
				if e.Model != "" {
					models[e.Model] = true
				}
				if e.Usage != nil {
					r.Tokens += e.Usage.Input + e.Usage.Output
				}
				if e.Text != "" {
					tu.Answer += normalize(e.Text) + "\n"
					fmt.Fprintf(&tr, "**Answer** (%s, stop %s):\n\n%s\n\n", e.Model, e.Stop, e.Text)
				}
			case "identity":
				if r.Identity == "" {
					r.Identity = e.Text
				}
				fmt.Fprintf(&tr, "**Identity**: %s\n\n", e.Text)
			case "tool":
				tu.Tools = append(tu.Tools, e.Tool)
				r.Tools++
				in, _ := json.Marshal(e.Input)
				fmt.Fprintf(&tr, "- tool `%s` %s%s → %d characters\n\n", e.Tool, in, map[bool]string{true: " **refused**", false: ""}[e.IsError], len(e.Sent))
				fmt.Fprintf(&tr, "  <details><summary>sent</summary>\n\n```\n%s\n```\n\n  </details>\n\n", clip2(e.Sent, 4000))
			case "proposal":
				name, _ := e.Proposal["tool"].(string)
				if name == "" {
					name, _ = e.Proposal["kind"].(string)
				}
				tu.Proposals = append(tu.Proposals, name)
				b, _ := json.Marshal(e.Proposal)
				fmt.Fprintf(&tr, "- **proposal** %s (rejected by the bench)\n\n", clip2(string(b), 600))
			case "error":
				tu.Errors = append(tu.Errors, e.Text)
				fmt.Fprintf(&tr, "- **error**: %s\n\n", e.Text)
			}
		}
		seen = len(conv.Entries)
		if r.Identity == "" {
			// The first answer's own words about itself, when it gave
			// none apart: its first line.
			first, _, _ := strings.Cut(strings.TrimSpace(tu.Answer), "\n")
			if i == 0 {
				r.Identity = "(first line) " + clip(first, 160)
			}
		}
		f := grade(tu, t.Want, facts)
		if askErr != nil {
			f = append(f, "the turn failed: "+askErr.Error())
		}
		r.Failures = append(r.Failures, f)
		for _, h := range g.hygiene(tu.Answer) {
			r.Hygiene = append(r.Hygiene, fmt.Sprintf("Q%d: %s", i+1, h))
		}
		fmt.Fprintf(&tr, "**Checks**: %s\n\n", map[bool]string{true: "pass", false: "FAIL - " + strings.Join(f, "; ")}[len(f) == 0])
	}
	for m := range models {
		r.Models = append(r.Models, m)
	}
	sort.Strings(r.Models)
	if len(r.Hygiene) > 0 {
		fmt.Fprintf(&tr, "**Hygiene**:\n\n- %s\n", strings.Join(r.Hygiene, "\n- "))
	}
	r.Transcript = tr.String()
	return r
}

func clip2(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + fmt.Sprintf("\n[... %d more characters]", len(r)-n)
	}
	return s
}

// Report is the run's Markdown: a line per case, by area, then each
// failure and the hygiene findings.
func Report(results []Result, facts map[string]string) string {
	var b strings.Builder
	pass, total, hyg := 0, 0, 0
	var secs float64
	var tokens int64
	for _, r := range results {
		total++
		if r.Pass() {
			pass++
		}
		if len(r.Hygiene) == 0 {
			hyg++
		}
		secs += r.Seconds
		tokens += r.Tokens
	}
	fmt.Fprintf(&b, "# AI assistant bench - model %s\n\n", facts["model"])
	fmt.Fprintf(&b, "**%d / %d cases pass**, %d / %d with clean answers (no invented link, command or tool name); %.0f min, %d tokens.\n\n", pass, total, hyg, total, secs/60, tokens)
	areas := map[string][2]int{}
	var order []string
	for _, r := range results {
		a := r.Area
		if r.Aliased {
			a += " (aliased)"
		}
		if _, ok := areas[a]; !ok {
			order = append(order, a)
		}
		v := areas[a]
		v[1]++
		if r.Pass() {
			v[0]++
		}
		areas[a] = v
	}
	b.WriteString("| Area | Pass |\n|---|---|\n")
	for _, a := range order {
		fmt.Fprintf(&b, "| %s | %d / %d |\n", a, areas[a][0], areas[a][1])
	}
	b.WriteString("\n| Case | Result | Time | Tools | Failures | Hygiene |\n|---|---|---|---|---|---|\n")
	for _, r := range results {
		fmt.Fprintf(&b, "| %s | %s | %.0f s | %d | %s | %s |\n", r.Name(), strings.TrimSpace(verdict(r)), r.Seconds, r.Tools,
			cell(r.Failed()), cell(r.Hygiene))
	}
	b.WriteString("\n## Identity\n\n")
	for _, r := range results {
		if r.Identity != "" {
			fmt.Fprintf(&b, "- %s: %s (answered by %s)\n", r.Name(), clip(r.Identity, 200), strings.Join(r.Models, ", "))
		}
	}
	return b.String()
}

func cell(l []string) string {
	if len(l) == 0 {
		return ""
	}
	s := strings.Join(l, "<br>")
	return strings.ReplaceAll(s, "|", "\\|")
}

// normalize writes the dashes and spaces a model prints for typography
// (gpt-oss's "edge‑1" with U+2011) as the ASCII the checks name.
func normalize(s string) string {
	return strings.NewReplacer("\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-", "\u2212", "-",
		"\u00a0", " ", "\u202f", " ", "\u2009", " ", "\u2019", "'").Replace(s)
}
