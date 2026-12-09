package redact

import (
	"net/netip"
	"strings"
	"testing"
)

// planted are secrets as nodes and users show them; none may survive.
var planted = []struct{ in, secret string }{
	{"token janus_0a1b2c3d_00112233445566778899aabbccddeeff in a log", "00112233445566778899aabbccddeeff"},
	{"registration_token: janus-enroll_abcdef12_ffeeddccbbaa99887766554433221100", "ffeeddccbbaa99887766554433221100"},
	{"  00016  Authorization: Basic YWRtaW46aHVudGVyMg==\r\n", "YWRtaW46aHVudGVyMg=="},
	{"Cookie: SESSIONID=s3cr3tv4lue", "s3cr3tv4lue"},
	{"set-cookie: id=abcdef; Path=/", "id=abcdef"},
	{"GET https://bob:hunter2pass@api.internal/x", "hunter2pass"},
	{"GET /cb?code=0123456789&state=x HTTP/1.1", "0123456789"},
	{"/download?X-Amz-Signature=deadbeefcafe&sig=abcdef0123", "abcdef0123"},
	{"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJlLXZhbHVl", "c2lnbmF0dXJlLXZhbHVl"},
	{"key AKIAIOSFODNN7EXAMPLE", "AKIAIOSFODNN7EXAMPLE"},
	{"ANTHROPIC_API_KEY=sk-ant-api03-abcdefghijklmnopqrstuvwxyz", "abcdefghijklmnopqrstuvwxyz"},
	{`{"password": "correct horse battery"}`, "correct horse battery"},
	{"secret=Tr0ub4dor&3", "Tr0ub4dor"},
	{"Bearer abcdefghij0123456789", "abcdefghij0123456789"},
	{"-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----", "MIIEow"},
	{"pairing code 7K2M-QX4P-9RTV-B3HW-NZ8D", "7K2M-QX4P-9RTV-B3HW-NZ8D"},
}

func TestScrubberRemovesPlantedSecrets(t *testing.T) {
	var s Scrubber
	for _, p := range planted {
		out, n := s.Text(p.in)
		if strings.Contains(out, p.secret) || n == 0 {
			t.Errorf("%q -> %q (%d removed): %q survived", p.in, out, n, p.secret)
		}
	}
}

func TestScrubberKeepsOrdinaryText(t *testing.T) {
	var s Scrubber
	for _, in := range []string{
		"backend app\n    server s1 10.0.0.1:8080 check inter 2s\n",
		"timeout http-keep-alive 10s",
		"tune.ssl.default-dh-param 2048",
		"GET /index.html?page=2 HTTP/1.1",
		"Host: www.example.com",
	} {
		if out, n := s.Text(in); out != in || n != 0 {
			t.Errorf("%q -> %q (%d)", in, out, n)
		}
	}
}

func TestScrubberLearnt(t *testing.T) {
	real := "userlist admins\n    user bob password $6$salty$hashvalue\n# old: stats auth admin:Sup3rS3cret\n    stats auth admin:Sup3rS3cret\n"
	redacted := "userlist admins\n    user bob password <redacted>\n# old: stats auth admin:Sup3rS3cret\n    stats auth admin:<redacted>\n"
	var s Scrubber
	s.Learn(ConfigSecrets([]byte(real), []byte(redacted))...)
	out, _ := s.Text(redacted + "[ALERT] parsing [haproxy.cfg:3]: 'stats auth admin:Sup3rS3cret' $6$salty$hashvalue")
	for _, sec := range []string{"Sup3rS3cret", "$6$salty$hashvalue"} {
		if strings.Contains(out, sec) {
			t.Errorf("%q survived in %q", sec, out)
		}
	}
	// a short learnt value is not replaced everywhere
	s.Learn("admin")
	if out, _ := s.Text("user admin"); out != "user admin" {
		t.Errorf("short secret replaced: %q", out)
	}
}

func TestPseudonymizerRoundTrip(t *testing.T) {
	p := NewPseudonymizer(NewTable())
	p.Names(KindHost, "lb-paris-1")
	p.Names(KindCluster, "kluster-prod")
	in := "node lb-paris-1 in kluster-prod: server s1 10.1.2.10:8080, s2 10.1.2.11:8080, net 10.1.2.0/24, " +
		"acl lan src 10.0.0.0/8, vip 2001:db8:1::151, host api.shop.wenske.fr and *.wenske.fr, " +
		"see https://docs.haproxy.org/3.4/configuration.html and file haproxy.cfg, mask 255.255.255.0, lo 127.0.0.1"
	out := p.Alias(in)
	for _, real := range []string{"lb-paris-1", "kluster-prod", "10.1.2.10", "10.1.2.0/24", "2001:db8:1::151", "wenske", "10.0.0.0/8"} {
		if strings.Contains(out, real) {
			t.Errorf("%q left in %q", real, out)
		}
	}
	for _, kept := range []string{"docs.haproxy.org", "haproxy.cfg", "255.255.255.0", "127.0.0.1", ":8080"} {
		if !strings.Contains(out, kept) {
			t.Errorf("%q lost in %q", kept, out)
		}
	}
	if back := p.Restore(out); back != in {
		t.Errorf("round trip:\n in  %q\n out %q\n back %q", in, out, back)
	}
	// the same values give the same aliases on the next turn
	if again := p.Alias(in); again != out {
		t.Errorf("aliases not stable:\n%q\n%q", out, again)
	}
}

func TestPseudonymizerKeepsPrefixes(t *testing.T) {
	for range 200 { // a new key each time
		keepsPrefixes(t)
	}
}

func keepsPrefixes(t *testing.T) {
	p := NewPseudonymizer(NewTable())
	out := p.Alias("10.1.2.10 10.1.2.11 10.1.3.1 10.0.0.0/8 192.168.1.1")
	f := strings.Fields(out)
	a := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	same24 := func(x, y string) bool {
		px, _ := a(x).Prefix(24)
		py, _ := a(y).Prefix(24)
		return px == py
	}
	if !same24(f[0], f[1]) {
		t.Errorf("same /24 lost: %v", f)
	}
	if same24(f[0], f[2]) {
		t.Errorf("different /24 merged: %v", f)
	}
	net := netip.MustParsePrefix(f[3])
	for _, m := range f[:3] {
		if !net.Contains(a(m)) {
			t.Errorf("%s not in %s", m, net)
		}
	}
	if net.Contains(a(f[4])) {
		t.Errorf("192.168.1.1's alias %s in 10/8's %s", f[4], net)
	}
	for _, m := range f {
		if !aliasV4.Contains(netip.MustParsePrefix(strings.SplitN(m+"/32", "/", 3)[0] + "/32").Addr()) {
			t.Errorf("%s outside 240.0.0.0/4", m)
		}
	}
}

func TestLeftover(t *testing.T) {
	p := NewPseudonymizer(NewTable())
	p.Names(KindHost, "lb-paris-1")
	al := p.Alias("server s1 10.1.2.10:8080 # lb-paris-1")
	// the model adds a server the table doesn't know, in alias space
	proposal := al + "\nserver s3 241.9.9.9:8080\nserver s4 host77:80\n"
	back := p.Restore(proposal)
	left := Leftover(back)
	if len(left) != 2 || !strings.Contains(strings.Join(left, " "), "241.9.9.9") || !strings.Contains(strings.Join(left, " "), "host77") {
		t.Errorf("Leftover(%q) = %v", back, left)
	}
	if l := Leftover("server s1 10.1.2.10:8080 # lb-paris-1"); len(l) != 0 {
		t.Errorf("real text has leftovers: %v", l)
	}
}

func TestPseudonymizerNetworksNeverOverlap(t *testing.T) {
	for range 50 {
		p := NewPseudonymizer(NewTable())
		in := "10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 203.0.113.0/24 fd00:1::/32 2001:db8::/32 2a01:e0a::/32"
		f := strings.Fields(p.Alias(in))
		for i := range f {
			pi := netip.MustParsePrefix(f[i])
			for j := range f {
				if i != j && pi.Overlaps(netip.MustParsePrefix(f[j])) {
					t.Fatalf("%s and %s overlap: %v", strings.Fields(in)[i], strings.Fields(in)[j], f)
				}
			}
		}
		if got := p.Restore(strings.Join(f, " ")); got != in {
			t.Fatalf("restored %q", got)
		}
	}
	p := NewPseudonymizer(NewTable())
	if got := p.Alias("0.0.0.0/0 10.0.0.0/7 ::/0 2000::/3"); got != "0.0.0.0/0 10.0.0.0/7 ::/0 2000::/3" {
		t.Errorf("wide prefixes aliased: %q", got)
	}
}
