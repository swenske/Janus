package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// fakeEngine answers the Engine API calls the updater makes for images,
// over a Unix socket like Docker's.
func fakeEngine(t *testing.T, handler http.Handler) *docker {
	t.Helper()
	dir, err := os.MkdirTemp("", "engine") // short: a socket path is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(l) //nolint:errcheck // ends with the test
	t.Cleanup(func() { srv.Close() })
	return newDocker(sock)
}

func TestRepoImagesAndRemoval(t *testing.T) {
	var mu sync.Mutex
	var deleted []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /images/json", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{ //nolint:errcheck
			{"Id": "sha256:new", "RepoDigests": []string{"swenske/janus-controller@sha256:new"}, "Size": 120 << 20},
			{"Id": "sha256:old", "RepoTags": []string{"swenske/janus-controller:v2026.11.01", "mirror.example/janus-controller:v2026.11.01"}, "RepoDigests": []string{"swenske/janus-controller@sha256:old"}, "Size": 118 << 20},
			{"Id": "sha256:busybox", "RepoTags": []string{"busybox:latest"}, "RepoDigests": []string{"busybox@sha256:bb"}},
			{"Id": "sha256:dangling", "RepoTags": []string{"<none>:<none>"}, "RepoDigests": []string{"<none>@<none>"}},
		})
	})
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("all") != "1" {
			t.Error("containers listed without the stopped ones")
		}
		json.NewEncoder(w).Encode([]map[string]any{{"ImageID": "sha256:new"}, {"ImageID": "sha256:busybox"}}) //nolint:errcheck
	})
	mux.HandleFunc("DELETE /images/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		ref := r.PathValue("ref")
		mu.Lock()
		deleted = append(deleted, ref)
		mu.Unlock()
		switch {
		case strings.Contains(ref, "@sha256:old"): // gone with the last tag
			http.Error(w, `{"message":"No such image"}`, http.StatusNotFound)
		case strings.Contains(ref, "in-use"):
			http.Error(w, `{"message":"conflict: image is being used by a container"}`, http.StatusConflict)
		default:
			w.Write([]byte("[]")) //nolint:errcheck
		}
	})
	d := fakeEngine(t, mux)
	ctx := context.Background()

	got, err := d.repoImages(ctx, "docker.io/swenske/janus-controller")
	if err != nil {
		t.Fatal(err)
	}
	want := []repoImage{
		{ID: "sha256:new", Refs: []string{"swenske/janus-controller@sha256:new"}, Size: 120 << 20, InUse: true},
		// The mirror's tag isn't the repository's: never removed.
		{ID: "sha256:old", Refs: []string{"swenske/janus-controller:v2026.11.01", "swenske/janus-controller@sha256:old"}, Size: 118 << 20},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("repoImages = %+v\nwant %+v", got, want)
	}

	if err := d.removeReference(ctx, "swenske/janus-controller:v2026.11.01"); err != nil {
		t.Errorf("removing a tag: %v", err)
	}
	if err := d.removeReference(ctx, "swenske/janus-controller@sha256:old"); err != nil {
		t.Errorf("a reference already gone with its tag: %v", err)
	}
	if err := d.removeReference(ctx, "swenske/janus-controller:in-use"); err == nil || !strings.Contains(err.Error(), "409 Conflict") {
		t.Errorf("a refused removal: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"swenske/janus-controller:v2026.11.01", "swenske/janus-controller@sha256:old", "swenske/janus-controller:in-use"}; !reflect.DeepEqual(deleted, want) {
		t.Errorf("DELETE /images/%q, want %q (the whole reference, slashes and all)", deleted, want)
	}
}
