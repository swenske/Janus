package feed

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/swenske/Janus/internal/security"
)

// transport is how a list is fetched when it isn't the daemon's ordinary
// way: under its own authority (caCert), through a proxy, or both.
func transport(caCert string, proxy *security.Proxy) *http.Transport {
	t := &http.Transport{
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   20 * time.Second,
		ResponseHeaderTimeout: time.Minute,
		DisableKeepAlives:     true,
	}
	if caCert != "" {
		// A source of the operator's own: its authority, and no other.
		t.TLSClientConfig.RootCAs = pool(caCert)
	}
	if proxy == nil {
		return t
	}
	u, err := url.Parse(proxy.URL)
	if err != nil { // checked with the policy
		return t
	}
	if proxy.Username != "" {
		u.User = url.UserPassword(proxy.Username, proxy.Password)
	}
	t.Proxy = http.ProxyURL(u)
	if u.Scheme == "https" {
		// With a proxy, DialTLSContext dials only the proxy: the list's
		// host, inside the tunnel, goes by TLSClientConfig above.
		cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}
		if proxy.CACert != "" {
			cfg.RootCAs = pool(proxy.CACert)
		}
		d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 20 * time.Second}, Config: cfg}
		t.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return d.DialContext(ctx, network, addr)
		}
	}
	return t
}

func pool(pem string) *x509.CertPool {
	p := x509.NewCertPool()
	p.AppendCertsFromPEM([]byte(pem))
	return p
}
