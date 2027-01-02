package security

import (
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParsePolicy(t *testing.T) {
	p, errs := Parse([]byte(`{
		"allow": ["203.0.114.0/24", "203.0.114.0/24", "::ffff:198.41.0.4", "2001:DB8::1/64"],
		"lists": [
			{"name": "drop", "url": "https://lists.example.org/drop.json", "cause": "reputation"},
			{"name": "ours", "url": "http://shield.example.net/c/1.tsv", "format": "tsv", "action": "observe", "refresh": "10m",
			 "header": {"name": "Authorization", "value": "Bearer abc"}}
		],
		"detection": {"probes": {"over": 30}, "auth": {"off": true}, "ban": ["5m", "1h", "7d"]}
	}`))
	if len(errs) > 0 {
		t.Fatalf("a valid policy: %v", errs)
	}
	if p.Mode != ModeObserve {
		t.Errorf("a policy that names no mode: %q, want observe - a new policy never refuses by surprise", p.Mode)
	}
	if want := []string{"198.41.0.4", "2001:db8::/64", "203.0.114.0/24"}; !slices.Equal(p.Allow, want) {
		t.Errorf("allow = %v, want %v", p.Allow, want)
	}
	if l := p.Lists[1]; l.Field != "1" || l.ActionOr() != ActionObserve || l.RefreshOr() != 10*time.Minute || !l.On() {
		t.Errorf("list ours = %+v", l)
	}
	th := p.Detection.Thresholds()
	if th.Probes != 30 || th.Auth != 0 || th.Connections != DefaultConnections || th.Reports != DefaultReports {
		t.Errorf("thresholds = %+v", th)
	}
	if got := p.Detection.Ladder(); !slices.Equal(got, []time.Duration{5 * time.Minute, time.Hour, 7 * 24 * time.Hour}) {
		t.Errorf("ladder = %v", got)
	}
	if (*Detection)(nil).Thresholds() != (Thresholds{}) {
		t.Error("a policy without a detection section detects")
	}

	// What an operator gets back never shows a source's credential, and
	// applying it back keeps the one that is saved.
	red := string(p.Redacted().Canonical())
	if strings.Contains(red, "Bearer abc") || !strings.Contains(red, Secret) {
		t.Errorf("the redacted policy: %s", red)
	}
	again, errs := Parse([]byte(red))
	if len(errs) > 0 {
		t.Fatalf("the redacted policy applied back: %v", errs)
	}
	if errs := again.KeepSecrets(p); len(errs) > 0 || again.Lists[1].Header.Value != "Bearer abc" {
		t.Errorf("KeepSecrets: %v, header %+v", errs, again.Lists[1].Header)
	}
	if errs := again.Redacted().KeepSecrets(nil); len(errs) != 1 {
		t.Errorf("a mask with nothing saved behind it: %v", errs)
	}
	if p.Lists[1].Source() != "http://shield.example.net/c/1.tsv" {
		t.Errorf("Source = %q", p.Lists[1].Source())
	}

	for doc, want := range map[string]string{
		`{"mode": "blok"}`:              "mode",
		`{"mode": "block", "alow": []}`: "alow",
		`{"allow": ["example.org"]}`:    "isn't an address",
		`{"lists": [{"name": "Bad_Name", "url": "https://x.example/l"}]}`:                                       "name",
		`{"lists": [{"name": "a", "url": "ftp://x.example/l"}]}`:                                                "https or http",
		`{"lists": [{"name": "a", "url": "https://u:p@x.example/l"}]}`:                                          "credential",
		`{"lists": [{"name": "a", "url": "https://x.example/l", "refresh": "10s"}]}`:                            "at least",
		`{"lists": [{"name": "a", "url": "https://x.example/1"}, {"name": "a", "url": "https://x.example/2"}]}`: "twice",
		`{"lists": [{"name": "a", "url": "https://x.example/l", "header": {"name": "X", "value": "a\nb"}}]}`:    "one line",
		`{"detection": {"ban": ["1h", "10m"]}}`:                                                                 "shorter",
		`{"detection": {"rules": {"paths": {"wp-login.php": 5}}}}`:                                              "begins with /",
		`{"detection": {"rules": {"agents": {"SQLmap": 5}}}}`:                                                   "lowercase",
		`{"detection": {"rules": {"ai_bots": "maybe"}}}`:                                                        "ai_bots",
		`{"table": {"size": 10}}`:                                                                               "1000 at least",
		`{"mode": "block"} {"mode": "off"}`:                                                                     "follows",
	} {
		if _, errs := Parse([]byte(doc)); len(errs) == 0 || !strings.Contains(strings.Join(errs, "; "), want) {
			t.Errorf("%s: %v, want a complaint about %q", doc, errs, want)
		}
	}
	// A saved policy with a key this release doesn't know still loads.
	if _, err := Load([]byte(`{"mode": "block", "tomorrow": {"x": 1}}`)); err != nil {
		t.Errorf("a saved policy with a newer release's key: %v", err)
	}
}

func TestTargets(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.114.7": "203.0.114.7", "203.0.114.77/24": "203.0.114.0/24", "::ffff:203.0.114.7": "203.0.114.7",
		"2001:db8:1:2:3:4:5:6/64": "2001:db8:1:2::/64", "2001:db8::1": "2001:db8::1", "::ffff:10.0.0.0/104": "10.0.0.0/8",
	} {
		p, err := ParseTarget(in)
		if err != nil || TargetString(p) != want {
			t.Errorf("ParseTarget(%q) = %v %v, want %s", in, p, err, want)
		}
	}
	for _, in := range []string{"", "example.org", "203.0.114.7/33", "fe80::1%eth0", "1.2.3"} {
		if _, err := ParseTarget(in); err == nil {
			t.Errorf("ParseTarget(%q) accepted", in)
		}
	}
	for in, want := range map[string]bool{"203.0.114.7": true, "203.0.0.0/16": true, "203.0.0.0/12": false, "127.0.0.1": false, "0.0.0.0/0": false, "fe80::1": false, "2001:db8::/32": true, "2001::/20": false} {
		if got := Blockable(netip.MustParsePrefix(prefixOf(in)), false) == ""; got != want {
			t.Errorf("Blockable(%s) = %v, want %v", in, got, want)
		}
	}
	if Blockable(netip.MustParsePrefix("203.0.0.0/12"), true) != "" || Blockable(netip.MustParsePrefix("200.0.0.0/6"), true) == "" {
		t.Error("force admits a /12 and never a /6")
	}
	if d, err := ParseDuration("7d"); err != nil || d != 7*24*time.Hour {
		t.Errorf("ParseDuration(7d) = %v %v", d, err)
	}
	if TargetOf(netip.MustParseAddr("2001:db8:1:2:3:4:5:6")).String() != "2001:db8:1:2::/64" || TargetOf(netip.MustParseAddr("::ffff:203.0.114.7")).String() != "203.0.114.7/32" {
		t.Error("a decision names an IPv4 address or an IPv6 /64")
	}
}

func prefixOf(s string) string {
	if strings.Contains(s, "/") {
		return s
	}
	if strings.Contains(s, ":") {
		return s + "/128"
	}
	return s + "/32"
}

func TestRulesetDocument(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	r := Ruleset{
		Mode:  ModeBlock,
		Ports: []int{9506, 9505},
		Allow: []netip.Prefix{netip.MustParsePrefix("203.0.114.0/24"), netip.MustParsePrefix("::1/128")},
		Now:   now,
		Decisions: []Decision{
			{Target: netip.MustParsePrefix("198.41.0.4/32"), Action: ActionBlock, Until: now.Add(time.Hour)},
			{Target: netip.MustParsePrefix("198.41.0.9/32"), Action: ActionBlock},
			{Target: netip.MustParsePrefix("2001:db8:1::/64"), Action: ActionBlock, Until: now.Add(time.Hour)},
			{Target: netip.MustParsePrefix("198.51.0.0/16"), Action: ActionBlock},
			{Target: netip.MustParsePrefix("192.0.9.9/32"), Action: ActionAllow},
			{Target: netip.MustParsePrefix("192.0.8.8/32"), Action: ActionObserve},
		},
		Lists: []ListSet{
			{Name: "spamhaus-drop", Action: ActionBlock, V4: []netip.Prefix{netip.MustParsePrefix("203.0.115.0/24"), netip.MustParsePrefix("203.0.116.7/32")}},
			{Name: "watch", Action: ActionObserve},
			{Name: "friends", Action: ActionAllow, V4: []netip.Prefix{netip.MustParsePrefix("192.0.7.0/24")}},
		},
	}
	doc := r.Document()
	for _, want := range []string{
		"destroy table inet janus_security\ntable inet janus_security {",
		"type filter hook prerouting priority -310; policy accept;",
		"tcp flags & (fin | syn | rst | ack) != syn accept",
		"tcp dport { 9505, 9506 } accept",
		"198.41.0.4 timeout 3600s", "198.41.0.9",
		"set blocknet4 {\n\t\ttype ipv4_addr; flags interval; auto-merge;\n\t\telements = {\n\t\t\t198.51.0.0/16\n",
		"set blocknet6 {\n\t\ttype ipv6_addr; flags interval; auto-merge;\n\t\telements = {\n\t\t\t2001:db8:1::/64\n",
		"192.0.7.0/24, 192.0.9.9, 203.0.114.0/24",
		"ip saddr @l_spamhaus_drop_h4 jump l_spamhaus_drop\n\t\tip saddr @l_spamhaus_drop_4 jump l_spamhaus_drop",
		"ip6 saddr @l_spamhaus_drop_h6 jump l_spamhaus_drop\n\t\tip6 saddr @l_spamhaus_drop_6 jump l_spamhaus_drop",
		// A list's single addresses in a plain set, its prefixes apart.
		"set l_spamhaus_drop_h4 {\n\t\ttype ipv4_addr;\n\t\telements = {\n\t\t\t203.0.116.7\n",
		"set l_spamhaus_drop_4 {\n\t\ttype ipv4_addr; flags interval; auto-merge;\n\t\telements = {\n\t\t\t203.0.115.0/24\n",
		"set l_spamhaus_drop_h6 {\n\t\ttype ipv6_addr;\n\t}",
		"log prefix \"janus-security list spamhaus-drop \" level debug\n\t\tcounter name l_spamhaus_drop drop",
		// A list that only observes counts and goes on, in block mode too.
		"log prefix \"janus-security list watch \" level debug\n\t\tcounter name l_watch\n\t\tcounter name observed return",
		"counter name decisions drop",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %q:\n%s", want, doc)
		}
	}
	for _, not := range []string{"192.0.8.8", "l_friends", "elements = {\n\t\t}"} {
		if strings.Contains(doc, not) {
			t.Errorf("the document has %q:\n%s", not, doc)
		}
	}
	// Observing: the same rules, and none that drops.
	r.Mode = ModeObserve
	if doc := r.Document(); strings.Contains(doc, " drop") || !strings.Contains(doc, "counter name decisions\n\t\tcounter name observed return") {
		t.Errorf("observe mode drops, or doesn't count:\n%s", doc)
	}
	// Off: the table goes, and nothing else is said.
	r.Mode = ModeOff
	if doc := r.Document(); doc != "destroy table inet janus_security\n" {
		t.Errorf("off: %q", doc)
	}
}

func TestSmallDocuments(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	doc := HostsDocument(
		[]Decision{{Target: netip.MustParsePrefix("198.41.0.4/32"), Until: now.Add(90 * time.Second)}, {Target: netip.MustParsePrefix("2001:db8::7/128")}},
		[]netip.Prefix{netip.MustParsePrefix("198.41.0.5/32")}, now)
	want := "add element inet janus_security block4 { 198.41.0.4 timeout 90s }\n" +
		"add element inet janus_security block6 { 2001:db8::7 }\n" +
		"destroy element inet janus_security block4 { 198.41.0.5 }\n"
	if doc != want {
		t.Errorf("HostsDocument =\n%s\nwant\n%s", doc, want)
	}
	if HostsDocument(nil, nil, now) != "" {
		t.Error("nothing to do is a document")
	}
	doc = ListDocument(ListSet{Name: "a-b", V4: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("198.41.0.4/32")}})
	want = "flush set inet janus_security l_a_b_h4\nadd element inet janus_security l_a_b_h4 {\n198.41.0.4\n}\n" +
		"flush set inet janus_security l_a_b_4\nadd element inet janus_security l_a_b_4 {\n198.51.100.0/24\n}\n" +
		"flush set inet janus_security l_a_b_h6\nflush set inet janus_security l_a_b_6\n"
	if doc != want {
		t.Errorf("ListDocument =\n%s\nwant\n%s", doc, want)
	}
}

func TestParseCountersAndHits(t *testing.T) {
	// nft 1.1.3's answer, captured from the build machine.
	doc := `{"nftables": [{"metainfo": {"version": "1.1.3", "release_name": "Commodore Bullmoose #4", "json_schema_version": 1}},
	 {"table": {"family": "inet", "name": "janus_security", "handle": 1}},
	 {"counter": {"family": "inet", "name": "decisions", "table": "janus_security", "handle": 4, "packets": 12, "bytes": 720}},
	 {"counter": {"family": "inet", "name": "observed", "table": "janus_security", "handle": 5, "packets": 3, "bytes": 180}},
	 {"counter": {"family": "inet", "name": "l_spamhaus_drop", "table": "janus_security", "handle": 6, "packets": 40, "bytes": 2400}},
	 {"set": {"family": "inet", "name": "block4", "table": "janus_security", "type": "ipv4_addr", "handle": 9, "flags": ["timeout"],
	   "elem": [{"elem": {"val": "198.41.0.4", "timeout": 60, "expires": 59, "counter": {"packets": 7, "bytes": 420}}},
	            {"elem": {"val": "198.41.0.9", "counter": {"packets": 0, "bytes": 0}}}], "stmt": [{"counter": null}]}},
	 {"set": {"family": "inet", "name": "allow4", "table": "janus_security", "type": "ipv4_addr", "handle": 7, "flags": ["interval"],
	   "elem": [{"prefix": {"addr": "10.0.0.0", "len": 8}}]}}]}`
	c, err := ParseCounters([]byte(doc), []string{"spamhaus-drop", "other"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Decisions != 12 || c.Observed != 3 || c.Lists["spamhaus-drop"] != 40 || c.Hosts[netip.MustParseAddr("198.41.0.4")] != 7 || len(c.Hosts) != 1 {
		t.Errorf("counters = %+v", c)
	}
	if c, err := ParseCounters(nil, nil, nil); err != nil || c.Decisions != 0 {
		t.Errorf("no table: %+v %v", c, err)
	}

	h, ok := ParseHit("janus-security list spamhaus-drop IN=eth0 OUT= MAC=52:54:00:aa:00:01:52:55:0a:00:02:02:08:00 SRC=198.51.100.7 DST=10.0.2.15 LEN=60 TOS=0x00 PREC=0x00 TTL=64 ID=4242 DF PROTO=TCP SPT=40312 DPT=443 WINDOW=64240 RES=0x00 SYN URGP=0 ")
	if !ok || h.By != "spamhaus-drop" || h.Addr != netip.MustParseAddr("198.51.100.7") || h.Port != 443 {
		t.Errorf("a list's hit = %+v %v", h, ok)
	}
	h, ok = ParseHit("janus-security decision IN=eth0 OUT= MAC= SRC=2001:0db8:0000:0000:0000:0000:0000:0007 DST=2001:0db8:0000:0000:0000:0000:0000:0001 LEN=80 TC=0 HOPLIMIT=64 FLOWLBL=0 PROTO=TCP SPT=40312 DPT=8080 WINDOW=64800 RES=0x00 SYN URGP=0 ")
	if !ok || h.By != "decision" || h.Addr != netip.MustParseAddr("2001:db8::7") || h.Port != 8080 {
		t.Errorf("a decision's hit = %+v %v", h, ok)
	}
	for _, msg := range []string{"audit: type=1400", "janus-security something else", "janus-security decision IN=eth0 SRC=nonsense"} {
		if _, ok := ParseHit(msg); ok {
			t.Errorf("%q read as a hit", msg)
		}
	}
}

func TestStore(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "sub", "decisions.json")
	s, err := OpenStore(path, now)
	if err != nil {
		t.Fatal(err)
	}
	host := netip.MustParsePrefix("198.41.0.4/32")
	s.Put(Decision{Target: host, Action: ActionBlock, Cause: "manual", Origin: OriginOperator, Since: now, Until: now.Add(time.Hour)})
	s.Put(Decision{Target: netip.MustParsePrefix("198.41.0.0/24"), Action: ActionBlock, Cause: "manual", Since: now.Add(time.Second)})
	s.Put(Decision{Target: netip.MustParsePrefix("2001:db8::/64"), Action: ActionAllow, Cause: "manual", Since: now, Until: now.Add(time.Minute)})
	if got := s.Covering(netip.MustParseAddr("::ffff:198.41.0.4")); len(got) != 2 || got[0].Key != "198.41.0.4" || got[1].Key != "198.41.0.0/24" {
		t.Errorf("Covering = %+v", got)
	}
	if s.Strike(host, now, time.Hour) != 1 || s.Strike(host, now.Add(time.Minute), time.Hour) != 2 || s.Strike(host, now.Add(3*time.Hour), time.Hour) != 1 {
		t.Error("strikes count within the time they are remembered, and start again after it")
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the saved file: %v %v", fi, err)
	}
	// A reboot later: what has ended meanwhile isn't loaded.
	later := now.Add(10 * time.Minute)
	s2, err := OpenStore(path, later)
	if err != nil || s2.Len() != 2 || s2.Strikes(host) != 1 {
		t.Fatalf("reloaded: %d decisions, %d strikes, %v", s2.Len(), s2.Strikes(host), err)
	}
	if gone := s2.Expire(now.Add(2 * time.Hour)); len(gone) != 1 || gone[0].Key != "198.41.0.4" || s2.Len() != 1 {
		t.Errorf("Expire = %+v, %d left", gone, s2.Len())
	}
	if !s2.Delete(netip.MustParsePrefix("198.41.0.0/24")) || s2.Delete(netip.MustParsePrefix("198.41.0.0/24")) {
		t.Error("Delete")
	}
	// A file that isn't one starts an empty store and says so.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s3, err := OpenStore(path, now); err == nil || s3.Len() != 0 {
		t.Errorf("a broken file: %v, %d decisions", err, s3.Len())
	}
}

func TestHAProxyParts(t *testing.T) {
	cfg := TableConfig(50000, time.Hour, true)
	if !strings.Contains(cfg, "backend janus_security\n    stick-table type ipv6 size 50000 expire 3600s peers janus store gpt0,gpc(4),gpc_rate(4,1m),conn_cur,conn_rate(10s),http_req_rate(10s),http_err_rate(10s)\n") ||
		!strings.Contains(cfg, "backend janus_security_fp\n    stick-table type string len 32 size 20000 expire 3600s store gpt0,gpc(1),gpc_rate(1,1m)\n") {
		t.Errorf("TableConfig:\n%s", cfg)
	}
	if strings.Contains(TableConfig(1000, time.Minute, false), "peers") {
		t.Error("a table without janusd's peers section names it")
	}
	for target, want := range map[string]string{"203.0.114.7/32": "::ffff:203.0.114.7", "2001:db8:1:2::/64": "2001:db8:1:2::", "203.0.114.0/24": "", "2001:db8::7/128": ""} {
		key, ok := TableKey(netip.MustParsePrefix(target))
		if key != want || ok != (want != "") {
			t.Errorf("TableKey(%s) = %q %v, want %q", target, key, ok, want)
		}
		if ok {
			if back, ok := KeyTarget(key); !ok || back.String() != target {
				t.Errorf("KeyTarget(%s) = %v", key, back)
			}
		}
	}
	protected, unprotected := Frontends(`
global
    chroot /var/empty
defaults web
    mode http
frontend fe_web from web
    bind :443 ssl crt-list /etc/haproxy/files/crt.lst
    tcp-request connection track-sc2 src,ipmask(32,64) table janus_security
    tcp-request connection reject if { sc2_get_gpt0 eq 1 }
frontend fe_plain
    bind :80
    # tcp-request connection track-sc2 src table janus_security
    http-request redirect scheme https
listen drive
    bind :6690
    tcp-request connection track-sc0 src,ipmask(32,64) table janus_security
    server nas 192.0.2.20:6690
backend st
    stick-table type ipv6 size 10k expire 10m store conn_cur
`)
	if !slices.Equal(protected, []string{"fe_web", "drive"}) || !slices.Equal(unprotected, []string{"fe_plain"}) {
		t.Errorf("Frontends = %v, %v", protected, unprotected)
	}
	for v, want := range map[string]bool{"3.4.11": true, "3.2.0": true, "3.0.35": false, "4.0.1": true, "": false, "3.2-dev7": true} {
		if scoresReadable(v) != want {
			t.Errorf("scoresReadable(%q) = %v", v, !want)
		}
	}
}

func TestRuleMaps(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(PathsMap, "# trap paths\n/.env 5\n/.git/ 5\n/wp-login.php 3\nbroken line here\n")
	write(AgentsMap, "sqlmap 10\nnikto 10\n")
	write(AIBotsMap, "gptbot 1\nclaudebot 1\n")
	off := false
	// By default: the image's rules, the AI crawlers in a map of their
	// own - the frontend's deny reads it.
	paths, agents, ai := RuleMaps(nil, dir)
	if !strings.Contains(paths, "/.env 5\n") || strings.Contains(paths, "broken") || !strings.Contains(agents, "sqlmap 10\n") || strings.Contains(agents, "gptbot") || !strings.Contains(ai, "claudebot 1\n") {
		t.Errorf("default maps:\n%s\n%s\n%s", paths, agents, ai)
	}
	// The policy's own on top: a weight replaced, a rule taken out, one
	// added; the crawlers scored like scanners.
	paths, agents, ai = RuleMaps(&Rules{AIBots: AIScore, Paths: map[string]int{"/wp-login.php": 0, "/.env": 9, "/Admin/": 4}, Agents: map[string]int{"mybot": 2}}, dir)
	if !strings.Contains(paths, "/.env 9\n") || strings.Contains(paths, "wp-login") || !strings.Contains(paths, "/admin/ 4\n") || !strings.Contains(agents, "gptbot 1\n") || !strings.Contains(agents, "mybot 2\n") || strings.Contains(ai, "gptbot") {
		t.Errorf("policy maps:\n%s\n%s\n%s", paths, agents, ai)
	}
	// Left alone, and without the image's rules.
	paths, agents, ai = RuleMaps(&Rules{Builtin: &off, AIBots: AIAllow, Paths: map[string]int{"/only": 1}}, dir)
	if strings.Contains(paths, ".env") || !strings.Contains(paths, "/only 1\n") || strings.Contains(agents, "sqlmap") || strings.Contains(agents+ai, "gptbot") {
		t.Errorf("no builtin, AI allowed:\n%s\n%s\n%s", paths, agents, ai)
	}
}

// The examples the docs show (examples/security): the policy is one the
// node accepts, and the configuration's frontends are the ones it finds
// protected.
func TestExamples(t *testing.T) {
	doc, err := os.ReadFile("../../examples/security/policy.json")
	if err != nil {
		t.Fatal(err)
	}
	p, errs := Parse(doc)
	if len(errs) > 0 {
		t.Fatalf("examples/security/policy.json: %v", errs)
	}
	if string(p.Canonical()) != string(doc) {
		t.Errorf("examples/security/policy.json isn't written as the node writes a policy:\n%s", p.Canonical())
	}
	if th := p.Detection.Thresholds(); th != (Thresholds{Connections: DefaultConnections, Errors: DefaultErrors, Probes: DefaultProbes, Auth: DefaultAuth, Reports: DefaultReports}) {
		t.Errorf("the example's thresholds aren't the defaults it says they are: %+v", th)
	}
	if !slices.Equal(p.Detection.Ladder(), DefaultBan) || p.Detection.ForgetAfter() != DefaultForget {
		t.Error("the example's ladder isn't the default it says it is")
	}
	cfg, err := os.ReadFile("../../examples/security/haproxy.cfg")
	if err != nil {
		t.Fatal(err)
	}
	// "shared" hands its clients to "sites" with their address in a PROXY
	// header: they are counted there, by session rules, and not twice.
	protected, unprotected := Frontends(string(cfg))
	if !slices.Equal(protected, []string{"web", "secure", "passthrough", "sites"}) || !slices.Equal(unprotected, []string{"shared"}) {
		t.Errorf("examples/security/haproxy.cfg: protected %v, unprotected %v", protected, unprotected)
	}
	if !strings.Contains(string(cfg), "tcp-request session track-sc2 src,ipmask(32,64) table "+TableName+"\n") ||
		!strings.Contains(string(cfg), "tcp-request session reject if { sc2_get_gpt0 eq 1 }\n") {
		t.Error("examples/security/haproxy.cfg: the frontend behind the PROXY protocol doesn't have the lines as session rules")
	}
	// The maps it reads are the ones the node writes.
	for _, name := range []string{PathsMap, AgentsMap, AIBotsMap} {
		if !strings.Contains(string(cfg), "/etc/haproxy/"+MapsDir+"/"+name) {
			t.Errorf("examples/security/haproxy.cfg doesn't read %s", name)
		}
	}
	// And the rules the image ships are lines the node reads.
	for _, name := range []string{PathsMap, AgentsMap, AIBotsMap} {
		got := map[string]int{}
		readMap(filepath.Join("../../extensions/security/rules", name), got)
		if len(got) < 10 {
			t.Errorf("extensions/security/rules/%s: %d rules read", name, len(got))
		}
		for k := range got {
			if msg := ruleKey(k, name == PathsMap); msg != "" {
				t.Errorf("extensions/security/rules/%s: %q: %s", name, k, msg)
			}
			if k != strings.ToLower(k) {
				t.Errorf("extensions/security/rules/%s: %q isn't lowercase", name, k)
			}
		}
	}
}

func TestCrawlerMaps(t *testing.T) {
	off := false
	lists := []List{
		{Name: "googlebot", URL: "https://x.example/g.json", Action: ActionAllow, Crawler: "googlebot"},
		{Name: "bing", URL: "https://x.example/b.json", Action: ActionAllow, Crawler: "bingbot"},
		{Name: "idle", URL: "https://x.example/i.json", Action: ActionAllow, Crawler: "idlebot", Enabled: &off},
		{Name: "friends", URL: "https://x.example/f.txt", Action: ActionAllow},
	}
	content := map[string]GuardPrefixes{
		"googlebot": {V4: []netip.Prefix{netip.MustParsePrefix("66.249.64.0/27")}, V6: []netip.Prefix{netip.MustParsePrefix("2001:4860:4801:10::/64")}},
		"idle":      {V4: []netip.Prefix{netip.MustParsePrefix("203.0.114.0/24")}},
		"friends":   {V4: []netip.Prefix{netip.MustParsePrefix("203.0.115.0/24")}},
	}
	names, ranges := crawlerMapsOf(lists, content)
	if !strings.Contains(names, "googlebot googlebot\n") || !strings.Contains(ranges, "66.249.64.0/27 googlebot\n") || !strings.Contains(ranges, "2001:4860:4801:10::/64 googlebot\n") {
		t.Errorf("the maps:\n%s\n%s", names, ranges)
	}
	// Bing's ranges aren't fetched yet: nobody is a fake Bingbot before
	// they are. A list that is off, or that names no crawler, is none.
	for _, not := range []string{"bingbot", "idlebot", "203.0.114", "203.0.115"} {
		if strings.Contains(names+ranges, not) {
			t.Errorf("the maps hold %q:\n%s\n%s", not, names, ranges)
		}
	}
	for doc, want := range map[string]string{
		`{"lists": [{"name": "g", "url": "https://x.example/g", "crawler": "googlebot"}]}`:                     "action allow",
		`{"lists": [{"name": "g", "url": "https://x.example/g", "action": "allow", "crawler": "Google Bot"}]}`: "lowercase",
	} {
		if _, errs := Parse([]byte(doc)); len(errs) == 0 || !strings.Contains(strings.Join(errs, "; "), want) {
			t.Errorf("%s: %v, want a complaint about %q", doc, errs, want)
		}
	}
}
