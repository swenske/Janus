package waf

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/swenske/Janus/internal/ring"
)

// What the engine matched (docs/guide/waf-extension.md "What the engine
// matched"). The engine logs a line for each rule that matches a
// request: janusd reads them as they come, keeps the last ones - what a
// policy is tuned from in detect mode, before it blocks - and counts
// them. Nothing of it is on STATE: it starts again with janusd.

// Match is one rule the engine matched on one request, as its log has
// it. A request's matches share Request: the rules that found something,
// then, when its score reaches the policy's threshold, the rule set's
// evaluation ("Inbound Anomaly Score Exceeded (Total Score: 20)") and
// its report of the scores.
type Match struct {
	At     time.Time
	Client string
	URI    string
	Rule   int
	// Message and Data: what the rule looks for, and what it found.
	Message, Data string
	// Severity is the rule's, in the engine's word - "critical", "error",
	// "warning", "notice": what a match adds to its request's score; ""
	// for a rule that has none.
	Severity string
	// From says whose rule it is: the Core Rule Set's - the ones that
	// score -, a check of the engine's own settings, or one of the
	// policy's directives, which its exclude doesn't take out.
	From string
	// Request is the engine's identifier for the request.
	Request string
	// Blocking: the engine was refusing when the rule matched (block
	// mode). The engine says it of every match of a request then - not of
	// the one that refused - and of none in detect mode.
	Blocking bool
}

// Whose rule a match's is, by the file the engine read it from.
const (
	FromRuleSet = "rule_set"
	FromEngine  = "engine"
	FromPolicy  = "policy"
)

// What a match is.
const (
	// KindRule: a rule of the rule set found something.
	KindRule = "rule"
	// KindEvaluation: the rule set's verdict on a request's score, logged
	// once it reaches the threshold - what refuses it in block mode.
	KindEvaluation = "evaluation"
	// KindReport: the rule set's report of a request's scores.
	KindReport = "report"
	// KindEngine: a check of the engine's own settings (a body it
	// couldn't parse).
	KindEngine = "engine"
	// KindOwn: one of the policy's own directives.
	KindOwn = "own"
)

// Kind says what a match is.
func (m Match) Kind() string {
	switch m.From {
	case FromPolicy:
		return KindOwn
	case FromEngine:
		return KindEngine
	}
	switch m.Rule / 1000 {
	case 949, 959:
		return KindEvaluation
	case 980:
		return KindReport
	}
	return KindRule
}

func ruleFrom(file string) string {
	switch {
	case strings.HasPrefix(file, "@owasp_crs/"):
		return FromRuleSet
	case strings.HasPrefix(file, "@"):
		return FromEngine
	}
	return FromPolicy
}

// parseMatch reads one line of the engine's output: a JSON object, a
// "match" in those that say a rule matched.
func parseMatch(line string) (Match, bool) {
	i := strings.IndexByte(line, '{')
	if i < 0 || !strings.Contains(line, `"match"`) {
		return Match{}, false
	}
	var rec struct {
		Time  string `json:"time"`
		Match *struct {
			Client     string `json:"client"`
			File       string `json:"file"`
			RuleID     int    `json:"rule_id"`
			Msg        string `json:"msg"`
			Data       string `json:"data"`
			Severity   string `json:"severity"`
			URI        string `json:"uri"`
			UniqueID   string `json:"unique_id"`
			Disruptive bool   `json:"disruptive"`
		} `json:"match"`
	}
	if json.Unmarshal([]byte(line[i:]), &rec) != nil || rec.Match == nil {
		return Match{}, false
	}
	// What a client sent is in the URI and in what a rule found: kept
	// short - the engine's log has the whole of it.
	m := Match{
		Client: clip(rec.Match.Client, 64), URI: clip(rec.Match.URI, maxURI), Rule: rec.Match.RuleID, Message: clip(rec.Match.Msg, maxText),
		Data: clip(rec.Match.Data, maxText), Request: clip(rec.Match.UniqueID, 64), Severity: clip(rec.Match.Severity, 16),
		From: ruleFrom(rec.Match.File), Blocking: rec.Match.Disruptive,
	}
	if m.Severity == "unknown" {
		m.Severity = ""
	}
	if t, err := time.Parse(time.RFC3339, rec.Time); err == nil {
		m.At = t
	}
	return m, true
}

// MatchesKept is how many matches the node keeps: the last ones.
const MatchesKept = 2000

// What a kept match holds of a request at most: a client chooses how
// long its URI and the value a rule matched are, and janusd keeps two
// thousand of them in memory.
const (
	maxURI  = 1024
	maxText = 512
)

// clip cuts s to n bytes at most, at a character's boundary, and says
// so with an ellipsis.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// Follow reads the engine's output as janusd keeps it - lines is its
// service's log - until ctx is done.
func (m *Manager) Follow(ctx context.Context, lines *ring.Ring[string]) {
	var seq uint64
	for {
		changed := lines.Changed()
		got, next := lines.Since(seq)
		seq = next
		for _, line := range got {
			m.note(line)
		}
		if len(got) > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// note keeps and counts one line of the engine's output, when it says a
// rule matched.
func (m *Manager) note(line string) {
	match, ok := parseMatch(line)
	if !ok {
		return
	}
	m.matches.Append(match)
	switch match.Kind() {
	case KindEvaluation:
		// While blocking, HAProxy counts what it refuses itself
		// (RefusedVar): the engine logs its verdict whether HAProxy still
		// waited for it or not.
		if !match.Blocking {
			m.counts.detected.Add(1)
		}
	case KindReport:
	default:
		m.counts.matches.Add(1)
	}
}

// reloadCounter adds a counter of HAProxy's up across its reloads: each
// new process starts it again at zero.
type reloadCounter struct{ last, base int64 }

func (c *reloadCounter) see(v int64) {
	if v < c.last {
		c.base += c.last
	}
	c.last = v
}

func (c *reloadCounter) total() uint64 { return uint64(max(c.base+c.last, 0)) } //nolint:gosec // G115: never negative

// haproxyCounts reads what the frontends' lines count in the running
// HAProxy: the requests refused on the engine's verdict, and those the
// engine didn't judge. HAProxyFiles reads them before each new HAProxy
// starts, and Watch often: little is lost across a reload.
func (m *Manager) haproxyCounts() (refused, unjudged uint64) {
	m.hap.mu.Lock()
	defer m.hap.mu.Unlock()
	if m.ProcVar != nil {
		if v, err := m.ProcVar(RefusedVar); err == nil {
			m.hap.refused.see(v)
		}
		if v, err := m.ProcVar(UnjudgedVar); err == nil {
			m.hap.unjudged.see(v)
		}
	}
	return m.hap.refused.total(), m.hap.unjudged.total()
}

// Watch reads HAProxy's counts every interval while a policy has
// requests inspected, until ctx is done: a reload starts them again.
func (m *Manager) Watch(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if p := m.active.Load(); p != nil && p.ModeOr() != ModeOff {
				m.haproxyCounts()
			}
		}
	}
}

// Counts are what the engine matched, and what HAProxy did of it, since
// janusd started.
type Counts struct {
	// Matches: rules that found something - the rule set's evaluation and
	// report of a request's score aren't counted.
	Matches uint64
	// Refused: requests HAProxy refused on the engine's verdict - a 403.
	// Detected: those whose score reached the threshold in detect mode,
	// and went on.
	Refused, Detected uint64
	// Unjudged: inspected requests the engine didn't judge - it was down,
	// or answered too late: they went on, or got a 503, as the policy's
	// on_error says. HAProxy's count, a little under the truth when many
	// threads count at once.
	Unjudged uint64
}

// Counts returns them.
func (m *Manager) Counts() Counts {
	refused, unjudged := m.haproxyCounts()
	return Counts{Matches: m.counts.matches.Load(), Refused: refused, Detected: m.counts.detected.Load(), Unjudged: unjudged}
}

// Matches returns what the engine matched lately, the newest first,
// limit at most, and whether there were older ones - kept and left out,
// or no longer kept. A request comes whole or not at all: the matches of
// one the limit cuts through are left out.
func (m *Manager) Matches(limit int) (out []Match, more bool) {
	if limit <= 0 || limit > MatchesKept {
		limit = MatchesKept
	}
	kept, end := m.matches.Last(0)
	return wholeRequests(kept, limit, end > uint64(len(kept)))
}

// wholeRequests turns matches oldest first into the newest first, limit
// at most, no request cut.
func wholeRequests(oldestFirst []Match, limit int, more bool) ([]Match, bool) {
	out := make([]Match, len(oldestFirst))
	for i, m := range oldestFirst {
		out[len(out)-1-i] = m
	}
	if len(out) <= limit {
		return out, more
	}
	// The requests with a match beyond the limit: theirs are left out,
	// wherever they are - two requests judged at once mix their lines.
	cut := map[string]bool{}
	for _, m := range out[limit:] {
		if m.Request != "" {
			cut[m.Request] = true
		}
	}
	whole := make([]Match, 0, limit)
	for _, m := range out[:limit] {
		if !cut[m.Request] {
			whole = append(whole, m)
		}
	}
	if len(whole) == 0 {
		// One request alone is over the limit: its newest matches.
		whole = out[:limit]
	}
	return whole, true
}

// Request is what the engine matched on one request: who asked, what,
// the rules that found something in the order they matched, and what
// became of it.
type Request struct {
	ID          string
	At          time.Time
	Client, URI string
	Rules       []Match
	// Score is the request's, as the rule set's own lines say it; -1 when
	// none does. Threshold: what it was judged against; -1 the same.
	Score, Threshold int
	// Verdict: what became of the request.
	Verdict string
}

// What became of a request.
const (
	// VerdictRefused: its score reached the threshold while the engine
	// refused - a 403.
	VerdictRefused = "refused"
	// VerdictWould: it reached the threshold in detect mode and went on -
	// block mode refuses it.
	VerdictWould = "would be refused"
	// VerdictUnder: rules of the rule set matched, under the threshold.
	VerdictUnder = "under the threshold"
	// VerdictOther: only rules that add to no score matched - the
	// policy's own, the engine's checks: what they do with a request is
	// theirs, and the engine's log doesn't say it.
	VerdictOther = "no score"
)

var (
	totalScore  = regexp.MustCompile(`Total Score: (\d+)`)
	inboundPart = regexp.MustCompile(`Inbound Scores: blocking=(\d+)[^)]*threshold=(\d+)`)
)

// Requests gathers matches - the newest first, as Matches gives them - by
// request, the newest request first. A match without a request's
// identifier is a request by itself.
func Requests(matches []Match) []Request {
	byID := map[string]*Request{}
	var order []*Request
	state := map[*Request]struct{ evaluated, blocking bool }{}
	lone := 0
	for _, m := range matches {
		id := m.Request
		if id == "" {
			lone++
			id = "-" + strconv.Itoa(lone)
		}
		r := byID[id]
		if r == nil {
			r = &Request{ID: id, At: m.At, Client: m.Client, URI: m.URI, Score: -1, Threshold: -1}
			byID[id] = r
			order = append(order, r)
		}
		if m.At.After(r.At) {
			r.At = m.At
		}
		st := state[r]
		st.blocking = st.blocking || m.Blocking
		switch m.Kind() {
		case KindEvaluation:
			st.evaluated = true
			if g := totalScore.FindStringSubmatch(m.Message); g != nil {
				r.Score, _ = strconv.Atoi(g[1])
			}
		case KindReport:
			if g := inboundPart.FindStringSubmatch(m.Message); g != nil {
				if r.Score < 0 {
					r.Score, _ = strconv.Atoi(g[1])
				}
				r.Threshold, _ = strconv.Atoi(g[2])
			}
		default:
			// Newest first in: a request's rules in the order they matched.
			r.Rules = append([]Match{m}, r.Rules...)
		}
		state[r] = st
	}
	out := make([]Request, 0, len(order))
	for _, r := range order {
		st := state[r]
		switch {
		case st.evaluated && st.blocking:
			r.Verdict = VerdictRefused
		case st.evaluated:
			r.Verdict = VerdictWould
		default:
			r.Verdict = VerdictOther
			for _, x := range r.Rules {
				if x.Kind() == KindRule {
					r.Verdict = VerdictUnder
					break
				}
			}
		}
		out = append(out, *r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

// RuleCount is a rule among those that found something: how often, on
// how many requests, how many of those reached the threshold.
type RuleCount struct {
	Rule     int
	Message  string
	Severity string
	Kind     string
	Matches  int
	Requests int
	Over     int
	Last     time.Time
}

// RankRules ranks the rules that found something by how often they
// matched - then by how many requests, then by number. The rule set's
// evaluation and report aren't rules to tune: they aren't ranked.
func RankRules(requests []Request) []RuleCount {
	byRule := map[int]*RuleCount{}
	for _, r := range requests {
		seen := map[int]bool{}
		for _, x := range r.Rules {
			e := byRule[x.Rule]
			if e == nil {
				e = &RuleCount{Rule: x.Rule, Message: x.Message, Severity: x.Severity, Kind: x.Kind()}
				byRule[x.Rule] = e
			}
			e.Matches++
			if seen[x.Rule] {
				continue
			}
			seen[x.Rule] = true
			e.Requests++
			if r.Verdict == VerdictRefused || r.Verdict == VerdictWould {
				e.Over++
			}
			if r.At.After(e.Last) {
				e.Last = r.At
			}
		}
	}
	out := make([]RuleCount, 0, len(byRule))
	for _, e := range byRule {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Matches != b.Matches {
			return a.Matches > b.Matches
		}
		if a.Requests != b.Requests {
			return a.Requests > b.Requests
		}
		return a.Rule < b.Rule
	})
	return out
}
