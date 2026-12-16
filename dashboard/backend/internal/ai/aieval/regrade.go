package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// regrade grades a run again with today's checks, from its transcripts:
// a check found to fail a right answer is fixed once, and every run
// compared with it is graded the same way. What the transcript keeps
// is what grading reads - the answers, the tools called, the proposals,
// the errors -, so nothing is asked again. It writes report-regraded.md
// beside the run's report and returns it.
func regrade(dir string, g *grader) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "results.json"))
	if err != nil {
		return "", err
	}
	var run struct {
		Facts   map[string]string `json:"facts"`
		Results []Result          `json:"results"`
	}
	if err := json.Unmarshal(b, &run); err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	cases := map[string]Case{}
	for _, k := range Cases() {
		cases[k.ID] = k
	}
	var out []Result
	for _, r := range run.Results {
		k, ok := cases[r.ID]
		if !ok {
			continue // a case since dropped
		}
		t, err := os.ReadFile(filepath.Join(dir, r.Name()+".md"))
		if err != nil {
			return "", err
		}
		turns := parseTranscript(string(t))
		r.Failures, r.Hygiene = nil, nil
		for i, w := range k.Turns {
			var tu turn
			var failed []string
			if i < len(turns) {
				tu, failed = turns[i].turn, turns[i].failed
			}
			f := append(grade(tu, w.Want, run.Facts), failed...)
			r.Failures = append(r.Failures, f)
			for _, h := range g.hygiene(tu.Answer) {
				r.Hygiene = append(r.Hygiene, fmt.Sprintf("Q%d: %s", i+1, h))
			}
		}
		out = append(out, r)
	}
	report := Report(out, run.Facts)
	return report, os.WriteFile(filepath.Join(dir, "report-regraded.md"), []byte(report), 0o644)
}

// parsedTurn is a turn as a transcript tells it, and its failure that
// came from the panel (the turn failed), not from a check.
type parsedTurn struct {
	turn   turn
	failed []string
}

var (
	proposalTool = regexp.MustCompile(`"(?:tool|kind)":"([^"]+)"`)
	toolLine     = regexp.MustCompile("^- tool `([^`]+)`")
)

// parseTranscript reads runCase's Markdown back: each "## Q" section's
// answers, tools, proposals and errors. A tool's output (its <details>)
// is skipped whole: what a node said is no answer.
func parseTranscript(md string) []parsedTurn {
	var out []parsedTurn
	var cur *parsedTurn
	var answer []string
	inAnswer, inDetails := false, false
	flush := func() {
		if inAnswer && cur != nil {
			a := strings.Trim(strings.Join(answer, "\n"), "\n")
			if a != "" {
				cur.turn.Answer += normalize(a) + "\n"
			}
		}
		inAnswer, answer = false, nil
	}
	for _, line := range strings.Split(md, "\n") {
		if inDetails {
			if line == "  </details>" {
				inDetails = false
			}
			continue
		}
		marker := strings.HasPrefix(line, "## Q") || strings.HasPrefix(line, "**Answer** (") || strings.HasPrefix(line, "- tool `") ||
			strings.HasPrefix(line, "- **proposal**") || strings.HasPrefix(line, "- **error**: ") ||
			strings.HasPrefix(line, "**Checks**: ") || strings.HasPrefix(line, "**Identity**: ") ||
			strings.HasPrefix(line, "**Hygiene**:") || line == "  <details><summary>sent</summary>"
		if !marker {
			if inAnswer {
				answer = append(answer, line)
			}
			continue
		}
		flush()
		switch {
		case strings.HasPrefix(line, "## Q"):
			out = append(out, parsedTurn{})
			cur = &out[len(out)-1]
		case cur == nil:
		case line == "  <details><summary>sent</summary>":
			inDetails = true
		case strings.HasPrefix(line, "**Answer** ("):
			inAnswer = true
		case strings.HasPrefix(line, "- tool `"):
			cur.turn.Tools = append(cur.turn.Tools, toolLine.FindStringSubmatch(line)[1])
		case strings.HasPrefix(line, "- **proposal**"):
			if m := proposalTool.FindStringSubmatch(line); m != nil {
				cur.turn.Proposals = append(cur.turn.Proposals, m[1])
			} else {
				cur.turn.Proposals = append(cur.turn.Proposals, "")
			}
		case strings.HasPrefix(line, "- **error**: "):
			cur.turn.Errors = append(cur.turn.Errors, strings.TrimPrefix(line, "- **error**: "))
		case strings.HasPrefix(line, "**Checks**: "):
			if _, f, ok := strings.Cut(line, "the turn failed: "); ok {
				cur.failed = append(cur.failed, "the turn failed: "+f)
			}
		}
	}
	flush()
	return out
}
