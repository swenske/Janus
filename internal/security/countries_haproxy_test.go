package security

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCountryMapsInHAProxy asks a real HAProxy (JANUS_HAPROXY, or the
// PATH's) what the maps make of clients, their address given by the PROXY
// protocol - an IPv4 client of a socket for both families included, which
// HAProxy knows as ::ffff:a.b.c.d.
func TestCountryMapsInHAProxy(t *testing.T) {
	bin := os.Getenv("JANUS_HAPROXY")
	if bin == "" {
		var err error
		if bin, err = exec.LookPath("haproxy"); err != nil {
			t.Skip("no haproxy")
		}
	}
	p, errs := Parse([]byte(`{"mode": "block", "countries": {"rules": [
	  {"name": "shop", "scope": "frontend", "only": ["fr"], "action": "block"},
	  {"name": "blog", "scope": "frontend", "refuse": ["be"], "action": "block"}]}}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	data := map[string]*CountryData{
		"country.fr.4": {V4: prefixes("2.0.0.0/8")}, "country.fr.6": {V6: prefixes("2a01::/20")},
		"country.be.4": {V4: prefixes("5.0.0.0/16")}, "country.be.6": {V6: prefixes("2a02:a000::/24")},
	}
	maps := countryMapsOf(p, data, judgingOf(p, data, nil), prefixes("9.9.9.9/32"), true)
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	countries, rules := write(CountriesMap, maps.countries), write(CountryRulesMap, maps.rules)
	conf := "defaults\n  mode http\n  timeout client 2s\n  timeout connect 2s\n  timeout server 2s\n"
	addrs := map[string]string{}
	for _, rule := range []string{"shop", "blog"} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addrs[rule] = ln.Addr().String()
		ln.Close()
		conf += fmt.Sprintf("frontend %s\n  bind %s accept-proxy\n"+
			"  http-request set-var-fmt(txn.c) \"%s:%%[src,map_ip(%s,--)]\"\n"+
			"  http-request return status 200 content-type text/plain lf-string \"%%[var(txn.c)] %%[var(txn.c),map_beg(%s,pass)]\"\n",
			rule, addrs[rule], rule, countries, rules)
	}
	cmd := exec.Command(bin, "-f", write("h.cfg", conf))
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	ask := func(rule, client string) string {
		var c net.Conn
		var err error
		for range 50 {
			if c, err = net.Dial("tcp", addrs[rule]); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		family, to := "TCP4", "192.0.2.1"
		if strings.Contains(client, ":") {
			family, to = "TCP6", "2001:db8::1"
		}
		fmt.Fprintf(c, "PROXY %s %s %s 1000 80\r\nGET / HTTP/1.0\r\n\r\n", family, client, to)
		out, _ := io.ReadAll(c)
		_, body, _ := strings.Cut(string(out), "\r\n\r\n")
		return body
	}
	for _, c := range []struct{ client, shop, blog string }{
		{"2.1.1.1", "pass", "pass"},
		{"::ffff:2.1.1.1", "pass", "pass"},
		{"5.0.1.1", "refuse", "refuse"},
		{"::ffff:5.0.1.1", "refuse", "refuse"},
		{"8.8.8.8", "refuse", "pass"},
		{"::ffff:8.8.8.8", "refuse", "pass"},
		{"9.9.9.9", "pass", "pass"},
		{"::ffff:9.9.9.9", "pass", "pass"},
		{"10.1.1.1", "pass", "pass"},
		{"::ffff:10.1.1.1", "pass", "pass"},
		{"2a01:1::1", "pass", "pass"},
		{"2a02:a001::1", "refuse", "refuse"},
		{"2a03::1", "refuse", "pass"},
		{"fd00::1", "pass", "pass"},
		{"fe80::1", "pass", "pass"},
	} {
		for rule, want := range map[string]string{"shop": c.shop, "blog": c.blog} {
			if got := ask(rule, c.client); !strings.HasSuffix(got, " "+want) {
				t.Errorf("%s, a client at %s: %q, want %s", rule, c.client, got, want)
			}
		}
	}
}
