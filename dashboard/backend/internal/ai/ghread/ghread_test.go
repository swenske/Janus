package ghread

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGitHub answers the calls ghread makes.
func fakeGitHub(t *testing.T) (*Client, *atomic.Int32, *string) {
	t.Helper()
	calls := &atomic.Int32{}
	lastQ := new(string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/x/releases":
			_, _ = w.Write([]byte(`[
				{"tag_name":"v2026.12.09","name":"Janus v2026.12.09","html_url":"https://github.com/swenske/Janus/releases/tag/v2026.12.09","published_at":"2026-12-09T08:00:00Z","body":"notes 09"},
				{"tag_name":"v2026.12.09-3","name":"Janus v2026.12.09-3 (Alpha) - pre-release","prerelease":true,"published_at":"2026-12-09T18:03:00Z","body":"notes 09-3"},
				{"tag_name":"v2026.12.10","draft":true,"body":"draft"},
				{"tag_name":"v2026.12.08-2","name":"Janus v2026.12.08-2","published_at":"2026-12-08T13:00:00Z","body":"notes 08-2"}]`))
		case "/repos/x/releases/tags/v2026.01.01":
			_, _ = w.Write([]byte(`{"tag_name":"v2026.01.01","name":"old","body":"old notes"}`))
		case "/repos/x/issues/826":
			_, _ = w.Write([]byte(`{"number":826,"title":"ai: chat","state":"closed","html_url":"https://github.com/swenske/Janus/pull/826",
				"user":{"login":"swenske"},"labels":[{"name":"ai"}],"created_at":"2026-12-09T10:00:00Z","closed_at":"2026-12-09T12:00:00Z",
				"comments":2,"body":"the panel","pull_request":{"merged_at":"2026-12-09T12:00:00Z"}}`))
		case "/repos/x/issues/5":
			_, _ = w.Write([]byte(`{"number":5,"title":"bug","state":"open","user":{"login":"someone"},"body":"it breaks"}`))
		case "/search":
			*lastQ = r.URL.Query().Get("q")
			_, _ = w.Write([]byte(`{"total_count":1,"items":[{"number":5,"title":"bug","state":"open","body":"long body"}]}`))
		case "/repos/x/issues/6":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	oldAPI, oldSearch := API, SearchAPI
	API, SearchAPI = srv.URL+"/repos/x", srv.URL+"/search"
	t.Cleanup(func() { API, SearchAPI = oldAPI, oldSearch })
	return New(), calls, lastQ
}

func TestReleases(t *testing.T) {
	c, calls, _ := fakeGitHub(t)
	ctx := context.Background()
	rs, err := c.Releases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var tags []string
	for _, r := range rs {
		tags = append(tags, r.Tag)
	}
	if got := strings.Join(tags, " "); got != "v2026.12.09-3 v2026.12.09 v2026.12.08-2" {
		t.Fatalf("releases %s: newest first, no draft", got)
	}
	for tag, want := range map[string]string{
		"latest": "notes 09", "prerelease": "notes 09-3", "v2026.12.08-2": "notes 08-2", "2026.12.08-2": "notes 08-2",
		"v2026.01.01": "old notes", // older than the list: asked by tag
	} {
		r, err := c.Release(ctx, tag)
		if err != nil || r.Body != want {
			t.Errorf("Release(%q) = %q, %v; want %q", tag, r.Body, err, want)
		}
	}
	if _, err := c.Release(ctx, "v2026.12.10"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a draft: %v", err)
	}
	if _, err := c.Release(ctx, "v1999.01.01"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such release: %v", err)
	}
	// The list is fetched once in CacheFor.
	before := calls.Load()
	_, _ = c.Releases(ctx)
	if calls.Load() != before {
		t.Error("the list was fetched again within CacheFor")
	}
	c.now = func() time.Time { return time.Now().Add(CacheFor + time.Second) }
	_, _ = c.Releases(ctx)
	if calls.Load() != before+1 {
		t.Error("the list wasn't fetched again after CacheFor")
	}
}

func TestItemAndSearch(t *testing.T) {
	c, _, lastQ := fakeGitHub(t)
	ctx := context.Background()
	it, err := c.Item(ctx, 826)
	if err != nil {
		t.Fatal(err)
	}
	if !it.PR || it.State != "merged" || it.Author != "swenske" || len(it.Labels) != 1 || it.Comments != 2 {
		t.Errorf("PR 826: %+v", it)
	}
	if it, _ := c.Item(ctx, 5); it.PR || it.State != "open" {
		t.Errorf("issue 5: %+v", it)
	}
	if _, err := c.Item(ctx, 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("no #7: %v", err)
	}
	if _, err := c.Item(ctx, 6); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("rate limited: %v", err)
	}
	items, total, err := c.Search(ctx, "timeout reload", "issue", "open", 5)
	if err != nil || total != 1 || len(items) != 1 || items[0].Body != "" {
		t.Fatalf("search: %+v %d %v", items, total, err)
	}
	if *lastQ != "timeout reload repo:swenske/Janus is:issue state:open" {
		t.Errorf("query %q", *lastQ)
	}
}
