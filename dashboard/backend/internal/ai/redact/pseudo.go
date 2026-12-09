package redact

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Aliases have shapes no real fleet uses, so one left in what the model
// writes is recognized (Leftover) and never applied to a node:
//   - IPv4 addresses in 240.0.0.0/4 (reserved, "class E");
//   - IPv6 addresses in 3fff::/20 (documentation, RFC 9637);
//   - names host<N>, cluster<N>, label<N>, and domains
//     [sub<N>.]...domain<N>.example (RFC 2606's .example).
//
// Addresses keep their prefixes (a Crypto-PAn-style mapping): two
// addresses in the same /24 have aliases in the same /24, and a CIDR's
// alias contains its members' aliases - an ACL on 10.0.0.0/8 still
// covers the servers it covered. The four (IPv4) or twenty (IPv6) top
// bits make room for the reserved prefix: addresses that differ only
// there may look related.
var (
	aliasV4  = netip.MustParsePrefix("240.0.0.0/4")
	aliasV6  = netip.MustParsePrefix("3fff::/20")
	aliasTok = regexp.MustCompile(`\b(?:host|cluster|label|sub)[0-9]+\b|\bdomain[0-9]+\.example\b`)
)

// Kinds of names the inventory gives.
const (
	KindHost    = "host"
	KindCluster = "cluster"
	KindLabel   = "label"
)

// Table is a conversation's pseudonyms, kept (sealed) with it so that
// every turn uses the same aliases and the answers can be shown with the
// real values.
type Table struct {
	Key   []byte            `json:"key"`   // the address mapping's secret
	Real  map[string]string `json:"real"`  // alias -> real
	Alias map[string]string `json:"alias"` // real (names lower-cased) -> alias
	Next  map[string]int    `json:"next"`  // next number per kind
}

// Pseudonymizer replaces addresses and names with aliases and back.
type Pseudonymizer struct {
	mu   sync.Mutex
	t    *Table
	keep map[string]bool // names never replaced (lower-cased)
	dict []dictEntry     // inventory names, longest first
}

type dictEntry struct{ name, kind string }

// NewTable is an empty table with a fresh key.
func NewTable() *Table {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return &Table{Key: k, Real: map[string]string{}, Alias: map[string]string{}, Next: map[string]int{}}
}

// NewPseudonymizer works on t (a conversation's, or NewTable's). keep
// names domains never replaced: the docs' own hosts are always kept.
func NewPseudonymizer(t *Table, keep ...string) *Pseudonymizer {
	if t.Real == nil {
		t.Real = map[string]string{}
	}
	if t.Alias == nil {
		t.Alias = map[string]string{}
	}
	if t.Next == nil {
		t.Next = map[string]int{}
	}
	p := &Pseudonymizer{t: t, keep: map[string]bool{}}
	for _, k := range append([]string{"docs.haproxy.org", "www.haproxy.org", "haproxy.org", "janus.sw-servers.net", "github.com", "letsencrypt.org"}, keep...) {
		p.keep[strings.ToLower(k)] = true
	}
	return p
}

// Names adds the inventory's names of a kind (node names, cluster names,
// label values): replaced wherever they appear as whole words.
func (p *Pseudonymizer) Names(kind string, names ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, n := range names {
		if len(n) < 3 || p.keep[strings.ToLower(n)] {
			continue
		}
		p.dict = append(p.dict, dictEntry{n, kind})
	}
	sort.SliceStable(p.dict, func(i, j int) bool { return len(p.dict[i].name) > len(p.dict[j].name) })
}

var (
	v4re   = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?:/\d{1,2})?\b`)
	v6re   = regexp.MustCompile(`(?i)(?:^|[^0-9a-z:.])((?:[0-9a-f]{0,4}:){2,7}[0-9a-f]{0,4}(?:%[0-9a-z]+)?(?:/\d{1,3})?)`)
	fqdnre = regexp.MustCompile(`(?i)(^|[^a-z0-9_./-])(\*\.)?((?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,24})\b`)
)

// fileExt: last labels that are file names far more often than domains
// in what nodes say (haproxy.cfg, vrrp.md, check.sh).
var fileExt = map[string]bool{
	"cfg": true, "conf": true, "md": true, "sh": true, "go": true, "js": true, "py": true, "pl": true, "rs": true,
	"so": true, "ts": true, "pem": true, "crt": true, "key": true, "json": true, "yaml": true, "yml": true, "txt": true,
	"log": true, "map": true, "lst": true, "html": true, "css": true, "efi": true, "img": true, "tar": true, "gz": true,
	"zst": true, "squashfs": true, "sock": true, "pid": true, "service": true, "lua": true, "acl": true, "csv": true,
	"example": true, // already an alias - or a documentation name
}

// Alias returns text with its addresses and names replaced.
func (p *Pseudonymizer) Alias(text string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	text = v4re.ReplaceAllStringFunc(text, p.aliasAddr)
	text = replaceGroup(v6re, text, 1, p.aliasAddr)
	text = replaceGroup(fqdnre, text, 3, p.aliasDomain)
	for _, d := range p.dict {
		re := regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_.-])(` + regexp.QuoteMeta(d.name) + `)($|[^A-Za-z0-9_-])`)
		text = replaceGroup(re, text, 2, func(m string) string { return p.name(d.kind, m) })
	}
	return text
}

// replaceGroup replaces submatch g of each match with f(submatch).
func replaceGroup(re *regexp.Regexp, s string, g int, f func(string) string) string {
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		if m[2*g] < 0 {
			continue
		}
		b.WriteString(s[last:m[2*g]])
		b.WriteString(f(s[m[2*g]:m[2*g+1]]))
		last = m[2*g+1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func (p *Pseudonymizer) remember(real, alias string) string {
	p.t.Alias[real] = alias
	p.t.Real[alias] = real
	return alias
}

func (p *Pseudonymizer) name(kind, real string) string {
	key := strings.ToLower(real)
	if a, ok := p.t.Alias[key]; ok {
		return a
	}
	p.t.Next[kind]++
	return p.remember(key, kind+strconv.Itoa(p.t.Next[kind]))
}

// aliasDomain: the registrable part becomes domain<N>.example, each label
// before it sub<N> - so subdomains stay subdomains of the same alias.
func (p *Pseudonymizer) aliasDomain(d string) string {
	ld := strings.ToLower(d)
	labels := strings.Split(ld, ".")
	if p.keep[ld] || fileExt[labels[len(labels)-1]] || aliasTok.MatchString(ld) {
		return d
	}
	for k := range p.keep {
		if strings.HasSuffix(ld, "."+k) {
			return d
		}
	}
	reg := 2
	if len(labels) >= 3 && twoLevel[strings.Join(labels[len(labels)-2:], ".")] {
		reg = 3
	}
	if len(labels) < reg {
		return d
	}
	root := strings.Join(labels[len(labels)-reg:], ".")
	ra, ok := p.t.Alias[root]
	if !ok {
		p.t.Next["domain"]++
		ra = p.remember(root, fmt.Sprintf("domain%d.example", p.t.Next["domain"]))
	}
	out := ra
	for i := len(labels) - reg - 1; i >= 0; i-- {
		out = p.name("sub", labels[i]) + "." + out
	}
	if out != ra {
		p.remember(ld, out)
	}
	return out
}

// twoLevel: public suffixes of two labels common enough to matter.
var twoLevel = map[string]bool{"co.uk": true, "org.uk": true, "ac.uk": true, "gov.uk": true, "com.au": true, "net.au": true, "co.jp": true, "co.nz": true, "com.br": true, "co.za": true, "com.cn": true, "gouv.fr": true}

// keepAddr: addresses that name nothing - loopback, unspecified,
// multicast, broadcast, netmasks - and aliases already.
func keepAddr(a netip.Addr) bool {
	if a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || aliasV4.Contains(a) || aliasV6.Contains(a) {
		return true
	}
	if a.Is4() {
		b := a.As4()
		v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		if v == 0xffffffff || b[0] == 0 {
			return true
		}
		// a netmask: ones then zeros
		if b[0] == 255 && (^v)&(^v+1) == 0 {
			return true
		}
	}
	return false
}

func (p *Pseudonymizer) aliasAddr(m string) string {
	s, bits := m, -1
	if i := strings.IndexByte(m, '/'); i >= 0 {
		s = m[:i]
		n, err := strconv.Atoi(m[i+1:])
		if err != nil {
			return m
		}
		bits = n
	}
	zone := ""
	if i := strings.IndexByte(s, '%'); i >= 0 {
		s, zone = s[:i], s[i:]
	}
	a, err := netip.ParseAddr(s)
	if err != nil || keepAddr(a) || bits > a.BitLen() {
		return m
	}
	key := a.String()
	al, ok := p.t.Alias[key]
	if !ok {
		al = p.remember(key, p.mapAddr(a).String())
	}
	out := al + zone
	if bits >= 0 {
		pa := netip.MustParseAddr(al)
		pre, _ := pa.Prefix(bits)
		if bits < reservedBits(a) {
			pre = netip.PrefixFrom(pre.Addr(), reservedBits(a))
		}
		out = pre.Masked().String()
		if pre.Masked().Addr() != pa {
			p.remember(a.String()+"/"+strconv.Itoa(bits), out)
		}
	}
	return out
}

func reservedBits(a netip.Addr) int {
	if a.Is4() {
		return aliasV4.Bits()
	}
	return aliasV6.Bits()
}

// mapAddr is the prefix-preserving mapping: bit i of the result is bit i
// of a flipped by a keyed function of a's first i bits; then the top bits
// are replaced by the reserved prefix. Collisions (two addresses that
// differ only in those top bits) are moved to a free alias.
func (p *Pseudonymizer) mapAddr(a netip.Addr) netip.Addr {
	in := a.AsSlice()
	out := make([]byte, len(in))
	for i := 0; i < len(in)*8; i++ {
		bit := (in[i/8] >> (7 - i%8)) & 1
		if p.flip(in, i) {
			bit ^= 1
		}
		out[i/8] |= bit << (7 - i%8)
	}
	res, _ := netip.AddrFromSlice(out)
	pre := aliasV4
	if a.Is6() {
		pre = aliasV6
	}
	res = withPrefix(res, pre)
	for {
		if _, taken := p.t.Real[res.String()]; !taken {
			return res
		}
		res = withPrefix(res.Next(), pre)
	}
}

func (p *Pseudonymizer) flip(in []byte, i int) bool {
	m := hmac.New(sha256.New, p.t.Key)
	m.Write([]byte{byte(i), byte(len(in))})
	prefix := make([]byte, len(in))
	for j := 0; j < i; j++ {
		prefix[j/8] |= in[j/8] & (1 << (7 - j%8))
	}
	m.Write(prefix)
	return m.Sum(nil)[0]&1 == 1
}

// withPrefix sets a's top bits to pre's.
func withPrefix(a netip.Addr, pre netip.Prefix) netip.Addr {
	b, pb := a.AsSlice(), pre.Addr().AsSlice()
	for i := 0; i < pre.Bits(); i++ {
		mask := byte(1 << (7 - i%8))
		b[i/8] = b[i/8]&^mask | pb[i/8]&mask
	}
	r, _ := netip.AddrFromSlice(b)
	return r
}

var restoreRe = regexp.MustCompile(`(?i)\b(?:(?:[a-z0-9-]+\.)*domain[0-9]+\.example|(?:host|cluster|label|sub)[0-9]+)\b|\b24[0-9]\.\d{1,3}\.\d{1,3}\.\d{1,3}(?:/\d{1,2})?\b|\b25[0-5]\.\d{1,3}\.\d{1,3}\.\d{1,3}(?:/\d{1,2})?\b|\b3fff:[0-9a-f:]*(?:/\d{1,3})?`)

// Restore returns text with every known alias back to its real value.
// An alias the table doesn't know stays: Leftover finds it.
func (p *Pseudonymizer) Restore(text string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return restoreRe.ReplaceAllStringFunc(text, func(m string) string {
		if r, ok := p.t.Real[strings.ToLower(m)]; ok {
			return r
		}
		if r, ok := p.t.Real[m]; ok {
			return r
		}
		// a domain whose subdomain labels are known one by one
		if strings.HasSuffix(strings.ToLower(m), ".example") {
			labels := strings.Split(strings.ToLower(m), ".")
			for i := range labels {
				root := strings.Join(labels[i:], ".")
				if r, ok := p.t.Real[root]; ok && strings.HasPrefix(root, "domain") {
					out := r
					for j := i - 1; j >= 0; j-- {
						lr, ok := p.t.Real[labels[j]]
						if !ok {
							return m
						}
						out = lr + "." + out
					}
					return out
				}
			}
		}
		return m
	})
}

// Leftover lists the alias-shaped words text still holds: what a model
// wrote that Restore couldn't map back - never to be applied.
func Leftover(text string) []string {
	var out []string
	out = append(out, aliasTok.FindAllString(text, -1)...)
	for _, m := range v4re.FindAllString(text, -1) {
		if a, err := netip.ParseAddr(strings.SplitN(m, "/", 2)[0]); err == nil && aliasV4.Contains(a) {
			out = append(out, m)
		}
	}
	for _, m := range v6re.FindAllStringSubmatch(text, -1) {
		s := strings.SplitN(strings.SplitN(m[1], "/", 2)[0], "%", 2)[0]
		if a, err := netip.ParseAddr(s); err == nil && aliasV6.Contains(a) {
			out = append(out, m[1])
		}
	}
	return out
}
