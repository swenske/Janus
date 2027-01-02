package geo

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// source serves testdata's databases (documentation addresses only, made
// with maxmind/mmdbwriter) for the months it has.
type source struct {
	*httptest.Server
	mu     sync.Mutex
	files  map[string][]byte
	asked  []string
	broken bool
}

func newSource(t *testing.T) *source {
	t.Helper()
	s := &source{files: map[string][]byte{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.asked = append(s.asked, r.URL.Path)
		data, ok := s.files[r.URL.Path]
		switch {
		case s.broken:
			http.Error(w, "down", http.StatusBadGateway)
		case !ok:
			http.NotFound(w, r)
		default:
			_, _ = w.Write(data)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (s *source) has(path string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path] = data
}

func (s *source) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.asked
	s.asked = nil
	return out
}

func (s *source) settings() Settings {
	return Settings{Enabled: true, CountryURL: s.URL + "/country-{month}.gz", ASNURL: s.URL + "/asn-{month}"}
}

func openStore(t *testing.T, dir string, now *time.Time) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *now }
	return s
}

func lookup(s *Store, addr string) Place { return s.Lookup(netip.MustParseAddr(addr)) }

func TestStore(t *testing.T) {
	src := newSource(t)
	src.has("/country-2026-12.gz", gzipped(t, testdata(t, "country.mmdb")))
	src.has("/asn-2026-12", testdata(t, "asn.mmdb"))
	dir := t.TempDir()
	now := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	s := openStore(t, dir, &now)

	// Off: nothing is asked, nothing is known.
	s.Refresh(t.Context(), true)
	if got := src.requests(); len(got) != 0 {
		t.Fatalf("asked while off: %v", got)
	}

	// On: this month's isn't out yet, last month's serves.
	if err := s.Set(src.settings()); err != nil {
		t.Fatal(err)
	}
	s.Refresh(t.Context(), false)
	st := s.Status()
	if st.Country.Month != "2026-12" || st.Country.Error != "" || st.Country.Name != "DBIP-Country-Lite" || st.Country.Built == nil || st.ASN.Month != "2026-12" {
		t.Fatalf("status: %+v", st)
	}
	for addr, want := range map[string]Place{
		"198.51.100.7":        {Country: "FR", ASN: 64500, Org: "Example Net"},
		"::ffff:198.51.100.7": {Country: "FR", ASN: 64500, Org: "Example Net"},
		"2001:db8::1":         {Country: "DE", ASN: 64502, Org: "Third Net"},
		"192.0.2.1":           {}, // ZZ
		"10.0.0.1":            {},
	} {
		if got := lookup(s, addr); got != want {
			t.Errorf("%s: %+v, want %+v", addr, got, want)
		}
	}

	// This month's is looked for again later, not at each round.
	src.requests()
	s.Refresh(t.Context(), false)
	if got := src.requests(); len(got) != 0 {
		t.Fatalf("asked again at once: %v", got)
	}
	now = now.Add(retryAfter)
	src.has("/country-2027-01.gz", gzipped(t, testdata(t, "country.mmdb")))
	src.has("/asn-2027-01", testdata(t, "asn.mmdb"))
	s.Refresh(t.Context(), false)
	if st := s.Status(); st.Country.Month != "2027-01" || st.ASN.Month != "2027-01" {
		t.Fatalf("this month's wasn't taken: %+v", st)
	}
	now = now.Add(retryAfter)
	src.requests()
	s.Refresh(t.Context(), false)
	if got := src.requests(); len(got) != 0 {
		t.Fatalf("asked though current: %v", got)
	}

	// A failure is said, and what was there stays.
	src.mu.Lock()
	src.broken = true
	src.mu.Unlock()
	s.Refresh(t.Context(), true)
	if st := s.Status(); !strings.Contains(st.Country.Error, "502") || st.Country.Name == "" {
		t.Fatalf("after a failure: %+v", st.Country)
	}
	if got := lookup(s, "198.51.100.7"); got.Country != "FR" {
		t.Fatalf("after a failure: %+v", got)
	}

	// Opened again: read from the disk.
	s = openStore(t, dir, &now)
	if got := lookup(s, "203.0.113.9"); got != (Place{Country: "US", ASN: 64501, Org: "Other Net"}) {
		t.Fatalf("opened again: %+v", got)
	}
	// Restored from a backup, which holds no database: due.
	if err := os.Remove(filepath.Join(dir, Dir, "country.mmdb")); err != nil {
		t.Fatal(err)
	}
	src.mu.Lock()
	src.broken = false
	src.mu.Unlock()
	s = openStore(t, dir, &now)
	s.Refresh(t.Context(), false)
	if got := lookup(s, "203.0.113.9"); got.Country != "US" {
		t.Fatalf("restored: %+v", got)
	}

	// Off again: the files go.
	set := src.settings()
	set.Enabled = false
	if err := s.Set(set); err != nil {
		t.Fatal(err)
	}
	if got := lookup(s, "203.0.113.9"); got != (Place{}) {
		t.Fatalf("off: %+v", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, Dir, "*.mmdb")); len(left) != 0 {
		t.Fatalf("left on disk: %v", left)
	}
}

// What isn't the database asked for is refused.
func TestRefusedDatabases(t *testing.T) {
	country := testdata(t, "country.mmdb")
	damaged := bytes.Clone(country)
	for i := range 200 {
		damaged[i] = 0xff
	}
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"a page":        {[]byte("<html>sign in</html>"), "not a MaxMind DB file"},
		"the other one": {testdata(t, "asn.mmdb"), "not one of type Country"},
		"damaged":       {damaged, "damaged"},
		"cut gzip":      {gzipped(t, country)[:200], "unexpected EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			src := newSource(t)
			src.has("/c", tc.data)
			src.has("/a", testdata(t, "asn.mmdb"))
			now := time.Now()
			s := openStore(t, t.TempDir(), &now)
			if err := s.Set(Settings{Enabled: true, CountryURL: src.URL + "/c", ASNURL: src.URL + "/a"}); err != nil {
				t.Fatal(err)
			}
			s.Refresh(t.Context(), false)
			st := s.Status()
			if !strings.Contains(st.Country.Error, tc.want) || st.Country.Name != "" {
				t.Errorf("%+v, want %q", st.Country, tc.want)
			}
			if st.ASN.Error != "" {
				t.Errorf("the other database: %s", st.ASN.Error)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	for raw, ok := range map[string]bool{
		"":                                      true,
		"https://mirror.example/c-{month}.mmdb": true,
		"http://mirror.example/c.mmdb.gz":       true,
		"file:///etc/passwd":                    false,
		"mirror.example/c.mmdb":                 false,
		"https://user:secret@mirror.example/c":  false,
	} {
		if err := (Settings{CountryURL: raw}).Validate(); (err == nil) != ok {
			t.Errorf("%q: %v", raw, err)
		}
	}
}
