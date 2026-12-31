package security

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/swenske/Janus/internal/haproxy"
)

func TestSyslogPolicy(t *testing.T) {
	p, errs := Parse([]byte(`{"mode": "block", "syslog": {"sources": [
		{"name": "nas", "from": ["192.0.2.20", "192.0.2.20/32", "2001:DB8::20"],
		 "match": ["from \\[(?P<addr>[^\\]]+)\\] failed to (sign|log) in"]},
		{"name": "web", "from": ["192.0.2.0/28"], "match": ["Failed password"], "cause": "ssh", "weight": 5, "within": "5s", "alert_only": true}
	]}}`))
	if len(errs) > 0 {
		t.Fatalf("a valid section: %v", errs)
	}
	s := p.Syslog
	if !s.On() || s.ListenOr() != ":5514" {
		t.Errorf("listen %q, on %v", s.ListenOr(), s.On())
	}
	nas, _ := s.Source("nas")
	if want := []string{"192.0.2.20", "2001:db8::20"}; !slices.Equal(nas.From, want) {
		t.Errorf("from = %v, want %v", nas.From, want)
	}
	if nas.CauseOr() != CauseAuth || nas.WeightOr() != 1 || nas.WithinOr() != time.Minute || len(nas.Patterns()) != 1 || len(nas.Senders()) != 2 {
		t.Errorf("nas's defaults: %+v", nas)
	}
	web, _ := s.Source("web")
	if web.CauseOr() != "ssh" || web.WeightOr() != 5 || web.WithinOr() != 5*time.Second || !web.AlertOnly {
		t.Errorf("web: %+v", web)
	}
	if _, ok := s.Source("other"); ok {
		t.Error("a source nobody named")
	}
	if (*Syslog)(nil).On() || (&Syslog{}).On() {
		t.Error("a section without a source hears")
	}

	for doc, want := range map[string]string{
		`{"syslog": {"sources": []}}`: "no source",
		`{"syslog": {"listen": "514", "sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"]}]}}`:                                      "an address and a port",
		`{"syslog": {"listen": ":514", "sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"]}]}}`:                                     "a port from 1024",
		`{"syslog": {"listen": "nas:5514", "sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"]}]}}`:                                 "isn't an address of the node",
		`{"syslog": {"sources": [{"name": "A b", "from": ["192.0.2.1"], "match": ["x"]}]}}`:                                                     "its name",
		`{"syslog": {"sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"]}, {"name": "a", "from": ["192.0.2.2"], "match": ["x"]}]}}`: "named twice",
		`{"syslog": {"sources": [{"name": "a", "match": ["x"]}]}}`:                                                                              "the addresses its lines come from",
		`{"syslog": {"sources": [{"name": "a", "from": ["nas.example.net"], "match": ["x"]}]}}`:                                                 "from:",
		`{"syslog": {"sources": [{"name": "a", "from": ["0.0.0.0/0"], "match": ["x"]}]}}`:                                                       "is everybody",
		`{"syslog": {"sources": [{"name": "a", "from": ["192.0.2.1"]}]}}`:                                                                       "the patterns of a refused sign-in",
		`{"syslog": {"sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["("]}]}}`:                                                       "missing closing",
		`{"syslog": {"sources": [{"name": "a", "from": ["192.0.2.1"], "match": [""]}]}}`:                                                        "a pattern of 1 to",
		`{"syslog": {"sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"], "cause": "Bad Cause"}]}}`:                                 "cause",
		`{"syslog": {"sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"], "weight": 5000}]}}`:                                       "weight 5000",
		`{"syslog": {"sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"], "within": "soon"}]}}`:                                     "isn't a duration",
		`{"syslog": {"sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"], "within": "1h"}]}}`:                                       "between 1s and",
		`{"syslog": {"sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"], "port": 1}]}}`:                                            "unknown field",
	} {
		if _, errs := Parse([]byte(doc)); len(errs) == 0 || !strings.Contains(strings.Join(errs, "; "), want) {
			t.Errorf("%s: %v, want a complaint about %q", doc, errs, want)
		}
	}
	// A saved policy with a key a later release added is still read.
	if _, err := Load([]byte(`{"syslog": {"later": 1, "sources": [{"name": "a", "from": ["192.0.2.1"], "match": ["x"], "port": 1}]}}`)); err != nil {
		t.Errorf("a saved policy with unknown keys: %v", err)
	}
}

func TestSyslogAddr(t *testing.T) {
	for text, want := range map[string]string{
		"203.0.113.7":           "203.0.113.7",
		"203.0.113.7:51234":     "203.0.113.7",
		"::ffff:203.0.113.7":    "203.0.113.7",
		"2001:db8::1":           "2001:db8::1",
		"[2001:db8::1]":         "2001:db8::1",
		"[2001:db8::1]:51234":   "2001:db8::1",
		"fe80::1%eth0":          "fe80::1",
		"":                      "",
		"nas.example.net":       "",
		"203.0.113.7 port 22":   "",
		strings.Repeat("1", 80): "",
	} {
		got := ""
		if a, ok := SyslogAddr(text); ok {
			got = a.String()
		}
		if got != want {
			t.Errorf("SyslogAddr(%q) = %q, want %q", text, got, want)
		}
	}
}

const hearingStat = `# pxname,svname,qcur,type,addr,
passthrough,FRONTEND,0,0,,
files,nas,0,2,192.0.2.20:6690,
files,BACKEND,0,1,,
app,a1,0,2,192.0.2.30:8080,
app,six,0,2,[2001:db8::30]:8080,
app,BACKEND,0,1,,
`

func stream(src, backend, server string, age uint64) haproxy.Session {
	return haproxy.Session{ID: "0x1", Proto: "tcpv4", Source: src, Frontend: "passthrough", Backend: backend, Server: server, AgeSeconds: age}
}

func TestHeard(t *testing.T) {
	tm := newModule(t, `{"mode": "block", "allow": ["203.0.114.0/24"], "detection": {"reports": {"over": 3}},
		"syslog": {"sources": [
			{"name": "nas", "from": ["192.0.2.20"], "match": ["failed"], "within": "30s"},
			{"name": "six", "from": ["2001:db8::30"], "match": ["failed"]},
			{"name": "quiet", "from": ["192.0.2.30"], "match": ["failed"], "alert_only": true}
		]}}`)
	tm.hap.stat = hearingStat
	nas := netip.MustParseAddr("192.0.2.20")
	node := netip.MustParseAddr("192.0.2.10") // the node's own, as newModule says
	heard := func(source string, sender netip.Addr, named string) string {
		g := GuardMatch{Source: source, Sender: sender, At: tm.now}
		if named != "" {
			g.Addr = netip.MustParseAddr(named)
		}
		return tm.Heard(g)
	}
	sessions := func(s ...haproxy.Session) {
		tm.hap.mu.Lock()
		tm.hap.sessions = s
		tm.hap.mu.Unlock()
	}
	blocked := func(target string) (Decision, bool) {
		ds, _ := tm.Decisions(netip.MustParseAddr(target), "", 0)
		for _, d := range ds {
			if d.Action == ActionBlock {
				return d, true
			}
		}
		return Decision{}, false
	}

	// Nobody is connected to the application: the line is nobody's.
	if got := heard("nas", nas, ""); got != HeardUnattributed {
		t.Errorf("with no stream: %q", got)
	}
	// One client connected a moment ago; another has been there for an
	// hour, a third talks to another application.
	sessions(
		stream("198.41.0.4:51234", "files", "nas", 5),
		stream("198.41.0.9:40000", "files", "nas", 3600),
		stream("198.41.0.77:40001", "app", "a1", 2),
		stream("198.41.0.78:40002", "files", "", 1), // no server yet
		stream("unix:1", "files", "nas", 1),
	)
	for i := 1; i <= 3; i++ {
		// The application names the node, as it does on TCP passed
		// through - or nobody.
		named := ""
		if i%2 == 0 {
			named = node.String()
		}
		if got := heard("nas", nas, named); got != HeardAttributed {
			t.Fatalf("line %d: %q, want it held against the one young client", i, got)
		}
		if _, ok := blocked("198.41.0.4"); ok {
			t.Fatalf("blocked after %d refused sign-in(s): the threshold is more than 3", i)
		}
	}
	if got := heard("nas", nas, ""); got != HeardAttributed {
		t.Fatalf("the fourth line: %q", got)
	}
	d, ok := blocked("198.41.0.4")
	if !ok || d.Cause != CauseAuth || d.Origin != OriginReport || d.By != "syslog:nas" || !strings.Contains(d.Note, "a refused sign-in nas logged") || !strings.Contains(d.Note, "the only client that connected to 192.0.2.20 in the 30s before") {
		t.Fatalf("the client's decision: %+v (found %v)", d, ok)
	}
	if _, ok := blocked("198.41.0.9"); ok {
		t.Error("the client connected for an hour was blocked")
	}

	// Two young clients: nobody is held to it. Two streams of one IPv6
	// /64 are one client.
	sessions(stream("198.41.0.5:1000", "files", "nas", 1), stream("198.41.0.6:1000", "files", "nas", 2))
	if got := heard("nas", nas, ""); got != HeardAmbiguous {
		t.Errorf("two young clients: %q", got)
	}
	sessions(stream("2001:db8:5:5::1:1000", "app", "six", 1), stream("2001:db8:5:5::2:1001", "app", "six", 2))
	if got := heard("six", netip.MustParseAddr("2001:db8::30"), ""); got != HeardAttributed {
		t.Errorf("two streams of one /64, to a server with an IPv6 address: %q", got)
	}

	// A line that names its client: believed when the node saw that
	// client, not otherwise.
	sessions()
	if got := heard("nas", nas, "198.41.0.50"); got != HeardUnattributed {
		t.Errorf("an address the node never saw: %q", got)
	}
	key, _ := TableKey(TargetOf(netip.MustParseAddr("198.41.0.50")))
	tm.hap.mu.Lock()
	tm.hap.entries[key] = entry(key, "conn_cur", "0")
	tm.hap.mu.Unlock()
	for range 4 {
		if got := heard("nas", nas, "198.41.0.50"); got != HeardAttributed {
			t.Fatalf("an address the node saw: %q", got)
		}
	}
	if d, ok := blocked("198.41.0.50"); !ok || !strings.Contains(d.Note, "the line names it") {
		t.Errorf("the named client's decision: %+v (found %v)", d, ok)
	}

	// Read too late, the connections are no longer the ones.
	sessions(stream("198.41.0.4:51234", "files", "nas", 5))
	if got := tm.Heard(GuardMatch{Source: "nas", Sender: nas, At: tm.now.Add(-time.Minute)}); got != HeardUnattributed {
		t.Errorf("a line read a minute late: %q", got)
	}
	// A sender that is no server of HAProxy's.
	if got := heard("nas", netip.MustParseAddr("192.0.2.99"), ""); got != HeardUnattributed {
		t.Errorf("from an address no server has: %q", got)
	}
	// A source the policy no longer names.
	if got := heard("gone", nas, ""); got != "" {
		t.Errorf("a source nobody names: %q", got)
	}

	// alert_only: counted, said, and nothing held against the client.
	sessions(stream("198.41.0.60:1000", "app", "a1", 1))
	for range 10 {
		if got := heard("quiet", netip.MustParseAddr("192.0.2.30"), ""); got != HeardAttributed {
			t.Fatalf("alert_only: %q", got)
		}
	}
	if _, ok := blocked("198.41.0.60"); ok {
		t.Error("alert_only blocked")
	}

	st := tm.Status().Syslog
	if st == nil || st.Listen != DefaultSyslogListen || len(st.Sources) != 3 {
		t.Fatalf("status: %+v", st)
	}
	if s := st.Sources[0]; s.Name != "nas" || s.Attributed != 8 || s.Ambiguous != 1 || s.Unattributed != 4 {
		t.Errorf("nas: %+v", s)
	}
	if s := st.Sources[2]; s.Name != "quiet" || s.Attributed != 10 {
		t.Errorf("quiet: %+v", s)
	}
	if c := tm.HeardCounts()["six"]; c[HeardAttributed] != 1 || c[HeardAmbiguous] != 0 {
		t.Errorf("six: %v", c)
	}

	// An allowed client that fails a sign-in is never blocked.
	sessions(stream("203.0.114.7:1000", "files", "nas", 1))
	for range 10 {
		heard("nas", nas, "")
	}
	if _, ok := blocked("203.0.114.7"); ok {
		t.Error("an allowed client was blocked for refused sign-ins")
	}

	// Off: nothing is heard.
	if _, _, _, err := tm.ApplyTrial([]byte(`{"mode": "off"}`), time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := heard("nas", nas, ""); got != "" {
		t.Errorf("mode off: %q", got)
	}
	if tm.Status().Syslog != nil {
		t.Error("a policy without the section shows a hearing")
	}
	// What was counted for a source goes with it: back in a later
	// policy, it starts from nothing, as the daemon's own counts do.
	if c := tm.HeardCounts(); len(c) != 0 {
		t.Errorf("counts kept for sources the policy no longer names: %v", c)
	}
}
