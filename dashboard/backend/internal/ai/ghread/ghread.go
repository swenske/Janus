// Package ghread reads the Janus project on GitHub for the AI
// assistant: its releases (with their notes), its issues and pull
// requests. Anonymous, like the Controller's own release check - the
// project is public - so GitHub's anonymous limits apply (60 calls an
// hour, 10 searches a minute, per address): answers are kept
// CacheFor. Never anything but api.github.com's answers for this
// repository.
package ghread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/swenske/Janus/internal/calver"
)

// Repo is the project.
const Repo = "swenske/Janus"

// API is the repository's API root; SearchAPI GitHub's issue search
// (variables for tests).
var (
	API       = "https://api.github.com/repos/" + Repo
	SearchAPI = "https://api.github.com/search/issues"
)

// CacheFor is how long an answer is reused.
const CacheFor = 10 * time.Minute

// maxBody caps an answer: 100 releases with their notes stay far below.
const maxBody = 8 << 20

// ErrNotFound: no such release, issue or pull request.
var ErrNotFound = errors.New("not found on GitHub")

// Client reads GitHub. The zero value isn't usable: New.
type Client struct {
	HTTP *http.Client
	now  func() time.Time

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	at   time.Time
	body []byte
}

// New is a client with its own cache.
func New() *Client {
	return &Client{HTTP: &http.Client{Timeout: 20 * time.Second}, now: time.Now, cache: map[string]cached{}}
}

// Default is the Controller's.
var Default = New()

func (c *Client) get(ctx context.Context, u string, v any) error {
	c.mu.Lock()
	if e, ok := c.cache[u]; ok && c.now().Sub(e.at) < CacheFor {
		c.mu.Unlock()
		return json.Unmarshal(e.body, v)
	}
	c.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("GitHub: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		if resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.StatusCode == http.StatusTooManyRequests {
			return errors.New("GitHub's limit for this Controller's address is reached (anonymous calls) - try again later")
		}
		return errors.New("GitHub refused the call: " + resp.Status)
	case resp.StatusCode != http.StatusOK:
		return errors.New("GitHub answered " + resp.Status)
	case len(body) > maxBody:
		return errors.New("GitHub's answer is too big")
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("GitHub's answer: %w", err)
	}
	c.mu.Lock()
	for k, e := range c.cache {
		if c.now().Sub(e.at) >= CacheFor {
			delete(c.cache, k)
		}
	}
	c.cache[u] = cached{at: c.now(), body: body}
	c.mu.Unlock()
	return nil
}

// Release is a published release.
type Release struct {
	Tag        string `json:"tag_name"`
	Name       string `json:"name"`
	URL        string `json:"html_url"`
	Published  string `json:"published_at"`
	Prerelease bool   `json:"prerelease"`
	Draft      bool   `json:"draft"`
	Body       string `json:"body"`
}

// Releases are the newest 100, newest version first, drafts left out.
func (c *Client) Releases(ctx context.Context) ([]Release, error) {
	var all []Release
	if err := c.get(ctx, API+"/releases?per_page=100", &all); err != nil {
		return nil, err
	}
	out := all[:0]
	for _, r := range all {
		if !r.Draft {
			out = append(out, r)
		}
	}
	calver.SortNewestFirst(out, func(r Release) string { return r.Tag })
	return out, nil
}

// Release is one by tag - "latest" the newest release, "prerelease"
// the newest pre-release.
func (c *Client) Release(ctx context.Context, tag string) (Release, error) {
	rs, err := c.Releases(ctx)
	if err != nil {
		return Release{}, err
	}
	tag = strings.TrimSpace(tag)
	if tag != "" && tag[0] != 'v' && tag != "latest" && tag != "prerelease" {
		tag = "v" + tag
	}
	for _, r := range rs {
		switch {
		case tag == "latest" && !r.Prerelease,
			tag == "prerelease" && r.Prerelease,
			r.Tag == tag:
			return r, nil
		}
	}
	if tag == "latest" || tag == "prerelease" {
		return Release{}, ErrNotFound
	}
	// Older than the newest 100.
	var r Release
	if err := c.get(ctx, API+"/releases/tags/"+url.PathEscape(tag), &r); err != nil {
		return Release{}, err
	}
	if r.Draft {
		return Release{}, ErrNotFound
	}
	return r, nil
}

// Item is an issue or a pull request.
type Item struct {
	Number   int
	PR       bool
	Title    string
	State    string // open, closed, merged
	URL      string
	Author   string
	Labels   []string
	Created  string
	Closed   string
	Comments int
	Body     string
}

type ghItem struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
	URL    string `json:"html_url"`
	User   struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Created  string `json:"created_at"`
	Closed   string `json:"closed_at"`
	Comments int    `json:"comments"`
	Body     string `json:"body"`
	PR       *struct {
		Merged string `json:"merged_at"`
	} `json:"pull_request"`
}

func (g ghItem) item() Item {
	it := Item{Number: g.Number, Title: g.Title, State: g.State, URL: g.URL, Author: g.User.Login,
		Created: g.Created, Closed: g.Closed, Comments: g.Comments, Body: g.Body, PR: g.PR != nil}
	if g.PR != nil && g.PR.Merged != "" {
		it.State = "merged"
	}
	for _, l := range g.Labels {
		it.Labels = append(it.Labels, l.Name)
	}
	return it
}

// Item is issue or pull request n.
func (c *Client) Item(ctx context.Context, n int) (Item, error) {
	if n <= 0 {
		return Item{}, ErrNotFound
	}
	var g ghItem
	if err := c.get(ctx, API+"/issues/"+strconv.Itoa(n), &g); err != nil {
		return Item{}, err
	}
	return g.item(), nil
}

// Search finds issues and pull requests: kind "issue", "pr" or both,
// state "open", "closed" or both. Their bodies are left out.
func (c *Client) Search(ctx context.Context, words, kind, state string, limit int) (items []Item, total int, err error) {
	q := strings.TrimSpace(words) + " repo:" + Repo
	switch kind {
	case "issue":
		q += " is:issue"
	case "pr":
		q += " is:pr"
	}
	switch state {
	case "open", "closed":
		q += " state:" + state
	}
	var res struct {
		Total int      `json:"total_count"`
		Items []ghItem `json:"items"`
	}
	v := url.Values{"q": {q}, "per_page": {strconv.Itoa(limit)}}
	if err := c.get(ctx, SearchAPI+"?"+v.Encode(), &res); err != nil {
		return nil, 0, err
	}
	for _, g := range res.Items {
		it := g.item()
		it.Body = ""
		items = append(items, it)
	}
	return items, res.Total, nil
}
