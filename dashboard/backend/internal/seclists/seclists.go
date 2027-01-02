// Package seclists gives the security extension's lists to the nodes that
// don't reach the Internet (docs/guide/security-extension.md "A node
// without Internet"): a node whose policy has its lists pushed says which
// ones it waits for, and the Controller fetches each once for every node
// that wants it. It reads nothing of a list: the node does, as when it
// fetches one itself.
//
// What to fetch comes from the nodes' policies, which an operator writes:
// the Controller is never led to an address of its own network that way
// (egress.Allowed), unless an admin listed it.
package seclists

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/egress"
)

// Settings are the Controller's (<data>/security/lists.json): off until
// an admin turns them on.
type Settings struct {
	Enabled bool `json:"enabled"`
	// PrivateAddresses are those of the Controller's networks a list may
	// come from: 10.1.2.3, 10.1.2.3:8080, 10.1.2.0/24. Public ones need
	// no entry.
	PrivateAddresses []string `json:"private_addresses,omitempty"`
}

const settingsFile = "lists.json"

// Check returns what is wrong with the settings.
func (s Settings) Check() error {
	if len(s.PrivateAddresses) > 100 {
		return errors.New("private_addresses: 100 at most")
	}
	if _, err := egress.ParseAllowed(s.PrivateAddresses); err != nil {
		return fmt.Errorf("private_addresses: %w", err)
	}
	return nil
}

// Load reads dir's settings; none saved: off.
func Load(dir string) (Settings, error) {
	var s Settings
	data, err := os.ReadFile(filepath.Join(dir, settingsFile))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	if err != nil {
		return s, fmt.Errorf("%s: %w", settingsFile, err)
	}
	return s, nil
}

// Save writes them.
func Save(dir string, s Settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, settingsFile)
	if err := os.WriteFile(path+".tmp", append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// Node is one node of the fleet.
type Node struct{ ID, Name string }

// Want is a list a node waits for.
type Want struct {
	Name string
	// URL and CACert are the policy's; Source is the URL as it may be
	// shown, without what its query holds.
	URL, CACert, Source string
	// Refresh is the list's pace.
	Refresh time.Duration
}

// Nodes is the fleet, as the engine reaches it.
type Nodes interface {
	List() []Node
	// Wanted are the lists n waits for; ErrNothing: it has none to give.
	Wanted(ctx context.Context, n Node) ([]Want, error)
	// Put gives n a list, and says how many prefixes it kept.
	Put(ctx context.Context, n Node, w Want, content []byte) (uint32, error)
	// PutFailure tells n why it couldn't be fetched.
	PutFailure(ctx context.Context, n Node, w Want, why string) error
}

// ErrNothing: the node has no list to be given - no extension, or a
// release that fetches its lists itself.
var ErrNothing = errors.New("no list to give")

// Bounds.
const (
	// MaxList is the largest list passed on, as its host serves it.
	MaxList = 32 << 20
	// maxKept bounds the copies kept between two rounds.
	maxKept = 64 << 20
	// failureKept is how long a failure answers for a list: the nodes
	// that want it don't each have its host asked again.
	failureKept  = time.Minute
	fetchTimeout = 2 * time.Minute
	nodesAtOnce  = 8
	listsAtOnce  = 4
)

// Source is a list as the settings page shows it: where it comes from,
// when it was last fetched, and who got it.
type Source struct {
	Source  string     `json:"source"`
	Fetched *time.Time `json:"fetched,omitempty"`
	Bytes   int        `json:"bytes,omitempty"`
	Error   string     `json:"error,omitempty"`
	// Nodes are those it was given to, by name.
	Nodes map[string]Given `json:"nodes"`
}

// Given is one list given to one node.
type Given struct {
	List    string    `json:"list"`
	At      time.Time `json:"at"`
	Entries uint32    `json:"entries"`
	Error   string    `json:"error,omitempty"`
}

// key is what makes two nodes' lists the same.
type key struct{ url, ca string }

type copied struct {
	content  []byte
	err      error
	at       time.Time
	etag     string
	modified string
}

// Engine gives the lists.
type Engine struct {
	Nodes     Nodes
	UserAgent string
	Log       func(format string, a ...any)
	Now       func() time.Time

	mu      sync.Mutex
	copies  map[key]*copied
	sources map[key]*Source
}

// New makes an engine over nodes.
func New(nodes Nodes) *Engine {
	return &Engine{Nodes: nodes, UserAgent: "janus-controller", Log: func(string, ...any) {}, Now: time.Now, copies: map[key]*copied{}, sources: map[key]*Source{}}
}

// Status is the lists given since the Controller started, by source.
func (e *Engine) Status() []Source {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Source, 0, len(e.sources))
	for _, s := range e.sources {
		c := *s
		c.Nodes = make(map[string]Given, len(s.Nodes))
		for n, g := range s.Nodes {
			c.Nodes[n] = g
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b Source) int { return cmp.Compare(a.Source, b.Source) })
	return out
}

// Forget drops what was fetched: the settings went off.
func (e *Engine) Forget() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.copies, e.sources = map[key]*copied{}, map[key]*Source{}
}

type asked struct {
	node Node
	want Want
}

// Round asks every node what it waits for, and gives it.
func (e *Engine) Round(ctx context.Context, set Settings) {
	if !set.Enabled {
		return
	}
	allowed, err := egress.ParseAllowed(set.PrivateAddresses)
	if err != nil {
		e.Log("security lists: %v", err)
		return
	}
	var mu sync.Mutex
	wanted := map[key][]asked{}
	each(nodesAtOnce, e.Nodes.List(), func(n Node) {
		// A node that doesn't answer says so on its own page; it is
		// asked again at the next round.
		list, err := e.Nodes.Wanted(ctx, n)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, w := range list {
			k := key{w.URL, w.CACert}
			wanted[k] = append(wanted[k], asked{n, w})
		}
	})
	keys := make([]key, 0, len(wanted))
	for k := range wanted {
		keys = append(keys, k)
	}
	guard := allowed.Guard("a list", "Settings › Lists for the nodes without Internet")
	each(listsAtOnce, keys, func(k key) { e.give(ctx, k, wanted[k], guard) })
}

// give fetches one list, or takes the copy kept of it, for the nodes
// that want it.
func (e *Engine) give(ctx context.Context, k key, to []asked, guard egress.Guard) {
	pace := to[0].want.Refresh
	for _, a := range to {
		pace = min(pace, a.want.Refresh)
	}
	c := e.copyOf(ctx, k, pace, guard)
	each(nodesAtOnce, to, func(a asked) {
		g := Given{List: a.want.Name}
		if c.err != nil {
			// The node says it on its list, and waits longer each time.
			g.Error = c.err.Error()
			if err := e.Nodes.PutFailure(ctx, a.node, a.want, "the Controller couldn't fetch it: "+g.Error); err != nil {
				g.Error = err.Error()
			}
		} else if n, err := e.Nodes.Put(ctx, a.node, a.want, c.content); err != nil {
			g.Error = err.Error()
			e.Log("security lists: %s: list %s (%s): %v", a.node.Name, a.want.Name, a.want.Source, err)
		} else {
			g.Entries = n
		}
		g.At = e.Now().UTC()
		e.mu.Lock()
		defer e.mu.Unlock()
		if s := e.sources[k]; s != nil {
			s.Nodes[a.node.Name] = g
		}
	})
}

// copyOf is the list at k, no older than half its pace: what the nodes
// that want it in turn all get.
func (e *Engine) copyOf(ctx context.Context, k key, pace time.Duration, guard egress.Guard) *copied {
	e.mu.Lock()
	was := e.copies[k]
	e.mu.Unlock()
	now := e.Now()
	if was != nil && (was.err == nil && now.Sub(was.at) < pace/2 || was.err != nil && now.Sub(was.at) < failureKept) {
		return was
	}
	c := e.fetch(ctx, k, was, guard)
	c.at = now
	if c.err != nil {
		e.Log("security lists: %s: %v", shown(k.url), c.err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.copies[k] = c
	e.trim(k)
	s := e.sources[k]
	if s == nil {
		s = &Source{Source: shown(k.url), Nodes: map[string]Given{}}
		e.sources[k] = s
	}
	s.Error = ""
	if c.err != nil {
		s.Error = c.err.Error()
	} else {
		at := now.UTC()
		s.Fetched, s.Bytes = &at, len(c.content)
	}
	return c
}

// trim forgets the oldest copies once they are too much together, never
// the one just made; mu is held.
func (e *Engine) trim(keep key) {
	for {
		total, oldest := 0, keep
		for k, c := range e.copies {
			total += len(c.content)
			if k != keep && (oldest == keep || c.at.Before(e.copies[oldest].at)) {
				oldest = k
			}
		}
		if oldest == keep || total <= maxKept && len(e.copies) <= 1000 {
			return
		}
		delete(e.copies, oldest)
		if len(e.sources) > 1000 {
			delete(e.sources, oldest)
		}
	}
}

func (e *Engine) fetch(ctx context.Context, k key, was *copied, guard egress.Guard) *copied {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	fail := func(err error) *copied {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL may hold a secret in its query
		}
		return &copied{err: fmt.Errorf("fetching %s: %w", shown(k.url), err)}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("User-Agent", e.UserAgent)
	if was != nil && was.err == nil {
		if was.etag != "" {
			req.Header.Set("If-None-Match", was.etag)
		}
		if was.modified != "" {
			req.Header.Set("If-Modified-Since", was.modified)
		}
	}
	resp, err := client(k.ca, guard).Do(req)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified && was != nil && was.err == nil {
		return &copied{content: was.content, etag: was.etag, modified: was.modified}
	}
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Errorf("its host answered %s", resp.Status))
	}
	content, err := io.ReadAll(io.LimitReader(resp.Body, MaxList+1))
	if err != nil {
		return fail(err)
	}
	if len(content) > MaxList {
		return fail(fmt.Errorf("over %d MiB", MaxList>>20))
	}
	return &copied{content: content, etag: resp.Header.Get("ETag"), modified: resp.Header.Get("Last-Modified")}
}

// client fetches from public addresses, and the listed private ones: the
// address is checked as it is dialed, redirects included. Through no
// proxy, which would dial in its place.
func client(ca string, guard egress.Guard) *http.Client {
	d := &net.Dialer{Timeout: 20 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		return guard(netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()))
	}}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "" {
		cfg.RootCAs = x509.NewCertPool()
		cfg.RootCAs.AppendCertsFromPEM([]byte(ca))
	}
	return &http.Client{Transport: &http.Transport{
		DialContext: d.DialContext, TLSClientConfig: cfg, TLSHandshakeTimeout: 20 * time.Second,
		ResponseHeaderTimeout: time.Minute, DisableKeepAlives: true,
	}}
}

// shown is a URL without what may be secret in it.
func shown(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "the list"
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	return u.String()
}

// each runs f over items, n at a time.
func each[T any](n int, items []T, f func(T)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, n)
	for _, it := range items {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f(it)
		})
	}
	wg.Wait()
}
