package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swenske/Janus/internal/schematic"
	"github.com/swenske/Janus/internal/variants"
)

// fakeGitHub serves two releases - one with schematic support - and
// records workflow dispatches.
type fakeGitHub struct {
	srv        *httptest.Server
	mu         sync.Mutex
	dispatches []map[string]string
	runs       []map[string]any
	catalog    string // v2026.10.02's schematic-catalog.json, if not the default one
	// catalogDown: GitHub answering 504 for v2026.10.02's catalog after
	// catalogDelay.
	catalogDown  bool
	catalogDelay time.Duration
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	asset := func(tag, name string) map[string]string {
		return map[string]string{"name": name, "browser_download_url": f.srv.URL + "/dl/" + tag + "/" + name}
	}
	mux.HandleFunc("GET /repos/swenske/Janus/releases", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			// A pre-release: for testing, never anyone's update.
			{"tag_name": "v2026.10.03", "name": "Janus v2026.10.03 (Alpha) - pre-release", "html_url": "https://github.com/swenske/Janus/releases/tag/v2026.10.03", "prerelease": true,
				"assets": []map[string]string{{"name": "schematic-catalog.json", "browser_download_url": f.srv.URL + "/dl/v2026.10.02/schematic-catalog.json"}, asset("v2026.10.03", "uki-b.efi")}},
			{"tag_name": "v2026.10.02", "name": "Janus v2026.10.02 (Alpha)", "html_url": "https://github.com/swenske/Janus/releases/tag/v2026.10.02",
				"assets": []map[string]string{asset("v2026.10.02", "schematic-catalog.json"), asset("v2026.10.02", "uki-b.efi"), asset("v2026.10.02", "rootfs.squashfs.sha256"), asset("v2026.10.02", "janus.qcow2")}},
			{"tag_name": "v2026.09.30-3", "html_url": "https://github.com/swenske/Janus/releases/tag/v2026.09.30-3",
				"assets": []map[string]string{asset("v2026.09.30-3", "uki-b.efi"), asset("v2026.09.30-3", "janus.iso")}},
			{"tag_name": "v2099.01.01", "draft": true},
		})
	})
	mux.HandleFunc("GET /dl/v2026.10.02/schematic-catalog.json", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		down, delay := f.catalogDown, f.catalogDelay
		f.mu.Unlock()
		if down {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
			}
			http.Error(w, "gateway timeout", http.StatusGatewayTimeout)
			return
		}
		if f.catalog != "" {
			_, _ = io.WriteString(w, f.catalog)
			return
		}
		_, _ = io.WriteString(w, `{"version":"v2026.10.02","extensions":[
			{"name":"node-exporter","version":"1.12.1","description":"metrics","arches":["amd64","arm64"]},
			{"name":"qemu-guest-agent","version":"11.1.2","description":"agent","arches":["amd64"]}]}`)
	})
	// An older release than the list: the last one offering HAProxy 3.0.
	mux.HandleFunc("GET /repos/swenske/Janus/releases/tags/v2026.10.01", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v2026.10.01", "html_url": "https://github.com/swenske/Janus/releases/tag/v2026.10.01",
			"assets": []map[string]string{asset("v2026.10.01", "schematic-catalog.json")}})
	})
	mux.HandleFunc("GET /dl/v2026.10.01/schematic-catalog.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"version":"v2026.10.01","extensions":[],
			"haproxy":[{"name":"3.4","version":"3.4.5","default":true,"arches":["amd64","arm64"]},{"name":"3.0","version":"3.0.28","arches":["amd64"]}],
			"kernel":[{"name":"longterm","version":"6.18.54","default":true,"arches":["amd64","arm64"]}]}`)
	})
	mux.HandleFunc("GET /dl/v2026.10.02/rootfs.squashfs.sha256", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("c", 64)+"  rootfs.squashfs\n")
	})
	mux.HandleFunc("POST /repos/swenske/Janus/actions/workflows/schematic-build.yml/dispatches", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		var body struct {
			Ref    string            `json:"ref"`
			Inputs map[string]string `json:"inputs"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.dispatches = append(f.dispatches, body.Inputs)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /repos/swenske/Janus/actions/workflows/schematic-build.yml/runs", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": f.runs})
	})
	t.Cleanup(f.srv.Close)
	return f
}

func newTestApp(t *testing.T) (*app, *fakeGitHub, *httptest.Server) {
	gh := newFakeGitHub(t)
	st, err := newStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stats, err := newDownloadStats(st.dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{store: st, gh: newGitHub(gh.srv.URL, "swenske/Janus", "tok", "schematic-build.yml"), publicURL: "https://site.test", builds: newBuildLimiter(), stats: stats}
	mux := http.NewServeMux()
	a.routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return a, gh, srv
}

func call(t *testing.T, method, url, body string, out any) int {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		_ = json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func TestVersionsAndCatalog(t *testing.T) {
	_, _, srv := newTestApp(t)
	var rels []release
	if code := call(t, "GET", srv.URL+"/api/v1/versions", "", &rels); code != 200 || len(rels) != 3 {
		t.Fatalf("versions: %d %+v", code, rels)
	}
	// The pre-release is listed, said to be one (the builder offers it).
	if !rels[0].Prerelease || rels[1].Prerelease || rels[2].Prerelease {
		t.Errorf("pre-releases: %+v", rels)
	}
	if !rels[1].Schematics || rels[2].Schematics {
		t.Errorf("schematic support: %+v", rels)
	}
	var cat schematic.Catalog
	call(t, "GET", srv.URL+"/api/v1/versions/v2026.10.02/extensions", "", &cat)
	if len(cat.Extensions) != 2 {
		t.Errorf("catalog %+v", cat)
	}
	call(t, "GET", srv.URL+"/api/v1/versions/v2026.09.30-3/extensions", "", &cat)
	if len(cat.Extensions) != 0 {
		t.Errorf("an old release has no extensions: %+v", cat)
	}
}

// A suspended target stays in the builder's list, marked; an
// architecture whose every image is suspended gets no build, the others
// build as before.
func TestSuspendedTargets(t *testing.T) {
	saved := platforms
	t.Cleanup(func() { platforms = saved })
	platforms = markSuspended(slices.Clone(saved), []string{variants.TargetVMware, variants.TargetRaspberryPi})
	_, gh, srv := newTestApp(t)

	var ps []platform
	call(t, "GET", srv.URL+"/api/v1/platforms", "", &ps)
	if len(ps) != len(saved) {
		t.Fatalf("platforms %+v", ps)
	}
	for _, p := range ps {
		if want := p.ID == "vmware" || p.ID == "rpi4" || p.ID == "rpi5"; p.Suspended != want {
			t.Errorf("%s: suspended %v", p.ID, p.Suspended)
		}
	}

	var v schematicView
	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"extensions":["node-exporter"]}}`, &v); code != 201 {
		t.Fatalf("create: %d", code)
	}
	var e map[string]string
	if code := call(t, "POST", srv.URL+"/api/v1/images/"+v.ID+"/v2026.10.02/arm64", "", &e); code != 409 || !strings.Contains(e["error"], "suspended") {
		t.Errorf("arm64 build: %d %v", code, e)
	}
	var st imageStatus
	if code := call(t, "POST", srv.URL+"/api/v1/images/"+v.ID+"/v2026.10.02/amd64", "", &st); code != 202 {
		t.Errorf("amd64 build: %d %+v", code, st)
	}
	if len(gh.dispatches) != 1 || gh.dispatches[0]["arch"] != "amd64" {
		t.Errorf("dispatches %+v", gh.dispatches)
	}
}

func TestSchematicLifecycle(t *testing.T) {
	a, gh, srv := newTestApp(t)
	var v schematicView
	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"extensions":["qemu-guest-agent","node-exporter"]}}`, &v); code != 201 {
		t.Fatalf("create: %d", code)
	}
	if v.Default || len(v.Extensions) != 2 || !strings.Contains(v.YAML, "- node-exporter") {
		t.Errorf("view %+v", v)
	}
	var got schematicView
	call(t, "GET", srv.URL+"/api/v1/schematics/"+v.ID, "", &got)
	if got.ID != v.ID {
		t.Errorf("get: %+v", got)
	}
	var e map[string]string
	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"extensions":["bird"]}}`, &e); code != 400 {
		t.Errorf("an extension no release offers: %d %v", code, e)
	}

	// Not built yet; the old release doesn't do custom schematics; arm64
	// lacks the guest agent.
	var st imageStatus
	call(t, "GET", srv.URL+"/api/v1/images/"+v.ID+"/v2026.10.02/amd64", "", &st)
	if st.State != "none" {
		t.Errorf("status %+v", st)
	}
	call(t, "GET", srv.URL+"/api/v1/images/"+v.ID+"/v2026.09.30-3/amd64", "", &st)
	if st.State != "unavailable" {
		t.Errorf("old release: %+v", st)
	}
	call(t, "GET", srv.URL+"/api/v1/images/"+v.ID+"/v2026.10.02/arm64", "", &st)
	if st.State != "unavailable" || !strings.Contains(st.Message, "qemu-guest-agent") {
		t.Errorf("arm64: %+v", st)
	}

	// Build: dispatched once, then "building" without a second dispatch.
	if code := call(t, "POST", srv.URL+"/api/v1/images/"+v.ID+"/v2026.10.02/amd64", "", &st); code != 202 || st.State != "building" {
		t.Fatalf("build: %d %+v", code, st)
	}
	call(t, "POST", srv.URL+"/api/v1/images/"+v.ID+"/v2026.10.02/amd64", "", &st)
	if len(gh.dispatches) != 1 || gh.dispatches[0]["schematic_id"] != v.ID || gh.dispatches[0]["version"] != "v2026.10.02" {
		t.Fatalf("dispatches %+v", gh.dispatches)
	}
	if sc, err := schematic.Parse([]byte(gh.dispatches[0]["schematic"])); err != nil || sc.ID() != v.ID {
		t.Errorf("dispatched schematic %q", gh.dispatches[0]["schematic"])
	}

	// A failed run shows, and can be retried.
	gh.mu.Lock()
	gh.runs = []map[string]any{{"display_title": runName(v.ID, "v2026.10.02", "amd64"), "status": "completed", "conclusion": "failure", "html_url": "https://run"}}
	gh.mu.Unlock()
	call(t, "GET", srv.URL+"/api/v1/images/"+v.ID+"/v2026.10.02/amd64", "", &st)
	if st.State != "failed" || st.RunURL != "https://run" {
		t.Errorf("failed run: %+v", st)
	}
	call(t, "POST", srv.URL+"/api/v1/images/"+v.ID+"/v2026.10.02/amd64", "", &st)
	if len(gh.dispatches) != 2 {
		t.Errorf("retry didn't dispatch: %d", len(gh.dispatches))
	}

	// The build uploads its files and manifest: ready, served.
	dir := a.store.ImageDir(v.ID, "v2026.10.02", "amd64")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "janus.qcow2"), []byte("QFI\xfb disk"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "rootfs.squashfs"), []byte("hsqs"), 0o644)
	m, _ := json.Marshal(manifest{Schematic: v.ID, Version: "v2026.10.02", Arch: "amd64",
		Files: []manifestFile{{Name: "janus.qcow2", Size: 9, SHA256: "aa"}, {Name: "rootfs.squashfs", Size: 4, SHA256: strings.Repeat("d", 64)}}})
	_ = os.WriteFile(filepath.Join(dir, "manifest.json"), m, 0o644)
	call(t, "GET", srv.URL+"/api/v1/images/"+v.ID+"/v2026.10.02/amd64", "", &st)
	if st.State != "ready" || len(st.Files) != 2 || st.Files[0].URL != "https://site.test/image/"+v.ID+"/v2026.10.02/amd64/janus.qcow2" {
		t.Fatalf("ready: %+v", st)
	}
	resp, err := http.Get(srv.URL + "/image/" + v.ID + "/v2026.10.02/amd64/janus.qcow2")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "QFI\xfb disk" || !strings.Contains(resp.Header.Get("Content-Disposition"), "janus-v2026.10.02-") {
		t.Errorf("download: %d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Disposition"))
	}
	for _, bad := range []string{"../../../etc/passwd", "janus.iso", "pi4-disk.img"} {
		resp, _ := http.Get(srv.URL + "/image/" + v.ID + "/v2026.10.02/amd64/" + bad)
		if resp.StatusCode != 404 {
			t.Errorf("%s: %d", bad, resp.StatusCode)
		}
		resp.Body.Close()
	}

	// Updates for this schematic: the newest release offering it, ready.
	var up update
	call(t, "GET", srv.URL+"/api/v1/updates/"+v.ID+"?from=v2026.09.30-3", "", &up)
	if up.State != "ready" || up.Version != "v2026.10.02" || up.BundleURL != "https://site.test/image/"+v.ID+"/v2026.10.02/amd64" || up.SHA256 != strings.Repeat("d", 64) || up.UpToDate {
		t.Errorf("update %+v", up)
	}
}

func TestDefaultSchematic(t *testing.T) {
	_, gh, srv := newTestApp(t)
	id := schematic.DefaultID()
	var st imageStatus
	call(t, "GET", srv.URL+"/api/v1/images/"+id+"/v2026.09.30-3/amd64", "", &st)
	if st.State != "ready" || len(st.Files) != 2 {
		t.Errorf("default images come from the release: %+v", st)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(srv.URL + "/image/" + id + "/v2026.09.30-3/amd64/janus.iso")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 302 || !strings.HasSuffix(resp.Header.Get("Location"), "/dl/v2026.09.30-3/janus.iso") {
		t.Errorf("redirect: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	var up update
	call(t, "GET", srv.URL+"/api/v1/updates/"+id+"?from=v2026.10.02", "", &up)
	if up.Version != "v2026.10.02" || !up.UpToDate || up.SHA256 != strings.Repeat("c", 64) || !strings.HasSuffix(up.BundleURL, "/dl/v2026.10.02") {
		t.Errorf("default update %+v", up)
	}
	if len(gh.dispatches) != 0 {
		t.Error("the default schematic never needs a build")
	}
}

func TestUpdateTriggersBuild(t *testing.T) {
	a, gh, srv := newTestApp(t)
	sc, _ := schematic.Parse([]byte(`{"customization":{"extensions":["node-exporter"]}}`))
	id, _ := a.store.PutSchematic(sc)
	var up update
	call(t, "GET", srv.URL+"/api/v1/updates/"+id, "", &up)
	if up.State != "building" || up.BundleURL != "" || len(gh.dispatches) != 1 {
		t.Errorf("update %+v, %d dispatches", up, len(gh.dispatches))
	}
}

// TestUpdateSaysWhatTheReleaseLacks: a schematic no release offers is
// answered with what the newest release lacks - here the CPU mitigations
// choice, which the test releases predate (lab 101, O4).
func TestUpdateSaysWhatTheReleaseLacks(t *testing.T) {
	a, _, srv := newTestApp(t)
	sc, err := schematic.Parse([]byte(`{"customization":{"cpu_mitigations":"off"}}`))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := a.store.PutSchematic(sc)
	var e map[string]string
	if code := call(t, "GET", srv.URL+"/api/v1/updates/"+id, "", &e); code != http.StatusNotFound || !strings.Contains(e["error"], "CPU mitigations choice") {
		t.Errorf("update: %d %v", code, e)
	}
}

// TestUpdatesSkipPrereleases: the newest release - not the pre-release
// above it - is the update, for the default schematic too, and the only
// one built ahead of time.
func TestUpdatesSkipPrereleases(t *testing.T) {
	a, gh, srv := newTestApp(t)
	var up update
	if code := call(t, "GET", srv.URL+"/api/v1/updates/"+schematic.DefaultID(), "", &up); code != 200 || up.Version != "v2026.10.02" {
		t.Errorf("default schematic's update: %d %+v", code, up)
	}
	sc, _ := schematic.Parse([]byte(`{"customization":{"extensions":["node-exporter"]}}`))
	id, _ := a.store.PutSchematic(sc)
	if err := os.MkdirAll(filepath.Join(a.store.dir, "images", id, "v2026.10.01"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.prebuild(t.Context())
	if len(gh.dispatches) != 1 || gh.dispatches[0]["version"] != "v2026.10.02" {
		t.Errorf("prebuilt: %v", gh.dispatches)
	}
}

func TestBuildLimits(t *testing.T) {
	b := newBuildLimiter()
	b.perIP, b.global = 2, 3
	for i, want := range []bool{true, true, false} {
		start, err := b.allow("k"+string(rune('a'+i)), "1.1.1.1", false, false)
		if start != want || (err != nil) == want {
			t.Errorf("request %d: start=%v err=%v", i, start, err)
		}
	}
	if start, err := b.allow("ka", "1.1.1.1", false, false); start || err != nil {
		t.Errorf("a pending build requested again: %v %v", start, err)
	}
	if start, _ := b.allow("kz", "2.2.2.2", false, false); !start {
		t.Error("another client refused under the global limit")
	}
	if _, err := b.allow("ky", "3.3.3.3", false, false); err == nil {
		t.Error("the global limit didn't apply")
	}
	// A visitor whose IP is the string "prebuild" is still a visitor,
	// held to the visitors' limits (here the global one) - not given the
	// prebuild budget (security review #14).
	if _, err := b.allow("spoof", "prebuild", false, false); err == nil {
		t.Error("the prebuild sentinel as an IP escaped the visitors' limits")
	}
	b.prebuilds = 4
	for i := range 4 {
		if start, err := b.allow("p"+string(rune('a'+i)), "", true, false); !start || err != nil {
			t.Errorf("prebuild %d, past the visitors' limits: %v %v", i, start, err)
		}
	}
	if _, err := b.allow("pz", "", true, false); err == nil {
		t.Error("prebuild's own budget didn't apply")
	}
}

// TestPrebuildBudget: a release's builds for the schematics in use
// aren't held to a visitor's limits, nor take the visitors' budget -
// they have their own.
func TestPrebuildBudget(t *testing.T) {
	a, gh, _ := newTestApp(t)
	a.builds.perIP, a.builds.global, a.builds.prebuilds = 1, 1, 2
	for _, doc := range []string{`["node-exporter"]`, `["qemu-guest-agent"]`, `["node-exporter","qemu-guest-agent"]`} {
		sc, err := schematic.Parse([]byte(`{"customization":{"extensions":` + doc + `}}`))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := a.store.PutSchematic(sc)
		if err := os.MkdirAll(filepath.Join(a.store.dir, "images", id, "v2026.10.01"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	a.prebuild(t.Context())
	if len(gh.dispatches) != 2 {
		t.Fatalf("prebuild dispatched %d builds, want its budget's 2", len(gh.dispatches))
	}
	if start, err := a.builds.allow("visitor", "1.1.1.1", false, false); !start || err != nil {
		t.Errorf("a visitor after the prebuilds: %v %v", start, err)
	}
}

func TestCompareVersions(t *testing.T) {
	ordered := []string{"v2026.09.29", "v2026.09.30", "v2026.09.30-2", "v2026.09.30-10", "v2026.10.01"}
	for i := 1; i < len(ordered); i++ {
		if compareVersions(ordered[i-1], ordered[i]) >= 0 {
			t.Errorf("%s should sort before %s", ordered[i-1], ordered[i])
		}
	}
}

func TestPrune(t *testing.T) {
	st, _ := newStore(t.TempDir())
	id := strings.Repeat("e", 64)
	for _, v := range []string{"v2026.09.29", "v2026.09.30-2", "v2026.09.30-10", "v2026.10.01"} {
		_ = os.MkdirAll(st.ImageDir(id, v, "amd64"), 0o755)
	}
	if err := st.Prune(2, compareVersions, func(string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(st.dir, "images", id))
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != "v2026.09.30-10,v2026.10.01" {
		t.Errorf("kept %v", got)
	}
}

// Pre-releases newer than every release built stay, and don't count
// against the releases kept; one a release superseded goes.
func TestPruneKeepsReleasesPastPrereleases(t *testing.T) {
	st, _ := newStore(t.TempDir())
	id := strings.Repeat("e", 64)
	pre := map[string]bool{"v2026.10.03": true, "v2026.10.05": true, "v2026.10.05-2": true}
	for _, v := range []string{"v2026.10.01", "v2026.10.02", "v2026.10.03", "v2026.10.04", "v2026.10.05", "v2026.10.05-2"} {
		_ = os.MkdirAll(st.ImageDir(id, v, "amd64"), 0o755)
	}
	if err := st.Prune(2, compareVersions, func(v string) bool { return pre[v] }); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(st.dir, "images", id))
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != "v2026.10.02,v2026.10.04,v2026.10.05,v2026.10.05-2" {
		t.Errorf("kept %v", got)
	}
}

// renamedCatalog is v2026.10.02 offering node-exporter under a new name.
const renamedCatalog = `{"version":"v2026.10.02","extensions":[
	{"name":"prometheus-node-exporter","version":"1.12.1","description":"metrics","arches":["amd64","arm64"],"replaces":["node-exporter"]},
	{"name":"qemu-guest-agent","version":"11.1.2","description":"agent","arches":["amd64"]}]}`

func TestUpdateMigratesRenamedExtensions(t *testing.T) {
	a, gh, srv := newTestApp(t)
	gh.catalog = renamedCatalog
	old, _ := schematic.Parse([]byte(`{"customization":{"extensions":["node-exporter","qemu-guest-agent"]}}`))
	oldID, _ := a.store.PutSchematic(old)
	want, _ := schematic.Parse([]byte(`{"customization":{"extensions":["prometheus-node-exporter","qemu-guest-agent"]}}`))

	var up update
	if code := call(t, "GET", srv.URL+"/api/v1/updates/"+oldID+"?from=v2026.10.02", "", &up); code != http.StatusOK {
		t.Fatalf("updates: %d", code)
	}
	if up.Schematic != want.ID() || up.Renamed["node-exporter"] != "prometheus-node-exporter" || up.Version != "v2026.10.02" {
		t.Fatalf("update = %+v", up)
	}
	if up.UpToDate {
		t.Error("a rename isn't up to date, even on the same release")
	}
	if up.State != "building" || len(gh.dispatches) != 1 || !strings.Contains(gh.dispatches[0]["schematic"], "prometheus-node-exporter") {
		t.Fatalf("update %+v, dispatches %v", up, gh.dispatches)
	}
	if _, err := a.store.Schematic(want.ID()); err != nil {
		t.Fatalf("the migrated schematic isn't stored: %v", err)
	}
}

func TestPrebuildMigratesRenamedExtensions(t *testing.T) {
	a, gh, _ := newTestApp(t)
	gh.catalog = renamedCatalog
	old, _ := schematic.Parse([]byte(`{"customization":{"extensions":["node-exporter"]}}`))
	oldID, _ := a.store.PutSchematic(old)
	// In use: an image of it was built for an older release.
	dir := filepath.Join(a.store.dir, "images", oldID, "v2026.10.01-2")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	a.prebuild(t.Context())
	if len(gh.dispatches) != 1 || !strings.Contains(gh.dispatches[0]["schematic"], `"prometheus-node-exporter"`) {
		t.Fatalf("dispatches = %v", gh.dispatches)
	}
}

// variantCatalog is v2026.10.02 offering HAProxy branches and kernel
// tracks.
const variantCatalog = `{"version":"v2026.10.02","extensions":[
	{"name":"qemu-guest-agent","version":"11.1.2","description":"agent","arches":["amd64"]}],
	"haproxy":[{"name":"3.4","version":"3.4.6","default":true,"arches":["amd64","arm64"]},{"name":"3.2","version":"3.2.25","arches":["amd64"]}],
	"kernel":[{"name":"stable","version":"7.2.9","default":true,"arches":["amd64","arm64"]},{"name":"longterm","version":"6.18.55","arches":["amd64"]}],
	"retired":[{"component":"haproxy","name":"3.0","last_release":"v2026.10.01"}]}`

func TestSchematicVariants(t *testing.T) {
	_, _, srv := newTestApp(t)
	var e map[string]string
	// No release offers a choice yet.
	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"haproxy":"3.2"}}`, &e); code != 400 {
		t.Errorf("a branch no release offers: %d %v", code, e)
	}

	_, gh, srv := newTestApp(t) // catalogs are cached per release
	gh.catalog = variantCatalog
	var v schematicView
	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"haproxy":"3.2","kernel":"longterm"}}`, &v); code != 201 {
		t.Fatalf("create: %d", code)
	}
	if v.HAProxy != "3.2" || v.Kernel != "longterm" || v.Default || !strings.Contains(v.YAML, `haproxy: "3.2"`) {
		t.Errorf("view %+v", v)
	}
	// A retired branch: older releases still build it.
	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"haproxy":"3.0"}}`, &v); code != 201 {
		t.Errorf("a retired branch: %d", code)
	}
	for _, doc := range []string{`{"customization":{"haproxy":"2.8"}}`, `{"customization":{"kernel":"mainline"}}`} {
		if code := call(t, "POST", srv.URL+"/api/v1/schematics", doc, &e); code != 400 {
			t.Errorf("%s: %d %v", doc, code, e)
		}
	}
}

// An update for a schematic with a HAProxy branch says what it's built
// with; one whose branch the newest releases retired gets the last
// release that had it, told so.
func TestUpdateVariants(t *testing.T) {
	a, gh, srv := newTestApp(t)
	gh.catalog = variantCatalog
	pinned, _ := schematic.Parse([]byte(`{"customization":{"haproxy":"3.2"}}`))
	id, _ := a.store.PutSchematic(pinned)
	var up update
	if code := call(t, "GET", srv.URL+"/api/v1/updates/"+id, "", &up); code != http.StatusOK {
		t.Fatalf("updates: %d", code)
	}
	if up.Version != "v2026.10.02" || up.Components["haproxy"].Version != "3.2.25" || up.Components["kernel"].Name != "stable" || up.Retired != nil {
		t.Fatalf("update = %+v", up)
	}

	old, _ := schematic.Parse([]byte(`{"customization":{"haproxy":"3.0"}}`))
	oldID, _ := a.store.PutSchematic(old)
	up = update{}
	if code := call(t, "GET", srv.URL+"/api/v1/updates/"+oldID+"?from=v2026.10.01", "", &up); code != http.StatusOK {
		t.Fatalf("updates: %d", code)
	}
	if up.Version != "v2026.10.01" || up.Retired == nil || up.Retired.LastRelease != "v2026.10.01" || !up.UpToDate ||
		!strings.Contains(up.Message, "no longer offered") || up.Components["haproxy"].Version != "3.0.28" {
		t.Fatalf("update = %+v", up)
	}
}

// An extension without the one it requires: the schematic is stored (the
// list as written), its images are refused with the requirement's
// message - the builder's, the Controller's, Terraform's.
func TestImageRefusesMissingRequirement(t *testing.T) {
	_, gh, srv := newTestApp(t)
	gh.catalog = `{"version":"v2026.10.02","extensions":[
	{"name":"bird","version":"2.19.2","description":"BGP","arches":["amd64","arm64"]},
	{"name":"prometheus-bird-exporter","version":"1.4.3","description":"metrics","arches":["amd64","arm64"],"requires":["bird"]}]}`
	var alone, both schematicView
	if code := call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"extensions":["prometheus-bird-exporter"]}}`, &alone); code != 201 {
		t.Fatalf("create: %d", code)
	}
	if len(alone.Extensions) != 1 {
		t.Errorf("the schematic changed: %+v", alone)
	}
	var st imageStatus
	call(t, "GET", srv.URL+"/api/v1/images/"+alone.ID+"/v2026.10.02/amd64", "", &st)
	if st.State != "unavailable" || st.Message != `extension "prometheus-bird-exporter" requires the "bird" extension: choose it too` {
		t.Errorf("alone: %+v", st)
	}
	call(t, "POST", srv.URL+"/api/v1/schematics", `{"customization":{"extensions":["prometheus-bird-exporter","bird"]}}`, &both)
	call(t, "GET", srv.URL+"/api/v1/images/"+both.ID+"/v2026.10.02/amd64", "", &st)
	if st.State != "none" {
		t.Errorf("with bird: %+v", st)
	}
}
