package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
)

// A tarball hack/upstream downloaded is taken from its cache only when
// it's the pinned one.
func TestCached(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "0123456789abcdef-haproxy-3.4.11.tar.gz"), []byte("tarball"), 0o600); err != nil {
		t.Fatal(err)
	}
	pin := knowledge.Pin{Branch: "3.4", Version: "3.4.11", SHA256: sha256Hex([]byte("tarball"))}
	if got := cached(pin, dir); string(got) != "tarball" {
		t.Errorf("cached = %q", got)
	}
	other := pin
	other.SHA256 = sha256Hex([]byte("another"))
	if got := cached(other, dir); got != nil {
		t.Errorf("a tarball that isn't the pinned one was taken: %q", got)
	}
	other = pin
	other.Version = "3.4.1"
	if got := cached(other, dir); got != nil {
		t.Errorf("another version's tarball was taken: %q", got)
	}
}

// A 429 is asked again, a 404 isn't.
func TestDownloadAsksAgain(t *testing.T) {
	old := busyWaits
	busyWaits = []time.Duration{0, 0}
	defer func() { busyWaits = old }()
	asked := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked[r.URL.Path]++
		switch {
		case r.URL.Path == "/busy" && asked["/busy"] < 3:
			w.WriteHeader(http.StatusTooManyRequests)
		case r.URL.Path == "/none":
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()
	if b, err := download(srv.URL + "/busy"); err != nil || string(b) != "ok" || asked["/busy"] != 3 {
		t.Errorf("busy: %q, %v after %d requests", b, err, asked["/busy"])
	}
	if _, err := download(srv.URL + "/none"); err == nil || asked["/none"] != 1 {
		t.Errorf("none: %v after %d requests", err, asked["/none"])
	}
}
