package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// manyReleases is a GitHub of n releases, newest first, each with a
// catalog GitHub takes delay to serve: the newest offers "fresh", the
// oldest "vintage" too. gets counts the catalogs fetched.
func manyReleases(t *testing.T, n int, delay time.Duration, gets *atomic.Int32) *app {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("GET /repos/swenske/Janus/releases", func(w http.ResponseWriter, _ *http.Request) {
		var rels []map[string]any
		for i := range n {
			tag := fmt.Sprintf("v2026.11.%02d", 30-i)
			rels = append(rels, map[string]any{"tag_name": tag, "assets": []map[string]string{
				{"name": "schematic-catalog.json", "browser_download_url": srv.URL + "/dl/" + tag + "/schematic-catalog.json"}}})
		}
		_ = json.NewEncoder(w).Encode(rels)
	})
	mux.HandleFunc("GET /dl/{tag}/schematic-catalog.json", func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		time.Sleep(delay)
		tag := r.PathValue("tag")
		exts := `{"name":"fresh","version":"1","arches":["amd64"]}`
		if tag == fmt.Sprintf("v2026.11.%02d", 30-n+1) {
			exts += `,{"name":"vintage","version":"1","arches":["amd64"]}`
		}
		_, _ = fmt.Fprintf(w, `{"version":%q,"extensions":[%s]}`, tag, exts)
	})
	st, err := newStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &app{store: st, gh: newGitHub(srv.URL, "swenske/Janus", "", "schematic-build.yml"), builds: newBuildLimiter()}
}

// Registering a schematic the newest release settles reads its catalog
// alone; one only an older release offers reads the others together -
// thirty catalogs one by one took a restarted site 10.5 s, and the
// Controller gave up on it (#916).
func TestCheckKnownReadsWhatItNeeds(t *testing.T) {
	const n, delay = 30, 50 * time.Millisecond
	var gets atomic.Int32
	a := manyReleases(t, n, delay, &gets)
	mux := http.NewServeMux()
	a.routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"extensions":["fresh"]}}`, nil); code != 201 {
		t.Fatalf("fresh: %d", code)
	}
	if got := gets.Load(); got != 1 {
		t.Errorf("fresh: %d catalogs read, want the newest only", got)
	}

	start := time.Now()
	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"extensions":["fresh","vintage"]}}`, nil); code != 201 {
		t.Fatalf("vintage: %d", code)
	}
	if took, serial := time.Since(start), time.Duration(n-1)*delay; took > serial/2 {
		t.Errorf("vintage took %s: the older catalogs were read one by one (%s)", took, serial)
	}
	if got := gets.Load(); got != n {
		t.Errorf("vintage: %d catalogs read, want %d", got, n)
	}

	var e struct {
		Error string `json:"error"`
	}
	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"extensions":["nowhere"]}}`, &e); code != 400 || !strings.Contains(e.Error, `no release offers the extension "nowhere"`) {
		t.Errorf("nowhere: %d %q", code, e.Error)
	}
}

// logTrouble logs the API answers that went wrong - a 5xx with its
// error, a slow one, one whose client had gone - and nothing else (#916:
// the factory's journal had no line of a request a Controller gave up
// on).
func TestLogTrouble(t *testing.T) {
	out := &lockedBuffer{}
	prev := log.Writer()
	log.SetOutput(out)
	t.Cleanup(func() { log.SetOutput(prev) })
	prevSlow := slowAnswer
	slowAnswer = 100 * time.Millisecond
	t.Cleanup(func() { slowAnswer = prevSlow })

	released := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/fine", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]string{}) })
	mux.HandleFunc("GET /api/v1/broken", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusBadGateway, "GitHub release v2: 502 Bad Gateway")
	})
	mux.HandleFunc("GET /api/v1/slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		writeJSON(w, 200, map[string]string{})
	})
	mux.HandleFunc("POST /api/v1/abandoned", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body) // as handlePostSchematic: net/http sees a client go only once the body is read
		<-r.Context().Done()      // the client gives up first
		writeJSON(w, http.StatusCreated, map[string]string{})
		close(released)
	})
	mux.HandleFunc("GET /docs/broken", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", 500) })
	srv := httptest.NewServer(logTrouble(mux))
	t.Cleanup(srv.Close)

	for _, p := range []string{"/api/v1/fine", "/api/v1/broken", "/api/v1/slow", "/docs/broken"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	client := &http.Client{Timeout: 50 * time.Millisecond}
	if _, err := client.Post(srv.URL+"/api/v1/abandoned", "application/json", strings.NewReader("{}")); err == nil {
		t.Fatal("the abandoned request was answered")
	}
	select {
	case <-released:
	case <-time.After(10 * time.Second):
		t.Fatal("the abandoned request's handler never saw its client go")
	}
	// Its line is written once the handler has returned.
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(out.String(), "/api/v1/abandoned") && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	logged := out.String()
	for _, want := range []string{
		"GET /api/v1/broken: 502 in ",
		"(GitHub release v2: 502 Bad Gateway)",
		"GET /api/v1/slow: 200 in ",
		"POST /api/v1/abandoned: 201 in ",
		" - its client had gone",
	} {
		if !strings.Contains(logged, want) {
			t.Errorf("log lacks %q:\n%s", want, logged)
		}
	}
	for _, not := range []string{"/api/v1/fine", "/docs/broken"} {
		if strings.Contains(logged, not) {
			t.Errorf("log has %s:\n%s", not, logged)
		}
	}
}

// lockedBuffer is a log output the test reads while servers write it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
