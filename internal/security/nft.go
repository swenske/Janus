package security

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

// NFTTable is the nftables table janusd keeps for the module, in the inet
// family - its own, beside the operator's ruleset (internal/firewall's
// reserved tables): a ruleset can neither change it nor remove it.
const NFTTable = "janus_security"

// LogPrefix begins the kernel log line of a refusal: "janus-security
// decision " or "janus-security list NAME ".
const LogPrefix = "janus-security "

// What the rules look like (docs/guide/security-extension.md "How it refuses"):
//
//   - Only a TCP connection being opened is judged - a SYN alone. What
//     the node itself opened towards a refused address keeps working,
//     without connection tracking: a load balancer pays for conntrack on
//     every packet.
//   - The node's own API ports are never judged: their callers prove who
//     they are, and a wrong list must not cut the node from its
//     operators.
//   - Allowed addresses leave first; then the decisions; then each list;
//     then the rules by country.
//   - In the raw priority's neighbourhood, before anything else looks at
//     the packet.
const (
	hookPriority = -310
	logRate      = "limit rate 10/second burst 20 packets"
)

// ListSet is one list's addresses as the rules use them.
type ListSet struct {
	Name   string
	Action string // block, allow or observe
	V4, V6 []netip.Prefix
}

// ident is a list's name as an nftables identifier.
func ident(list string) string { return "l_" + strings.ReplaceAll(list, "-", "_") }

// Ruleset is everything the table is made from.
type Ruleset struct {
	// Mode: off (no table), observe (count, never refuse) or block.
	Mode string
	// Ports are the TCP ports never judged: the node's API's.
	Ports []int
	// Allow are the prefixes never refused.
	Allow []netip.Prefix
	// Decisions are those in force; Now dates what is left of each.
	Decisions []Decision
	Now       time.Time
	Lists     []ListSet
	// Countries are the rules by country the kernel judges.
	Countries []CountrySet
}

// Document is the nft document that replaces the module's table with
// what r says - none when the mode is off. The table is destroyed first,
// in the same transaction: the rules are never half there.
func (r Ruleset) Document() string {
	var b strings.Builder
	fmt.Fprintf(&b, "destroy table inet %s\n", NFTTable)
	if r.Mode != ModeObserve && r.Mode != ModeBlock {
		return b.String()
	}
	fmt.Fprintf(&b, "table inet %s {\n", NFTTable)
	b.WriteString("\tcounter decisions { }\n\tcounter observed { }\n")
	for _, l := range r.blockLists() {
		fmt.Fprintf(&b, "\tcounter %s { }\n", ident(l.Name))
	}
	allow4, allow6 := r.allowed()
	writeSet(&b, "allow4", "ipv4_addr", "flags interval; auto-merge;", prefixElements(allow4))
	writeSet(&b, "allow6", "ipv6_addr", "flags interval; auto-merge;", prefixElements(allow6))
	host4, host6, net4, net6 := r.blocked()
	writeSet(&b, "block4", "ipv4_addr", "flags timeout; counter;", host4)
	writeSet(&b, "block6", "ipv6_addr", "flags timeout; counter;", host6)
	writeSet(&b, "blocknet4", "ipv4_addr", "flags interval; auto-merge;", prefixElements(net4))
	writeSet(&b, "blocknet6", "ipv6_addr", "flags interval; auto-merge;", prefixElements(net6))
	for _, l := range r.blockLists() {
		// A list's single addresses apart from its prefixes: a plain set
		// holds one for half the memory of an interval set's, and loads
		// in a fraction of the time - most long lists are addresses.
		h4, n4 := splitHosts(l.V4)
		h6, n6 := splitHosts(l.V6)
		writeSet(&b, ident(l.Name)+"_h4", "ipv4_addr", "", h4)
		writeSet(&b, ident(l.Name)+"_4", "ipv4_addr", "flags interval; auto-merge;", prefixElements(n4))
		writeSet(&b, ident(l.Name)+"_h6", "ipv6_addr", "", h6)
		writeSet(&b, ident(l.Name)+"_6", "ipv6_addr", "flags interval; auto-merge;", prefixElements(n6))
	}
	// One chain a verdict: a refusal is logged - a sample of them, for
	// the kernel log is not a firehose - then counted and dropped.
	writeVerdict(&b, "decided", "decision", "decisions", r.Mode == ModeBlock)
	for _, l := range r.blockLists() {
		writeVerdict(&b, ident(l.Name), "list "+l.Name, ident(l.Name), r.Mode == ModeBlock && l.Action == ActionBlock)
	}
	writeCountries(&b, r.Countries)
	fmt.Fprintf(&b, "\tchain prerouting {\n\t\ttype filter hook prerouting priority %d; policy accept;\n", hookPriority)
	b.WriteString("\t\tmeta l4proto != tcp accept\n")
	b.WriteString("\t\ttcp flags & (fin | syn | rst | ack) != syn accept\n")
	if len(r.Ports) > 0 {
		ports := slices.Clone(r.Ports)
		slices.Sort(ports)
		parts := make([]string, len(ports))
		for i, p := range ports {
			parts[i] = fmt.Sprint(p)
		}
		fmt.Fprintf(&b, "\t\ttcp dport { %s } accept\n", strings.Join(parts, ", "))
	}
	b.WriteString("\t\tip saddr @allow4 accept\n\t\tip6 saddr @allow6 accept\n")
	b.WriteString("\t\tip saddr @block4 jump decided\n\t\tip6 saddr @block6 jump decided\n")
	b.WriteString("\t\tip saddr @blocknet4 jump decided\n\t\tip6 saddr @blocknet6 jump decided\n")
	for _, l := range r.blockLists() {
		id := ident(l.Name)
		fmt.Fprintf(&b, "\t\tip saddr @%s_h4 jump %s\n\t\tip saddr @%s_4 jump %s\n", id, id, id, id)
		fmt.Fprintf(&b, "\t\tip6 saddr @%s_h6 jump %s\n\t\tip6 saddr @%s_6 jump %s\n", id, id, id, id)
	}
	b.WriteString("\t\tjump countries\n")
	b.WriteString("\t}\n}\n")
	return b.String()
}

// blockLists are the lists that have sets of their own: every one but
// the allow lists, whose addresses join the allowed ones.
func (r Ruleset) blockLists() []ListSet {
	var out []ListSet
	for _, l := range r.Lists {
		if l.Action != ActionAllow {
			out = append(out, l)
		}
	}
	return out
}

// allowed are the prefixes never refused: the policy's, the allow
// decisions and the allow lists.
func (r Ruleset) allowed() (v4, v6 []netip.Prefix) {
	add := func(p netip.Prefix) {
		if p.Addr().Is4() {
			v4 = append(v4, p)
		} else {
			v6 = append(v6, p)
		}
	}
	for _, p := range r.Allow {
		add(p)
	}
	for _, d := range r.Decisions {
		if d.Action == ActionAllow {
			add(d.Target)
		}
	}
	for _, l := range r.Lists {
		if l.Action == ActionAllow {
			v4, v6 = append(v4, l.V4...), append(v6, l.V6...)
		}
	}
	return v4, v6
}

// blocked are the block decisions: single addresses with what is left of
// them, as elements; prefixes apart - an interval set takes no timeout
// next to auto-merge, janusd ends those itself.
func (r Ruleset) blocked() (host4, host6 []string, net4, net6 []netip.Prefix) {
	for _, d := range r.Decisions {
		if d.Action != ActionBlock {
			continue
		}
		switch {
		case d.Target.IsSingleIP() && d.Target.Addr().Is4():
			host4 = append(host4, hostElement(d, r.Now))
		case d.Target.IsSingleIP():
			host6 = append(host6, hostElement(d, r.Now))
		case d.Target.Addr().Is4():
			net4 = append(net4, d.Target)
		default:
			net6 = append(net6, d.Target)
		}
	}
	slices.Sort(host4)
	slices.Sort(host6)
	return host4, host6, net4, net6
}

// hostElement is a single address as a set element, with its timeout.
func hostElement(d Decision, now time.Time) string {
	if left := d.Left(now); left > 0 {
		return fmt.Sprintf("%s timeout %ds", d.Target.Addr(), int(left.Round(time.Second).Seconds()))
	}
	return d.Target.Addr().String()
}

// prefixElements are prefixes as set elements, sorted.
func prefixElements(ps []netip.Prefix) []string {
	ps = slices.Clone(ps)
	slices.SortFunc(ps, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	ps = slices.Compact(ps)
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = TargetString(p)
	}
	return out
}

// splitHosts separates single addresses - as set elements, sorted - from
// the prefixes.
func splitHosts(ps []netip.Prefix) (hosts []string, nets []netip.Prefix) {
	for _, p := range ps {
		if p.IsSingleIP() {
			hosts = append(hosts, p.Addr().String())
		} else {
			nets = append(nets, p)
		}
	}
	slices.Sort(hosts)
	return slices.Compact(hosts), nets
}

func writeSet(b *strings.Builder, name, typ, flags string, elements []string) {
	fmt.Fprintf(b, "\tset %s {\n\t\ttype %s;", name, typ)
	if flags != "" {
		b.WriteString(" " + flags)
	}
	b.WriteString("\n")
	writeElements(b, "\t\t", elements)
	b.WriteString("\t}\n")
}

// writeElements writes "elements = { ... }", a few a line; nothing for
// none - nft refuses an empty list.
func writeElements(b *strings.Builder, indent string, elements []string) {
	if len(elements) == 0 {
		return
	}
	b.WriteString(indent + "elements = {\n")
	for i, e := range elements {
		if i%8 == 0 {
			b.WriteString(indent + "\t")
		}
		b.WriteString(e)
		if i < len(elements)-1 {
			b.WriteString(",")
		}
		if i%8 == 7 || i == len(elements)-1 {
			b.WriteString("\n")
		} else {
			b.WriteString(" ")
		}
	}
	b.WriteString(indent + "}\n")
}

func writeVerdict(b *strings.Builder, chain, what, counter string, refuse bool) {
	fmt.Fprintf(b, "\tchain %s {\n\t\t%s log prefix \"%s%s \" level debug\n", chain, logRate, LogPrefix, what)
	if refuse {
		fmt.Fprintf(b, "\t\tcounter name %s drop\n\t}\n", counter)
		return
	}
	// Observed: counted where a refusal would have been, and under
	// "observed" too; the next rules still look at it.
	fmt.Fprintf(b, "\t\tcounter name %s\n\t\tcounter name observed return\n\t}\n", counter)
}

// HostsDocument adds and removes single addresses of the block sets
// without touching the rest: add are decisions, remove their targets.
func HostsDocument(add []Decision, remove []netip.Prefix, now time.Time) string {
	var b strings.Builder
	sets := map[string][]string{}
	for _, d := range add {
		set := "block6"
		if d.Target.Addr().Is4() {
			set = "block4"
		}
		sets[set] = append(sets[set], hostElement(d, now))
	}
	for _, set := range []string{"block4", "block6"} {
		if len(sets[set]) > 0 {
			fmt.Fprintf(&b, "add element inet %s %s { %s }\n", NFTTable, set, strings.Join(sets[set], ", "))
		}
	}
	gone := map[string][]string{}
	for _, p := range remove {
		set := "block6"
		if p.Addr().Is4() {
			set = "block4"
		}
		gone[set] = append(gone[set], p.Addr().String())
	}
	for _, set := range []string{"block4", "block6"} {
		if len(gone[set]) > 0 {
			// destroy: no error for one already gone - its timeout may
			// have taken it a second before.
			fmt.Fprintf(&b, "destroy element inet %s %s { %s }\n", NFTTable, set, strings.Join(gone[set], ", "))
		}
	}
	return b.String()
}

// SetDocument replaces one interval set's content, in one transaction:
// between the old content and the new there is nothing.
func SetDocument(set string, prefixes []netip.Prefix) string {
	return elementsDocument(set, prefixElements(prefixes))
}

func elementsDocument(set string, el []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "flush set inet %s %s\n", NFTTable, set)
	if len(el) > 0 {
		fmt.Fprintf(&b, "add element inet %s %s {\n", NFTTable, set)
		for i, e := range el {
			b.WriteString(e)
			if i < len(el)-1 {
				b.WriteString(",")
			}
			if i%8 == 7 || i == len(el)-1 {
				b.WriteString("\n")
			} else {
				b.WriteString(" ")
			}
		}
		b.WriteString("}\n")
	}
	return b.String()
}

// ListDocument replaces a block list's four sets: its single addresses
// and its prefixes, of each family.
func ListDocument(l ListSet) string {
	h4, n4 := splitHosts(l.V4)
	h6, n6 := splitHosts(l.V6)
	id := ident(l.Name)
	return elementsDocument(id+"_h4", h4) + SetDocument(id+"_4", n4) + elementsDocument(id+"_h6", h6) + SetDocument(id+"_6", n6)
}

// Counters are the table's, as `nft --json list table` reports them.
type Counters struct {
	Decisions, Observed uint64
	Lists               map[string]uint64 // by list name
	Countries           map[string]uint64 // by country rule
	// Hosts are the connections each single blocked address tried.
	Hosts map[netip.Addr]uint64
}

// ParseCounters reads `nft --json list table inet janus_security`; names
// are the policy's list names, countries its country rules'.
func ParseCounters(doc []byte, names, countries []string) (Counters, error) {
	c := Counters{Lists: map[string]uint64{}, Countries: map[string]uint64{}, Hosts: map[netip.Addr]uint64{}}
	if len(doc) == 0 {
		return c, nil
	}
	var top struct {
		Nftables []struct {
			Counter *struct {
				Name    string `json:"name"`
				Packets uint64 `json:"packets"`
			} `json:"counter"`
			Set *struct {
				Name string            `json:"name"`
				Elem []json.RawMessage `json:"elem"`
			} `json:"set"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(doc, &top); err != nil {
		return c, fmt.Errorf("nft's answer: %v", err)
	}
	byIdent := map[string]string{}
	for _, n := range names {
		byIdent[ident(n)] = n
	}
	byRule := map[string]string{}
	for _, n := range countries {
		byRule[countryIdent(n)] = n
	}
	for _, o := range top.Nftables {
		switch {
		case o.Counter != nil:
			switch name := o.Counter.Name; name {
			case "decisions":
				c.Decisions = o.Counter.Packets
			case "observed":
				c.Observed = o.Counter.Packets
			default:
				if list, ok := byIdent[name]; ok {
					c.Lists[list] = o.Counter.Packets
				} else if rule, ok := byRule[name]; ok {
					c.Countries[rule] = o.Counter.Packets
				}
			}
		case o.Set != nil && (o.Set.Name == "block4" || o.Set.Name == "block6"):
			for _, raw := range o.Set.Elem {
				var e struct {
					Elem struct {
						Val     string `json:"val"`
						Counter struct {
							Packets uint64 `json:"packets"`
						} `json:"counter"`
					} `json:"elem"`
				}
				if json.Unmarshal(raw, &e) != nil {
					continue
				}
				if a, err := netip.ParseAddr(e.Elem.Val); err == nil && e.Elem.Counter.Packets > 0 {
					c.Hosts[a] = e.Elem.Counter.Packets
				}
			}
		}
	}
	return c, nil
}

// Hit is one refusal the kernel logged.
type Hit struct {
	At      time.Time
	Addr    netip.Addr
	Port    int
	By      string // "decision", a list's name, or "country:RULE"
	Refused bool
}

// ParseHit reads a kernel log message of the module's rules:
// "janus-security list drop IN=eth0 OUT= MAC=... SRC=198.51.100.7
// DST=... PROTO=TCP SPT=40000 DPT=443 ...". ok is false for any other.
func ParseHit(msg string) (h Hit, ok bool) {
	rest, found := strings.CutPrefix(msg, LogPrefix)
	if !found {
		return h, false
	}
	what, fields, found := strings.Cut(rest, " IN=")
	if !found {
		return h, false
	}
	what = strings.TrimSpace(what)
	if list, isList := strings.CutPrefix(what, "list "); isList {
		h.By = list
	} else if rule, isRule := strings.CutPrefix(what, "country "); isRule {
		h.By = CountryHit + rule
	} else if what == "decision" {
		h.By = "decision"
	} else {
		return h, false
	}
	for _, f := range strings.Fields(fields) {
		k, v, _ := strings.Cut(f, "=")
		switch k {
		case "SRC":
			a, err := netip.ParseAddr(v)
			if err != nil {
				return h, false
			}
			h.Addr = a.Unmap()
		case "DPT":
			h.Port, _ = strconv.Atoi(v)
		}
	}
	return h, h.Addr.IsValid()
}
