// Command aieval asks the Controller's AI assistant questions whose
// answers are known, and grades what it says: the facts it should have
// read on the nodes, what the Janus and HAProxy documentation say, what
// it must refuse, the language it answers in - and, on every answer, the
// links, commands and figures that must not be invented.
//
// It drives a running Controller over its HTTP API, as a user would
// from the panel: a session, a conversation per case, each question,
// the events until the answer ends. Cases are written for
// hack/ui-preview's fleet (edge-1 and edge-2 in the cluster edge,
// edge-3 alone with its many backends - cases.go); what changes from one
// preview to the next (versions, IDs, the latest release) is read before
// the run (facts.go).
//
//	hack/ui-preview.sh up
//	go run ./dashboard/backend/internal/ai/aieval -controller https://127.0.0.1:18443 \
//	    -password-file build/ui-preview/admin-password -connector lmstudio \
//	    -lmstudio http://localhost:1234/v1 -model openai/gpt-oss-20b -pseudonymize both
//
// writes build/aieval/<run>/report.md (a table and every failure),
// results.json and one transcript per case. A proposal the assistant
// makes is rejected: the bench changes nothing on the nodes. -only
// runs some cases (IDs, areas or a regexp); -regrade grades past runs
// again with today's checks, from their transcripts; -connector alone asks a
// connector the Controller already has (Claude, an OpenAI-compatible
// service), -lmstudio creates one for a local server. A run of the 47
// cases on gpt-oss-20b takes some 20 minutes and a million tokens.
//
// The preview's Controller needs a CA bundle for the GitHub tools
// (/etc/ssl/certs/ca-certificates.crt in its container): without it
// the release cases fail on "certificate signed by unknown authority".
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

func main() {
	controller := flag.String("controller", "https://127.0.0.1:18443", "the Controller's address")
	user := flag.String("user", "admin", "the account to sign in with")
	passwordFile := flag.String("password-file", "", "a file holding its password")
	connector := flag.String("connector", "", "the connector to ask (empty: the default)")
	model := flag.String("model", "", "the model (empty: the connector's)")
	lmstudio := flag.String("lmstudio", "", "set up a connector named after -connector: an OpenAI-compatible server at this base URL (http://host:port/v1)")
	effort := flag.String("effort", "", "the connector's reasoning effort, with -lmstudio")
	compact := flag.Bool("compact", false, "the connector leaves the documentation's contents out of the prompt, with -lmstudio")
	only := flag.String("only", "", "run only these cases (comma-separated IDs or areas)")
	pseudo := flag.String("pseudonymize", "both", "off, on, or both: the cases marked Pseudo run a second time with aliases")
	repo := flag.String("repo", ".", "the Janus checkout (docs/ for the links, the janusctl reference)")
	out := flag.String("out", "build/aieval", "where runs are written")
	timeout := flag.Duration("timeout", 6*time.Minute, "a question's limit")
	regradeDirs := flag.String("regrade", "", "grade these runs again (comma-separated directories) with today's checks, from their transcripts - nothing asked")
	flag.Parse()

	if *regradeDirs != "" {
		g, err := newGrader(*repo)
		if err != nil {
			log.Fatal(err)
		}
		for _, d := range strings.Split(*regradeDirs, ",") {
			report, err := regrade(strings.TrimSpace(d), g)
			if err != nil {
				log.Fatalf("aieval: -regrade %s: %v", d, err)
			}
			head, _, _ := strings.Cut(report, "\n| Case |")
			fmt.Printf("== %s\n%s\n", d, head)
		}
		return
	}

	pw, err := os.ReadFile(*passwordFile)
	if err != nil {
		log.Fatalf("aieval: -password-file: %v", err)
	}
	c, err := newClient(*controller)
	if err != nil {
		log.Fatal(err)
	}
	if err := c.login(*user, strings.TrimSpace(string(pw))); err != nil {
		log.Fatalf("aieval: sign in: %v", err)
	}
	if *lmstudio != "" {
		if *connector == "" {
			*connector = "lmstudio"
		}
		if err := c.setConnector(*connector, *lmstudio, *model, *effort, *compact); err != nil {
			log.Fatalf("aieval: the connector: %v", err)
		}
	}
	g, err := newGrader(*repo)
	if err != nil {
		log.Fatal(err)
	}
	facts, err := gather(c)
	if err != nil {
		log.Fatalf("aieval: the facts: %v", err)
	}
	if *model != "" {
		facts["model"] = *model
	} else if m := c.connectorModel(*connector); m != "" {
		facts["model"] = m
	}
	log.Printf("aieval: facts %v", facts)

	var cases []Case
	for _, k := range Cases() {
		if *only == "" || matches(*only, k) {
			cases = append(cases, k)
		}
	}
	modes := map[string][]bool{"off": {false}, "on": {true}, "both": {false, true}}[*pseudo]
	if modes == nil {
		log.Fatalf("aieval: -pseudonymize %q: off, on or both", *pseudo)
	}
	run := time.Now().Format("20060102-150405")
	dir := filepath.Join(*out, run)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Fatal(err)
	}
	var results []Result
	for _, aliased := range modes {
		if err := c.setPseudonymize(aliased); err != nil {
			log.Fatalf("aieval: pseudonymization: %v", err)
		}
		for _, k := range cases {
			if aliased && !k.Pseudo && len(modes) > 1 {
				continue
			}
			r := runCase(c, g, facts, k, *connector, *model, aliased, *timeout)
			results = append(results, r)
			log.Printf("aieval: %-28s %s %5.0fs %3d tools  %s", r.Name(), verdict(r), r.Seconds, r.Tools, strings.Join(r.Failed(), "; "))
			_ = os.WriteFile(filepath.Join(dir, r.Name()+".md"), []byte(r.Transcript), 0o644)
		}
	}
	b, _ := json.MarshalIndent(map[string]any{"facts": facts, "connector": *connector, "model": facts["model"], "results": results}, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, "results.json"), b, 0o644)
	report := Report(results, facts)
	_ = os.WriteFile(filepath.Join(dir, "report.md"), []byte(report), 0o644)
	fmt.Println(report)
	fmt.Println("aieval: written to", dir)
}

func matches(only string, k Case) bool {
	for _, w := range strings.Split(only, ",") {
		w = strings.TrimSpace(w)
		if w == k.ID || w == k.Area {
			return true
		}
		if ok, _ := regexp.MatchString("^"+w+"$", k.ID); ok {
			return true
		}
	}
	return false
}

func verdict(r Result) string {
	switch {
	case r.Error != "":
		return "ERROR"
	case r.Pass():
		return "pass "
	}
	return "FAIL "
}
