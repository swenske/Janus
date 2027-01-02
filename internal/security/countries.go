package security

import (
	"crypto/x509"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Rules by country (docs/guide/security-extension.md "By country"): a
// rule refuses some countries, or lets only some in, on the whole node -
// in the kernel, every service at once - or on the HAProxy frontends that
// name it. What belongs to a country is a list of prefixes like any
// other: fetched, or given, by the daemon.

// Scopes of a country rule.
const (
	// ScopeNode: the kernel judges the connection before HAProxy, for
	// every service of the node, or for the ports the rule names.
	ScopeNode = "node"
	// ScopeFrontend: HAProxy judges it, where haproxy.cfg has the rule's
	// lines.
	ScopeFrontend = "frontend"
)

const (
	// DefaultCountrySource is where a country's prefixes come from: where
	// addresses are used, not the registries' country of allocation.
	DefaultCountrySource = "https://raw.githubusercontent.com/ipverse/geo-ip-blocks/master/country/{country}/{country}-ipv{family}.txt"
	// DefaultCountryRefresh is how often: the source changes once a day.
	DefaultCountryRefresh = 24 * time.Hour
	// MaxCountryRules and MaxCountries bound a policy's rules and the
	// countries they name together: each is addresses in memory.
	MaxCountryRules = 16
	MaxCountries    = 64
	// maxCountryEntries bounds one country's prefixes of one family: the
	// longest, the United States', is 93 000 in 2027.
	maxCountryEntries = 250_000
	// staleCountry is the age at which a country's data is worth an
	// error: addresses change hands.
	staleCountry = 14 * 24 * time.Hour
	// countryPrefix begins the name of a country's list: no list of a
	// policy can have a dot in its name.
	countryPrefix = "country."
	// CountryHit begins Hit.By for a country rule.
	CountryHit = "country:"
)

// Countries are the policy's rules by country.
type Countries struct {
	// Rules: each refuses some countries, or lets only some in.
	Rules []CountryRule `json:"rules,omitempty"`
	// Source is the URL of a country's prefixes, one file a family:
	// {country} is its code in lowercase, {family} 4 or 6.
	Source string `json:"source,omitempty"`
	// Refresh is how often they are fetched ("24h").
	Refresh string `json:"refresh,omitempty"`
	// Via is how they reach the node, when it isn't as the policy's fetch
	// says: "direct", "proxy" or "pushed".
	Via string `json:"via,omitempty"`
	// CACert is the authority (PEM) of a source of one's own.
	CACert string `json:"ca_cert,omitempty"`
}

// CountryRule is one rule.
type CountryRule struct {
	// Name: lowercase letters, digits and dashes, 32 at most.
	Name string `json:"name"`
	// Scope: "node" or "frontend".
	Scope string `json:"scope"`
	// Refuse or Only: the countries (ISO 3166-1 codes) refused, or the
	// only ones let in.
	Refuse []string `json:"refuse,omitempty"`
	Only   []string `json:"only,omitempty"`
	// Ports limits a rule of the node to these TCP ports.
	Ports []int `json:"ports,omitempty"`
	// EveryPort says that "only" is meant for the whole node: what comes
	// from elsewhere - a certificate authority's checks - is refused too.
	EveryPort bool `json:"every_port,omitempty"`
	// Action: "observe" (the default: counted only) or "block".
	Action string `json:"action,omitempty"`
}

// Codes are the countries the rule names.
func (r CountryRule) Codes() []string {
	if len(r.Only) > 0 {
		return r.Only
	}
	return r.Refuse
}

// Blocks reports whether the rule refuses, in a policy that blocks.
func (r CountryRule) Blocks() bool { return r.Action == ActionBlock }

var (
	countryCode = regexp.MustCompile(`^[a-z]{2}$`)
	// families are the two files of a country.
	families = []string{"4", "6"}
)

// countryList is the name of the list that holds a country's prefixes of
// one family.
func countryList(code, family string) string { return countryPrefix + code + "." + family }

// IsCountry reports whether l holds a country's addresses: a list made
// from the policy's country rules.
func (l List) IsCountry() bool { return strings.HasPrefix(l.Name, countryPrefix) }

// CountryOf is the country and the family of a country's list.
func CountryOf(list string) (code, family string, ok bool) {
	rest, found := strings.CutPrefix(list, countryPrefix)
	if !found {
		return "", "", false
	}
	return strings.Cut(rest, ".")
}

// codes are the countries the rules name together, sorted.
func (c *Countries) codes() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, r := range c.Rules {
		out = append(out, r.Codes()...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// SourceOr is the URL of the countries' prefixes.
func (c *Countries) SourceOr() string {
	if c == nil || c.Source == "" {
		return DefaultCountrySource
	}
	return c.Source
}

// lists are the countries' prefixes as lists, two a country.
func (c *Countries) lists() []List {
	var out []List
	for _, code := range c.codes() {
		for _, f := range families {
			out = append(out, List{
				Name: countryList(code, f), URL: strings.NewReplacer("{country}", code, "{family}", f).Replace(c.SourceOr()),
				Via: c.Via, Refresh: defaultTo(c.Refresh, DefaultCountryRefresh.String()), CACert: c.CACert,
				MaxEntries: maxCountryEntries,
			})
		}
	}
	return out
}

func defaultTo(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// AllLists are the policy's lists and its countries': everything the
// daemon fetches, or waits for.
func (p *Policy) AllLists() []List {
	if p == nil {
		return nil
	}
	return append(slices.Clone(p.Lists), p.Countries.lists()...)
}

// check returns what is wrong with c, and normalizes its codes.
func (c *Countries) check(p *Policy) []string {
	if c == nil {
		return nil
	}
	var errs []string
	bad := func(format string, a ...any) { errs = append(errs, fmt.Sprintf("countries: "+format, a...)) }
	if c.Source != "" {
		if !strings.Contains(c.Source, "{country}") || !strings.Contains(c.Source, "{family}") {
			bad("source %q: it needs {country} and {family}, one file for each", c.Source)
		}
		if msg := checkURL(strings.NewReplacer("{country}", "fr", "{family}", "4").Replace(c.Source)); msg != "" {
			bad("source: %s", msg)
		}
	}
	if c.Refresh != "" {
		if d, err := time.ParseDuration(c.Refresh); err != nil {
			bad("refresh %q isn't a duration (24h)", c.Refresh)
		} else if d < MinRefresh {
			bad("refresh %s: %s at least", c.Refresh, MinRefresh)
		}
	}
	if msg := checkVia(c.Via); msg != "" {
		bad("%s", msg)
	}
	if c.Via == ViaProxy && (p.Fetch == nil || p.Fetch.Proxy == nil) {
		bad("via proxy, and fetch names no proxy")
	}
	if c.CACert != "" {
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(c.CACert)) {
			bad("ca_cert holds no certificate (PEM)")
		}
		if strings.HasPrefix(c.Source, "http://") {
			bad("ca_cert means nothing for an http:// source")
		}
	}
	if len(c.Rules) > MaxCountryRules {
		bad("%d rules: %d at most", len(c.Rules), MaxCountryRules)
	}
	seen := map[string]bool{}
	for i := range c.Rules {
		r := &c.Rules[i]
		if !listName.MatchString(r.Name) {
			bad("rule %d: its name %q must be lowercase letters, digits and dashes, 32 at most", i+1, r.Name)
			continue
		}
		rule := func(format string, a ...any) { bad("rule %q: "+format, append([]any{r.Name}, a...)...) }
		if seen[r.Name] {
			rule("named twice")
		}
		seen[r.Name] = true
		switch r.Scope {
		case ScopeNode:
		case ScopeFrontend:
			if len(r.Ports) > 0 || r.EveryPort {
				rule("ports and every_port are for the scope node: a frontend's rule applies where haproxy.cfg has its lines")
			}
		default:
			rule("scope %q: node (every service of the node) or frontend", r.Scope)
		}
		if (len(r.Only) > 0) == (len(r.Refuse) > 0) {
			rule("it names the countries to refuse, or the only ones let in: one of refuse and only")
		}
		r.Only, r.Refuse = normalCodes(r.Only), normalCodes(r.Refuse)
		for _, code := range r.Codes() {
			if !countryCode.MatchString(code) {
				rule("country %q: a code of two letters (ISO 3166-1), as fr", code)
			} else if code == privateCode {
				rule("country %q isn't one", code)
			}
		}
		slices.Sort(r.Ports)
		r.Ports = slices.Compact(r.Ports)
		for _, port := range r.Ports {
			if port < 1 || port > 65535 {
				rule("port %d", port)
			}
		}
		if r.EveryPort && len(r.Ports) > 0 {
			rule("every_port, and ports: one of them")
		}
		if r.Scope == ScopeNode && len(r.Only) > 0 && len(r.Ports) == 0 && !r.EveryPort {
			rule("only these countries, on every service of the node: a certificate authority checks from several countries, and certificates would stop renewing - say every_port if that is meant, or name ports")
		}
		switch r.Action {
		case "", ActionObserve, ActionBlock:
		default:
			rule("action %q: observe or block", r.Action)
		}
	}
	// A country refused on the whole node is gone before HAProxy, or any
	// other rule, could let it in.
	for _, n := range c.Rules {
		if n.Scope != ScopeNode || len(n.Ports) > 0 {
			continue
		}
		for _, r := range c.Rules {
			if r.Name == n.Name {
				continue
			}
			for _, code := range r.Only {
				if slices.Contains(n.Refuse, code) {
					bad("rule %q lets %s in, and rule %q refuses it on the whole node, before: take it out of one", r.Name, code, n.Name)
				}
				if len(n.Only) > 0 && !slices.Contains(n.Only, code) {
					bad("rule %q lets %s in, and rule %q, before, lets only others in: add it there", r.Name, code, n.Name)
				}
			}
		}
	}
	if n := len(c.codes()); n > MaxCountries {
		bad("%d countries: %d at most", n, MaxCountries)
	}
	return errs
}

func normalCodes(codes []string) []string {
	for i, c := range codes {
		codes[i] = strings.ToLower(strings.TrimSpace(c))
	}
	slices.Sort(codes)
	return slices.Compact(codes)
}

// CountrySet is a node's country rule as the kernel has it.
type CountrySet struct {
	Name   string
	Only   bool
	Refuse bool // what it matches is refused; false: counted only
	Ports  []int
	V4, V6 []netip.Prefix
	// Ready4 and Ready6: the rule judges that family (see judging). One
	// that lets only some countries in judges nobody until it has their
	// prefixes: it would refuse everyone.
	Ready4, Ready6 bool
}

func countryIdent(rule string) string { return "c_" + strings.ReplaceAll(rule, "-", "_") }

// privates are the addresses no country has: never judged by a country
// rule - the node's own networks.
var privates = func() (out []netip.Prefix) {
	for _, s := range []string{"10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7", "fe80::/10"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func isPrivate(a netip.Addr) bool {
	return slices.ContainsFunc(privates, func(p netip.Prefix) bool { return p.Contains(a) })
}

// judgements are the lines of the countries chain: what each rule asks.
func countryJudgements(sets []CountrySet) []string {
	if len(sets) == 0 {
		return nil
	}
	var four, six []string
	for _, p := range privates {
		if p.Addr().Is4() {
			four = append(four, p.String())
		} else {
			six = append(six, TargetString(p))
		}
	}
	out := []string{
		"ip saddr { " + strings.Join(four, ", ") + " } return",
		"ip6 saddr { " + strings.Join(six, ", ") + " } return",
	}
	for _, s := range sets {
		id, port, is := countryIdent(s.Name), "", ""
		if len(s.Ports) > 0 {
			ports := make([]string, len(s.Ports))
			for i, p := range s.Ports {
				ports[i] = fmt.Sprint(p)
			}
			port = "tcp dport { " + strings.Join(ports, ", ") + " } "
		}
		if s.Only {
			is = "!= "
		}
		if !s.Only || s.Ready4 {
			out = append(out, fmt.Sprintf("%sip saddr %s@%s_4 jump %s", port, is, id, id))
		}
		if !s.Only || s.Ready6 {
			out = append(out, fmt.Sprintf("%sip6 saddr %s@%s_6 jump %s", port, is, id, id))
		}
	}
	return out
}

// writeCountries writes the rules' counters, sets and chains inside the
// module's table. Their addresses are in the same document as what
// judges by them: there is no moment when a rule that lets only some
// countries in knows none.
func writeCountries(b *strings.Builder, sets []CountrySet) {
	for _, s := range sets {
		id := countryIdent(s.Name)
		fmt.Fprintf(b, "\tcounter %s { }\n", id)
		writeSet(b, id+"_4", "ipv4_addr", "flags interval; auto-merge;", prefixElements(s.V4))
		writeSet(b, id+"_6", "ipv6_addr", "flags interval; auto-merge;", prefixElements(s.V6))
		writeVerdict(b, id, "country "+s.Name, id, s.Refuse)
	}
	b.WriteString("\tchain countries {\n")
	for _, line := range countryJudgements(sets) {
		b.WriteString("\t\t" + line + "\n")
	}
	b.WriteString("\t}\n")
}

// CountriesDocument replaces the addresses of the node's country rules,
// and what judges by them, in one transaction; their counters stay.
func CountriesDocument(sets []CountrySet) string {
	var b strings.Builder
	fmt.Fprintf(&b, "flush chain inet %s countries\n", NFTTable)
	for _, s := range sets {
		id := countryIdent(s.Name)
		b.WriteString(SetDocument(id+"_4", s.V4))
		b.WriteString(SetDocument(id+"_6", s.V6))
	}
	for _, line := range countryJudgements(sets) {
		fmt.Fprintf(&b, "add rule inet %s countries %s\n", NFTTable, line)
	}
	return b.String()
}

// HAProxy's part: two maps, always there. CountriesMap gives each prefix
// its country, CountryRulesMap says what a rule does with a country, as
// "RULE:COUNTRY" - and a frontend asks the two. A rule the policy doesn't
// have lets everyone in: a haproxy.cfg that still names it stays valid.
const (
	CountriesMap    = "countries.map"
	CountryRulesMap = "country-rules.map"

	// privateCode is the "country" of the addresses never refused: a code
	// ISO 3166 leaves to its users.
	privateCode = "zz"
	// unknown4 and unknown6 are the "countries" of every other address.
	unknown4, unknown6 = "-4", "-6"

	countryPass    = "pass"
	countryObserve = "observe"
	countryRefuse  = "refuse"
)

// countryVar counts, in HAProxy, what a rule matched.
func countryVar(rule string) string {
	return "proc.janus_country_" + strings.ReplaceAll(rule, "-", "_")
}

// countryMaps are the two maps' contents.
type countryMaps struct{ countries, rules string }

const mapHeader = "# Written by janusd for the security extension.\n"

// countryMapsOf makes the maps of p's frontend rules. data is each
// country's list, by name; judging, the families each rule judges; allowed, the prefixes never refused; refuses,
// whether the module does.
func countryMapsOf(p *Policy, data map[string]*CountryData, judging judging, allowed []netip.Prefix, refuses bool) *countryMaps {
	out := &countryMaps{countries: mapHeader, rules: mapHeader}
	if p == nil || p.Countries == nil || p.ModeOr() == ModeOff {
		return out
	}
	var rules strings.Builder
	rules.WriteString(mapHeader)
	codes := map[string]bool{}
	for _, r := range p.Countries.Rules {
		if r.Scope != ScopeFrontend {
			continue
		}
		verdict := countryObserve
		if r.Blocks() && refuses {
			verdict = countryRefuse
		}
		for _, code := range r.Codes() {
			codes[code] = true
			if len(r.Only) > 0 {
				fmt.Fprintf(&rules, "%s:%s %s\n", r.Name, code, countryPass)
			} else {
				fmt.Fprintf(&rules, "%s:%s %s\n", r.Name, code, verdict)
			}
		}
		if len(r.Only) == 0 {
			continue
		}
		// Another rule's country, and an address of no known one - unless
		// a country let in is not known yet: it could be its.
		fmt.Fprintf(&rules, "%s: %s\n%s:%s %s\n", r.Name, verdict, r.Name, privateCode, countryPass)
		for i, unknown := range []string{unknown4, unknown6} {
			v := verdict
			if !judging[r.Name+":"+families[i]] {
				v = countryPass
			}
			fmt.Fprintf(&rules, "%s:%s %s\n", r.Name, unknown, v)
		}
	}
	if len(codes) == 0 {
		return out
	}
	out.rules = rules.String()

	var b strings.Builder
	b.WriteString(mapHeader)
	// The longest prefix wins: a country's prefix inside an allowed one
	// is left out, or it would take it back.
	never := newCover(append(slices.Clone(privates), allowed...))
	for _, p := range never.sorted() {
		fmt.Fprintf(&b, "%s %s\n", p, privateCode)
	}
	seen := map[netip.Prefix]bool{}
	for _, code := range sortedKeys(codes) {
		for _, f := range families {
			d := data[countryList(code, f)]
			if d == nil {
				continue
			}
			for _, p := range append(slices.Clone(d.V4), d.V6...) {
				if seen[p] || never.holds(p) {
					continue
				}
				seen[p] = true
				fmt.Fprintf(&b, "%s %s\n", p, code)
			}
		}
	}
	// IPv4 in two halves, rather than a prefix of no bit. In IPv6 only
	// what is routed (2000::/3): a socket for both families gives an IPv4
	// client as ::ffff:a.b.c.d, which HAProxy looks for among the IPv6
	// prefixes first - a wider one would take it.
	fmt.Fprintf(&b, "0.0.0.0/1 %s\n128.0.0.0/1 %s\n2000::/3 %s\n", unknown4, unknown4, unknown6)
	out.countries = b.String()
	return out
}

// judging holds, as "rule:family", what the rules that let only some
// countries in judge. Such a rule waits - it lets everyone in - until it
// has the prefixes of all its countries; once it judges, a country added
// to it doesn't open it again: that country's clients stay refused, as
// they were, until its prefixes come.
type judging map[string]bool

func judgingOf(p *Policy, data map[string]*CountryData, before judging) judging {
	out := judging{}
	if p == nil || p.Countries == nil {
		return out
	}
	for _, r := range p.Countries.Rules {
		if len(r.Only) == 0 {
			continue
		}
		for _, f := range families {
			has := 0
			for _, code := range r.Only {
				if data[countryList(code, f)] != nil {
					has++
				}
			}
			out[r.Name+":"+f] = has == len(r.Only) || has > 0 && before[r.Name+":"+f]
		}
	}
	return out
}

// cover is a set of prefixes, asked which hold another.
type cover struct {
	in   map[netip.Prefix]bool
	bits map[bool][]int // by family (IPv4: true), the lengths there are
}

func newCover(ps []netip.Prefix) cover {
	c := cover{in: map[netip.Prefix]bool{}, bits: map[bool][]int{}}
	for _, p := range ps {
		p = p.Masked()
		c.in[p] = true
		if is4 := p.Addr().Is4(); !slices.Contains(c.bits[is4], p.Bits()) {
			c.bits[is4] = append(c.bits[is4], p.Bits())
		}
	}
	return c
}

func (c cover) holds(p netip.Prefix) bool {
	for _, n := range c.bits[p.Addr().Is4()] {
		if n <= p.Bits() && c.in[netip.PrefixFrom(p.Addr(), n).Masked()] {
			return true
		}
	}
	return false
}

func (c cover) sorted() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(c.in))
	for p := range c.in {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		if n := a.Addr().Compare(b.Addr()); n != 0 {
			return n
		}
		return a.Bits() - b.Bits()
	})
	return out
}

// countryLine is how a frontend names its rule: "RULE:%[src,map_ip(...)]".
var countryLine = regexp.MustCompile(`([A-Za-z0-9_-]+):%\[[^\]]*` + regexp.QuoteMeta(MapsDir+"/"+CountriesMap))

// CountryFrontends reads a haproxy.cfg: the frontends that ask each
// country rule.
func CountryFrontends(cfg string) map[string][]string {
	out := map[string][]string{}
	name := ""
	for _, line := range strings.Split(cfg, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if slices.Contains(sections, f[0]) {
			name = ""
			if (f[0] == "frontend" || f[0] == "listen") && len(f) > 1 {
				name = f[1]
			}
			continue
		}
		if name == "" {
			continue
		}
		for _, g := range countryLine.FindAllStringSubmatch(line, -1) {
			if !slices.Contains(out[g[1]], name) {
				out[g[1]] = append(out[g[1]], name)
			}
		}
	}
	return out
}
