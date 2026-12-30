package security

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// The extension's daemon, janus-guard, and janusd speak HTTP and JSON
// over a Unix socket of the daemon's (RunDir/guard.sock): the daemon
// answers, janusd asks. What crosses is addresses and counts, parsed and
// bounded on the daemon's side - never a list's text.

// Paths under the module's run directory.
const (
	// PolicyFile is the daemon's copy of the policy: what it fetches.
	PolicyFile = "policy.json"
	// SocketFile is the daemon's socket.
	SocketFile = "guard.sock"
)

// GuardStatus is the daemon's state (GET /v1/status).
type GuardStatus struct {
	Version string `json:"version"`
	// Policy is the SHA-256 of the policy file the daemon last read.
	Policy string      `json:"policy"`
	Lists  []GuardList `json:"lists"`
}

// GuardList is one list as the daemon has it.
type GuardList struct {
	Name string `json:"name"`
	// Content names what the list holds now: it changes when its
	// addresses do, and only then - a daemon that restarts and fetches
	// the same list gives the same.
	Content string `json:"content"`
	Entries int    `json:"entries"`
	// Skipped are the lines left out: not an address, private, too wide.
	Skipped   int       `json:"skipped"`
	FetchedAt time.Time `json:"fetched_at,omitzero"`
	NextFetch time.Time `json:"next_fetch,omitzero"`
	Error     string    `json:"error,omitempty"`
}

// GuardPrefixes is a list's content (GET /v1/lists/NAME).
type GuardPrefixes struct {
	Content string         `json:"content"`
	V4      []netip.Prefix `json:"v4"`
	V6      []netip.Prefix `json:"v6"`
}

// GuardContains names the lists that hold an address (GET
// /v1/contains?address=).
type GuardContains struct {
	Lists []string `json:"lists"`
}

// Guard is janusd's side of the daemon's socket.
type Guard struct {
	client *http.Client
}

// NewGuard speaks to the daemon listening on socket.
func NewGuard(socket string) *Guard {
	return &Guard{client: &http.Client{
		Timeout: 60 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
			MaxIdleConns:    2,
			IdleConnTimeout: 30 * time.Second,
		},
	}}
}

// maxAnswer bounds what janusd reads of one answer: a list of four
// million prefixes fits, a daemon gone wrong does not fill the memory.
const maxAnswer = 256 << 20

func (g *Guard) call(method, path string, out any) error {
	req, err := http.NewRequest(method, "http://guard"+path, nil)
	if err != nil {
		return err
	}
	resp, err := g.client.Do(req)
	if err != nil {
		// "Get http://guard/v1/status: dial unix ...: connect: no such
		// file": the daemon isn't up - said in its own words.
		if ue, ok := err.(*url.Error); ok {
			err = ue.Err
		}
		return fmt.Errorf("the security daemon doesn't answer: %v", err)
	}
	defer resp.Body.Close()
	body := io.LimitReader(resp.Body, maxAnswer)
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(body, 4<<10))
		return fmt.Errorf("the security daemon: %s", strings.TrimSpace(string(msg)))
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, body)
		return nil
	}
	return json.NewDecoder(body).Decode(out)
}

// Status asks the daemon what it has.
func (g *Guard) Status() (GuardStatus, error) {
	var st GuardStatus
	return st, g.call(http.MethodGet, "/v1/status", &st)
}

// List asks for one list's content.
func (g *Guard) List(name string) (GuardPrefixes, error) {
	var p GuardPrefixes
	return p, g.call(http.MethodGet, "/v1/lists/"+url.PathEscape(name), &p)
}

// Contains asks which lists hold addr.
func (g *Guard) Contains(addr netip.Addr) ([]string, error) {
	var c GuardContains
	err := g.call(http.MethodGet, "/v1/contains?address="+url.QueryEscape(addr.String()), &c)
	return c.Lists, err
}

// Reload has the daemon read its policy file again.
func (g *Guard) Reload() error { return g.call(http.MethodPost, "/v1/reload", nil) }

// Refresh has the daemon fetch a list now; "": every one.
func (g *Guard) Refresh(name string) error {
	return g.call(http.MethodPost, "/v1/refresh?name="+url.QueryEscape(name), nil)
}
