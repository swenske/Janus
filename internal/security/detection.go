package security

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Causes of a decision the node makes by itself: what the address did.
const (
	CauseManual      = "manual"
	CauseConnections = "flood"  // too many new connections
	CauseErrors      = "errors" // too many requests answered 4xx
	CauseProbes      = "probe"  // known probes: trap paths, scanners
	CauseAuth        = "auth"   // refused sign-ins
	CauseReports     = "report" // what applications and the node reported
)

// Detection is what the node finds hostile by itself, from what HAProxy
// counts for each address in the janus_security table - for the frontends
// whose configuration tracks it - and from what is reported
// (SecurityReport). An address over a threshold is blocked for the first
// duration of Ban, for the next one if it comes back, and so on.
type Detection struct {
	// Connections: new connections from one address within 10 seconds.
	Connections *Threshold `json:"connections,omitempty"`
	// Errors: requests of one address answered 4xx within 10 seconds.
	Errors *Threshold `json:"errors,omitempty"`
	// Probes: the score of an address's known probes within a minute -
	// each trap path or scanner's agent adds its weight (Rules).
	Probes *Threshold `json:"probes,omitempty"`
	// Auth: sign-ins refused to one address (answers 401 and 403) within
	// a minute.
	Auth *Threshold `json:"auth,omitempty"`
	// Reports: the weight reported against one address within 10
	// minutes.
	Reports *Threshold `json:"reports,omitempty"`
	// Ban is how long each successive block of an address lasts:
	// ["10m", "1h", "24h", "7d"] when empty.
	Ban []string `json:"ban,omitempty"`
	// Forget is how long an address's past blocks count ("7d").
	Forget string `json:"forget,omitempty"`
	// Rules are the known probes HAProxy scores.
	Rules *Rules `json:"rules,omitempty"`
}

// Threshold is one detection: off, or what an address must exceed.
type Threshold struct {
	// Over is the count or the score an address must exceed; 0: the
	// default of its detection.
	Over int `json:"over,omitempty"`
	// Off turns the detection off.
	Off bool `json:"off,omitempty"`
}

// Rules are the known probes: what the image ships (Builtin), and the
// policy's own.
type Rules struct {
	// Builtin: false leaves out the rules the image ships.
	Builtin *bool `json:"builtin,omitempty"`
	// AIBots says what to do with the crawlers of AI companies that name
	// themselves: "block" (the default), "score" (as a probe) or "allow".
	AIBots string `json:"ai_bots,omitempty"`
	// Paths are request paths and what a request for one is worth: a
	// path that begins with a key adds its weight to the address's score.
	Paths map[string]int `json:"paths,omitempty"`
	// Agents are parts of User-Agent values, lowercase, and their weight.
	Agents map[string]int `json:"agents,omitempty"`
}

// Default thresholds.
const (
	DefaultConnections = 300 // new connections in 10 s
	DefaultErrors      = 100 // 4xx answers in 10 s
	DefaultProbes      = 20  // probe score in a minute
	DefaultAuth        = 20  // refused sign-ins in a minute
	DefaultReports     = 10  // reported weight in 10 minutes
	DefaultForget      = 7 * 24 * time.Hour
	maxRuleEntries     = 2000
	maxRuleWeight      = 1000
)

// DefaultBan is the ladder of an address blocked again and again.
var DefaultBan = []time.Duration{10 * time.Minute, time.Hour, 24 * time.Hour, 7 * 24 * time.Hour}

// over is t's threshold: def when it names none, 0 when it is off.
func (t *Threshold) over(def int) int {
	switch {
	case t == nil:
		return def
	case t.Off:
		return 0
	case t.Over > 0:
		return t.Over
	}
	return def
}

// Thresholds are the detection's, resolved: 0 means off. A nil Detection
// detects nothing.
type Thresholds struct {
	Connections, Errors, Probes, Auth, Reports int
}

// Thresholds resolves d's.
func (d *Detection) Thresholds() Thresholds {
	if d == nil {
		return Thresholds{}
	}
	return Thresholds{
		Connections: d.Connections.over(DefaultConnections),
		Errors:      d.Errors.over(DefaultErrors),
		Probes:      d.Probes.over(DefaultProbes),
		Auth:        d.Auth.over(DefaultAuth),
		Reports:     d.Reports.over(DefaultReports),
	}
}

// Ladder is how long each successive block lasts.
func (d *Detection) Ladder() []time.Duration {
	if d == nil || len(d.Ban) == 0 {
		return DefaultBan
	}
	out := make([]time.Duration, 0, len(d.Ban))
	for _, s := range d.Ban {
		if dur, err := ParseDuration(s); err == nil && dur > 0 {
			out = append(out, dur)
		}
	}
	if len(out) == 0 {
		return DefaultBan
	}
	return out
}

// ForgetAfter is how long past blocks count.
func (d *Detection) ForgetAfter() time.Duration {
	if d != nil && d.Forget != "" {
		if dur, err := ParseDuration(d.Forget); err == nil && dur > 0 {
			return dur
		}
	}
	return DefaultForget
}

// AI bot policies.
const (
	AIBlock = "block"
	AIScore = "score"
	AIAllow = "allow"
)

// AIBotsOr is what the rules do with AI crawlers: blocked unless said
// otherwise.
func (r *Rules) AIBotsOr() string {
	if r == nil || r.AIBots == "" {
		return AIBlock
	}
	return r.AIBots
}

// BuiltinOn reports whether the image's rules are used.
func (r *Rules) BuiltinOn() bool { return r == nil || r.Builtin == nil || *r.Builtin }

func (d *Detection) check() []string {
	if d == nil {
		return nil
	}
	var errs []string
	bad := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	for name, t := range map[string]*Threshold{"connections": d.Connections, "errors": d.Errors, "probes": d.Probes, "auth": d.Auth, "reports": d.Reports} {
		if t != nil && (t.Over < 0 || t.Over > 10_000_000) {
			bad("detection: %s: over %d", name, t.Over)
		}
	}
	if len(d.Ban) > 10 {
		bad("detection: ban: 10 durations at most")
	}
	var last time.Duration
	for _, s := range d.Ban {
		dur, err := ParseDuration(s)
		switch {
		case err != nil:
			bad("detection: ban: %v", err)
		case dur < time.Minute || dur > 365*24*time.Hour:
			bad("detection: ban: %s: between 1m and 365d", s)
		case dur < last:
			bad("detection: ban: %s is shorter than the block before it", s)
		}
		last = dur
	}
	if d.Forget != "" {
		if dur, err := ParseDuration(d.Forget); err != nil {
			bad("detection: forget: %v", err)
		} else if dur < time.Hour {
			bad("detection: forget: %s: 1h at least", d.Forget)
		}
	}
	if r := d.Rules; r != nil {
		switch r.AIBots {
		case "", AIBlock, AIScore, AIAllow:
		default:
			bad("detection: rules: ai_bots %q: block, score or allow", r.AIBots)
		}
		if len(r.Paths) > maxRuleEntries || len(r.Agents) > maxRuleEntries {
			bad("detection: rules: %d entries at most in paths, and in agents", maxRuleEntries)
		}
		for _, k := range sortedKeys(r.Paths) {
			if msg := ruleKey(k, true); msg != "" {
				bad("detection: rules: path %q: %s", k, msg)
			}
			if w := r.Paths[k]; w < 0 || w > maxRuleWeight {
				bad("detection: rules: path %q: weight %d: 0 to %d", k, w, maxRuleWeight)
			}
		}
		for _, k := range sortedKeys(r.Agents) {
			if msg := ruleKey(k, false); msg != "" {
				bad("detection: rules: agent %q: %s", k, msg)
			}
			if k != strings.ToLower(k) {
				bad("detection: rules: agent %q: lowercase - agents are compared in lowercase", k)
			}
			if w := r.Agents[k]; w < 0 || w > maxRuleWeight {
				bad("detection: rules: agent %q: weight %d: 0 to %d", k, w, maxRuleWeight)
			}
		}
	}
	return errs
}

// ruleKey says why key can't be a line of a HAProxy map file: the key is
// the line's first word.
func ruleKey(key string, path bool) string {
	switch {
	case key == "":
		return "empty"
	case len(key) > 200:
		return "200 characters at most"
	case strings.ContainsAny(key, " \t\r\n") || strings.HasPrefix(key, "#"):
		return "no space, and no # first: it is one word of a map file"
	case path && !strings.HasPrefix(key, "/"):
		return "a path begins with /"
	}
	for _, c := range key {
		if c < 0x21 || c > 0x7e {
			return "printable ASCII only"
		}
	}
	return ""
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
