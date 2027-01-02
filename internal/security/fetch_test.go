package security

import (
	"strings"
	"testing"
)

func TestFetch(t *testing.T) {
	doc := `{"mode": "block",
	  "fetch": {"via": "proxy", "proxy": {"url": "http://proxy.example.net:3128", "username": "node", "password": "s3cret"}},
	  "lists": [{"name": "a", "url": "https://lists.example.net/a"}, {"name": "b", "url": "https://lists.example.net/b", "via": "pushed"}, {"name": "c", "url": "http://10.1.2.3/c", "via": "direct"}]}`
	p, errs := Parse([]byte(doc))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for i, want := range []string{ViaProxy, ViaPushed, ViaDirect} {
		if got := p.ViaOf(p.Lists[i]); got != want || (p.ProxyOf(p.Lists[i]) != nil) != (want == ViaProxy) {
			t.Errorf("list %s: via %s, want %s", p.Lists[i].Name, got, want)
		}
	}
	if (&Policy{}).ViaOf(List{}) != ViaDirect {
		t.Error("a policy that says nothing: the node fetches its lists")
	}

	red := p.Redacted()
	if strings.Contains(string(red.Canonical()), "s3cret") || p.Fetch.Proxy.Password != "s3cret" {
		t.Errorf("redacted: %s", red.Canonical())
	}
	if errs := red.KeepSecrets(p); len(errs) > 0 || red.Fetch.Proxy.Password != "s3cret" {
		t.Errorf("applied back: %v %+v", errs, red.Fetch.Proxy)
	}
	// The password isn't kept for another proxy.
	moved := p.Redacted()
	moved.Fetch.Proxy.URL = "http://elsewhere.example:3128"
	if errs := moved.KeepSecrets(p); len(errs) != 1 {
		t.Errorf("a masked password for another proxy: %v", errs)
	}

	for doc, want := range map[string]string{
		`{"fetch": {"via": "pigeon"}}`:                                                                                                    "via",
		`{"fetch": {"via": "proxy"}}`:                                                                                                     "needs the proxy's url",
		`{"fetch": {"proxy": {"url": "socks5://p.example:1080"}}}`:                                                                        "http or https",
		`{"fetch": {"proxy": {"url": "http://u:p@p.example:3128"}}}`:                                                                      "credential",
		`{"fetch": {"proxy": {"url": "http://p.example:3128", "password": "x"}}}`:                                                         "without a username",
		`{"fetch": {"proxy": {"url": "https://p.example:3128", "ca_cert": "x"}}}`:                                                         "no certificate",
		`{"lists": [{"name": "a", "url": "https://l.example/a", "via": "proxy"}]}`:                                                        "names no proxy",
		`{"fetch": {"via": "pushed"}, "lists": [{"name": "a", "url": "https://l.example/a", "header": {"name": "X-Key", "value": "k"}}]}`: "credential",
	} {
		if _, errs := Parse([]byte(doc)); !strings.Contains(strings.Join(errs, "\n"), want) {
			t.Errorf("%s: %v, want %q", doc, errs, want)
		}
	}
}
