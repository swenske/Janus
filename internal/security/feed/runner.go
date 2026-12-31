package feed

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/swenske/Janus/internal/security"
)

// Runner keeps a policy's lists fetched: each at its own pace, a failure
// tried again sooner, the last good content kept meanwhile.
type Runner struct {
	// Client fetches; UserAgent names the daemon to the lists' hosts.
	Client    *http.Client
	UserAgent string
	// Now is the clock; tests move it.
	Now func() time.Time

	mu     sync.Mutex
	policy string // the SHA-256 of the policy the lists come from
	lists  map[string]*entry
	order  []string
	wake   chan struct{}
}

type entry struct {
	list      security.List
	set       *Set
	etag      string
	modified  string
	fetchedAt time.Time
	next      time.Time
	err       string
	failures  int
	fetching  bool
}

// Fetch limits.
const (
	fetchTimeout = 2 * time.Minute
	// maxFetches bounds the lists fetched at once.
	maxFetches = 4
	// firstRetry is how long after a first failure a list is tried
	// again; it doubles, up to the list's own pace.
	firstRetry = time.Minute
)

// NewRunner makes a Runner with nothing to fetch.
func NewRunner(userAgent string) *Runner {
	return &Runner{
		Client: &http.Client{
			Timeout: fetchTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("more than 5 redirects")
				}
				return nil
			},
		},
		UserAgent: userAgent,
		Now:       time.Now,
		lists:     map[string]*entry{},
		wake:      make(chan struct{}, 1),
	}
}

// sameContent reports whether two lists hold the same thing once
// fetched: where it is and how it is read. A credential and the
// authority that vouches for the host say who may fetch it, not what it
// holds.
func sameContent(a, b security.List) bool {
	return a.URL == b.URL && a.Format == b.Format && a.Field == b.Field &&
		a.MaxEntriesOr() == b.MaxEntriesOr() &&
		(a.AllowPrivate || a.ActionOr() == security.ActionAllow) == (b.AllowPrivate || b.ActionOr() == security.ActionAllow)
}

// same reports whether two lists fetch and read the same thing: what a
// list holds doesn't change with its cause or its pace.
func same(a, b security.List) bool {
	ha, hb := "", ""
	if a.Header != nil {
		ha = a.Header.Name + "\n" + a.Header.Value
	}
	if b.Header != nil {
		hb = b.Header.Name + "\n" + b.Header.Value
	}
	return a.URL == b.URL && a.Format == b.Format && a.Field == b.Field && ha == hb && a.CACert == b.CACert &&
		a.MaxEntriesOr() == b.MaxEntriesOr() &&
		(a.AllowPrivate || a.ActionOr() == security.ActionAllow) == (b.AllowPrivate || b.ActionOr() == security.ActionAllow)
}

// SetPolicy gives the runner its lists: those it already has, unchanged,
// keep what was fetched; the others are fetched now.
func (r *Runner) SetPolicy(doc []byte, p *security.Policy) {
	sum := sha256.Sum256(doc)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.policy = hex.EncodeToString(sum[:])
	next := map[string]*entry{}
	r.order = r.order[:0]
	if p != nil && p.ModeOr() != security.ModeOff {
		for _, l := range p.Lists {
			if !l.On() {
				continue
			}
			e := r.lists[l.Name]
			switch {
			case e == nil || !sameContent(e.list, l):
				e = &entry{}
			case !same(e.list, l):
				// Another credential, another authority: fetched again
				// now, and what it held is kept until that fetch
				// succeeds - a credential mistyped must not empty a list.
				e = &entry{set: e.set, fetchedAt: e.fetchedAt}
			}
			e.list = l
			next[l.Name] = e
			r.order = append(r.order, l.Name)
		}
	}
	r.lists = next
	r.poke()
}

func (r *Runner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run fetches what is due until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		r.fetchDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-r.wake:
		}
	}
}

func (r *Runner) fetchDue(ctx context.Context) {
	now := r.Now()
	r.mu.Lock()
	running := 0
	for _, e := range r.lists {
		if e.fetching {
			running++
		}
	}
	var due []*entry
	for _, name := range r.order {
		e := r.lists[name]
		if e.fetching || now.Before(e.next) || running+len(due) >= maxFetches {
			continue
		}
		e.fetching = true
		due = append(due, e)
	}
	r.mu.Unlock()
	for _, e := range due {
		go r.fetch(ctx, e)
	}
}

// fetch gets one list and keeps it if it is one.
func (r *Runner) fetch(ctx context.Context, e *entry) {
	r.mu.Lock()
	l, etag, modified := e.list, e.etag, e.modified
	r.mu.Unlock()
	set, newETag, newModified, err := r.get(ctx, l, etag, modified)
	now := r.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	e.fetching = false
	pace := l.RefreshOr()
	switch {
	case err != nil:
		e.failures++
		e.err = err.Error()
		// Sooner than the list's pace, later each time: its host may be
		// down for a minute or for a week.
		retry := firstRetry << min(e.failures-1, 10)
		e.next = now.Add(min(retry, pace))
		log.Printf("list %s: %v - tried again at %s, the content of %s is kept", l.Name, err, e.next.Format(time.RFC3339), orNever(e.fetchedAt))
	case set == nil: // not modified
		e.failures, e.err = 0, ""
		e.fetchedAt = now
		e.next = now.Add(jitter(pace))
	default:
		e.failures, e.err = 0, ""
		changed := e.set == nil || e.set.Content != set.Content
		e.set, e.etag, e.modified, e.fetchedAt = set, newETag, newModified, now
		e.next = now.Add(jitter(pace))
		if changed {
			log.Printf("list %s: %d prefix(es), %d entr(ies) left out", l.Name, set.Len(), set.Skipped)
		}
	}
}

func orNever(t time.Time) string {
	if t.IsZero() {
		return "no fetch yet"
	}
	return t.Format(time.RFC3339)
}

// jitter spreads a pace by a twentieth: a fleet's nodes don't all ask a
// list's host in the same second.
func jitter(d time.Duration) time.Duration {
	return d + time.Duration(rand.Int64N(int64(d)/20+1)) //nolint:gosec // G404: a spread of fetch times, nothing to guess
}

// get fetches l; a nil set means the host says it hasn't changed.
func (r *Runner) get(ctx context.Context, l security.List, etag, modified string) (*Set, string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.URL, nil)
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set("User-Agent", r.UserAgent)
	req.Header.Set("Accept", "*/*")
	if l.Header != nil {
		req.Header.Set(l.Header.Name, l.Header.Value)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if modified != "" {
		req.Header.Set("If-Modified-Since", modified)
	}
	client := r.Client
	if l.CACert != "" {
		// A source of the operator's own: its authority, and no other.
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM([]byte(l.CACert))
		pinned := *r.Client
		pinned.Transport = &http.Transport{
			TLSClientConfig:       &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   20 * time.Second,
			ResponseHeaderTimeout: time.Minute,
			DisableKeepAlives:     true,
		}
		client = &pinned
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", "", fmt.Errorf("fetching %s: %v", l.Source(), cleanURLError(err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return nil, etag, modified, nil
	case resp.StatusCode != http.StatusOK:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, "", "", fmt.Errorf("fetching %s: its host answered %s", l.Source(), resp.Status)
	}
	set, err := Parse(resp.Body, l)
	if err != nil {
		return nil, "", "", fmt.Errorf("reading %s: %v", l.Source(), err)
	}
	if set.Len() == 0 && l.Format != "crowdsec" {
		// An empty list where there was one, or a page that isn't the
		// list: never taken for "nothing to block any more". A CrowdSec
		// that bans nobody says so in its own format: that is an answer.
		return nil, "", "", fmt.Errorf("reading %s: no address in it (%d entr(ies) left out)", l.Source(), set.Skipped)
	}
	return set, resp.Header.Get("ETag"), resp.Header.Get("Last-Modified"), nil
}

// cleanURLError is err without the URL *url.Error repeats: a list's URL
// may carry a token in its query.
func cleanURLError(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) {
		if inner := ue.Unwrap(); inner != nil {
			return inner
		}
	}
	return err
}

// Refresh has a list fetched now; "": every one. False: no such list.
func (r *Runner) Refresh(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	found := name == ""
	for n, e := range r.lists {
		if name == "" || n == name {
			e.next, e.etag, e.modified = time.Time{}, "", ""
			found = true
		}
	}
	r.poke()
	return found
}

// Status is the runner's lists, in the policy's order.
func (r *Runner) Status(version string) security.GuardStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := security.GuardStatus{Version: version, Policy: r.policy, Lists: []security.GuardList{}}
	for _, name := range r.order {
		e := r.lists[name]
		gl := security.GuardList{Name: name, FetchedAt: e.fetchedAt, NextFetch: e.next, Error: e.err}
		if e.set != nil {
			gl.Content, gl.Entries, gl.Skipped = e.set.Content, e.set.Len(), e.set.Skipped
		}
		st.Lists = append(st.Lists, gl)
	}
	return st
}

// Prefixes is a list's content; false: no such list, or nothing fetched.
func (r *Runner) Prefixes(name string) (security.GuardPrefixes, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.lists[name]
	if e == nil || e.set == nil {
		return security.GuardPrefixes{}, false
	}
	return security.GuardPrefixes{Content: e.set.Content, V4: e.set.V4, V6: e.set.V6}, true
}

// Contains names the lists that hold addr.
func (r *Runner) Contains(addr netip.Addr) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for _, name := range r.order {
		if r.lists[name].set.Contains(addr) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}
