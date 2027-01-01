package waf

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/swenske/Janus/internal/ring"
)

// engineLog is the engine's output as a real node keeps it (coraza-spoa 0.9.2,
// Core Rule Set 4.32.0; the fields janusd doesn't read left out): a
// request judged in detect mode - a rule, the score's evaluation, the
// scores' report, none "disruptive" -, then in block mode - where the
// engine says it of every match, of a rule that only scores too - a rule
// of the policy's own, and one request under the threshold.
const engineLog = `2026/12/31 13:28:40 extensions: started waf (waf, pid 76)
{"level":"info","time":"2026-12-31T13:28:41Z","message":"Starting coraza-spoa"}
{"level":"error","match":{"client":"198.51.100.7","file":"@owasp_crs/REQUEST-942-APPLICATION-ATTACK-SQLI.conf","line":6500,"rule_id":942100,"msg":"SQL Injection Attack Detected via libinjection","data":"Matched Data: 1 UNION SELECT found within ARGS:id","severity":"critical","tags":["OWASP_CRS"],"uri":"/login?id=1+UNION+SELECT","unique_id":"AAAA","disruptive":false,"phase":"request-body"},"time":"2026-12-31T13:30:00Z"}
{"level":"error","match":{"client":"198.51.100.7","file":"@owasp_crs/REQUEST-949-BLOCKING-EVALUATION.conf","rule_id":949110,"msg":"Inbound Anomaly Score Exceeded (Total Score: 5)","data":"","severity":"unknown","tags":["anomaly-evaluation","OWASP_CRS"],"uri":"/login?id=1+UNION+SELECT","unique_id":"AAAA","disruptive":false},"time":"2026-12-31T13:30:00Z"}
{"level":"error","match":{"client":"198.51.100.7","file":"@owasp_crs/RESPONSE-980-CORRELATION.conf","rule_id":980170,"msg":"Anomaly Scores: (Inbound Scores: blocking=5, detection=5, per_pl=5-0-0-0, threshold=5) - (Outbound Scores: blocking=0, detection=0, per_pl=0-0-0-0, threshold=4) - (SQLI=5, XSS=0, RFI=0, LFI=0, RCE=0, PHPI=0, HTTP=0, SESS=0, COMBINED_SCORE=5)","data":"","severity":"unknown","tags":["reporting","OWASP_CRS"],"uri":"/login?id=1+UNION+SELECT","unique_id":"AAAA","disruptive":false},"time":"2026-12-31T13:30:00Z"}
not json at all {"match"
{"level":"info","time":"2026-12-31T13:30:30Z","message":"Received SIGHUP, reloading configuration..."}
{"level":"error","match":{"client":"2001:db8::9","file":"@owasp_crs/REQUEST-913-SCANNER-DETECTION.conf","rule_id":913100,"msg":"Found User-Agent associated with security scanner","data":"Matched Data: sqlmap found within REQUEST_HEADERS:user-agent: sqlmap/1.8.2","severity":"critical","uri":"/admin","unique_id":"BBBB","disruptive":true},"time":"2026-12-31T13:31:00Z"}
{"level":"error","match":{"client":"2001:db8::9","file":"@owasp_crs/REQUEST-949-BLOCKING-EVALUATION.conf","rule_id":949110,"msg":"Inbound Anomaly Score Exceeded (Total Score: 5)","data":"","severity":"unknown","uri":"/admin","unique_id":"BBBB","disruptive":true},"time":"2026-12-31T13:31:00Z"}
{"level":"error","match":{"client":"2001:db8::9","file":"","line":9830,"rule_id":1000001,"msg":"ours","data":"","severity":"unknown","tags":[],"uri":"/login/private/x","unique_id":"CCCC","disruptive":true},"time":"2026-12-31T13:31:05Z"}
{"level":"warn","match":{"client":"2001:db8::9","file":"@owasp_crs/REQUEST-920-PROTOCOL-ENFORCEMENT.conf","rule_id":920350,"msg":"Host header is a numeric IP address","data":"192.0.2.10:8080","severity":"warning","uri":"/login","unique_id":"DDDD","disruptive":true},"time":"2026-12-31T13:31:10Z"}
{"level":"error","match":{"client":"2001:db8::9","file":"@coraza.conf-recommended","rule_id":200002,"msg":"Failed to parse request body.","data":"","severity":"critical","uri":"/login","unique_id":"EEEE","disruptive":true},"time":"2026-12-31T13:31:12Z"}
`

func noted(lines string) *Manager {
	m := New()
	for _, line := range strings.Split(lines, "\n") {
		m.note(line)
	}
	return m
}

func TestMatches(t *testing.T) {
	m := noted(engineLog)
	got, more := m.Matches(0)
	if len(got) != 8 || more {
		t.Fatalf("%d matches, more %v: %+v", len(got), more, got)
	}
	// The newest first; whose rule each is - the engine's own settings',
	// the rule set's, the policy's - and what the rule set's weigh.
	if x := got[0]; x.Rule != 200002 || x.From != FromEngine || x.Kind() != KindEngine || x.Severity != "critical" || x.Request != "EEEE" {
		t.Errorf("the newest match, a check of the engine's own: %+v", x)
	}
	if x := got[1]; x.Rule != 920350 || x.Kind() != KindRule || x.Severity != "warning" || !x.Blocking || x.Data != "192.0.2.10:8080" {
		t.Errorf("a match under the threshold: %+v", x)
	}
	if x := got[2]; x.Rule != 1000001 || x.Kind() != KindOwn || x.Severity != "" || x.URI != "/login/private/x" {
		t.Errorf("a rule of the policy's own: %+v", x)
	}
	// In block mode the engine says "disruptive" of every match, in detect
	// mode of none - the evaluation of a request's score included.
	if x := got[3]; x.Rule != 949110 || x.Kind() != KindEvaluation || !x.Blocking || x.Request != "BBBB" || x.Client != "2001:db8::9" {
		t.Errorf("the evaluation that refused: %+v", x)
	}
	if x := got[4]; x.Rule != 913100 || !x.Blocking || x.URI != "/admin" {
		t.Errorf("the rule that scored, while blocking: %+v", x)
	}
	if x := got[5]; x.Rule != 980170 || x.Kind() != KindReport || x.Blocking || !strings.Contains(x.Message, "blocking=5") {
		t.Errorf("the scores' report: %+v", x)
	}
	if x := got[6]; x.Rule != 949110 || x.Blocking || x.Request != "AAAA" || !x.At.Equal(time.Date(2026, 12, 31, 13, 30, 0, 0, time.UTC)) {
		t.Errorf("the evaluation in detect mode: %+v", x)
	}
	if x := got[7]; x.Message != "SQL Injection Attack Detected via libinjection" || !strings.Contains(x.Data, "UNION SELECT") || x.From != FromRuleSet {
		t.Errorf("the oldest match: %+v", x)
	}
	// Counted from the engine's output: the rules that found something -
	// not the rule set's own account of a score - and the request that
	// would have been refused. What was refused is HAProxy's to count:
	// the engine logs a verdict whether HAProxy still waited for it or
	// not.
	if c := m.Counts(); c != (Counts{Matches: 5, Detected: 1}) {
		t.Errorf("counts without HAProxy's: %+v", c)
	}
	// HAProxy's own counts, added up across its reloads: each new process
	// starts them again at zero.
	vars := map[string]int64{RefusedVar: 3, UnjudgedVar: 40}
	m.ProcVar = func(name string) (int64, error) {
		v, ok := vars[name]
		if !ok {
			return 0, errors.New("not found")
		}
		return v, nil
	}
	if c := m.Counts(); c.Refused != 3 || c.Unjudged != 40 || c.Detected != 1 {
		t.Errorf("counts with HAProxy's: %+v", c)
	}
	vars[RefusedVar], vars[UnjudgedVar] = 1, 0 // reloaded, then one more refused
	if c := m.Counts(); c.Refused != 4 || c.Unjudged != 40 {
		t.Errorf("counts across a reload: %+v", c)
	}
	vars[RefusedVar], vars[UnjudgedVar] = 2, 5
	if c := m.Counts(); c.Refused != 5 || c.Unjudged != 45 {
		t.Errorf("counts going on: %+v", c)
	}
	// HAProxy doesn't answer: what was counted stays.
	delete(vars, RefusedVar)
	delete(vars, UnjudgedVar)
	if c := m.Counts(); c.Refused != 5 || c.Unjudged != 45 {
		t.Errorf("counts while HAProxy doesn't answer: %+v", c)
	}
	// A limit says that there is more, and never cuts a request: the three
	// newest are whole, the next two would be half of BBBB's.
	for limit, want := range map[int]int{1: 1, 3: 3, 4: 3, 5: 5, 7: 5, 8: 8} {
		got, more := m.Matches(limit)
		if len(got) != want || more != (limit < 8) {
			t.Errorf("limit %d: %d matches, more %v - want %d", limit, len(got), more, want)
		}
	}
}

// Two requests judged at once mix their lines: the one a limit cuts
// through is left out wherever its matches are, and a request alone over
// the limit keeps its newest.
func TestMatchesWholeRequests(t *testing.T) {
	line := func(request string, rule int) string {
		return `{"level":"error","match":{"client":"198.51.100.7","file":"@owasp_crs/x.conf","rule_id":` + strconv.Itoa(rule) + `,"msg":"m","uri":"/","unique_id":"` + request + `"},"time":"2026-12-31T13:30:00Z"}` + "\n"
	}
	got, more := noted(line("OLD", 1) + line("MIXED", 2) + line("NEW", 3) + line("MIXED", 4) + line("NEW", 5)).Matches(3)
	if !more || len(got) != 2 || got[0].Rule != 5 || got[1].Rule != 3 {
		t.Errorf("a request the limit cuts through: %+v, more %v", got, more)
	}
	got, more = noted(line("ONE", 1) + line("ONE", 2) + line("ONE", 3)).Matches(2)
	if !more || len(got) != 2 || got[0].Rule != 3 || got[1].Rule != 2 {
		t.Errorf("one request over the limit: %+v, more %v", got, more)
	}
	if got, more := New().Matches(5); more || got == nil || len(got) != 0 {
		t.Errorf("nothing matched: %+v, more %v", got, more)
	}
	// Only the last ones are kept: older ones are said to be missing.
	var b strings.Builder
	for i := range MatchesKept + 10 {
		b.WriteString(line("R"+strconv.Itoa(i), 1))
	}
	if got, more := noted(b.String()).Matches(0); len(got) != MatchesKept || !more || got[0].Request != "R"+strconv.Itoa(MatchesKept+9) {
		t.Errorf("more than is kept: %d matches, more %v", len(got), more)
	}
}

func TestRequests(t *testing.T) {
	matches, _ := noted(engineLog).Matches(0)
	requests := Requests(matches)
	if len(requests) != 5 {
		t.Fatalf("%d requests: %+v", len(requests), requests)
	}
	want := []struct {
		id, verdict      string
		score, threshold int
		rules            int
	}{
		{"EEEE", VerdictOther, -1, -1, 1}, // a check of the engine's own: no score
		{"DDDD", VerdictUnder, -1, -1, 1},
		{"CCCC", VerdictOther, -1, -1, 1}, // a rule of the policy's own
		{"BBBB", VerdictRefused, 5, -1, 1},
		{"AAAA", VerdictWould, 5, 5, 1},
	}
	for i, w := range want {
		r := requests[i]
		if r.ID != w.id || r.Verdict != w.verdict || r.Score != w.score || r.Threshold != w.threshold || len(r.Rules) != w.rules {
			t.Errorf("request %d: %+v, want %+v", i, r, w)
		}
	}
	if r := requests[4]; r.Client != "198.51.100.7" || r.URI != "/login?id=1+UNION+SELECT" || r.Rules[0].Rule != 942100 {
		t.Errorf("the oldest request: %+v", r)
	}

	// A request's rules in the order they matched; the rules ranked by how
	// often, then by how many requests, then by number.
	line := func(request string, rule int, at string) string {
		return `{"match":{"client":"c","file":"@owasp_crs/x.conf","rule_id":` + strconv.Itoa(rule) + `,"msg":"rule ` + strconv.Itoa(rule) + `","severity":"critical","uri":"/","unique_id":"` + request + `"},"time":"2026-12-31T13:30:` + at + `Z"}` + "\n"
	}
	eval := `{"match":{"file":"@owasp_crs/REQUEST-949-BLOCKING-EVALUATION.conf","rule_id":949110,"msg":"Inbound Anomaly Score Exceeded (Total Score: 10)","unique_id":"A"},"time":"2026-12-31T13:30:01Z"}` + "\n"
	matches, _ = noted(line("A", 942100, "01") + line("A", 941100, "01") + eval + line("B", 942100, "02") + line("B", 942100, "02") + line("C", 913100, "03")).Matches(0)
	requests = Requests(matches)
	if len(requests) != 3 || requests[0].ID != "C" || requests[2].ID != "A" || requests[2].Rules[0].Rule != 942100 || requests[2].Rules[1].Rule != 941100 || requests[2].Score != 10 {
		t.Fatalf("requests: %+v", requests)
	}
	ranked := RankRules(requests)
	if len(ranked) != 3 {
		t.Fatalf("ranked: %+v", ranked)
	}
	if r := ranked[0]; r.Rule != 942100 || r.Matches != 3 || r.Requests != 2 || r.Over != 1 || r.Message != "rule 942100" || r.Severity != "critical" || r.Kind != KindRule {
		t.Errorf("the rule that matched most: %+v", r)
	}
	if ranked[1].Rule != 913100 || ranked[2].Rule != 941100 || ranked[2].Over != 1 || ranked[1].Over != 0 {
		t.Errorf("the others, by number: %+v", ranked[1:])
	}
}

// Follow reads the engine's output as it comes, and stops with its
// context.
func TestFollow(t *testing.T) {
	m := New()
	lines := ring.New[string](100)
	lines.Append(`{"match":{"file":"@owasp_crs/x.conf","rule_id":942100,"unique_id":"A"},"time":"2026-12-31T13:30:00Z"}`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Follow(ctx, lines); close(done) }()
	wait := func(want uint64) {
		t.Helper()
		for range 500 {
			if m.Counts().Matches == want {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Fatalf("matches counted: %d, want %d", m.Counts().Matches, want)
	}
	wait(1)
	lines.Append("not a match")
	lines.Append(`{"match":{"file":"@owasp_crs/x.conf","rule_id":941100,"unique_id":"B"},"time":"2026-12-31T13:30:01Z"}`)
	wait(2)
	if got, _ := m.Matches(0); len(got) != 2 || got[0].Rule != 941100 {
		t.Errorf("followed: %+v", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Follow didn't stop with its context")
	}
}

// A number in exclude that names no rule the engine carries is said -
// where the image lists them.
func TestUnknownRules(t *testing.T) {
	old := RulesFile
	t.Cleanup(func() { RulesFile = old })
	RulesFile = filepath.Join(t.TempDir(), "none")
	if got := New().unknownRules([]int{1, 2}); got != nil {
		t.Errorf("without the list: %v", got)
	}
	RulesFile = filepath.Join(t.TempDir(), "rule-ids")
	if err := os.WriteFile(RulesFile, []byte("200002\n913100\n942100\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New()
	if got := m.unknownRules([]int{913100, 913999, 942100, 5}); len(got) != 2 || got[0] != 913999 || got[1] != 5 {
		t.Errorf("unknown rules: %v", got)
	}
	p, errs := Parse([]byte(`{"mode": "detect", "inspect": {"paths": ["/login"]}, "exclude": [913100, 913999]}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	w := strings.Join(m.warnings(p), "\n")
	if !strings.Contains(w, "exclude: 913999 names no rule of") || !strings.Contains(w, "nothing is taken out for it") {
		t.Errorf("warnings: %q", w)
	}
	if got := numbers([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}); got != "1, 2, 3, 4, 5, 6, 7, 8 and 2 more" {
		t.Errorf("numbers: %q", got)
	}
}

// What a client sent is kept short: its URI and what a rule found in it
// are as long as the client likes, and the node keeps two thousand.
func TestMatchesKeepRequestsShort(t *testing.T) {
	long := strings.Repeat("é", 5000)
	m := noted(`{"match":{"client":"198.51.100.7","file":"@owasp_crs/x.conf","rule_id":942100,"msg":"m","data":"Matched Data: ` + long + `","uri":"/login?q=` + long + `","unique_id":"A"},"time":"2026-12-31T13:30:00Z"}`)
	got, _ := m.Matches(0)
	if len(got) != 1 {
		t.Fatalf("matches: %+v", got)
	}
	x := got[0]
	if len(x.URI) > maxURI+len("…") || !strings.HasPrefix(x.URI, "/login?q=é") || !strings.HasSuffix(x.URI, "…") || !utf8.ValidString(x.URI) {
		t.Errorf("the URI kept: %d bytes, valid %v", len(x.URI), utf8.ValidString(x.URI))
	}
	if len(x.Data) > maxText+len("…") || !strings.HasSuffix(x.Data, "…") || !utf8.ValidString(x.Data) {
		t.Errorf("the data kept: %d bytes, valid %v", len(x.Data), utf8.ValidString(x.Data))
	}
	if clip("short", 10) != "short" || clip("abcdef", 3) != "abc…" || clip("éé", 3) != "é…" {
		t.Errorf("clip: %q %q %q", clip("short", 10), clip("abcdef", 3), clip("éé", 3))
	}
}
