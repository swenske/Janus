package seclists

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fleet struct {
	mu     sync.Mutex
	wanted map[string][]Want
	got    map[string]string
	failed map[string]string
}

func (f *fleet) List() []Node { return []Node{{"1", "lb-1"}, {"2", "lb-2"}, {"3", "old"}} }

func (f *fleet) Wanted(_ context.Context, n Node) ([]Want, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n.Name == "old" {
		return nil, ErrNothing
	}
	return f.wanted[n.Name], nil
}

func (f *fleet) Put(_ context.Context, n Node, w Want, content []byte) (uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if string(content) == "nothing\n" {
		return 0, errors.New("no address in it")
	}
	f.got[n.Name+"/"+w.Name] += string(content)
	return 1, nil
}

func (f *fleet) PutFailure(_ context.Context, n Node, w Want, why string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed[n.Name+"/"+w.Name] = why
	return nil
}

func TestRound(t *testing.T) {
	var gets, unchanged atomic.Int32
	var status atomic.Int32
	status.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		switch {
		case r.URL.Path == "/away":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
		case status.Load() != 200:
			w.WriteHeader(int(status.Load()))
		case r.Header.Get("If-None-Match") == `"1"`:
			unchanged.Add(1)
			w.WriteHeader(http.StatusNotModified)
		default:
			w.Header().Set("ETag", `"1"`)
			_, _ = w.Write([]byte("203.0.113.7\n"))
		}
	}))
	defer srv.Close()
	bad := Want{Name: "bad", URL: srv.URL + "/list?key=hidden", Source: srv.URL + "/list", Refresh: time.Hour}
	same := bad
	same.Name = "other-name"
	f := &fleet{wanted: map[string][]Want{"lb-1": {bad}, "lb-2": {same}}, got: map[string]string{}, failed: map[string]string{}}
	e := New(f)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	e.Now = func() time.Time { return now }
	on := Settings{Enabled: true, PrivateAddresses: []string{"127.0.0.0/8"}}

	// Off: nobody is asked anything.
	e.Round(t.Context(), Settings{})
	if gets.Load() != 0 || len(f.got) != 0 {
		t.Fatal("a round with the lists off fetched something")
	}
	// A private address nobody listed: refused, and the nodes told why.
	e.Round(t.Context(), Settings{Enabled: true})
	if gets.Load() != 0 || !strings.Contains(f.failed["lb-1/bad"], "an admin must list it") || strings.Contains(f.failed["lb-1/bad"], "hidden") {
		t.Fatalf("an unlisted private address: %d requests, %q", gets.Load(), f.failed["lb-1/bad"])
	}
	// One fetch for both nodes.
	now = now.Add(2 * time.Minute)
	e.Round(t.Context(), on)
	if gets.Load() != 1 || f.got["lb-1/bad"] != "203.0.113.7\n" || f.got["lb-2/other-name"] != "203.0.113.7\n" {
		t.Fatalf("%d requests, given %v", gets.Load(), f.got)
	}
	// Wanted again within half its pace: the copy; later, asked again and
	// unchanged, the content the same.
	now = now.Add(20 * time.Minute)
	e.Round(t.Context(), on)
	if gets.Load() != 1 {
		t.Errorf("%d requests within half the list's pace, want 1", gets.Load())
	}
	now = now.Add(20 * time.Minute)
	e.Round(t.Context(), on)
	if unchanged.Load() != 1 || strings.Count(f.got["lb-1/bad"], "\n") != 3 {
		t.Errorf("unchanged %d, given %q", unchanged.Load(), f.got["lb-1/bad"])
	}
	// Its host fails: said, and not asked again for a minute.
	now = now.Add(time.Hour)
	status.Store(503)
	before := gets.Load()
	e.Round(t.Context(), on)
	e.Round(t.Context(), on)
	if gets.Load() != before+1 || !strings.Contains(f.failed["lb-2/other-name"], "503") {
		t.Errorf("a failing host: %d requests, %q", gets.Load()-before, f.failed["lb-2/other-name"])
	}
	st := e.Status()
	if len(st) != 1 || st[0].Source != srv.URL+"/list" || st[0].Fetched == nil || !strings.Contains(st[0].Error, "503") || len(st[0].Nodes) != 2 {
		t.Errorf("status: %+v", st)
	}
	// A redirect is checked too, and a cloud's metadata never reached,
	// whatever the list says.
	status.Store(200)
	f.wanted = map[string][]Want{"lb-1": {{Name: "away", URL: srv.URL + "/away", Refresh: time.Hour}}}
	e.Round(t.Context(), Settings{Enabled: true, PrivateAddresses: []string{"127.0.0.0/8", "169.254.0.0/16"}})
	if !strings.Contains(f.failed["lb-1/away"], "may not reach 169.254.169.254") {
		t.Errorf("a redirect to the metadata service: %q", f.failed["lb-1/away"])
	}
}

func TestSettings(t *testing.T) {
	dir := t.TempDir()
	if s, err := Load(dir); err != nil || s.Enabled {
		t.Fatalf("nothing saved: %+v %v", s, err)
	}
	want := Settings{Enabled: true, PrivateAddresses: []string{"10.1.2.0/24"}}
	if err := Save(dir, want); err != nil {
		t.Fatal(err)
	}
	if s, err := Load(dir); err != nil || !s.Enabled || len(s.PrivateAddresses) != 1 {
		t.Errorf("read back: %+v %v", s, err)
	}
	if want.Check() != nil || (Settings{PrivateAddresses: []string{"intranet"}}).Check() == nil {
		t.Error("Check: addresses, not names")
	}
}
