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
}

func tableOf(p *Policy) tablePolicy {
	t := tablePolicy{size: p.TableSize(), expire: p.TableExpire()}
	if p != nil && p.Detection != nil {
		t.rules = p.Detection.Rules
	}
	return t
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
		v := tableOf(nil)
		t = &v
	}
	peers := m.Peers != nil && m.Peers()
	file := filepath.Join(m.HAProxyDir, ConfigFile)
	if err := writeIfChanged(file, []byte(TableConfig(t.size, t.expire, peers))); err != nil {
		log.Printf("security: %v - HAProxy runs without the security table", err)
		return ""
	}
	paths, agents, ai := RuleMaps(t.rules, RulesDir)
	dir := filepath.Join(m.HAProxyDir, MapsDir)
	for name, content := range map[string]string{PathsMap: paths, AgentsMap: agents, AIBotsMap: ai} {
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
// policy replaces the image's, a weight of 0 takes it out.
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
// what it loaded differs: the table's size, a rule.
func (m *Manager) syncHAProxyFiles(before, after *Policy) {
	was, is := tableOf(before), tableOf(after)
	m.tablePolicy.Store(&is)
	if m.HAProxyDir == "" || m.ReloadHAProxy == nil {
		return
	}
	p0, a0, ai0 := RuleMaps(was.rules, RulesDir)
	p1, a1, ai1 := RuleMaps(is.rules, RulesDir)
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
		verdict = verdictJudged
		if d.Action == ActionBlock && m.active.ModeOr() == ModeBlock {
			verdict = verdictBlocked
		}
	}
	err := m.HAProxy.TableSet(TableName, key, []haproxy.TableValue{{Data: "gpt0", Value: verdict}})
	if err != nil && !errors.Is(err, haproxy.ErrNotFound) {
		log.Printf("security: HAProxy's table: %s: %v", d.Key, err)
	}
}

// syncTable writes every decision's verdict again when HAProxy's table
// may have lost them: a new process that learnt nothing from the one
// before it.
func (m *Manager) syncTable() {
	if m.HAProxy == nil || !m.HAProxy.Running() {
		return
	}
	head, marked, _, err := m.HAProxy.TableShow(TableName, "", []haproxy.TableFilter{{Data: "gpt0", Op: "gt", Value: 0}}, 1_000_000)
	if err != nil {
		return
	}
	_ = head
	have := map[string]bool{}
	for _, e := range marked {
		have[e.Key] = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil || !m.loaded {
		return
	}
	want := map[string]Decision{}
	for _, d := range m.store.List() {
		if d.Action == ActionAllow {
			continue
		}
		if key, ok := TableKey(d.Target); ok {
			want[key] = d
		}
	}
	for key, d := range want {
		if !have[key] {
			m.mark(d, true)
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
