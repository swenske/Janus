package nodeproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swenske/Janus/internal/schematic"
)

func TestMirrorFor(t *testing.T) {
	for _, c := range []struct{ factory, flag, want string }{
		{DefaultImageFactory, "auto", DefaultImageFactoryMirror},
		{DefaultImageFactory + "/", "auto", DefaultImageFactoryMirror},
		{"https://factory.example", "auto", ""}, // another factory: its own mirror, if any, is named
		{DefaultImageFactory, "", ""},
		{"https://factory.example", "https://mirror.example/", "https://mirror.example"},
	} {
		if got := MirrorFor(c.factory, c.flag); got != c.want {
			t.Errorf("MirrorFor(%q, %q) = %q, want %q", c.factory, c.flag, got, c.want)
		}
	}
}

// fakeMirror answers like the site in mirror mode: GETs only - it never
// registers a schematic nor builds one.
func fakeMirror(t *testing.T, calls *atomic.Int32, status int, updateBody, imageBody string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("the mirror got a %s %s", r.Method, r.URL.Path)
			http.Error(w, "read only", http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(status)
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/updates/"):
			_, _ = io.WriteString(w, updateBody)
		case strings.HasPrefix(r.URL.Path, "/api/v1/images/"):
			_, _ = io.WriteString(w, imageBody)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// resetMirror also seeds the release list: checkUpdate would fetch
// GitHub's, and keep real releases' security.json for the next tests.
func resetMirror(t *testing.T, url string) {
	t.Helper()
	seedRelease(t, &ReleaseInfo{TagName: "v2"})
	prev, prevTry := ImageFactoryMirrorURL, factoryTryTimeout
	ImageFactoryMirrorURL, factoryTryTimeout = url, 300*time.Millisecond
	factoryDownLog.answered()
	t.Cleanup(func() {
		ImageFactoryMirrorURL, factoryTryTimeout = prev, prevTry
		factoryDownLog.answered()
	})
}

// A factory that can't be reached - 5xx, no answer in time, nothing
// listening - leaves the update to its mirror, said so.
func TestCheckUpdateFromMirror(t *testing.T) {
	node := nodeWith("node-exporter")
	body := `{"schematic":"` + node.SchematicId + `","version":"v2","bundle_url":"https://mirror.invalid/image/x/v2/amd64","sha256":"abc","state":"ready"}`
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for name, factory := range map[string]http.HandlerFunc{
		"503": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "no server", http.StatusServiceUnavailable)
		},
		"timeout": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		},
		"closed": nil,
	} {
		t.Run(name, func(t *testing.T) {
			url := closed.URL
			if factory != nil {
				srv := httptest.NewServer(factory)
				t.Cleanup(srv.Close)
				url = srv.URL
			}
			var calls atomic.Int32
			resetFactory(t, url)
			resetMirror(t, fakeMirror(t, &calls, http.StatusOK, body, "").URL)
			uc := checkUpdate(context.Background(), node)
			if uc.Via != "mirror" || uc.State != "ready" || uc.BundleURL != "https://mirror.invalid/image/x/v2/amd64" || !uc.UpdateAvailable {
				t.Fatalf("update check = %+v", uc)
			}
		})
	}
}

// The factory's own answer - a refusal included - is the answer: the
// mirror isn't asked.
func TestCheckUpdateFactoryAnswerSkipsMirror(t *testing.T) {
	var calls, mirrored atomic.Int32
	resetFactory(t, fakeFactory(t, &calls, http.StatusNotFound, `{"error":"no release offers this schematic's extensions"}`).URL)
	resetMirror(t, fakeMirror(t, &mirrored, http.StatusOK, `{}`, "").URL)
	uc := checkUpdate(context.Background(), nodeWith("qemu-guest-agent"))
	if uc.State != "unavailable" || uc.Via != "" || !strings.Contains(uc.Message, "no release offers") || mirrored.Load() != 0 {
		t.Fatalf("update check = %+v (mirror asked %d times)", uc, mirrored.Load())
	}
}

// Both out: the message says what each said.
func TestCheckUpdateFactoryAndMirrorDown(t *testing.T) {
	var mirrored atomic.Int32
	factory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	t.Cleanup(factory.Close)
	resetFactory(t, factory.URL)
	resetMirror(t, fakeMirror(t, &mirrored, http.StatusNotFound, `{"error":"this mirror has no update for this schematic"}`, "").URL)
	uc := checkUpdate(context.Background(), nodeWith("node-exporter"))
	if uc.State != "unavailable" || !strings.Contains(uc.Message, "image factory: 502") || !strings.Contains(uc.Message, "the image factory's mirror: this mirror has no update") {
		t.Fatalf("update check = %+v", uc)
	}
}

// Machines and clusters resolve their update bundle the same way; a
// disk image (a new machine's) never comes from the mirror.
func TestResolveBundleFromMirror(t *testing.T) {
	factory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no server", http.StatusServiceUnavailable)
	}))
	t.Cleanup(factory.Close)
	resetFactory(t, factory.URL)
	var mirrored atomic.Int32
	image := `{"state":"ready","files":[{"name":"rootfs.squashfs","url":"https://mirror.invalid/image/x/v2/amd64/rootfs.squashfs","size":4,"sha256":"` + strings.Repeat("d", 64) + `"}]}`
	resetMirror(t, fakeMirror(t, &mirrored, http.StatusOK, "", image).URL)
	sc := &schematic.Schematic{Customization: schematic.Customization{Extensions: []string{"node-exporter"}}}

	b, _, err := ResolveBundle(context.Background(), "v2", sc)
	if err != nil || b.BaseURL != "https://mirror.invalid/image/x/v2/amd64" || b.SHA256 != strings.Repeat("d", 64) {
		t.Fatalf("bundle = %+v, %v", b, err)
	}
	n := mirrored.Load()
	if _, err := ResolveVMImage(context.Background(), "v2", sc, "janus-kvm.qcow2"); err == nil {
		t.Error("a disk image resolved while the factory is down")
	}
	if mirrored.Load() != n {
		t.Error("the mirror was asked for a disk image")
	}
}

// stagedFactory answers like site/backend, each answer delay late:
// schematics registered by content, GET /api/v1/images/... with
// imageStatus and imageBody, GET /api/v1/updates/... with updateStatus
// and updateBody. A negative delay: no answer at all.
func stagedFactory(t *testing.T, delay time.Duration, imageStatus int, imageBody string, updateStatus int, updateBody string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read first: an HTTP/1.1 handler sees its client go only once the
		// body is read - else a call given up waited out the minute, and
		// the server's Close with it.
		data, _ := io.ReadAll(r.Body)
		wait := delay
		if wait < 0 {
			wait = time.Minute
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(wait):
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/schematics":
			sc, err := schematic.Parse(data)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": sc.ID()})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/images/"):
			w.WriteHeader(imageStatus)
			_, _ = io.WriteString(w, imageBody)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/updates/"):
			w.WriteHeader(updateStatus)
			_, _ = io.WriteString(w, updateBody)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const mirrorHasNone = "this mirror has no build of this schematic for v2: it holds the update bundles the image factory had built for its newest releases"

// The factory failing and its mirror without the image: the answer says
// both - the mirror's "no build" alone read as if the image didn't
// exist, when the factory builds it once it answers (#916).
func TestMirrorShortSaysTheFactoryFailed(t *testing.T) {
	gh := `{"error":"GitHub release v2: 502 Bad Gateway"}`
	resetFactory(t, stagedFactory(t, 0, http.StatusBadGateway, gh, http.StatusBadGateway, gh).URL)
	var mirrored atomic.Int32
	none := `{"state":"unavailable","message":"` + mirrorHasNone + `"}`
	resetMirror(t, fakeMirror(t, &mirrored, http.StatusOK, none, none).URL)
	want := []string{"the image factory couldn't be reached (image factory: GitHub release v2: 502 Bad Gateway)", mirrorHasNone, "try again once the factory answers"}

	sc := &schematic.Schematic{Customization: schematic.Customization{Extensions: []string{"node-exporter"}}}
	_, state, err := ResolveBundle(context.Background(), "v2", sc)
	if err == nil || state != "unavailable" {
		t.Fatalf("bundle: state %q, %v", state, err)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("bundle error %q lacks %q", err, w)
		}
	}

	uc := checkUpdate(context.Background(), nodeWith("node-exporter"))
	if uc.State != "unavailable" || uc.Via != "mirror" {
		t.Fatalf("update check = %+v", uc)
	}
	for _, w := range want {
		if !strings.Contains(uc.Message, w) {
			t.Errorf("update check message %q lacks %q", uc.Message, w)
		}
	}
}

// Each call to the factory has its own budget: registering the
// schematic, then asking for its image, each answered within it but not
// both, is the factory's answer - not the mirror's (#916: one budget for
// the whole exchange sent a new image to the mirror).
func TestFactoryBudgetPerCall(t *testing.T) {
	sum := strings.Repeat("e", 64)
	image := `{"state":"ready","files":[{"name":"rootfs.squashfs","url":"https://factory.invalid/image/x/v2/amd64/rootfs.squashfs","size":4,"sha256":"` + sum + `"}]}`
	resetFactory(t, stagedFactory(t, 200*time.Millisecond, http.StatusOK, image, http.StatusOK, `{}`).URL) // budget 300 ms a call
	var mirrored atomic.Int32
	resetMirror(t, fakeMirror(t, &mirrored, http.StatusOK, "", `{"state":"unavailable","message":"`+mirrorHasNone+`"}`).URL)

	sc := &schematic.Schematic{Customization: schematic.Customization{Extensions: []string{"node-exporter"}}}
	b, _, err := ResolveBundle(context.Background(), "v2", sc)
	if err != nil || b.BaseURL != "https://factory.invalid/image/x/v2/amd64" {
		t.Fatalf("bundle = %+v, %v", b, err)
	}
	if n := mirrored.Load(); n != 0 {
		t.Errorf("the mirror was asked %d times", n)
	}
}

// A factory that doesn't answer: said so, in words, with the call that
// waited.
func TestFactoryNoAnswerSaysSo(t *testing.T) {
	resetFactory(t, stagedFactory(t, -1, http.StatusOK, `{}`, http.StatusOK, `{}`).URL)
	var mirrored atomic.Int32
	resetMirror(t, fakeMirror(t, &mirrored, http.StatusOK, "", `{"state":"unavailable","message":"`+mirrorHasNone+`"}`).URL)
	sc := &schematic.Schematic{Customization: schematic.Customization{Extensions: []string{"node-exporter"}}}
	_, _, err := ResolveBundle(context.Background(), "v2", sc)
	if err == nil || !strings.Contains(err.Error(), "(image factory: no answer to POST /api/v1/schematics within 300ms)") {
		t.Fatalf("bundle error = %v", err)
	}
}

// The factory's failure is logged when its mirror is asked instead -
// once, until the factory answers again (#916: the Controller's log had
// no word of it).
func TestFactoryDownLogged(t *testing.T) {
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(prev) })
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no server", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	resetFactory(t, down.URL)
	var mirrored atomic.Int32
	m := fakeMirror(t, &mirrored, http.StatusOK, "", `{"state":"unavailable","message":"`+mirrorHasNone+`"}`)
	resetMirror(t, m.URL)
	sc := &schematic.Schematic{Customization: schematic.Customization{Extensions: []string{"node-exporter"}}}
	for range 2 {
		_, _, _ = ResolveBundle(context.Background(), "v2", sc)
	}
	line := "image factory: 503 Service Unavailable - asking its mirror " + m.URL
	if n := strings.Count(out.String(), line); n != 1 {
		t.Fatalf("logged %d times, want once:\n%s", n, out.String())
	}
	factoryDownLog.answered() // the factory answered in between
	_, _, _ = ResolveBundle(context.Background(), "v2", sc)
	if n := strings.Count(out.String(), line); n != 2 {
		t.Fatalf("logged %d times after the factory answered, want twice:\n%s", n, out.String())
	}
}

// A node running a pre-release changes its image: the factory's exchange
// has its own time, not what's left of the route's - lab campaign 106's
// page read "context deadline exceeded" twice, after the route's 10
// seconds, and the mirror was never asked.
func TestPrereleaseImageChangeAsksTheMirror(t *testing.T) {
	resetFactory(t, stagedFactory(t, -1, http.StatusOK, `{}`, http.StatusOK, `{}`).URL) // never answers
	var mirrored atomic.Int32
	none := `{"state":"unavailable","message":"` + mirrorHasNone + `"}`
	resetMirror(t, fakeMirror(t, &mirrored, http.StatusOK, none, none).URL) // budget 300 ms a call
	releasesWithPrereleases(t)
	if _, err := getLatestRelease(context.Background()); err != nil {
		t.Fatal(err)
	}

	onPre := nodeWith("node-exporter")
	onPre.Version = "v2026.10.05"
	sc := birdImage(t, "bird", "node-exporter")
	// The route's deadline, shorter than the factory's budget.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	eu := updateFor(ctx, onPre, sc)
	if !eu.TargetPrerelease || eu.State != "unavailable" {
		t.Fatalf("update: %+v", eu)
	}
	for _, w := range []string{"(image factory: no answer to POST /api/v1/schematics within 300ms)", mirrorHasNone, "try again once the factory answers"} {
		if !strings.Contains(eu.Message, w) {
			t.Errorf("message %q lacks %q", eu.Message, w)
		}
	}
	if mirrored.Load() == 0 {
		t.Error("the mirror wasn't asked")
	}
}

// catalogMirror answers a catalog as the site in mirror mode does: the
// releases it holds, v2's catalog.
func catalogMirror(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/versions":
			_, _ = io.WriteString(w, `[{"version":"v2","url":"https://github.invalid/r/v2","prerelease":false,"schematics":true}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/versions/v2/extensions":
			_, _ = io.WriteString(w, `{"version":"v2","extensions":[{"name":"node-exporter"}]}`)
		default:
			http.Error(w, `{"error":"this mirror has no catalog of that release"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The factory out, a node's Change the image lists its mirror's catalog
// - said to be the mirror's, and why, for a minute only; the factory's
// own when it answers; both out, both said, without waiting for the
// whole fetch (it was 30 seconds and "context deadline exceeded").
func TestFactoryCatalogFromMirror(t *testing.T) {
	mute := stagedFactory(t, -1, http.StatusOK, `{}`, http.StatusOK, `{}`)
	resetFactory(t, mute.URL)
	resetCatalog(t)
	var mirrored atomic.Int32
	resetMirror(t, catalogMirror(t, &mirrored).URL)

	start := time.Now()
	view, err := factoryCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if view.Via != "mirror" || view.Factory != mute.URL || view.Version != "v2" || len(view.Extensions) != 1 || view.Extensions[0].Name != "node-exporter" ||
		!strings.Contains(view.Down, "no answer to GET /api/v1/versions within 300ms") {
		t.Fatalf("catalog: %+v", view)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	catalogCache.mu.Lock()
	e := catalogCache.entries[mute.URL+" "]
	catalogCache.mu.Unlock()
	if left := time.Until(e.expires); left > time.Minute {
		t.Errorf("the mirror's catalog kept %s", left)
	}

	// The factory answers: its own, the mirror not asked.
	var calls atomic.Int32
	resetFactory(t, fakeCatalogFactory(t, &calls).URL)
	resetCatalog(t)
	asked := mirrored.Load()
	if view, err := factoryCatalog(context.Background()); err != nil || view.Via != "" || view.Down != "" {
		t.Fatalf("the factory's catalog: %+v, %v", view, err)
	}
	if mirrored.Load() != asked {
		t.Error("the mirror was asked although the factory answered")
	}

	// Both out: both said.
	resetFactory(t, mute.URL)
	resetCatalog(t)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no server", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	resetMirror(t, down.URL)
	_, err = factoryCatalog(context.Background())
	if err == nil || !strings.Contains(err.Error(), "image factory: no answer to GET /api/v1/versions within 300ms") || !strings.Contains(err.Error(), "the image factory's mirror: 503 Service Unavailable") {
		t.Fatalf("both out: %v", err)
	}
}
