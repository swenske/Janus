package security

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/swenske/Janus/internal/haproxy"
)

// HAProxy's part (docs/guide/security-extension.md "In HAProxy"): one stick table,
// janus_security, in a file janusd writes beside haproxy.cfg and gives
// HAProxy with it. A frontend that tracks its clients there gets, for
// each address: a verdict (gpt0: 1 refused, 2 judged without refusing),
// two scores HAProxy adds to by itself (gpc 0: known probes, gpc 1:
// refused sign-ins) and the rates the detection reads. The table's key
// is an IPv6 address - an IPv4 one mapped, an IPv6 one cut to its /64.
const (
	// TableName is the stick table, and the backend that holds it.
	TableName = "janus_security"
	// ConfigFile is janusd's file, beside haproxy.cfg.
	ConfigFile = "janus-security.cfg"
	// MapsDir holds the maps the frontends' rules read, beside it.
	MapsDir = "janus-security"

	PathsMap  = "paths.map"   // request paths that begin with a key -> weight
	AgentsMap = "agents.map"  // parts of User-Agent values -> weight
	AIBotsMap = "ai-bots.map" // parts of the AI crawlers' User-Agent -> 1
	// CrawlersMap names the crawlers whose ranges the policy has: the
	// word of their User-Agent -> the list's name; CrawlerRangesMap,
	// each of those ranges -> the list's name. A client that says it is
	// one from an address that isn't its own is a fake.
	CrawlersMap      = "crawlers.map"
	CrawlerRangesMap = "crawler-ranges.map"

	verdictBlocked = 1
	verdictJudged  = 2

	scoreProbes = 0 // gpc index
	scoreAuth   = 1
)

// tablePolicy is what of a policy the HAProxy files are made from.
type tablePolicy struct {
	size   int
	expire time.Duration
	rules  *Rules
	// refuses: the module refuses - block mode, and no rescue volume
	// keeps its rules out this boot. Only then does the AI crawlers' map
	// hold names (maps).
	refuses bool
}

// tableOf is what of p HAProxy's files are made from. skipped: a rescue
// volume keeps the module's rules out (Manager.Skip).
func tableOf(p *Policy, skipped bool) tablePolicy {
	t := tablePolicy{size: p.TableSize(), expire: p.TableExpire(), refuses: p.ModeOr() == ModeBlock && !skipped}
	if p != nil && p.Detection != nil {
		t.rules = p.Detection.Rules
	}
	return t
}

// maps are the three maps' contents for t: RuleMaps', and the AI
// crawlers' own map empty unless the module refuses. A frontend's deny
// line reads that map whatever the mode: with names in it, a module that
// only observes - or is off - refused every AI crawler.
func (t tablePolicy) maps(dir string) (paths, agents, aiBots string) {
	paths, agents, aiBots = RuleMaps(t.rules, dir)
	if !t.refuses {
		aiBots = mapFile(nil)
	}
	return paths, agents, aiBots
}

// TableConfig is the content of janusd's file: the backend that holds the
// stick table. peers: HAProxy runs with janusd's peers section - the
// table survives a reload and is shared by a cluster's members.
func TableConfig(size int, expire time.Duration, peers bool) string {
	var b strings.Builder
	b.WriteString("# Written by janusd for the security extension - never edited by hand, it\n")
	b.WriteString("# is written again at every start and check. A frontend uses the table\n")
	b.WriteString("# with the lines of docs/guide/security-extension.md.\n")
	fmt.Fprintf(&b, "backend %s\n", TableName)
	fmt.Fprintf(&b, "    stick-table type ipv6 size %d expire %ds", size, int(expire.Seconds()))
	if peers {
		b.WriteString(" peers janus")
	}
	b.WriteString(" store gpt0,gpc(4),gpc_rate(4,1m),conn_cur,conn_rate(10s),http_req_rate(10s),http_err_rate(10s)\n")
	// The clients by TLS fingerprint (fingerprint.go): a verdict, and how
	// often each is seen.
	fmt.Fprintf(&b, "\nbackend %s\n", FPTableName)
	fmt.Fprintf(&b, "    stick-table type string len 32 size %d expire %ds store gpt0,gpc(1),gpc_rate(1,1m)\n", fpTableSize, int(expire.Seconds()))
	return b.String()
}

// HAProxyFiles writes janusd's file and the maps for the policy in force
// and returns the file to give HAProxy; "" when the extension isn't in
// the image. Called before each start and each check of HAProxy: never
// under the Manager's lock, a reload asked by the module comes back here.
func (m *Manager) HAProxyFiles() string {
	if !Available() || m.HAProxyDir == "" {
		return ""
	}
	t := m.tablePolicy.Load()
	if t == nil {
		v := tableOf(nil, false)
		t = &v
	}
	peers := m.Peers != nil && m.Peers()
	file := filepath.Join(m.HAProxyDir, ConfigFile)
	if err := writeIfChanged(file, []byte(TableConfig(t.size, t.expire, peers))); err != nil {
		log.Printf("security: %v - HAProxy runs without the security table", err)
		return ""
	}
	paths, agents, ai := t.maps(RulesDir)
	dir := filepath.Join(m.HAProxyDir, MapsDir)
	crawlers := m.crawlerMaps.Load()
	if crawlers == nil {
		crawlers = &crawlerMaps{names: CrawlerMaps(nil, nil)}
		crawlers.ranges = crawlers.names
	}
	countries := m.loadedCountryMaps()
	for name, content := range map[string]string{PathsMap: paths, AgentsMap: agents, AIBotsMap: ai, CrawlersMap: crawlers.names, CrawlerRangesMap: crawlers.ranges, CountriesMap: countries.countries, CountryRulesMap: countries.rules} {
		if err := writeIfChanged(filepath.Join(dir, name), []byte(content)); err != nil {
			log.Printf("security: %v", err)
		}
	}
	return file
}

func writeIfChanged(path string, data []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// RuleMaps are the three maps' contents: the image's rules (dir), unless
// the policy leaves them out, and the policy's own on top - a key of the
// policy replaces the image's, a weight of 0 takes it out. The AI
// crawlers' map is the one of a module that blocks (tablePolicy.maps).
func RuleMaps(r *Rules, dir string) (paths, agents, aiBots string) {
	p, a, ai := map[string]int{}, map[string]int{}, map[string]int{}
	if r.BuiltinOn() {
		readMap(filepath.Join(dir, PathsMap), p)
		readMap(filepath.Join(dir, AgentsMap), a)
	}
	// The AI crawlers name themselves: blocked (a map of their own, and
	// the frontend's deny), scored like any scanner, or left alone.
	switch r.AIBotsOr() {
	case AIBlock:
		readMap(filepath.Join(dir, AIBotsMap), ai)
	case AIScore:
		readMap(filepath.Join(dir, AIBotsMap), a)
	}
	if r != nil {
		for k, w := range r.Paths {
			p[strings.ToLower(k)] = w
		}
		for k, w := range r.Agents {
			a[k] = w
		}
	}
	return mapFile(p), mapFile(a), mapFile(ai)
}

// crawlerMaps are the two crawler maps' contents, as last made.
type crawlerMaps struct{ names, ranges string }

// CrawlerMaps are the contents of the crawlers' two maps: lists are the
// policy's, content what each allow list holds now. The first of them is
// only its header when no list names a crawler.
func CrawlerMaps(lists []List, content map[string]GuardPrefixes) string {
	names, _ := crawlerMapsOf(lists, content)
	return names
}

func crawlerMapsOf(lists []List, content map[string]GuardPrefixes) (names, ranges string) {
	var n, r strings.Builder
	n.WriteString("# Written by janusd for the security extension.\n")
	r.WriteString("# Written by janusd for the security extension.\n")
	seen := map[string]bool{}
	for _, l := range lists {
		c := content[l.Name]
		// A crawler is named only once its ranges are known: until its
		// list is fetched - after a boot - nobody can be told a fake.
		if l.Crawler == "" || !l.On() || seen[l.Crawler] || len(c.V4)+len(c.V6) == 0 {
			continue
		}
		seen[l.Crawler] = true
		fmt.Fprintf(&n, "%s %s\n", l.Crawler, l.Name)
		for _, p := range c.V4 {
			fmt.Fprintf(&r, "%s %s\n", p, l.Name)
		}
		for _, p := range c.V6 {
			fmt.Fprintf(&r, "%s %s\n", p, l.Name)
		}
	}
	return n.String(), r.String()
}

// syncCrawlerMaps makes the crawlers' maps from the allow lists as they
// are now, and reloads HAProxy when they changed - it reads a map when it
// starts. Called with the lock held.
func (m *Manager) syncCrawlerMaps() {
	var lists []List
	if m.active != nil {
		lists = m.active.Lists
	}
	names, ranges := crawlerMapsOf(lists, m.allowed)
	next := &crawlerMaps{names: names, ranges: ranges}
	prev := m.crawlerMaps.Swap(next)
	if prev == nil {
		none, _ := crawlerMapsOf(nil, nil)
		prev = &crawlerMaps{names: none, ranges: none}
	}
	if *prev == *next {
		return
	}
	if m.HAProxyDir == "" || m.ReloadHAProxy == nil {
		return
	}
	go func() {
		if err := m.ReloadHAProxy(); err != nil {
			log.Printf("security: reloading HAProxy for the crawlers' ranges: %v", err)
		}
	}()
}

// readMap adds a map file's lines to into: "key weight", # comments.
func readMap(path string, into map[string]int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if w, err := strconv.Atoi(f[1]); err == nil && w > 0 {
			into[f[0]] = w
		}
	}
}

func mapFile(m map[string]int) string {
	var b strings.Builder
	b.WriteString("# Written by janusd for the security extension.\n")
	for _, k := range sortedKeys(m) {
		if m[k] > 0 && ruleKey(k, false) == "" {
			fmt.Fprintf(&b, "%s %d\n", k, m[k])
		}
	}
	return b.String()
}

// syncHAProxyFiles follows a change of policy: the maps are written at
// once - HAProxy reads them when it starts - and HAProxy is reloaded when
// what it loaded differs: the table's size, a rule, or the mode when it
// fills or empties the AI crawlers' map.
func (m *Manager) syncHAProxyFiles(before, after *Policy) {
	skipped := m.Skip != ""
	m.followTable(tableOf(before, skipped), tableOf(after, skipped))
}

// followTable makes is what HAProxy's files are made from, and reloads
// HAProxy when they differ from was's.
func (m *Manager) followTable(was, is tablePolicy) {
	m.tablePolicy.Store(&is)
	if m.HAProxyDir == "" || m.ReloadHAProxy == nil {
		return
	}
	p0, a0, ai0 := was.maps(RulesDir)
	p1, a1, ai1 := is.maps(RulesDir)
	if was.size == is.size && was.expire == is.expire && p0 == p1 && a0 == a1 && ai0 == ai1 {
		return
	}
	// Not under the lock: the reload asks for the files (HAProxyFiles).
	go func() {
		if err := m.ReloadHAProxy(); err != nil {
			log.Printf("security: reloading HAProxy for the new policy: %v", err)
		}
	}()
}

// TableKey is target as the stick table's key: an IPv4 address mapped,
// an IPv6 /64 by its first address. ok is false for a target the table
// can't hold - any other prefix: the kernel's rules alone refuse it.
func TableKey(target netip.Prefix) (key string, ok bool) {
	a := target.Addr()
	switch {
	case a.Is4() && target.Bits() == 32:
		return netip.AddrFrom16(a.As16()).String(), true
	case a.Is6() && target.Bits() == 64:
		return a.String(), true
	}
	return "", false
}

// KeyTarget is the decision's target for a key of the table: the IPv4
// address, or the IPv6 /64.
func KeyTarget(key string) (netip.Prefix, bool) {
	a, err := netip.ParseAddr(key)
	if err != nil {
		return netip.Prefix{}, false
	}
	if a.Is4In6() || a.Is4() {
		a = a.Unmap()
		return netip.PrefixFrom(a, 32), true
	}
	return netip.PrefixFrom(a, 64).Masked(), true
}

// TargetOf is what a decision about addr names: the address itself in
// IPv4, its /64 in IPv6 - a host changes its IPv6 address at will inside
// the prefix it was given.
func TargetOf(addr netip.Addr) netip.Prefix {
	addr = addr.Unmap()
	if addr.Is4() {
		return netip.PrefixFrom(addr, 32)
	}
	return netip.PrefixFrom(addr, 64).Masked()
}

// mark writes a decision's verdict in the stick table, or takes it out.
func (m *Manager) mark(d Decision, on bool) {
	if m.HAProxy == nil || !m.HAProxy.Running() || d.Action == ActionAllow {
		return
	}
	key, ok := TableKey(d.Target)
	if !ok {
		return
	}
	verdict := int64(0)
	if on {
		verdict = m.verdictOf(d.Action == ActionBlock)
	}
	err := m.HAProxy.TableSet(TableName, key, []haproxy.TableValue{{Data: "gpt0", Value: verdict}})
	if err != nil && !errors.Is(err, haproxy.ErrNotFound) {
		log.Printf("security: HAProxy's table: %s: %v", d.Key, err)
	}
}

// markedVerdicts reads the verdicts a table holds: gpt0 by key.
func (m *Manager) markedVerdicts(table string, limit int) (map[string]int64, error) {
	_, marked, _, err := m.HAProxy.TableShow(table, "", []haproxy.TableFilter{{Data: "gpt0", Op: "gt", Value: 0}}, limit)
	if err != nil {
		return nil, err
	}
	have := map[string]int64{}
	for _, e := range marked {
		v := int64(verdictJudged)
		for _, d := range e.Data {
			if d.Name == "gpt0" {
				if n, err := strconv.ParseInt(d.Value, 10, 64); err == nil {
					v = n
				}
			}
		}
		have[e.Key] = v
	}
	return have, nil
}

// verdictOf is what the table says of a decision in the mode in force:
// refused, judged without refusing - or nothing, with the module off or
// for what it only observed before it blocked.
func (m *Manager) verdictOf(block bool) int64 {
	switch mode := m.active.ModeOr(); {
	case mode == ModeOff || m.Skip != "":
		return 0
	case block && mode == ModeBlock:
		return verdictBlocked
	case mode == ModeBlock:
		return 0 // recorded while it observed: to be judged again
	}
	return verdictJudged
}

// syncTable brings the address table's verdicts in step with the
// decisions and the mode: after a new HAProxy process that learnt
// nothing from the one before it, and after a policy whose mode changed
// - a block the module no longer makes must not stay in HAProxy.
func (m *Manager) syncTable() {
	have, err := m.markedVerdicts(TableName, 1_000_000)
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return
	}
	want := map[string]int64{}
	for _, d := range m.store.List() {
		if d.Action == ActionAllow {
			continue
		}
		if key, ok := TableKey(d.Target); ok {
			if v := m.verdictOf(d.Action == ActionBlock); v != 0 {
				want[key] = v
			}
		}
	}
	for key, v := range want {
		if have[key] != v {
			_ = m.HAProxy.TableSet(TableName, key, []haproxy.TableValue{{Data: "gpt0", Value: v}})
		}
	}
	for key := range have {
		if _, ok := want[key]; !ok {
			_ = m.HAProxy.TableSet(TableName, key, []haproxy.TableValue{{Data: "gpt0", Value: 0}})
		}
	}
}

// syncTables brings both of HAProxy's tables in step with the decisions.
func (m *Manager) syncTables() {
	if m.HAProxy == nil || !m.HAProxy.Running() {
		return
	}
	m.syncTable()
	m.syncFingerprints()
}

// score is what HAProxy counts against addr now, by cause.
func (m *Manager) score(addr netip.Addr) map[string]uint32 {
	out := map[string]uint32{}
	if w := m.reports.sum(TargetOf(addr), m.now()); w > 0 {
		out[CauseReports] = uint32(w)
	}
	if m.HAProxy == nil || !m.HAProxy.Running() {
		return out
	}
	key, ok := TableKey(TargetOf(addr))
	if !ok {
		return out
	}
	_, entries, _, err := m.HAProxy.TableShow(TableName, key, nil, 1)
	if err != nil || len(entries) == 0 {
		return out
	}
	for _, d := range entries[0].Data {
		v, err := strconv.ParseUint(d.Value, 10, 32)
		if err != nil || v == 0 {
			continue
		}
		name, _, _ := strings.Cut(d.Name, "(")
		switch name {
		case "conn_rate":
			out[CauseConnections] = uint32(v)
		case "http_err_rate":
			out[CauseErrors] = uint32(v)
		case "gpc0_rate":
			out[CauseProbes] = uint32(v)
		case "gpc1_rate":
			out[CauseAuth] = uint32(v)
		}
	}
	return out
}

// scoresReadable reports whether HAProxy version lets the node read the
// scores it keeps (the stats socket filters an array's element from 3.2).
func scoresReadable(version string) bool {
	major, rest, _ := strings.Cut(version, ".")
	// "3.4.11", and a development version's "3.2-dev7".
	minor := rest
	if i := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		minor = rest[:i]
	}
	ma, err1 := strconv.Atoi(major)
	mi, err2 := strconv.Atoi(minor)
	if err1 != nil || err2 != nil {
		return false
	}
	return ma > 3 || ma == 3 && mi >= 2
}

// sections are the keywords that begin a section of haproxy.cfg.
var sections = []string{"global", "defaults", "frontend", "backend", "listen", "peers", "userlist", "resolvers", "mailers", "cache", "program", "ring", "http-errors", "crt-store", "fcgi-app", "log-forward", "traces", "acme", "log-profile", "aggregate-applet", "dynamic-update"}

// Frontends reads a haproxy.cfg: the frontends and listeners that track
// their clients in the module's table, and those that don't.
func Frontends(cfg string) (protected, unprotected []string) {
	name, tracks := "", false
	flush := func() {
		if name == "" {
			return
		}
		if tracks {
			protected = append(protected, name)
		} else {
			unprotected = append(unprotected, name)
		}
		name, tracks = "", false
	}
	for _, line := range strings.Split(cfg, "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if slices.Contains(sections, f[0]) {
			flush()
			if (f[0] == "frontend" || f[0] == "listen") && len(f) > 1 {
				name = f[1]
			}
			continue
		}
		if name != "" && slices.Contains(f, TableName) && slices.ContainsFunc(f, func(w string) bool { return strings.HasPrefix(w, "track-sc") }) {
			tracks = true
		}
	}
	flush()
	return protected, unprotected
}
