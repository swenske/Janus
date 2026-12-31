// Package waf is the node's part of the waf extension
// (docs/guide/waf-extension.md): a web application firewall for what
// HAProxy serves over HTTP - the OWASP Core Rule Set run by Coraza,
// reached from HAProxy through its SPOE filter.
//
// The engine (coraza-spoa, its own SELinux domain) judges requests and
// nothing else: it listens on the loopback, reads one file janusd writes
// for it, and logs what it matched. janusd keeps the policy - what is
// inspected, how strictly, what happens when the engine doesn't answer -
// and writes from it the engine's configuration and the two files
// HAProxy reads: the SPOE section that says which requests are sent, and
// the backend that reaches the engine. A frontend takes three fixed
// lines; everything that changes is the policy's.
//
// Inspection costs milliseconds of processor a request: a policy names
// the paths worth it rather than every request.
package waf

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Modes.
const (
	ModeOff    = "off"    // nothing is sent to the engine
	ModeDetect = "detect" // judged and logged, never refused
	ModeBlock  = "block"  // refused
)

// What a request gets when the engine doesn't answer.
const (
	OnErrorPass = "pass" // it goes on, uninspected
	OnErrorDeny = "deny" // it is refused (503)
)

// Limits and defaults.
const (
	MaxPolicyBytes   = 128 << 10
	DefaultParanoia  = 1
	MaxParanoia      = 4
	DefaultThreshold = 5
	MaxThreshold     = 1000
	maxPaths         = 100
	maxPath          = 200
	maxMethods       = 10
	maxExclude       = 500
	maxDirectives    = 200
	maxDirective     = 2000
)

// Policy is the extension's configuration: a JSON document, on STATE
// (config/waf.json).
type Policy struct {
	// Mode: "off", "detect" (the default of a new policy) or "block".
	Mode string `json:"mode"`
	// Inspect says which requests are sent to the engine; nil: every
	// request of the frontends that have the lines.
	Inspect *Inspect `json:"inspect,omitempty"`
	// Paranoia is the rule set's paranoia level, 1 (the default) to 4:
	// higher levels catch more and refuse more that was legitimate.
	Paranoia int `json:"paranoia,omitempty"`
	// Threshold is the anomaly score from which a request is refused (5:
	// one critical match).
	Threshold int `json:"threshold,omitempty"`
	// OnError: "pass" (the default) or "deny" - what an inspected request
	// gets when the engine doesn't answer.
	OnError string `json:"on_error,omitempty"`
	// Exclude are rules taken out, by their number: the ones that refuse
	// what an application legitimately does.
	Exclude []int `json:"exclude,omitempty"`
	// Directives are rules of one's own, in the engine's language
	// (SecLang), one a line, read after the rule set.
	Directives []string `json:"directives,omitempty"`
}

// Inspect says which requests are worth the engine's time: those whose
// path begins with one of Paths and whose method is one of Methods - a
// list left empty doesn't narrow.
type Inspect struct {
	Paths   []string `json:"paths,omitempty"`
	Methods []string `json:"methods,omitempty"`
}

// ModeOr is the policy's mode; a nil policy is off.
func (p *Policy) ModeOr() string {
	if p == nil || p.Mode == "" {
		return ModeOff
	}
	return p.Mode
}

// ParanoiaOr, ThresholdOr and OnErrorOr are the policy's, with their
// defaults.
func (p *Policy) ParanoiaOr() int {
	if p == nil || p.Paranoia == 0 {
		return DefaultParanoia
	}
	return p.Paranoia
}

func (p *Policy) ThresholdOr() int {
	if p == nil || p.Threshold == 0 {
		return DefaultThreshold
	}
	return p.Threshold
}

func (p *Policy) OnErrorOr() string {
	if p == nil || p.OnError == "" {
		return OnErrorPass
	}
	return p.OnError
}

// Everything reports whether the policy has every request inspected.
func (p *Policy) Everything() bool {
	return p.Inspect == nil || (len(p.Inspect.Paths) == 0 && len(p.Inspect.Methods) == 0)
}

var (
	// A path goes into an HAProxy ACL as it is: one word, nothing HAProxy
	// reads as more.
	pathPattern   = regexp.MustCompile(`^/[A-Za-z0-9/._~%+@:=,-]*$`)
	methodPattern = regexp.MustCompile(`^[A-Z]{1,16}$`)
	// What a policy's own directives may not set: where the engine reads
	// and writes, and whether it refuses - the node's and the mode's.
	ownedDirective = regexp.MustCompile(`(?i)^\s*(include|secruleengine|secauditlog[a-z0-9]*|secdebuglog[a-z]*|secdatadir|secuploaddir|sectmpdir|secremoterules[a-z]*|secrulescript|secwebappid|secserversignature)\b`)
)

// Parse reads a policy document strictly - an operator's: a key it
// doesn't know is a mistake - and checks it. It returns every complaint.
func Parse(doc []byte) (*Policy, []string) { return parse(doc, true) }

// Load reads a saved policy leniently: a release that knows fewer keys
// than the one that saved it still runs what it knows
// (internal/settingscompat).
func Load(doc []byte) (*Policy, error) {
	p, errs := parse(doc, false)
	if len(errs) > 0 {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	return p, nil
}

func parse(doc []byte, strict bool) (*Policy, []string) {
	if len(doc) > MaxPolicyBytes {
		return nil, []string{fmt.Sprintf("the policy is over %d bytes", MaxPolicyBytes)}
	}
	var p Policy
	dec := json.NewDecoder(bytes.NewReader(doc))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(&p); err != nil {
		return nil, []string{"not a policy: " + strings.TrimPrefix(err.Error(), "json: ")}
	}
	if dec.More() {
		return nil, []string{"not a policy: something follows the document"}
	}
	if errs := p.Check(); len(errs) > 0 {
		return nil, errs
	}
	return &p, nil
}

// Check returns what is wrong with p, and normalizes it. What only the
// engine can tell - a rule of one's own that doesn't parse - is its to
// say (Manager.Check).
func (p *Policy) Check() []string {
	var errs []string
	bad := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	switch p.Mode {
	case "":
		p.Mode = ModeDetect
	case ModeOff, ModeDetect, ModeBlock:
	default:
		bad("mode %q: off, detect or block", p.Mode)
	}
	if p.Paranoia < 0 || p.Paranoia > MaxParanoia {
		bad("paranoia %d: 1 to %d", p.Paranoia, MaxParanoia)
	}
	if p.Threshold < 0 || p.Threshold > MaxThreshold {
		bad("threshold %d: 1 to %d", p.Threshold, MaxThreshold)
	}
	switch p.OnError {
	case "", OnErrorPass, OnErrorDeny:
	default:
		bad("on_error %q: pass or deny", p.OnError)
	}
	if in := p.Inspect; in != nil {
		if len(in.Paths) > maxPaths {
			bad("inspect: %d paths: %d at most", len(in.Paths), maxPaths)
		}
		for _, path := range in.Paths {
			if len(path) > maxPath || !pathPattern.MatchString(path) {
				bad("inspect: path %q: the beginning of a path, from its slash - letters, digits and the usual punctuation, %d characters at most", path, maxPath)
			}
		}
		slices.Sort(in.Paths)
		in.Paths = slices.Compact(in.Paths)
		if len(in.Methods) > maxMethods {
			bad("inspect: %d methods: %d at most", len(in.Methods), maxMethods)
		}
		for i, m := range in.Methods {
			in.Methods[i] = strings.ToUpper(m)
			if !methodPattern.MatchString(in.Methods[i]) {
				bad("inspect: method %q: GET, POST, PUT...", m)
			}
		}
		slices.Sort(in.Methods)
		in.Methods = slices.Compact(in.Methods)
		if len(in.Paths) == 0 && len(in.Methods) == 0 {
			p.Inspect = nil
		}
	}
	if len(p.Exclude) > maxExclude {
		bad("exclude: %d rules: %d at most", len(p.Exclude), maxExclude)
	}
	for _, id := range p.Exclude {
		if id < 1 || id > 9_999_999 {
			bad("exclude: %d isn't a rule's number", id)
		}
	}
	slices.Sort(p.Exclude)
	p.Exclude = slices.Compact(p.Exclude)
	if len(p.Directives) > maxDirectives {
		bad("directives: %d lines: %d at most", len(p.Directives), maxDirectives)
	}
	for i, d := range p.Directives {
		switch {
		case strings.TrimSpace(d) == "":
			bad("directives: line %d is empty", i+1)
		case len(d) > maxDirective:
			bad("directives: line %d is over %d characters", i+1, maxDirective)
		case strings.ContainsFunc(d, func(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f }):
			bad("directives: line %d holds a control character - one directive a line", i+1)
		case ownedDirective.MatchString(d):
			bad("directives: line %d (%s): the node sets that itself - the mode says whether requests are refused, and the engine reads and writes no file of its own", i+1, strings.Fields(d)[0])
		}
	}
	return errs
}

// Canonical is p as the node saves it: indented JSON, keys in the
// struct's order, written as typed.
func (p *Policy) Canonical() []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(p)
	return b.Bytes()
}
