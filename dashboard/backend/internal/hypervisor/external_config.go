package hypervisor

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
)

// KindExternal is a platform of the operator's own, which speaks the
// Controller's external hypervisor API (docs/guide/external-hypervisor.md).
const KindExternal Kind = "external"

// ExternalConfig reaches an external hypervisor's API. Its bearer token
// isn't here: it's Hypervisor.TokenSecret, kept apart and never shown.
type ExternalConfig struct {
	// URL is the API's base: "https://platform.example.net/janus/v1".
	URL string `json:"url"`
	// Fingerprint pins the API's TLS certificate (SHA-256), once the
	// operator confirmed it. CACert, instead, is the CA that signs it.
	// Neither: not trusted yet.
	Fingerprint string `json:"fingerprint,omitempty"`
	CACert      string `json:"ca_cert,omitempty"`
	// Networks the machines may use, by the platform's own names.
	Networks []string `json:"networks"`
	// NamePrefix starts every virtual machine's name. Empty:
	// DefaultNamePrefix.
	NamePrefix string `json:"name_prefix,omitempty"`
}

// Prefix is the virtual machine name prefix to use.
func (c *ExternalConfig) Prefix() string {
	if c.NamePrefix != "" {
		return c.NamePrefix
	}
	return DefaultNamePrefix
}

// Base is the API's base URL, without a trailing slash.
func (c *ExternalConfig) Base() string { return strings.TrimRight(c.URL, "/") }

// Host is the name its certificate must have; Address, its host:port.
func (c *ExternalConfig) Host() string {
	u, err := url.Parse(c.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func (c *ExternalConfig) Address() string {
	u, err := url.Parse(c.URL)
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func (c *ExternalConfig) validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("API URL %q isn't https://host[:port][/path]", c.URL)
	}
	if len(c.Networks) == 0 {
		return errors.New("at least one network is required")
	}
	for _, n := range c.Networks {
		if !nameRe.MatchString(n) {
			return fmt.Errorf("network %q isn't a valid network name", n)
		}
	}
	if c.NamePrefix != "" && !prefixRe.MatchString(c.NamePrefix) {
		return fmt.Errorf("name prefix %q: letters, digits, '_', '.' and '-' only", c.NamePrefix)
	}
	if c.Fingerprint != "" && !hexColonsRe.MatchString(c.Fingerprint) {
		return fmt.Errorf("fingerprint %q isn't a SHA-256 fingerprint (AA:BB:...)", c.Fingerprint)
	}
	if c.CACert != "" {
		if _, err := ParseCACert(c.CACert); err != nil {
			return err
		}
	}
	return nil
}

func (c *ExternalConfig) clone() *ExternalConfig {
	n := *c
	n.Networks = slices.Clone(c.Networks)
	return &n
}
