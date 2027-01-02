package security

import (
	"crypto/x509"
	"fmt"
	"net/url"
	"strings"
)

// How a list reaches a node, for the nodes that don't reach the Internet
// themselves (docs/guide/security-extension.md "A node without
// Internet"): the policy's fetch says it for every list, a list's own
// via for that one.
const (
	// ViaDirect: the node fetches the list from its host itself.
	ViaDirect = "direct"
	// ViaProxy: through an HTTP(S) proxy.
	ViaProxy = "proxy"
	// ViaPushed: the node asks nobody. It says which lists it waits for,
	// and the Controller - or janusctl security list-put - gives them.
	ViaPushed = "pushed"
)

// ProxySecret names the proxy's password among a cluster's credentials,
// which are otherwise named for their list: no list can have this name.
const ProxySecret = "fetch.proxy" //nolint:gosec // G101: a name

// Fetch is how the lists reach the node.
type Fetch struct {
	// Via: "direct" (the default), "proxy" or "pushed".
	Via string `json:"via,omitempty"`
	// Proxy is the one of "proxy", a list's own via included.
	Proxy *Proxy `json:"proxy,omitempty"`
}

// Proxy is an HTTP proxy.
type Proxy struct {
	// URL: http://host:port, or https:// for one spoken to over TLS.
	URL string `json:"url"`
	// Username and Password sign in to it; the password is a secret.
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	// CACert is the authority (PEM) of an https:// proxy's certificate;
	// without it, the node's system store.
	CACert string `json:"ca_cert,omitempty"`
}

// ViaOf is how list l reaches the node.
func (p *Policy) ViaOf(l List) string {
	switch {
	case l.Via != "":
		return l.Via
	case p != nil && p.Fetch != nil && p.Fetch.Via != "":
		return p.Fetch.Via
	}
	return ViaDirect
}

// ProxyOf is the proxy list l is fetched through, nil when there is none.
func (p *Policy) ProxyOf(l List) *Proxy {
	if p == nil || p.Fetch == nil || p.ViaOf(l) != ViaProxy {
		return nil
	}
	return p.Fetch.Proxy
}

func checkVia(via string) string {
	switch via {
	case "", ViaDirect, ViaProxy, ViaPushed:
		return ""
	}
	return fmt.Sprintf("via %q: direct, proxy or pushed", via)
}

// checkFetch returns what is wrong with how the lists are fetched.
func (p *Policy) checkFetch() []string {
	var errs []string
	bad := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	if f := p.Fetch; f != nil {
		if msg := checkVia(f.Via); msg != "" {
			bad("fetch: %s", msg)
		}
		if f.Proxy != nil {
			if msg := f.Proxy.check(); msg != "" {
				bad("fetch: proxy: %s", msg)
			}
		}
	}
	if p.ViaOf(List{}) == ViaProxy && p.Fetch.Proxy == nil {
		bad("fetch: via proxy needs the proxy's url")
	}
	for _, l := range p.Lists {
		where := fmt.Sprintf("list %q", l.Name)
		if msg := checkVia(l.Via); msg != "" {
			bad("%s: %s", where, msg)
		}
		if l.Via == ViaProxy && (p.Fetch == nil || p.Fetch.Proxy == nil) {
			bad("%s: via proxy, and fetch names no proxy", where)
		}
		if l.Header != nil && p.ViaOf(l) == ViaPushed {
			bad("%s: it has a credential, which stays on the node: who pushes the list doesn't have it - give the list its own via, direct or proxy", where)
		}
	}
	return errs
}

func (x *Proxy) check() string {
	u, err := url.Parse(x.URL)
	switch {
	case err != nil || u.Hostname() == "":
		return fmt.Sprintf("url %q isn't one", x.URL)
	case u.Scheme != "http" && u.Scheme != "https":
		return fmt.Sprintf("url %q: http or https", x.URL)
	case u.User != nil:
		return "a credential in the URL would show to whoever reads the policy: put it in username and password"
	case strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "":
		return fmt.Sprintf("url %q: the host and the port only", x.URL)
	case x.Password != "" && x.Username == "":
		return "a password without a username"
	case strings.ContainsAny(x.Username, ":\r\n") || strings.ContainsAny(x.Password, "\r\n"):
		return "the username has no colon, and both are on one line"
	case x.CACert != "" && u.Scheme == "http":
		return "ca_cert means nothing for an http:// proxy"
	case x.CACert != "" && !x509.NewCertPool().AppendCertsFromPEM([]byte(x.CACert)):
		return "ca_cert holds no certificate (PEM)"
	}
	return ""
}

// withPassword is f with another password for its proxy.
func (f *Fetch) withPassword(password string) *Fetch {
	out, proxy := *f, *f.Proxy
	proxy.Password = password
	out.Proxy = &proxy
	return &out
}

// HasProxyPassword reports whether the policy's proxy takes a password.
func (p *Policy) HasProxyPassword() bool {
	return p != nil && p.Fetch != nil && p.Fetch.Proxy != nil && p.Fetch.Proxy.Password != ""
}

// SetProxyPassword gives the policy's proxy its password.
func (p *Policy) SetProxyPassword(password string) { p.Fetch = p.Fetch.withPassword(password) }
