package feed

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swenske/Janus/internal/security"
)

func prefixes(t *testing.T, s ...string) []netip.Prefix {
	t.Helper()
	out := []netip.Prefix{}
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

func parse(t *testing.T, doc string, l security.List) *Set {
	t.Helper()
	set, err := Parse(strings.NewReader(doc), l)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return set
}

func TestParseText(t *testing.T) {
	doc := `# a netset, as FireHOL writes them
; and a comment of the other kind
8.8.8.0/24
8.8.8.8          # inside the line above: gone
1.2.3.4	7
2606:4700::/32
9.9.9.9 ; a comment after it
not-an-address
10.0.0.0/8
192.168.1.1
0.0.0.0/0
4.0.0.0/6
fe80::1
`
	set := parse(t, doc, security.List{Name: "x"})
	if want := prefixes(t, "1.2.3.4/32", "8.8.8.0/24", "9.9.9.9/32"); !slices.Equal(set.V4, want) {
		t.Errorf("v4 = %v, want %v", set.V4, want)
	}
	if want := prefixes(t, "2606:4700::/32"); !slices.Equal(set.V6, want) {
		t.Errorf("v6 = %v, want %v", set.V6, want)
	}
	// not-an-address, 10/8, 192.168.1.1, 0/0, 4/6 (wider than a /8), fe80::1
	if set.Skipped != 6 {
		t.Errorf("skipped = %d, want 6", set.Skipped)
	}
	// A block list leaves the private ranges out; an allow list keeps
	// them, and so does one that says so.
	for _, l := range []security.List{{Name: "x", Action: "allow"}, {Name: "x", AllowPrivate: true}} {
		kept := parse(t, "10.0.0.0/8\n192.168.1.1\n", l)
		if want := prefixes(t, "10.0.0.0/8", "192.168.1.1/32"); !slices.Equal(kept.V4, want) {
			t.Errorf("%+v: v4 = %v, want %v", l, kept.V4, want)
		}
	}
}

func TestParseRanges(t *testing.T) {
	// DShield's block list: start, end, prefix length, then what it saw.
	doc := "# Start\tEnd\tNetmask\tAttacks\n45.148.10.0\t45.148.10.255\t24\t1234\tNAME\tNL\tabuse@example.net\n" +
		"80.94.95.0 - 80.94.95.127\n" +
		"198.41.0.4-198.41.0.6\n" +
		"5.5.5.5 5.5.5.4\n" // an end before its start: the first word alone
	set := parse(t, doc, security.List{Name: "x"})
	want := prefixes(t, "5.5.5.5/32", "45.148.10.0/24", "80.94.95.0/25", "198.41.0.4/31", "198.41.0.6/32")
	if !slices.Equal(set.V4, want) {
		t.Errorf("v4 = %v, want %v", set.V4, want)
	}
}

func TestParseJSON(t *testing.T) {
	for name, tc := range map[string]struct {
		doc, field string
		v4, v6     []string
	}{
		"one object a line, the last one about the file": {
			doc: `{"cidr":"1.10.16.0/20","sblid":"SBL256894","rir":"apnic"}
{"cidr":"2.56.192.0/22","sblid":"SBL459831","rir":"ripencc"}
{"type":"metadata","timestamp":1798600000,"size":2,"records":2,"copyright":"(c) 2026 Example","terms":"https://example.org/terms"}
`,
			v4: []string{"1.10.16.0/20", "2.56.192.0/22"},
		},
		"a crawler's published ranges": {
			doc: `{"creationTime": "2026-12-30T10:00:00.000000", "prefixes": [
				{"ipv6Prefix": "2001:4860:4801:10::/64"}, {"ipv4Prefix": "66.249.64.0/27"}, {"ipv4Prefix": "66.249.64.32/27"}]}`,
			v4: []string{"66.249.64.0/27", "66.249.64.32/27"},
			v6: []string{"2001:4860:4801:10::/64"},
		},
		"an array of strings": {doc: `["203.0.114.7", "2a00:1450::/29", "tomorrow"]`, v4: []string{"203.0.114.7/32"}, v6: []string{"2a00:1450::/29"}},
		"a named key only": {
			doc:   `[{"ip":"203.0.114.7","seen_from":"198.41.0.4"},{"ip":"203.0.114.9","seen_from":"198.41.0.4"}]`,
			field: "ip",
			v4:    []string{"203.0.114.7/32", "203.0.114.9/32"},
		},
		"a named key that holds an array": {
			doc:   `{"blocked":["203.0.114.7","203.0.114.8"],"allowed":["198.41.0.4"]}`,
			field: "blocked",
			v4:    []string{"203.0.114.7/32", "203.0.114.8/32"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			set := parse(t, tc.doc, security.List{Name: "x", Field: tc.field})
			if want := prefixes(t, tc.v4...); !slices.Equal(set.V4, want) {
				t.Errorf("v4 = %v, want %v", set.V4, want)
			}
			if want := prefixes(t, tc.v6...); !slices.Equal(set.V6, want) {
				t.Errorf("v6 = %v, want %v", set.V6, want)
			}
		})
	}
	if _, err := Parse(strings.NewReader(`{"cidr": "1.10.16.0/20"`), security.List{Name: "x"}); err == nil {
		t.Error("a document cut short was read as a list")
	}
}

func TestParseDelimited(t *testing.T) {
	// Records with a cause and an expiry beside the address, as a
	// collection of an internal list service gives them.
	tsv := "203.0.114.7\tattack,scan\t1798700000\n203.0.114.8\tabuse\t1798700000\n\nnot-one\tx\t0\n"
	set := parse(t, tsv, security.List{Name: "x", Format: "tsv", Field: "1"})
	if want := prefixes(t, "203.0.114.7/32", "203.0.114.8/32"); !slices.Equal(set.V4, want) || set.Skipped != 1 {
		t.Errorf("tsv: v4 = %v skipped = %d", set.V4, set.Skipped)
	}
	csvDoc := "first_seen,ip,\"country\"\n2026-12-30,203.0.114.7,NL\n2026-12-30,\"203.0.114.9\",DE\n"
	set = parse(t, csvDoc, security.List{Name: "x", Format: "csv", Field: "IP"})
	if want := prefixes(t, "203.0.114.7/32", "203.0.114.9/32"); !slices.Equal(set.V4, want) {
		t.Errorf("csv by name: v4 = %v", set.V4)
	}
	if _, err := Parse(strings.NewReader(csvDoc), security.List{Name: "x", Format: "csv", Field: "address"}); err == nil {
		t.Error("a column the file doesn't have was accepted")
	}
}

func TestParseGzipAndLimits(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	fmt.Fprintln(gz, "203.0.114.7\n203.0.114.8")
	gz.Close()
	set, err := Parse(&buf, security.List{Name: "x"})
	if err != nil || set.Len() != 2 {
		t.Fatalf("a .gz list: %v, %d prefixes", err, set.Len())
	}
	var long strings.Builder
	for i := range 20 {
		fmt.Fprintf(&long, "203.0.114.%d\n", i)
	}
	if _, err := Parse(strings.NewReader(long.String()), security.List{Name: "x", MaxEntries: 10}); !errors.Is(err, ErrTooLong) {
		t.Errorf("a list longer than max_entries: %v, want ErrTooLong", err)
	}
	if _, err := Parse(strings.NewReader(strings.Repeat("x", MaxLine+10)), security.List{Name: "x"}); err == nil {
		t.Error("one line of 64 KiB was read as a list")
	}
}

func TestSetContainsAndContent(t *testing.T) {
	a := parse(t, "8.8.8.0/24\n1.2.3.4\n2606:4700::/32\n9.9.9.0/24\n9.9.9.9\n", security.List{Name: "x"})
	b := parse(t, "2606:4700::/32\n9.9.9.0/24\n1.2.3.4\n8.8.8.0/24\n", security.List{Name: "x"})
	if a.Content != b.Content {
		t.Error("the same addresses in another order, or said twice, are another content")
	}
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "8.8.9.1": false, "1.2.3.4": true, "1.2.3.5": false, "9.9.9.9": true,
		"2606:4700::1": true, "2606:4701::1": false, "::ffff:8.8.8.8": true, "0.0.0.1": false,
	} {
		if got := a.Contains(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Contains(%s) = %v, want %v", addr, got, want)
		}
	}
	var none *Set
	if none.Contains(netip.MustParseAddr("8.8.8.8")) || none.Len() != 0 {
		t.Error("a list never fetched holds something")
	}
}

func TestRangePrefixes(t *testing.T) {
	ps, ok := rangePrefixes(netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.6"))
	if want := prefixes(t, "10.0.0.1/32", "10.0.0.2/31", "10.0.0.4/31", "10.0.0.6/32"); !ok || !slices.Equal(ps, want) {
		t.Errorf("10.0.0.1-10.0.0.6 = %v %v, want %v", ps, ok, want)
	}
	ps, ok = rangePrefixes(netip.MustParseAddr("2001:db8::"), netip.MustParseAddr("2001:db8::ffff"))
	if want := prefixes(t, "2001:db8::/112"); !ok || !slices.Equal(ps, want) {
		t.Errorf("an IPv6 /112 as a range = %v %v", ps, ok)
	}
	ps, ok = rangePrefixes(netip.MustParseAddr("0.0.0.0"), netip.MustParseAddr("255.255.255.255"))
	if want := prefixes(t, "0.0.0.0/0"); !ok || !slices.Equal(ps, want) {
		t.Errorf("the whole space = %v %v", ps, ok)
	}
}

// The runner keeps a list fetched: nothing fetched twice when its host
// says it hasn't changed, the last good content kept through a failure
// and through a page that isn't the list.
func TestRunner(t *testing.T) {
	var (
		gets, unchanged atomic.Int32
		body            atomic.Value
		status          atomic.Int32
	)
	body.Store("203.0.114.7\n203.0.114.8\n")
	status.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		if r.Header.Get("X-Token") != "s3cret" || !strings.HasPrefix(r.Header.Get("User-Agent"), "janus-guard/") {
			http.Error(w, "who are you", http.StatusForbidden)
			return
		}
		if st := int(status.Load()); st != 200 {
			http.Error(w, "down", st)
			return
		}
		etag := fmt.Sprintf("%q", body.Load().(string))
		if r.Header.Get("If-None-Match") == etag {
			unchanged.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		fmt.Fprint(w, body.Load().(string))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	r := NewRunner("janus-guard/test")
	r.Now = func() time.Time { return now }
	policy := &security.Policy{Mode: "block", Lists: []security.List{{Name: "bad", URL: srv.URL + "/list?token=inurl", Refresh: "1h", Header: &security.Header{Name: "X-Token", Value: "s3cret"}}}}
	r.SetPolicy([]byte("v1"), policy)
	round := func() {
		t.Helper()
		r.fetchDue(context.Background())
		deadline := time.Now().Add(5 * time.Second)
		for {
			r.mu.Lock()
			busy := false
			for _, e := range r.lists {
				busy = busy || e.fetching
			}
			r.mu.Unlock()
			if !busy {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("a fetch never ended")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	round()
	st := r.Status("test").Lists[0]
	if st.Entries != 2 || st.Error != "" || st.Content == "" {
		t.Fatalf("after the first fetch: %+v", st)
	}
	first := st.Content
	if got, ok := r.Prefixes("bad"); !ok || len(got.V4) != 2 || got.Content != first {
		t.Fatalf("Prefixes = %+v %v", got, ok)
	}
	if got := r.Contains(netip.MustParseAddr("203.0.114.8")); !slices.Equal(got, []string{"bad"}) {
		t.Errorf("Contains = %v", got)
	}
	// Not due yet: nothing is asked.
	round()
	if gets.Load() != 1 {
		t.Errorf("%d requests before the list was due, want 1", gets.Load())
	}
	// Due, unchanged: asked, not read again.
	now = now.Add(2 * time.Hour)
	round()
	if unchanged.Load() != 1 || r.Status("test").Lists[0].Content != first {
		t.Errorf("an unchanged list: %d conditional answers, content %s", unchanged.Load(), r.Status("test").Lists[0].Content)
	}
	// Its host is down: the content stays, the error says so, and the
	// next try comes sooner than the list's pace.
	now = now.Add(2 * time.Hour)
	status.Store(503)
	round()
	st = r.Status("test").Lists[0]
	if st.Content != first || !strings.Contains(st.Error, "503") || strings.Contains(st.Error, "inurl") {
		t.Errorf("a failed fetch: %+v", st)
	}
	if wait := st.NextFetch.Sub(now); wait > 2*time.Minute {
		t.Errorf("tried again in %s, want about a minute", wait)
	}
	// A page that isn't the list: not "nothing to block any more".
	now = now.Add(5 * time.Minute)
	status.Store(200)
	body.Store("<html>maintenance</html>\n")
	round()
	st = r.Status("test").Lists[0]
	if st.Content != first || st.Entries != 2 || !strings.Contains(st.Error, "no address") {
		t.Errorf("an empty answer replaced the list: %+v", st)
	}
	// The list changes: a new content.
	now = now.Add(time.Hour)
	body.Store("203.0.114.7\n203.0.114.9\n203.0.114.10\n")
	round()
	st = r.Status("test").Lists[0]
	if st.Content == first || st.Entries != 3 || st.Error != "" {
		t.Errorf("a changed list: %+v", st)
	}
	// A policy without the list, or with the module off: gone.
	r.SetPolicy([]byte("v2"), &security.Policy{Mode: "off", Lists: policy.Lists})
	if len(r.Status("test").Lists) != 0 || len(r.Contains(netip.MustParseAddr("203.0.114.9"))) != 0 {
		t.Error("a list of a module that is off is still held")
	}
	// The same list under another cause keeps what was fetched.
	r.SetPolicy([]byte("v1"), policy)
	round()
	changed := *policy
	changed.Lists = []security.List{policy.Lists[0]}
	changed.Lists[0].Cause = "attack"
	before := gets.Load()
	r.SetPolicy([]byte("v3"), &changed)
	if st := r.Status("test").Lists[0]; st.Entries != 3 {
		t.Errorf("a list whose cause changed lost its content: %+v", st)
	}
	round()
	if gets.Load() != before {
		t.Error("a list whose cause changed was fetched again")
	}
	// Another credential: fetched again at once, and a wrong one keeps
	// what the list held - it doesn't empty it.
	wrong := changed
	wrong.Lists = []security.List{changed.Lists[0]}
	wrong.Lists[0].Header = &security.Header{Name: "X-Token", Value: "mistyped"}
	r.SetPolicy([]byte("v4"), &wrong)
	round()
	st = r.Status("test").Lists[0]
	if gets.Load() != before+1 || st.Entries != 3 || !strings.Contains(st.Error, "403") {
		t.Errorf("a list given a wrong credential: %d requests more, %+v", gets.Load()-before, st)
	}
	if got, ok := r.Prefixes("bad"); !ok || len(got.V4) != 3 {
		t.Errorf("its content with a wrong credential: %+v %v", got, ok)
	}
	r.SetPolicy([]byte("v3"), &changed)
	round()
	if st = r.Status("test").Lists[0]; st.Entries != 3 || st.Error != "" {
		t.Errorf("the right credential back: %+v", st)
	}
	// Another address is another list: nothing is kept of the first.
	moved := changed
	moved.Lists = []security.List{changed.Lists[0]}
	moved.Lists[0].URL = srv.URL + "/other"
	status.Store(503)
	r.SetPolicy([]byte("v5"), &moved)
	round()
	if st = r.Status("test").Lists[0]; st.Entries != 0 || st.Content != "" {
		t.Errorf("a list moved to another address kept the old one's content: %+v", st)
	}
}

func TestParseCrowdSec(t *testing.T) {
	// What a CrowdSec Local API answers a bouncer that starts.
	doc := `{"new": [
	  {"duration": "3h59m", "id": 1, "origin": "crowdsec", "scenario": "crowdsecurity/http-probing", "scope": "Ip", "type": "ban", "value": "203.0.114.7"},
	  {"duration": "23h", "id": 2, "origin": "cscli", "scenario": "manual", "scope": "Range", "type": "ban", "value": "198.41.0.0/24"},
	  {"duration": "1h", "id": 3, "origin": "crowdsec", "scenario": "crowdsecurity/http-bad-user-agent", "scope": "Ip", "type": "captcha", "value": "203.0.114.8"},
	  {"duration": "1h", "id": 4, "origin": "lists", "scenario": "country", "scope": "Country", "type": "ban", "value": "ZZ"},
	  {"duration": "1h", "id": 5, "origin": "CAPI", "scenario": "community", "scope": "ip", "type": "ban", "value": "2001:db9::7"}
	], "deleted": [
	  {"duration": "-1h", "id": 0, "origin": "crowdsec", "scenario": "old", "scope": "Ip", "type": "ban", "value": "203.0.114.99"}
	]}`
	set := parse(t, doc, security.List{Name: "x", Format: "crowdsec"})
	if want := prefixes(t, "198.41.0.0/24", "203.0.114.7/32"); !slices.Equal(set.V4, want) {
		t.Errorf("v4 = %v, want %v", set.V4, want)
	}
	if want := prefixes(t, "2001:db9::7/128"); !slices.Equal(set.V6, want) || set.Skipped != 2 {
		t.Errorf("v6 = %v, skipped %d", set.V6, set.Skipped)
	}
	if _, err := Parse(strings.NewReader(`["203.0.114.7"]`), security.List{Name: "x", Format: "crowdsec"}); err == nil {
		t.Error("an array was read as a decisions stream")
	}
	// No decision at all is an answer too: "new" is null then.
	if set := parse(t, `{"new": null, "deleted": null}`, security.List{Name: "x", Format: "crowdsec"}); set.Len() != 0 {
		t.Errorf("an empty stream: %d prefixes", set.Len())
	}
}

func TestRunnerPushed(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	r := NewRunner("janus-guard/test")
	r.Now = func() time.Time { return now }
	const url = "https://lists.example.net/bad.txt"
	p := &security.Policy{Mode: "block", Fetch: &security.Fetch{Via: security.ViaPushed}, Lists: []security.List{{Name: "bad", URL: url, Refresh: "1h"}}}
	r.SetPolicy([]byte("v1"), p)
	state := func() security.GuardList { return r.Status("test").Lists[0] }
	r.fetchDue(t.Context())
	if st := state(); !st.Wanted || st.Via != security.ViaPushed || st.Error != "" {
		t.Fatalf("a pushed list that is due: %+v", st)
	}
	// Nobody gives it: said after a while.
	now = now.Add(11 * time.Minute)
	r.fetchDue(t.Context())
	if st := state(); !strings.Contains(st.Error, "nobody has given this list") {
		t.Errorf("nobody gives it: %+v", st)
	}
	if st, err := r.Put("bad", url, strings.NewReader("203.0.114.7\n203.0.114.9\n")); err != nil || st.Entries != 2 || st.Wanted || st.Error != "" {
		t.Fatalf("given: %+v %v", st, err)
	}
	r.fetchDue(t.Context())
	if state().Wanted {
		t.Error("wanted again before its pace")
	}
	// What isn't a list leaves the one there, and is asked for again soon.
	if _, err := r.Put("bad", "", strings.NewReader("<html>sign in</html>\n")); err == nil || state().Entries != 2 || state().Error == "" {
		t.Errorf("a page given for the list: %v, %+v", err, state())
	}
	now = now.Add(2 * time.Minute)
	r.fetchDue(t.Context())
	if !state().Wanted {
		t.Error("not wanted again after a failure")
	}
	if err := r.PutFailure("bad", url, "its host answered 503"); err != nil || state().Entries != 2 || state().Error != "its host answered 503" || state().Wanted {
		t.Errorf("a failure told: %v, %+v", err, state())
	}
	// Refused: another address than the policy's, a list it doesn't have,
	// and one the node fetches itself.
	if _, err := r.Put("bad", "https://elsewhere.example/", strings.NewReader("203.0.114.7\n")); !errors.Is(err, ErrMoved) {
		t.Errorf("a list from another address: %v", err)
	}
	if _, err := r.Put("none", "", strings.NewReader("203.0.114.7\n")); !errors.Is(err, ErrNoList) {
		t.Errorf("a list the policy doesn't have: %v", err)
	}
	direct := *p
	direct.Fetch = nil
	direct.Lists = []security.List{p.Lists[0]}
	r.SetPolicy([]byte("v2"), &direct)
	if _, err := r.Put("bad", "", strings.NewReader("203.0.114.7\n")); !errors.Is(err, ErrNotPushed) || state().Entries != 2 {
		t.Errorf("a list the node fetches: %v, %+v", err, state())
	}
}

func TestRunnerProxy(t *testing.T) {
	// The list's host is known to the proxy only.
	lists := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "203.0.114.7\n") }))
	defer lists.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lists.Certificate().Raw}))
	var asked atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("node:s3cret")) {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		asked.Store(req.Method + " " + req.Host)
		if req.Method != http.MethodConnect {
			fmt.Fprint(w, "203.0.114.8\n203.0.114.9\n")
			return
		}
		up, err := net.Dial("tcp", lists.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer up.Close()
		down, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer down.Close()
		fmt.Fprint(down, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(up, buf) }()
		_, _ = io.Copy(down, up)
	}))
	defer proxy.Close()
	r := NewRunner("janus-guard/test")
	x := &security.Proxy{URL: proxy.URL, Username: "node", Password: "s3cret"}
	set, _, _, err := r.get(t.Context(), security.List{Name: "plain", URL: "http://lists.invalid/bad"}, x, "", "")
	if err != nil || set.Len() != 2 || asked.Load() != "GET lists.invalid" {
		t.Errorf("http through the proxy: %v, asked %v", err, asked.Load())
	}
	// Its certificate is for example.com (httptest's), which the proxy
	// takes to the test's server.
	set, _, _, err = r.get(t.Context(), security.List{Name: "tls", URL: "https://example.com/bad", CACert: ca}, x, "", "")
	if err != nil || set.Len() != 1 || asked.Load() != "CONNECT example.com:443" {
		t.Errorf("https through the proxy: %v, asked %v", err, asked.Load())
	}
	wrong := *x
	wrong.Password = "other"
	if _, _, _, err = r.get(t.Context(), security.List{Name: "plain", URL: "http://lists.invalid/bad"}, &wrong, "", ""); err == nil || strings.Contains(err.Error(), "other") {
		t.Errorf("a wrong password: %v", err)
	}
}
