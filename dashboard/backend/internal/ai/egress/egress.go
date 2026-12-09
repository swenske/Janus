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
}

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
	u, _ := url.Parse(base)
	if o.Idle <= 0 {
		o.Idle = 2 * time.Minute
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = 64 << 20
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, addr)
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
		d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: cfg}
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
