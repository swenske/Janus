package egress

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestCheckURL(t *testing.T) {
	for base, ok := range map[string]bool{
		"https://api.anthropic.com":   true,
		"http://127.0.0.1:11434":      false, // AllowHTTP off
		"https://user:pw@api.example": false,
		"https://api.example/?key=x":  false,
		"ftp://api.example":           false,
	} {
		if err := CheckURL(base, Options{}); (err == nil) != ok {
			t.Errorf("%s: %v", base, err)
		}
	}
	for base, ok := range map[string]bool{
		"http://127.0.0.1:11434":   true,
		"http://192.168.1.20:1234": true,
		"http://[fd00::5]:8000":    true,
		"http://8.8.8.8":           false,
		"http://ollama.lan:11434":  false, // a name may resolve anywhere
	} {
		if err := CheckURL(base, Options{AllowHTTP: true}); (err == nil) != ok {
			t.Errorf("AllowHTTP %s: %v", base, err)
		}
	}
}

func TestIdleAndCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl := w.(http.Flusher)
		switch r.URL.Path {
		case "/slow":
			_, _ = io.WriteString(w, "a")
			fl.Flush()
			time.Sleep(300 * time.Millisecond)
			_, _ = io.WriteString(w, "b")
		case "/drip": // a byte every 50 ms: never idle for 200 ms
			for range 10 {
				_, _ = io.WriteString(w, "x")
				fl.Flush()
				time.Sleep(50 * time.Millisecond)
			}
		case "/big":
			_, _ = io.WriteString(w, strings.Repeat("y", 2000))
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL, Options{AllowHTTP: true, Idle: 200 * time.Millisecond, MaxBytes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) (string, error) {
		resp, err := c.Get(srv.URL + path)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return string(b), err
	}
	if _, err := read("/slow"); err == nil {
		t.Error("an idle answer wasn't cut")
	}
	if b, err := read("/drip"); err != nil || len(b) != 10 {
		t.Errorf("a slow but steady answer: %q %v", b, err)
	}
	if _, err := read("/big"); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("cap: %v", err)
	}
}

func TestPersonalGuard(t *testing.T) {
	a, err := ParseAllowed([]string{"10.1.2.3:1235", "192.168.5.7", "fd00:1::/64", " 100.64.1.1 "})
	if err != nil {
		t.Fatal(err)
	}
	g := a.Personal()
	for addr, ok := range map[string]bool{
		"203.0.113.10:443":         true, // public
		"[2001:db8::1]:443":        true,
		"[2606:4700::1]:443":       true,
		"10.1.2.3:1235":            true, // listed with its port
		"10.1.2.3:22":              false,
		"10.1.2.4:1235":            false,
		"192.168.5.7:9999":         true, // listed, any port
		"[fd00:1::5]:11434":        true, // in a listed prefix
		"[fd00:2::5]:11434":        false,
		"127.0.0.1:8080":           false, // the Controller itself
		"100.64.1.1:80":            true,
		"100.64.1.2:80":            false,
		"169.254.169.254:80":       false, // metadata, link-local
		"[fd00:ec2::254]:80":       false,
		"[fe80::1]:80":             false,
		"0.0.0.0:80":               false,
		"224.0.0.1:80":             false,
		"255.255.255.255:80":       false,
		"[::ffff:10.1.2.3]:1235":   true, // mapped: as its IPv4
		"[::ffff:127.0.0.1]:8080":  false,
		"[64:ff9b::a01:203]:1235":  true,  // NAT64 to 10.1.2.3, listed with its port
		"[64:ff9b::a09:909]:80":    false, // NAT64 to 10.9.9.9
		"[64:ff9b::cb00:710a]:443": true,  // NAT64 to a public address
		"[2002:a09:909::1]:80":     false, // 6to4 of 10.9.9.9
		"[64:ff9b::a9fe:a9fe]:80":  false, // NAT64 to the metadata service
	} {
		ap := netip.MustParseAddrPort(addr)
		ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
		if err := g(ap); (err == nil) != ok {
			t.Errorf("%s: allowed %v, want %v (%v)", addr, err == nil, ok, err)
		}
	}
	// Even listed, link-local and metadata stay refused.
	b, _ := ParseAllowed([]string{"169.254.0.0/16", "fd00:ec2::254"})
	if b.Personal()(netip.MustParseAddrPort("169.254.169.254:80")) == nil || b.Personal()(netip.MustParseAddrPort("[fd00:ec2::254]:80")) == nil {
		t.Error("metadata reachable once listed")
	}
	for _, bad := range []string{"10.1.2.3:", "host.example:80", "10.1.2.0/33", ""} {
		if _, err := ParseAllowed([]string{bad}); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestGuardedDial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	ap := netip.MustParseAddrPort(strings.TrimPrefix(srv.URL, "http://"))
	none, _ := ParseAllowed(nil)
	c, err := New(srv.URL, Options{AllowHTTP: true, Guard: none.Personal()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "an admin must list it") {
		t.Fatalf("an unlisted loopback: %v", err)
	}
	// A name resolving to it is refused the same way.
	byName := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	c2, _ := New("https://localhost", Options{Guard: none.Personal()})
	if _, err := c2.Get(strings.Replace(byName, "http://", "https://", 1)); err == nil || !strings.Contains(err.Error(), "an admin must list it") {
		t.Fatalf("by name: %v", err)
	}
	listed, _ := ParseAllowed([]string{ap.String()})
	c, _ = New(srv.URL, Options{AllowHTTP: true, Guard: listed.Personal()})
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatalf("listed: %v", err)
	}
	_ = resp.Body.Close()
	if _, err := New("https://api.example.com", Options{Guard: listed.Personal(), Proxy: "http://proxy.example:3128"}); err == nil {
		t.Error("a personal connector through a proxy")
	}
}
