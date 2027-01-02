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
	// Syslog is what the daemon hears, nil when the policy has it listen
	// to nothing.
	Syslog *GuardSyslog `json:"syslog,omitempty"`
}

// GuardSyslog is the daemon's syslog listener.
type GuardSyslog struct {
	// Listen is the address it listens on, over UDP and TCP.
	Listen string `json:"listen"`
	// Error is why it doesn't: the port is taken, the address isn't the
	// node's.
	Error string `json:"error,omitempty"`
	// Strangers are the lines and connections of senders no source
	// names: not read.
	Strangers uint64              `json:"strangers"`
	Sources   []GuardSyslogSource `json:"sources"`
}

// GuardSyslogSource is one source's lines as the daemon counted them.
type GuardSyslogSource struct {
	Name string `json:"name"`
	// Lines were read, Matched had a pattern match, Dropped came faster
	// than the daemon reads a source's.
	Lines     uint64    `json:"lines"`
	Matched   uint64    `json:"matched"`
	Dropped   uint64    `json:"dropped"`
	LastLine  time.Time `json:"last_line,omitzero"`
	LastMatch time.Time `json:"last_match,omitzero"`
}

// GuardMatch is one line a source's pattern matched: who sent it and
// when, and the address its "addr" group held, if it held one. Never the
// line: it names accounts.
type GuardMatch struct {
	Seq    uint64     `json:"seq"`
	Source string     `json:"source"`
	Sender netip.Addr `json:"sender"`
	At     time.Time  `json:"at"`
	Addr   netip.Addr `json:"addr,omitzero"`
}

// GuardMatches are the matches after one (GET /v1/syslog?after=&wait=):
// Next is what to ask after, Lost how many went by unread - the daemon
// keeps the last few thousand.
type GuardMatches struct {
	Matches []GuardMatch `json:"matches"`
	Next    uint64       `json:"next"`
	Lost    uint64       `json:"lost,omitempty"`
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
	// Via is how it comes (ViaDirect, ViaProxy, ViaPushed). Wanted: it is
	// a pushed one, and due - the daemon waits for it.
	Via    string `json:"via,omitempty"`
	Wanted bool   `json:"wanted,omitempty"`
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
	return g.send(g.client, method, path, nil, out)
}

func (g *Guard) send(client *http.Client, method, path string, content io.Reader, out any) error {
	req, err := http.NewRequest(method, "http://guard"+path, content)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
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
		if resp.StatusCode == http.StatusUnprocessableEntity {
			// What was given isn't a list: the giver's to put right.
			return fmt.Errorf("%w: %s", ErrInvalid, strings.TrimSpace(string(msg)))
		}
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

// putTimeout bounds the giving of a list, which comes at its sender's
// pace.
const putTimeout = 5 * time.Minute

// Put gives the daemon the content of a pushed list, as its host serves
// it: the daemon reads it. from is the address it was fetched from, ""
// when who gives it doesn't say.
func (g *Guard) Put(name, from string, content io.Reader) (GuardList, error) {
	client := *g.client
	client.Timeout = putTimeout
	var l GuardList
	return l, g.send(&client, http.MethodPut, "/v1/lists/"+url.PathEscape(name)+"?from="+url.QueryEscape(from), content, &l)
}

// PutFailure tells the daemon why a pushed list couldn't be fetched.
func (g *Guard) PutFailure(name, from, why string) error {
	return g.send(g.client, http.MethodPost, "/v1/lists/"+url.PathEscape(name)+"/failure?from="+url.QueryEscape(from), strings.NewReader(why), nil)
}

// Contains asks which lists hold addr.
func (g *Guard) Contains(addr netip.Addr) ([]string, error) {
	var c GuardContains
	err := g.call(http.MethodGet, "/v1/contains?address="+url.QueryEscape(addr.String()), &c)
	return c.Lists, err
}

// Matches asks for the lines matched after seq, waiting up to wait for
// one: the daemon answers as soon as a line matches.
func (g *Guard) Matches(after uint64, wait time.Duration) (GuardMatches, error) {
	var m GuardMatches
	err := g.call(http.MethodGet, fmt.Sprintf("/v1/syslog?after=%d&wait=%s", after, wait), &m)
	return m, err
}

// Reload has the daemon read its policy file again.
func (g *Guard) Reload() error { return g.call(http.MethodPost, "/v1/reload", nil) }

// Refresh has the daemon fetch a list now; "": every one.
func (g *Guard) Refresh(name string) error {
	return g.call(http.MethodPost, "/v1/refresh?name="+url.QueryEscape(name), nil)
}
