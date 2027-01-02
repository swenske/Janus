// Package security is the node's part of the security extension
// (docs/guide/security-extension.md): the policy, the decisions - who is refused,
// why, until when -, and how both become nftables rules and a HAProxy
// stick table.
//
// The extension's daemon (cmd/janus-guard, its own SELinux domain) is the
// only one that reads what the outside sends - the lists a policy names,
// the scores of what clients do: it hands this package addresses, never
// text. janusd alone writes the rules, the table and STATE.
package security

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Modes: what the module does with a match.
const (
	ModeOff     = "off"     // nothing is looked at
	ModeObserve = "observe" // counted and logged, never refused
	ModeBlock   = "block"   // refused
)

// Actions of a decision or a list.
const (
	ActionBlock   = "block"
	ActionAllow   = "allow"
	ActionObserve = "observe"
)

// Limits and defaults.
const (
	// MaxPolicyBytes bounds a policy document.
	MaxPolicyBytes = 256 << 10
	// MaxLists bounds a policy's lists: each is two sets and a chain.
	MaxLists = 64
	// DefaultRefresh is how often a list is fetched; MinRefresh, the
	// least a policy may ask for - a list's host is someone else's.
	DefaultRefresh = 6 * time.Hour
	MinRefresh     = 5 * time.Minute
	// DefaultMaxEntries bounds a list; MaxEntries what a policy may raise
	// it to. Loading a list costs memory while it loads, more than
	// holding it (docs/guide/security-extension.md "What a list costs"):
	// a hundred thousand prefixes fit a small node, a million don't.
	DefaultMaxEntries = 100_000
	MaxEntries        = 1_000_000
	// DefaultMaxDecisions bounds the decisions in force.
	DefaultMaxDecisions = 50_000
	MaxDecisions        = 500_000
	// DefaultTableSize and DefaultTableExpire are HAProxy's stick table.
	DefaultTableSize   = 50_000
	MaxTableSize       = 2_000_000
	DefaultTableExpire = time.Hour
	// Widest4 and Widest6 are the widest prefixes a block may name
	// without force: wider is a mistake more often than an attack.
	Widest4 = 16
	Widest6 = 32
	// hardWidest4 and hardWidest6 are refused even with force.
	hardWidest4 = 8
	hardWidest6 = 16
)

// Secret is what a masked secret reads as: applying it back keeps the
// saved one.
const Secret = "********"

// Policy is the security extension's configuration: a JSON document, on
// STATE (config/security.json), the same on every member of a cluster
// that manages it.
type Policy struct {
	// Mode: "off", "observe" (the default of a new policy) or "block".
	Mode string `json:"mode"`
	// Allow are addresses and prefixes never refused, whatever blocks
	// them elsewhere.
	Allow []string `json:"allow,omitempty"`
	// Lists are addresses fetched from elsewhere.
	Lists []List `json:"lists,omitempty"`
	// Fetch is how they reach the node; nil: it fetches them itself.
	Fetch *Fetch `json:"fetch,omitempty"`
	// Countries are the rules by country.
	Countries *Countries `json:"countries,omitempty"`
	// Table is HAProxy's stick table, janus_security.
	Table *Table `json:"table,omitempty"`
	// Detection is what the node finds hostile by itself.
	Detection *Detection `json:"detection,omitempty"`
	// Syslog is what the node hears from the applications behind it:
	// the refused sign-ins they log.
	Syslog *Syslog `json:"syslog,omitempty"`
	// MaxDecisions bounds the decisions in force (50 000).
	MaxDecisions int `json:"max_decisions,omitempty"`
}

// List is one source of addresses.
type List struct {
	// Name: lowercase letters, digits and dashes, 32 at most.
	Name string `json:"name"`
	// URL is where the list is fetched: https, or http.
	URL string `json:"url"`
	// Via is how this list reaches the node, when it isn't as the
	// policy's fetch says: "direct", "proxy" or "pushed".
	Via string `json:"via,omitempty"`
	// Format: "text" (an address or a prefix first on each line, the
	// default), "json" (an array, or one object a line), "csv", "tsv", or
	// "crowdsec" (a CrowdSec Local API's decisions stream).
	Format string `json:"format,omitempty"`
	// Field names where the address is: an object's key for json ("cidr"
	// when empty), a column for csv and tsv - its number from 1, or its
	// header's name.
	Field string `json:"field,omitempty"`
	// Action: "block" (the default), "allow" or "observe".
	Action string `json:"action,omitempty"`
	// Cause says what the list is about: "reputation", "attack"...
	Cause string `json:"cause,omitempty"`
	// Crawler makes an allow list the published ranges of a crawler: the
	// word its User-Agent holds, in lowercase ("googlebot"). A client
	// that says it is that crawler from an address outside the list is
	// scored as a probe by the frontends that have the lines for it.
	Crawler string `json:"crawler,omitempty"`
	// Refresh is how often it is fetched ("6h"); 5 minutes at least.
	Refresh string `json:"refresh,omitempty"`
	// Enabled: false keeps the list in the policy, unused.
	Enabled *bool `json:"enabled,omitempty"`
	// Header is sent with the request: a source's credential.
	Header *Header `json:"header,omitempty"`
	// CACert is the certificate authority (PEM) that signed the source's
	// certificate, for a source of one's own: with it, that authority
	// alone is trusted for this list; without it, the node's system
	// store is.
	CACert string `json:"ca_cert,omitempty"`
	// AllowPrivate keeps a list's private, loopback and link-local
	// prefixes: left out otherwise - a block list that names them (bogon
	// lists do) would cut the node from its own network.
	AllowPrivate bool `json:"allow_private,omitempty"`
	// MaxEntries bounds the list (100 000): a longer one is refused whole.
	MaxEntries int `json:"max_entries,omitempty"`
}

// Header is a request header; its value is a secret.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Table is the stick table HAProxy keeps for the module.
type Table struct {
	// Size is how many addresses it holds (50 000).
	Size int `json:"size,omitempty"`
	// Expire is how long an address stays without being seen ("1h").
	Expire string `json:"expire,omitempty"`
}

// On reports whether list l is used.
func (l List) On() bool { return l.Enabled == nil || *l.Enabled }

// ActionOr is l's action, block when it names none.
func (l List) ActionOr() string {
	if l.Action == "" {
		return ActionBlock
	}
	return l.Action
}

// RefreshOr is how often l is fetched.
func (l List) RefreshOr() time.Duration {
	if d, err := time.ParseDuration(l.Refresh); err == nil && d > 0 {
		return d
	}
	return DefaultRefresh
}

// MaxEntriesOr is l's bound.
func (l List) MaxEntriesOr() int {
	if l.MaxEntries > 0 {
		return l.MaxEntries
	}
	return DefaultMaxEntries
}

// Source is l's URL without its credentials or its query: what a status
// may show.
func (l List) Source() string {
	u, err := url.Parse(l.URL)
	if err != nil {
		return ""
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	return u.String()
}

// MaxDecisionsOr is the policy's bound on decisions.
func (p *Policy) MaxDecisionsOr() int {
	if p != nil && p.MaxDecisions > 0 {
		return p.MaxDecisions
	}
	return DefaultMaxDecisions
}

// TableSize and TableExpire are the stick table's, a nil policy's too.
func (p *Policy) TableSize() int {
	if p != nil && p.Table != nil && p.Table.Size > 0 {
		return p.Table.Size
	}
	return DefaultTableSize
}

func (p *Policy) TableExpire() time.Duration {
	if p != nil && p.Table != nil {
		if d, err := time.ParseDuration(p.Table.Expire); err == nil && d > 0 {
			return d
		}
	}
	return DefaultTableExpire
}

// ModeOr is the policy's mode; a nil policy is off.
func (p *Policy) ModeOr() string {
	if p == nil || p.Mode == "" {
		return ModeOff
	}
	return p.Mode
}

var (
	listName  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	causeName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	headerKey = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	// A crawler's word is a key of a HAProxy map: one word, no space.
	crawlerName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,39}$`)
)

// Parse reads a policy document strictly - an operator's: a key it
// doesn't know is a mistake - and checks it. It returns every complaint.
func Parse(doc []byte) (*Policy, []string) {
	return parse(doc, true)
}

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
		return nil, []string{"not a policy: " + jsonError(err)}
	}
	if dec.More() {
		return nil, []string{"not a policy: something follows the document"}
	}
	if errs := p.Check(); len(errs) > 0 {
		return nil, errs
	}
	return &p, nil
}

func jsonError(err error) string {
	return strings.TrimPrefix(err.Error(), "json: ")
}

// Check returns what is wrong with p, and normalizes its addresses.
func (p *Policy) Check() []string {
	var errs []string
	bad := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	switch p.Mode {
	case "":
		p.Mode = ModeObserve
	case ModeOff, ModeObserve, ModeBlock:
	default:
		bad("mode %q: off, observe or block", p.Mode)
	}
	for i, a := range p.Allow {
		pfx, err := ParseTarget(a)
		if err != nil {
			bad("allow: %v", err)
			continue
		}
		p.Allow[i] = TargetString(pfx)
	}
	slices.Sort(p.Allow)
	p.Allow = slices.Compact(p.Allow)
	if len(p.Lists) > MaxLists {
		bad("%d lists: %d at most", len(p.Lists), MaxLists)
	}
	seen := map[string]bool{}
	for i := range p.Lists {
		l := &p.Lists[i]
		where := fmt.Sprintf("list %q", l.Name)
		if !listName.MatchString(l.Name) {
			bad("list %d: its name %q must be lowercase letters, digits and dashes, 32 at most", i+1, l.Name)
			continue
		}
		if seen[l.Name] {
			bad("%s: named twice", where)
		}
		seen[l.Name] = true
		if msg := checkURL(l.URL); msg != "" {
			bad("%s: %s", where, msg)
		}
		switch l.Format {
		case "", "text", "json", "csv", "tsv", "crowdsec":
		default:
			bad("%s: format %q: text, json, csv, tsv or crowdsec", where, l.Format)
		}
		if (l.Format == "csv" || l.Format == "tsv") && l.Field == "" {
			l.Field = "1"
		}
		switch l.Action {
		case "", ActionBlock, ActionAllow, ActionObserve:
		default:
			bad("%s: action %q: block, allow or observe", where, l.Action)
		}
		if l.Crawler != "" {
			if !crawlerName.MatchString(l.Crawler) {
				bad("%s: crawler %q: the word its User-Agent holds, in lowercase - letters, digits, dots and dashes", where, l.Crawler)
			}
			if l.ActionOr() != ActionAllow {
				bad("%s: a crawler's list is its published ranges: action allow", where)
			}
		}
		if l.Cause != "" && !causeName.MatchString(l.Cause) {
			bad("%s: cause %q must be lowercase letters, digits, dashes and underscores, 32 at most", where, l.Cause)
		}
		if l.Refresh != "" {
			if d, err := time.ParseDuration(l.Refresh); err != nil {
				bad("%s: refresh %q isn't a duration (6h, 30m)", where, l.Refresh)
			} else if d < MinRefresh {
				bad("%s: refresh %s: %s at least", where, l.Refresh, MinRefresh)
			}
		}
		if l.MaxEntries < 0 || l.MaxEntries > MaxEntries {
			bad("%s: max_entries %d: %d at most", where, l.MaxEntries, MaxEntries)
		}
		if l.CACert != "" {
			if !x509.NewCertPool().AppendCertsFromPEM([]byte(l.CACert)) {
				bad("%s: ca_cert holds no certificate (PEM)", where)
			}
			if strings.HasPrefix(l.URL, "http://") {
				bad("%s: ca_cert means nothing for an http:// source", where)
			}
		}
		if h := l.Header; h != nil {
			if !headerKey.MatchString(h.Name) {
				bad("%s: header name %q", where, h.Name)
			}
			if h.Value == "" || strings.ContainsAny(h.Value, "\r\n") {
				bad("%s: header %s needs a value, on one line", where, h.Name)
			}
		}
	}
	if t := p.Table; t != nil {
		if t.Size < 0 || t.Size > MaxTableSize {
			bad("table: size %d: %d at most", t.Size, MaxTableSize)
		}
		if t.Size > 0 && t.Size < 1000 {
			bad("table: size %d: 1000 at least", t.Size)
		}
		if t.Expire != "" {
			if d, err := time.ParseDuration(t.Expire); err != nil {
				bad("table: expire %q isn't a duration (1h)", t.Expire)
			} else if d < time.Minute || d > 7*24*time.Hour {
				bad("table: expire %s: between 1m and 168h", t.Expire)
			}
		}
	}
	if p.MaxDecisions < 0 || p.MaxDecisions > MaxDecisions {
		bad("max_decisions %d: %d at most", p.MaxDecisions, MaxDecisions)
	}
	errs = append(errs, p.checkFetch()...)
	errs = append(errs, p.Countries.check(p)...)
	errs = append(errs, p.Detection.check()...)
	errs = append(errs, p.Syslog.check()...)
	return errs
}

func checkURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Sprintf("url %q isn't one", raw)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Sprintf("url %q: https or http", raw)
	}
	if u.User != nil {
		return "a credential in the URL would show in every status: put it in header"
	}
	return ""
}

// Canonical is p as the node saves it: indented JSON, keys in the
// struct's order.
func (p *Policy) Canonical() []byte {
	// Written as typed: a pattern's "<" and a URL's "&" stay themselves.
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(p)
	return b.Bytes()
}

// Redacted is p with the secrets of its sources masked: what a call that
// reads the policy gets.
func (p *Policy) Redacted() *Policy {
	out := *p
	out.Lists = slices.Clone(p.Lists)
	for i := range out.Lists {
		if h := out.Lists[i].Header; h != nil {
			out.Lists[i].Header = &Header{Name: h.Name, Value: Secret}
		}
	}
	if p.HasProxyPassword() {
		out.Fetch = p.Fetch.withPassword(Secret)
	}
	return &out
}

// KeepSecrets gives p the secrets of saved where p still has their mask:
// a policy read, changed and applied back keeps the credentials nobody
// could read. A mask with nothing saved behind it is an error.
func (p *Policy) KeepSecrets(saved *Policy) []string {
	var errs []string
	for i := range p.Lists {
		h := p.Lists[i].Header
		if h == nil || h.Value != Secret {
			continue
		}
		var was *Header
		if saved != nil {
			for _, s := range saved.Lists {
				if s.Name == p.Lists[i].Name && s.Header != nil && s.Header.Name == h.Name {
					was = s.Header
				}
			}
		}
		if was == nil {
			errs = append(errs, fmt.Sprintf("list %q: header %s is masked and the node has no value saved for it: give it", p.Lists[i].Name, h.Name))
			continue
		}
		p.Lists[i].Header = &Header{Name: h.Name, Value: was.Value}
	}
	if p.HasProxyPassword() && p.Fetch.Proxy.Password == Secret {
		// Kept for the same proxy and the same account only: a password
		// isn't sent to another host for having been masked.
		if x := p.Fetch.Proxy; saved.HasProxyPassword() && saved.Fetch.Proxy.URL == x.URL && saved.Fetch.Proxy.Username == x.Username {
			p.SetProxyPassword(saved.Fetch.Proxy.Password)
		} else {
			errs = append(errs, "fetch: the proxy's password is masked and the node has none saved for this proxy and username: give it")
		}
	}
	return errs
}

// ParseTarget reads an address or a prefix as a decision or the allow
// list names it: "192.0.2.7", "198.51.100.0/24", "2001:db8::/64". The
// result is masked; an IPv4 address written as IPv6 becomes IPv4.
func ParseTarget(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	var pfx netip.Prefix
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("%q isn't an address or a prefix", s)
		}
		pfx = p
	} else {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("%q isn't an address or a prefix", s)
		}
		if a.Zone() != "" {
			return netip.Prefix{}, fmt.Errorf("%q: an address with a zone means nothing here", s)
		}
		pfx = netip.PrefixFrom(a, a.BitLen())
	}
	if pfx.Addr().Is4In6() {
		bits := pfx.Bits() - 96
		if bits < 0 {
			return netip.Prefix{}, fmt.Errorf("%q: an IPv4-mapped prefix wider than the IPv4 space", s)
		}
		pfx = netip.PrefixFrom(pfx.Addr().Unmap(), bits)
	}
	return pfx.Masked(), nil
}

// TargetString writes a target as it is shown and kept: an address
// without its /32 or /128, a prefix otherwise.
func TargetString(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.String()
}

// Blockable says why prefix p must not be blocked - a loopback or
// unspecified address, a prefix too wide -, or "" when it may. force
// admits the widths a mistake usually explains.
func Blockable(p netip.Prefix, force bool) string {
	a := p.Addr()
	switch {
	case !p.IsValid():
		return "not an address"
	case a.IsLoopback(), a.IsUnspecified(), a.IsMulticast(), a.IsLinkLocalUnicast():
		return TargetString(p) + " is a loopback, link-local, multicast or unspecified address: blocking it would cut the node from itself"
	}
	widest, hard := Widest4, hardWidest4
	if a.Is6() {
		widest, hard = Widest6, hardWidest6
	}
	if p.Bits() < hard {
		return fmt.Sprintf("%s is wider than a /%d: never blocked as one prefix", p, hard)
	}
	if p.Bits() < widest && !force {
		return fmt.Sprintf("%s is wider than a /%d: say force if that is meant", p, widest)
	}
	return ""
}

// ParseDuration reads "1h", "30m", "7d" - Go's durations and days.
func ParseDuration(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%q isn't a duration", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q isn't a duration (30m, 1h, 7d)", s)
	}
	return d, nil
}
