// Package egress is how the Controller reaches an AI provider: https,
// trusting the server's certificate as tlstrust says (the system's
// store, a CA, a fingerprint), through a proxy only when one is set,
// no redirect followed, each answer capped. A stream may last minutes:
// no overall deadline, but one between two reads of an answer. Plain
// http is allowed only to a loopback, private or ULA address - a model
// on the LAN (Ollama, LM Studio, vLLM) - when the connector says so.
package egress

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/swenske/Janus/internal/tlstrust"
)

// Options are a connector's.
type Options struct {
	Trust tlstrust.Trust
	// Proxy is an http(s):// proxy's URL; empty: none.
	Proxy string
	// AllowHTTP lets plain http reach a loopback, private or ULA
	// address.
	AllowHTTP bool
	// Idle bounds the wait for the answer's headers and between two
	// reads of its body (default 2 min: a model may think long before
	// its first token).
	Idle time.Duration
	// MaxBytes caps an answer (default 64 MiB).
	MaxBytes int64
	// Guard, when set, checks every address the client connects to -
	// the one dialed, after name resolution - and refuses a proxy: a
	// user's own connector (Guarded).
	Guard Guard
}

// Guard says whether a connection to an address may be made.
type Guard func(netip.AddrPort) error

// CheckURL says whether base may be reached with o.
func CheckURL(base string, o Options) error {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%q: an http(s):// URL, no credentials or query in it", base)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if !o.AllowHTTP {
			return fmt.Errorf("%q: http only with \"local model over http\" checked", base)
		}
		a, err := netip.ParseAddr(u.Hostname())
		if err != nil {
			return fmt.Errorf("%q: http only to an IP address on this network (loopback, private, ULA), not a name", base)
		}
		if !local(a) {
			return fmt.Errorf("%q: http only to a loopback, private or ULA address", base)
		}
		return nil
	}
	return fmt.Errorf("%q: an http(s):// URL", base)
}

func local(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate()
}

// New is a client for o, to reach base (the connector's URL).
func New(base string, o Options) (*http.Client, error) {
	if err := CheckURL(base, o); err != nil {
		return nil, err
	}
	if err := o.Trust.Validate(); err != nil {
		return nil, err
	}
	if o.Guard != nil && o.Proxy != "" {
		return nil, errors.New("a personal connector connects directly: no proxy")
	}
	u, _ := url.Parse(base)
	if o.Idle <= 0 {
		o.Idle = 2 * time.Minute
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = 64 << 20
	}
	dialer := func() *net.Dialer {
		d := &net.Dialer{Timeout: 10 * time.Second}
		if o.Guard != nil {
			// Control sees the address actually connected to: a name
			// resolving to an internal address is refused too.
			d.Control = func(_, address string, _ syscall.RawConn) error {
				ap, err := netip.ParseAddrPort(address)
				if err != nil {
					return err
				}
				return o.Guard(netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()))
			}
		}
		return d
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialer().DialContext(ctx, network, addr)
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: o.Idle,
		MaxIdleConns:          4,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	// The TLS configuration is made for the host dialed: through a proxy,
	// the provider's, not the proxy's.
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		cfg, err := o.Trust.Config(host)
		if err != nil {
			return nil, err
		}
		cfg.NextProtos = []string{"h2", "http/1.1"}
		d := &tls.Dialer{NetDialer: dialer(), Config: cfg}
		return d.DialContext(ctx, network, addr)
	}
	if o.Proxy != "" {
		p, err := url.Parse(o.Proxy)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			return nil, fmt.Errorf("proxy %q: an http(s):// URL", o.Proxy)
		}
		tr.Proxy = http.ProxyURL(p)
		// Through a CONNECT tunnel the transport does the TLS itself:
		// the provider's configuration, made for its host.
		cfg, err := o.Trust.Config(u.Hostname())
		if err != nil {
			return nil, err
		}
		tr.DialTLSContext = nil
		tr.TLSClientConfig = cfg
	}
	return &http.Client{
		Transport: idleCapped{next: tr, o: o},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

type idleCapped struct {
	next http.RoundTripper
	o    Options
}

func (t idleCapped) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme == "http" {
		if err := CheckURL(req.URL.Scheme+"://"+req.URL.Host, t.o); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(req.Context())
	resp, err := t.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	b := &body{rc: resp.Body, left: t.o.MaxBytes, cancel: cancel, idle: t.o.Idle}
	b.timer = time.AfterFunc(t.o.Idle, cancel)
	resp.Body = b
	return resp, nil
}

// body cancels the request when no byte came for idle, and refuses to
// read past the cap.
type body struct {
	rc     io.ReadCloser
	left   int64
	cancel context.CancelFunc
	timer  *time.Timer
	idle   time.Duration
}

func (b *body) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, errors.New("egress: the answer is too long")
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	if n > 0 {
		b.timer.Reset(b.idle)
	}
	return n, err
}

func (b *body) Close() error {
	b.timer.Stop()
	b.cancel()
	return b.rc.Close()
}

// Allowed parses an admin's list of the private addresses personal
// connectors may reach: an address (any port), an address and a port
// (10.1.2.3:1235, [fd00::5]:11434) or a prefix (10.1.2.0/24).
type Allowed struct {
	addrs    map[netip.Addr]bool
	ports    map[netip.AddrPort]bool
	prefixes []netip.Prefix
}

// ParseAllowed is the list l, or what's wrong with an entry.
func ParseAllowed(l []string) (Allowed, error) {
	a := Allowed{addrs: map[netip.Addr]bool{}, ports: map[netip.AddrPort]bool{}}
	for _, e := range l {
		e = strings.TrimSpace(e)
		if ap, err := netip.ParseAddrPort(e); err == nil && ap.Port() != 0 {
			a.ports[netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())] = true
		} else if ad, err := netip.ParseAddr(e); err == nil {
			a.addrs[ad.Unmap()] = true
		} else if p, err := netip.ParsePrefix(e); err == nil {
			a.prefixes = append(a.prefixes, p.Masked())
		} else {
			return a, fmt.Errorf("%q: an address, an address:port or a prefix (10.1.2.3, 10.1.2.3:1235, 10.1.2.0/24)", e)
		}
	}
	return a, nil
}

func (a Allowed) has(ap netip.AddrPort) bool {
	if a.ports[ap] || a.addrs[ap.Addr()] {
		return true
	}
	for _, p := range a.prefixes {
		if p.Contains(ap.Addr()) {
			return true
		}
	}
	return false
}

// metadata are cloud instance-metadata services outside link-local.
var metadata = []netip.Addr{netip.MustParseAddr("fd00:ec2::254")}

// cgnat is RFC 6598's shared address space: a provider's internal
// network, private to the Controller.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

var (
	nat64      = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour  = netip.MustParsePrefix("2002::/16")
)

// Personal is a user's own connector's guard: a public address, or a
// private one (loopback, RFC 1918, ULA, 100.64/10) the admin listed;
// never a link-local, multicast or unspecified address, nor a cloud's
// metadata service, whatever the list says.
func (a Allowed) Personal() Guard {
	return a.Guard("a personal connector", "AI › Private addresses their connectors may reach")
}

// Guard is the same for who - what someone other than an admin makes the
// Controller reach -, the list of private addresses being at where.
func (a Allowed) Guard(who, where string) Guard {
	return func(ap netip.AddrPort) error {
		ip := ap.Addr().Unmap()
		// NAT64 (RFC 6052, 8215) and 6to4 carry an IPv4 address a
		// gateway reaches: that one is checked.
		if b := ip.As16(); ip.Is6() && (nat64.Contains(ip) || nat64Local.Contains(ip)) {
			ip = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		} else if ip.Is6() && sixToFour.Contains(ip) {
			ip = netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
		}
		switch {
		case ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast(), ip.IsMulticast(), ip.IsUnspecified(), slicesContains(metadata, ip),
			ip.Is4() && ip.As4() == [4]byte{255, 255, 255, 255}:
			return fmt.Errorf("%s may not reach %s", who, ip)
		case ip.IsLoopback(), ip.IsPrivate(), cgnat.Contains(ip), !ip.IsGlobalUnicast():
			if a.has(netip.AddrPortFrom(ip, ap.Port())) {
				return nil
			}
			return fmt.Errorf("%s is a private address: an admin must list it (%s)", netip.AddrPortFrom(ip, ap.Port()), where)
		}
		return nil
	}
}

func slicesContains(l []netip.Addr, a netip.Addr) bool {
	for _, v := range l {
		if v == a {
			return true
		}
	}
	return false
}
