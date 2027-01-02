package security

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCountriesCheck(t *testing.T) {
	rule := func(r string) string { return `{"countries": {"rules": [` + r + `]}}` }
	for doc, want := range map[string]string{
		rule(`{"name": "a", "scope": "node", "refuse": ["FR", "be", "fr"]}`):                                                           "",
		rule(`{"name": "a", "scope": "node", "only": ["fr"], "ports": [6690], "action": "block"}`):                                     "",
		rule(`{"name": "a", "scope": "node", "only": ["fr"], "every_port": true}`):                                                     "",
		rule(`{"name": "a", "scope": "node", "only": ["fr"]}`):                                                                         "say every_port",
		rule(`{"name": "a", "scope": "node", "only": ["fr"], "ports": [1], "every_port": true}`):                                       "one of them",
		rule(`{"name": "a", "scope": "frontend", "only": ["fr"], "ports": [443]}`):                                                     "for the scope node",
		rule(`{"name": "a", "scope": "frontend"}`):                                                                                     "one of refuse and only",
		rule(`{"name": "a", "scope": "frontend", "only": ["fr"], "refuse": ["be"]}`):                                                   "one of refuse and only",
		rule(`{"name": "a", "only": ["fr"]}`):                                                                                          `scope ""`,
		rule(`{"name": "A b", "scope": "node", "refuse": ["fr"]}`):                                                                     "its name",
		rule(`{"name": "a", "scope": "node", "refuse": ["france"]}`):                                                                   "two letters",
		rule(`{"name": "a", "scope": "node", "refuse": ["zz"]}`):                                                                       "isn't one",
		rule(`{"name": "a", "scope": "node", "refuse": ["fr"], "action": "drop"}`):                                                     "observe or block",
		rule(`{"name": "a", "scope": "node", "refuse": ["fr"]}, {"name": "a", "scope": "node", "refuse": ["be"]}`):                     "named twice",
		rule(`{"name": "a", "scope": "node", "refuse": ["fr"]}, {"name": "b", "scope": "frontend", "only": ["be", "fr"]}`):             `rule "b" lets fr in, and rule "a" refuses it`,
		rule(`{"name": "a", "scope": "node", "refuse": ["fr"], "ports": [25]}, {"name": "b", "scope": "frontend", "only": ["fr"]}`):    "",
		rule(`{"name": "a", "scope": "node", "only": ["be"], "every_port": true}, {"name": "b", "scope": "frontend", "only": ["fr"]}`): "lets only others in",
		`{"countries": {"source": "https://x.example/{country}", "rules": [{"name": "a", "scope": "node", "refuse": ["fr"]}]}}`:        "{family}",
		`{"countries": {"via": "proxy", "rules": [{"name": "a", "scope": "node", "refuse": ["fr"]}]}}`:                                 "names no proxy",
		`{"countries": {"refresh": "1s", "rules": [{"name": "a", "scope": "node", "refuse": ["fr"]}]}}`:                                "at least",
		`{"lists": [{"name": "country.fr.4", "url": "https://x.example/l"}]}`:                                                          "its name",
	} {
		_, errs := Parse([]byte(doc))
		got := strings.Join(errs, "; ")
		if want == "" && got != "" || want != "" && !strings.Contains(got, want) {
			t.Errorf("%s\n  = %q, want %q", doc, got, want)
		}
	}
	p, _ := Parse([]byte(rule(`{"name": "a", "scope": "node", "refuse": ["FR", "be", "fr"]}`)))
	var names []string
	for _, l := range p.AllLists() {
		names = append(names, l.Name)
	}
	if want := []string{"country.be.4", "country.be.6", "country.fr.4", "country.fr.6"}; !reflect.DeepEqual(names, want) {
		t.Errorf("lists = %v, want %v", names, want)
	}
	if u := p.AllLists()[3].URL; !strings.HasSuffix(u, "/country/fr/fr-ipv6.txt") {
		t.Errorf("the source of fr in IPv6: %s", u)
	}
}

// The examples the docs show.
func TestCountryExamples(t *testing.T) {
	doc, err := os.ReadFile("../../examples/security/policy-countries.json")
	if err != nil {
		t.Fatal(err)
	}
	p, errs := Parse(doc)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if string(p.Canonical()) != string(doc) {
		t.Errorf("policy-countries.json isn't written as the node writes a policy:\n%s", p.Canonical())
	}
	cfg, err := os.ReadFile("../../examples/security/haproxy-countries.cfg")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := CountryFrontends(string(cfg)), map[string][]string{"files": {"web", "passthrough"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("frontends = %v, want %v", got, want)
	}
	if !strings.Contains(string(cfg), countryVar("files")) || !strings.Contains(string(cfg), MapsDir+"/"+CountryRulesMap) {
		t.Error("haproxy-countries.cfg doesn't count, or doesn't ask the rules")
	}
}

func prefixes(s ...string) (out []netip.Prefix) {
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

func TestCountryMaps(t *testing.T) {
	p, errs := Parse([]byte(`{"mode": "block", "countries": {"rules": [
	  {"name": "shop", "scope": "frontend", "only": ["fr"], "action": "block"},
	  {"name": "blog", "scope": "frontend", "refuse": ["be"], "action": "observe"},
	  {"name": "node", "scope": "node", "refuse": ["aq"]}]}}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	data := map[string]*CountryData{
		"country.fr.4": {V4: prefixes("2.0.0.0/8", "90.40.0.0/16")},
		"country.be.4": {V4: prefixes("5.0.0.0/16")}, "country.be.6": {V6: prefixes("2a02:a000::/24")},
		"country.aq.4": {V4: prefixes("9.0.0.0/16")},
	}
	m := countryMapsOf(p, data, judgingOf(p, data, nil), prefixes("90.0.0.0/8", "5.0.1.7/32"), true)
	for _, want := range []string{"\n2.0.0.0/8 fr\n", "\n5.0.0.0/16 be\n", "\n5.0.1.7/32 zz\n", "\n90.0.0.0/8 zz\n", "\n10.0.0.0/8 zz\n", "\n2a02:a000::/24 be\n", "\n0.0.0.0/1 -4\n", "\n2000::/3 -6\n"} {
		if !strings.Contains(m.countries, want) {
			t.Errorf("countries.map lacks %q", want)
		}
	}
	for _, no := range []string{"90.40.0.0/16", "aq"} {
		if strings.Contains(m.countries, no) {
			t.Errorf("countries.map has %s: inside an allowed prefix, or of a rule of the node", no)
		}
	}
	// France has no IPv6 prefix yet: nobody is refused for one.
	want := mapHeader + "shop:fr pass\nshop: refuse\nshop:zz pass\nshop:-4 refuse\nshop:-6 pass\nblog:be observe\n"
	if m.rules != want {
		t.Errorf("country-rules.map =\n%swant\n%s", m.rules, want)
	}
	if m := countryMapsOf(p, data, judgingOf(p, data, nil), nil, false); strings.Contains(m.rules, "refuse") {
		t.Errorf("a module that only observes refuses:\n%s", m.rules)
	}
	p.Mode = ModeOff
	if m := countryMapsOf(p, data, judgingOf(p, data, nil), nil, false); m.rules != mapHeader || m.countries != mapHeader {
		t.Error("a module that is off has maps")
	}
}

// fakeGuard serves lists as the daemon does.
func fakeGuard(t *testing.T, content map[string]GuardPrefixes) *Guard {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "g.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		st := GuardStatus{}
		for name, c := range content {
			st.Lists = append(st.Lists, GuardList{Name: name, Content: c.Content, Entries: len(c.V4) + len(c.V6), FetchedAt: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)})
		}
		write(w, st)
	})
	mux.HandleFunc("GET /v1/lists/{name}", func(w http.ResponseWriter, r *http.Request) { write(w, content[r.PathValue("name")]) })
	mux.HandleFunc("GET /v1/contains", func(w http.ResponseWriter, _ *http.Request) { write(w, GuardContains{}) })
	mux.HandleFunc("POST /v1/reload", func(w http.ResponseWriter, _ *http.Request) { write(w, struct{}{}) })
	srv := httptest.NewUnstartedServer(mux)
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return NewGuard(sock)
}

func TestManagerCountries(t *testing.T) {
	tm := newModule(t, `{"mode": "block", "countries": {"rules": [
	  {"name": "everywhere", "scope": "node", "refuse": ["aq"], "action": "block"},
	  {"name": "nas", "scope": "node", "only": ["fr"], "ports": [6690], "action": "block"},
	  {"name": "shop", "scope": "frontend", "only": ["fr"], "action": "block"}]}}`)
	cfg := "frontend web\n  http-request set-var-fmt(txn.c) \"shop:%[src,map_ip(/etc/haproxy/janus-security/countries.map,--)]\"\n"
	tm.HAProxyDir, tm.HAProxyConfig = t.TempDir(), func() string { return cfg }
	// Nothing known of France: a rule that lets only it in judges nobody.
	if doc := tm.last(); strings.Contains(doc, "@c_nas_4 jump") || !strings.Contains(doc, "ip saddr @c_everywhere_4 jump c_everywhere") {
		t.Fatalf("the rules before any address came:\n%s", doc)
	}
	content := map[string]GuardPrefixes{
		"country.fr.4": {Content: "f4", V4: prefixes("2.0.0.0/8")}, "country.fr.6": {Content: "f6", V6: prefixes("2a01::/20")},
		"country.aq.4": {Content: "a4", V4: prefixes("9.0.0.0/16")},
	}
	tm.Guard = fakeGuard(t, content)
	tm.syncLists()
	doc := tm.last()
	for _, want := range []string{"flush chain inet janus_security countries\n", "add element inet janus_security c_nas_4 {\n2.0.0.0/8\n}",
		"add rule inet janus_security countries tcp dport { 6690 } ip saddr != @c_nas_4 jump c_nas\n", "countries tcp dport { 6690 } ip6 saddr != @c_nas_6 jump c_nas\n"} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %q:\n%s", want, doc)
		}
	}
	tm.pushCountryMaps()
	if got := strings.Join(tm.hap.maps[CountryRulesMap], "\n"); !strings.Contains(got, "shop:-4 refuse") {
		t.Errorf("HAProxy's rules: %s", got)
	}
	n := len(tm.docs)
	tm.syncLists()
	if len(tm.docs) != n {
		t.Error("the same addresses were loaded twice")
	}
	// Refused by the kernel: said, and tried again.
	content["country.fr.4"] = GuardPrefixes{Content: "f4b", V4: prefixes("2.0.0.0/8", "3.0.0.0/8")}
	tm.fail = errors.New("no memory")
	tm.syncLists()
	if e := tm.Status().Error; !strings.Contains(e, "the country rules: no memory") {
		t.Errorf("refused rules: %q", e)
	}
	tm.fail = nil
	tm.syncLists()
	if !strings.Contains(tm.last(), "3.0.0.0/8") || tm.Status().Error != "" {
		t.Errorf("not tried again: %q", tm.Status().Error)
	}

	for addr, want := range map[string][2]string{
		"9.0.0.7":      {ActionBlock, "country rule everywhere: in aq"},
		"2.1.1.1":      {"", "nothing is held against it"},
		"8.8.8.8":      {ActionBlock, "country rule nas: not in fr, on ports 6690"},
		"192.168.1.20": {"", "nothing is held against it"},
	} {
		e, err := tm.Explain(netip.MustParseAddr(addr))
		if err != nil || e.Verdict != want[0] || !strings.Contains(e.Reason, want[1]) {
			t.Errorf("Explain(%s) = %q %q %v, want %v", addr, e.Verdict, e.Reason, err, want)
		}
	}

	// What HAProxy counted, across a reload.
	count := func(pid int, v int64) {
		tm.hap.mu.Lock()
		tm.hap.vars = map[string]int64{countryVar("shop"): v}
		tm.hap.mu.Unlock()
		tm.countCountries(pid)
	}
	count(1, 50) // from before janusd
	count(1, 53)
	count(2, 60)
	var st Status
	for _, c := range func() []CountryRuleStatus { st = tm.Status(); return st.Countries }() {
		if c.Rule.Name == "shop" && (c.Matches != 63 || !c.Refuses || !reflect.DeepEqual(c.Frontends, []string{"web"})) {
			t.Errorf("shop: %+v, want 3+60 matches refused", c)
		}
	}
	if st.RefusedByCountries != 63 {
		t.Errorf("refused by countries: %d", st.RefusedByCountries)
	}
	tm.AddHit(Hit{Addr: netip.MustParseAddr("9.0.0.7"), By: "country:everywhere"})
	if h := tm.Hits(netip.Addr{}, 1); !h[0].Refused {
		t.Errorf("a refusal of a country rule: %+v", h)
	}

	// Kept on STATE: a node that starts has its countries at once.
	again := New()
	again.now = tm.Manager.now
	var boot string
	again.ApplyNFT = func(d string) error { boot = d; return nil }
	if err := again.Boot(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(boot, "9.0.0.0/16") || !strings.Contains(boot, "ip saddr != @c_nas_4 jump c_nas") {
		t.Errorf("after a restart:\n%s", boot)
	}
	// Two weeks without news are said.
	tm.now = tm.now.Add(15 * 24 * time.Hour)
	if d := tm.Status().CountryData; d[0].Country != "aq" || d[0].Error != "15 days old" {
		t.Errorf("old data: %+v", d)
	}
	// A policy without them, confirmed: nothing is kept.
	if _, _, _, err := tm.ApplyTrial([]byte(`{"mode": "block"}`), 0); err != nil {
		t.Fatal(err)
	}
	if err := tm.Confirm(tm.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(filepath.Join(Dir, countriesDir)); len(left) != 0 {
		t.Errorf("left on STATE: %v", left)
	}
}

// countryVerdict is what HAProxy's lookups say of addr for rule: the longest
// prefix in countries.map, then the longest key in country-rules.map.
func (f *fakeHAProxy) countryVerdict(rule string, addr netip.Addr) string {
	code, bits := "--", -1
	for _, l := range f.maps[CountriesMap] {
		if k, v, ok := strings.Cut(l, " "); ok && !strings.HasPrefix(l, "#") {
			if p := netip.MustParsePrefix(k); p.Contains(addr) && p.Bits() > bits {
				code, bits = v, p.Bits()
			}
		}
	}
	out, n := countryPass, -1
	for _, l := range f.maps[CountryRulesMap] {
		if k, v, ok := strings.Cut(l, " "); ok && strings.HasPrefix(rule+":"+code, k) && len(k) > n {
			out, n = v, len(k)
		}
	}
	return out
}

// A change, or a HAProxy that started, never lets in who was refused and
// still is, nor refuses who was let in and still is - not even between
// the two maps.
func TestCountryMapsNeverOpen(t *testing.T) {
	const policy = `{"mode": "block", "countries": {%s"rules": [{"name": "shop", "scope": "frontend", "only": [%s], "action": "block"}%s]}}`
	tm := newModule(t, fmt.Sprintf(policy, "", `"fr"`, ""))
	tm.HAProxyDir, tm.HAProxyConfig = t.TempDir(), func() string {
		return "frontend web\n  http-request set-var-fmt(txn.c) \"shop:%[src,map_ip(/etc/haproxy/janus-security/countries.map,--)]\"\n"
	}
	content := map[string]GuardPrefixes{}
	for i, code := range []string{"fr", "be", "ru"} {
		content["country."+code+".4"] = GuardPrefixes{Content: code + "4", V4: prefixes(fmt.Sprintf("%d.0.0.0/8", 20+i))}
		content["country."+code+".6"] = GuardPrefixes{Content: code + "6", V6: prefixes(fmt.Sprintf("2a0%d::/20", i+1))}
	}
	tm.Guard = fakeGuard(t, content)
	clients := map[string]netip.Addr{}
	for _, a := range []string{"20.1.1.1", "21.1.1.1", "22.1.1.1", "8.8.8.8", "192.168.1.1", "2a01::1", "2a02::1", "2a03::1", "2600::1"} {
		clients[a] = netip.MustParseAddr(a)
	}
	verdicts := func() map[string]string {
		out := map[string]string{}
		for name, a := range clients {
			out[name] = tm.hap.countryVerdict("shop", a)
		}
		return out
	}
	apply := func(doc string) {
		t.Helper()
		if _, _, _, err := tm.ApplyTrial([]byte(doc), 0); err != nil {
			t.Fatal(err)
		}
		if err := tm.Confirm(tm.now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		tm.syncLists()
	}
	tm.syncLists()
	tm.pushCountryMaps()
	if v := verdicts(); v["20.1.1.1"] != countryPass || v["22.1.1.1"] != countryRefuse || v["8.8.8.8"] != countryRefuse || v["192.168.1.1"] != countryPass || v["2a03::1"] != countryRefuse {
		t.Fatalf("to start with: %v", v)
	}
	for _, step := range []struct {
		name string
		do   func()
	}{
		{"HAProxy started again", func() { tm.pushMu.Lock(); tm.pushed = countryMaps{}; tm.pushMu.Unlock() }},
		{"a country more", func() { apply(fmt.Sprintf(policy, "", `"fr", "be"`, "")) }},
		{"another rule", func() {
			apply(fmt.Sprintf(policy, "", `"fr", "be"`, `, {"name": "blog", "scope": "frontend", "refuse": ["ru"], "action": "block"}`))
		}},
		{"a country less", func() { apply(fmt.Sprintf(policy, "", `"fr"`, "")) }},
		{"other addresses", func() {
			content["country.fr.4"] = GuardPrefixes{Content: "fr4b", V4: prefixes("20.0.0.0/8", "30.0.0.0/8")}
			tm.syncLists()
		}},
		{"the addresses gone", func() {
			tm.Guard = fakeGuard(t, map[string]GuardPrefixes{})
			apply(fmt.Sprintf(policy, `"source": "https://other.example/{country}-{family}", `, `"fr"`, ""))
		}},
	} {
		// The module pushes in the background as well: watched from
		// before the change, judged against the end.
		var seen []map[string]string
		tm.hap.mu.Lock()
		before := verdicts()
		tm.hap.replaced = func() { seen = append(seen, verdicts()) }
		tm.hap.mu.Unlock()
		step.do()
		tm.pushCountryMaps()
		tm.hap.mu.Lock()
		tm.hap.replaced = nil
		after := verdicts()
		tm.hap.mu.Unlock()
		if len(seen) == 0 {
			t.Errorf("%s: nothing was given to HAProxy", step.name)
		}
		for _, v := range seen {
			for name := range clients {
				if v[name] != before[name] && v[name] != after[name] {
					t.Errorf("%s: %s is %q for a while, %q before and %q after", step.name, name, v[name], before[name], after[name])
				}
			}
		}
	}
	if v := verdicts(); v["20.1.1.1"] != countryPass || v["22.1.1.1"] != countryPass {
		t.Errorf("a rule that waits for its addresses: %v", v)
	}
}

// TestCountriesInNetns judges real connections by the rules, in IPv4 and
// IPv6, in a network namespace of its own:
//
//	go test -c ./internal/security && unshare -rn sh -c 'ip link set lo up &&
//	  JANUS_NFT=$(command -v nft) ./security.test -test.run TestCountriesInNetns -test.v'
func TestCountriesInNetns(t *testing.T) {
	nft := os.Getenv("JANUS_NFT")
	if nft == "" {
		t.Skip("set JANUS_NFT to an nft binary and run under `unshare -rn`")
	}
	load := func(doc string) {
		t.Helper()
		cmd := exec.Command(nft, "-f", "-")
		cmd.Stdin = strings.NewReader(doc)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("nft: %v %s\n%s", err, out, doc)
		}
	}
	// One address of each country and family, and the server's.
	from := map[string]string{"fr4": "2.0.0.1", "aq4": "9.0.0.1", "other4": "8.8.8.8", "fr6": "2a01::1", "aq6": "2a02::1", "other6": "2a03::1", "lan4": "10.1.1.1", "lan6": "fd00::1"}
	for _, a := range append([]string{"5.5.5.5", "2a05::5"}, mapValues(from)...) {
		bits := "/32"
		if strings.Contains(a, ":") {
			bits = "/128"
		}
		if out, err := exec.Command("ip", "addr", "add", a+bits, "dev", "lo", "nodad").CombinedOutput(); err != nil && !strings.Contains(a, ":") {
			if out, err = exec.Command("ip", "addr", "add", a+bits, "dev", "lo").CombinedOutput(); err != nil {
				t.Fatalf("ip addr add %s: %v %s", a, err, out)
			}
		} else if err != nil {
			t.Fatalf("ip addr add %s: %v %s", a, err, out)
		}
	}
	ports := map[string]int{}
	for _, name := range []string{"web", "nas"} {
		ln, err := net.Listen("tcp", "[::]:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		ports[name] = ln.Addr().(*net.TCPAddr).Port
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
	}
	open := func(src, port string) bool {
		to := "5.5.5.5"
		if strings.HasSuffix(src, "6") {
			to = "2a05::5"
		}
		d := net.Dialer{Timeout: 300 * time.Millisecond, LocalAddr: &net.TCPAddr{IP: net.ParseIP(from[src])}}
		c, err := d.Dial("tcp", net.JoinHostPort(to, fmt.Sprint(ports[port])))
		if err == nil {
			c.Close()
		}
		return err == nil
	}
	expect := func(what string, refused ...string) {
		t.Helper()
		for src := range from {
			for port := range ports {
				key := src + ":" + port
				want := true
				for _, r := range refused {
					want = want && r != key && r != src
				}
				if got := open(src, port); got != want {
					t.Errorf("%s: %s connects = %v, want %v", what, key, got, want)
				}
			}
		}
	}
	sets := []CountrySet{
		{Name: "every-where", Refuse: true, V4: prefixes("9.0.0.0/16"), V6: prefixes("2a02::/32")},
		{Name: "nas", Only: true, Refuse: true, Ports: []int{ports["nas"]}},
	}
	r := Ruleset{Mode: ModeBlock, Now: time.Now(), Countries: sets}
	load(r.Document())
	t.Cleanup(func() { load("destroy table inet " + NFTTable + "\n") })
	expect("nothing known of fr", "aq4", "aq6")
	sets[1].V4, sets[1].Ready4 = prefixes("2.0.0.0/8"), true
	load(CountriesDocument(sets))
	expect("fr known in IPv4 alone", "aq4", "aq6", "other4:nas")
	sets[1].V6, sets[1].Ready6 = prefixes("2a01::/20"), true
	load(CountriesDocument(sets))
	expect("fr known", "aq4", "aq6", "other4:nas", "other6:nas")
	r.Allow = prefixes("9.0.0.1/32")
	load(r.Document())
	expect("an allowed address", "aq6", "other4:nas", "other6:nas")
	sets[0].Refuse, sets[1].Refuse = false, false
	load(r.Document())
	expect("observed only")
	out, err := exec.Command(nft, "--json", "list", "counters", "table", "inet", NFTTable).Output()
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseCounters(out, nil, []string{"every-where", "nas"})
	if err != nil || c.Countries["every-where"] == 0 || c.Countries["nas"] == 0 || c.Observed == 0 {
		t.Errorf("counters = %+v %v", c, err)
	}
}

func mapValues(m map[string]string) (out []string) {
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// A first policy's matches count from the first one, seen before HAProxy
// was next looked at or not; those of before janusd never do.
func TestCountryCountsStart(t *testing.T) {
	for name, c := range map[string]struct {
		before map[string]int64
		pid    int
		want   uint64
	}{
		"no HAProxy yet":           {nil, 0, 7},
		"nothing counted yet":      {nil, 1, 7},
		"counted before the start": {map[string]int64{countryVar("shop"): 5}, 1, 2},
	} {
		tm := newModule(t, `{"mode": "observe", "countries": {"rules": [{"name": "shop", "scope": "frontend", "only": ["fr"]}]}}`)
		tm.hap.vars = c.before
		tm.startCountries(c.pid)
		tm.hap.vars = map[string]int64{countryVar("shop"): 7}
		tm.countCountries(1)
		if got := tm.Status().Countries[0].Matches; got != c.want {
			t.Errorf("%s: %d matches, want %d", name, got, c.want)
		}
	}
	// No rule when janusd starts, one applied since.
	tm := newModule(t, `{"mode": "observe"}`)
	tm.startCountries(1)
	tm.tallyMu.Lock()
	started := tm.tally.last != nil
	tm.tallyMu.Unlock()
	if !started {
		t.Error("a first rule's matches would be left out")
	}
}
