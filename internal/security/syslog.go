package security

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// What applications log (docs/guide/security-extension.md "What
// applications log"): behind the node an application no longer sees its
// clients' addresses - on TCP passed through it sees the node's -, so
// the blocking it did by itself after refused sign-ins is blind. It can
// still say that a sign-in was refused: most log it, and send their logs
// by syslog. The node takes those lines (the daemon listens, in its own
// SELinux domain: it reads what the outside sends), keeps the ones a
// pattern of the policy matches, and holds each against a client - the
// one the line names when it names one that isn't the node, else the one
// the node itself saw connect to that application just before. Never an
// address taken from a packet alone: only a client the node saw.

// Syslog is the policy's syslog section.
type Syslog struct {
	// Listen is where the node takes syslog, over UDP and TCP: ":5514"
	// when empty. A port above 1023.
	Listen string `json:"listen,omitempty"`
	// Sources are the applications heard.
	Sources []SyslogSource `json:"sources"`
}

// SyslogSource is one application that sends its logs.
type SyslogSource struct {
	// Name: lowercase letters, digits and dashes, 32 at most.
	Name string `json:"name"`
	// From are the addresses and prefixes its lines come from - the
	// application's own, as the node sees it. A line from anywhere else
	// is not read.
	From []string `json:"from"`
	// Match are regular expressions (RE2 syntax): a line one of them
	// matches is a refused sign-in. A group named "addr" gives the
	// client's address when the line holds it.
	Match []string `json:"match"`
	// Cause is what a block made of these lines says ("auth").
	Cause string `json:"cause,omitempty"`
	// Weight is what one line adds to what is reported against the
	// client (1); detection.reports is the threshold.
	Weight int `json:"weight,omitempty"`
	// Within is how young a client's connection to the application must
	// be for a line that names no client to be held against it ("60s"):
	// a sign-in is refused soon after a client connects.
	Within string `json:"within,omitempty"`
	// AlertOnly records an event for each line held against a client and
	// adds nothing to what is reported against it.
	AlertOnly bool `json:"alert_only,omitempty"`
}

// Limits and defaults of the syslog section.
const (
	DefaultSyslogListen = ":5514"
	DefaultSyslogWithin = time.Minute
	MaxSyslogWithin     = 10 * time.Minute
	MaxSyslogSources    = 16
	maxSyslogFrom       = 32
	maxSyslogMatch      = 16
	maxSyslogPattern    = 512
	// SyslogAddrGroup is the pattern group that holds a client's address.
	SyslogAddrGroup = "addr"
)

// ListenOr is where the node listens.
func (s *Syslog) ListenOr() string {
	if s == nil || s.Listen == "" {
		return DefaultSyslogListen
	}
	return s.Listen
}

// On reports whether the policy has the node listen.
func (s *Syslog) On() bool { return s != nil && len(s.Sources) > 0 }

// CauseOr, WeightOr and WithinOr are a source's, with their defaults.
func (s SyslogSource) CauseOr() string {
	if s.Cause == "" {
		return CauseAuth
	}
	return s.Cause
}

func (s SyslogSource) WeightOr() int {
	if s.Weight <= 0 {
		return 1
	}
	return s.Weight
}

func (s SyslogSource) WithinOr() time.Duration {
	if d, err := time.ParseDuration(s.Within); err == nil && d > 0 {
		return d
	}
	return DefaultSyslogWithin
}

// Senders are the source's From, parsed; Patterns its Match, compiled.
// Both are empty for what Check refused.
func (s SyslogSource) Senders() []netip.Prefix {
	var out []netip.Prefix
	for _, f := range s.From {
		if p, err := ParseTarget(f); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func (s SyslogSource) Patterns() []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, m := range s.Match {
		if re, err := regexp.Compile(m); err == nil {
			out = append(out, re)
		}
	}
	return out
}

// Source returns the source named name.
func (s *Syslog) Source(name string) (SyslogSource, bool) {
	if s == nil {
		return SyslogSource{}, false
	}
	for _, src := range s.Sources {
		if src.Name == name {
			return src, true
		}
	}
	return SyslogSource{}, false
}

// check returns what is wrong with s, and normalizes its addresses.
func (s *Syslog) check() []string {
	if s == nil {
		return nil
	}
	var errs []string
	bad := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	if s.Listen != "" {
		host, port, err := net.SplitHostPort(s.Listen)
		n, perr := strconv.Atoi(port)
		switch {
		case err != nil || perr != nil:
			bad("syslog: listen %q: an address and a port (\":5514\", \"10.0.0.5:5514\")", s.Listen)
		case n < 1024 || n > 65535:
			bad("syslog: listen %q: a port from 1024 to 65535 - the daemon that listens has no privilege", s.Listen)
		case host != "":
			if a, err := netip.ParseAddr(host); err != nil || a.Zone() != "" {
				bad("syslog: listen %q: %q isn't an address of the node", s.Listen, host)
			}
		}
	}
	if len(s.Sources) == 0 {
		bad("syslog: no source - name the applications heard, or leave the section out")
	}
	if len(s.Sources) > MaxSyslogSources {
		bad("syslog: %d sources: %d at most", len(s.Sources), MaxSyslogSources)
	}
	seen := map[string]bool{}
	for i := range s.Sources {
		src := &s.Sources[i]
		where := fmt.Sprintf("syslog source %q", src.Name)
		if !listName.MatchString(src.Name) {
			bad("syslog source %d: its name %q must be lowercase letters, digits and dashes, 32 at most", i+1, src.Name)
			continue
		}
		if seen[src.Name] {
			bad("%s: named twice", where)
		}
		seen[src.Name] = true
		if len(src.From) == 0 {
			bad("%s: from: the addresses its lines come from - a line from anywhere else is not read", where)
		}
		if len(src.From) > maxSyslogFrom {
			bad("%s: %d senders: %d at most", where, len(src.From), maxSyslogFrom)
		}
		for j, f := range src.From {
			p, err := ParseTarget(f)
			if err != nil {
				bad("%s: from: %v", where, err)
				continue
			}
			if p.Bits() == 0 {
				bad("%s: from %s is everybody: name the application's addresses", where, f)
				continue
			}
			src.From[j] = TargetString(p)
		}
		slices.Sort(src.From)
		src.From = slices.Compact(src.From)
		if len(src.Match) == 0 {
			bad("%s: match: the patterns of a refused sign-in's line", where)
		}
		if len(src.Match) > maxSyslogMatch {
			bad("%s: %d patterns: %d at most", where, len(src.Match), maxSyslogMatch)
		}
		for _, m := range src.Match {
			if m == "" || len(m) > maxSyslogPattern {
				bad("%s: a pattern of 1 to %d characters", where, maxSyslogPattern)
				continue
			}
			if _, err := regexp.Compile(m); err != nil {
				bad("%s: match %q: %v", where, m, err)
			}
		}
		if src.Cause != "" && !causeName.MatchString(src.Cause) {
			bad("%s: cause %q must be lowercase letters, digits, dashes and underscores, 32 at most", where, src.Cause)
		}
		if src.Weight < 0 || src.Weight > 1000 {
			bad("%s: weight %d: 1000 at most", where, src.Weight)
		}
		if src.Within != "" {
			if d, err := time.ParseDuration(src.Within); err != nil {
				bad("%s: within %q isn't a duration (60s, 5m)", where, src.Within)
			} else if d < time.Second || d > MaxSyslogWithin {
				bad("%s: within %s: between 1s and %s", where, src.Within, MaxSyslogWithin)
			}
		}
	}
	return errs
}

// SyslogAddr reads the address a pattern's "addr" group held: an
// address, with or without brackets or a port ("203.0.113.7",
// "[2001:db8::1]:51234", "203.0.113.7:51234"). ok is false for anything
// else - a host name, nothing.
func SyslogAddr(text string) (netip.Addr, bool) {
	if text == "" || len(text) > 64 {
		return netip.Addr{}, false
	}
	if a, err := netip.ParseAddr(text); err == nil {
		return a.Unmap().WithZone(""), true
	}
	if ap, err := netip.ParseAddrPort(text); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	if len(text) > 2 && text[0] == '[' && text[len(text)-1] == ']' {
		if a, err := netip.ParseAddr(text[1 : len(text)-1]); err == nil {
			return a.Unmap().WithZone(""), true
		}
	}
	return netip.Addr{}, false
}
