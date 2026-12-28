package haproxy

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestReloadWaitsForTheTablesLearnt runs two real build/haproxy members of
// one peers section, started together - so neither has learnt its tables
// for the next ~5 s (each one's lesson from the other is partial) - and
// reloads one of them inside that window, as #701's lab campaign did
// under load. Without PeersSection, the new process starts with an empty
// table: the old one, not done learning, taught it nothing. With it, the
// reload waits until the running process has learnt, and the new one has
// the table at once.
func TestReloadWaitsForTheTablesLearnt(t *testing.T) {
	bin, _ := filepath.Abs("../../build/haproxy")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("build/haproxy not built (make haproxy-build)")
	}
	if testing.Short() {
		t.Skip("about 15 s of HAProxy resync timeouts")
	}
	for _, wait := range []bool{false, true} {
		t.Run(fmt.Sprintf("wait=%v", wait), func(t *testing.T) {
			a, b := newMember(t, bin, "a"), newMember(t, bin, "b")
			a.peersWith(t, b)
			b.peersWith(t, a)
			if wait {
				a.m.PeersSection = "janus"
			}
			for _, x := range []*member{a, b} {
				if errs, err := x.m.Apply([]byte(x.config())); err != nil {
					t.Fatalf("Apply %s: %v %v", x.name, err, errs)
				}
			}
			t.Cleanup(func() {
				_ = a.m.Stop(10 * time.Second)
				_ = b.m.Stop(10 * time.Second)
			})
			for range 5 {
				req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", a.front), nil)
				req.Header.Set("x-key", "k")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
			}
			waitFor(t, "b to have the key", func() bool { return b.count() == 5 })
			if s, err := a.m.ShowPeersSection("janus"); err != nil || s.Learnt {
				t.Fatalf("a has learnt its tables already (%v) - the window this test needs is gone", err)
			}

			start := time.Now()
			if err := a.m.Reload(); err != nil {
				t.Fatal(err)
			}
			took := time.Since(start)
			got := -1
			for range 5 {
				if got = a.count(); got == 5 {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			t.Logf("reload took %s, the new process's count: %d", took.Round(100*time.Millisecond), got)
			switch {
			case wait && got != 5:
				t.Errorf("the new process's count is %d, want 5: the reload didn't wait for the tables", got)
			case wait && took < time.Second:
				t.Errorf("the reload took %s: it didn't wait for the running process to learn", took)
			case !wait && got == 5:
				// HAProxy taught a process replaced before it had learnt:
				// waitLearnt may no longer be needed (src/peers.c).
				t.Errorf("without the wait the new process had the table at once - HAProxy changed")
			}
		})
	}
}

// TestReloadAddingATableLearnsIt is how a member joins a cluster: alone,
// its HAProxy runs janusd's standalone section (the local peer on a
// loopback port); joined, the cluster's section - still the bootstrap
// configuration, no table -; then, within a second, its version, which
// shares the cluster's table. That last reload must not wait for the
// table-less process to learn: once it has, it teaches the new one a
// finished lesson without the table, and the new process never asks the
// other member for it (v2026.11.28's build, qemu-clusterctl-test's
// "lb-4 hasn't the stick table"). Not waiting, the table-less process
// exits untaught and the new one learns the table from b.
func TestReloadAddingATableLearnsIt(t *testing.T) {
	bin, _ := filepath.Abs("../../build/haproxy")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("build/haproxy not built (make haproxy-build)")
	}
	if testing.Short() {
		t.Skip("about 10 s of HAProxy resync timeouts")
	}
	a, b := newMember(t, bin, "a"), newMember(t, bin, "b")
	a.m.PeersSection = "janus"
	b.peersWith(t, a)
	alone := fmt.Sprintf("peers janus\n    bind 127.0.0.1:%d\n    server a\n", freePort(t))
	if err := os.WriteFile(a.m.ExtraConfigs()[0], []byte(alone), 0o600); err != nil {
		t.Fatal(err)
	}
	if errs, err := b.m.Apply([]byte(b.config())); err != nil {
		t.Fatalf("Apply b: %v %v", err, errs)
	}
	if errs, err := a.m.Apply([]byte(a.bare())); err != nil {
		t.Fatalf("Apply a: %v %v", err, errs)
	}
	t.Cleanup(func() {
		_ = a.m.Stop(10 * time.Second)
		_ = b.m.Stop(10 * time.Second)
	})
	for range 5 {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", b.front), nil)
		req.Header.Set("x-key", "k")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	waitFor(t, "b to count the key", func() bool { return b.count() == 5 })

	// Joined: the cluster's section, the same table-less configuration.
	a.peersWith(t, b)
	if err := a.m.Reload(); err != nil {
		t.Fatal(err)
	}
	// Its version, sharing the table.
	start := time.Now()
	if errs, err := a.m.Apply([]byte(a.config())); err != nil {
		t.Fatalf("Apply a's version: %v %v", err, errs)
	}
	took := time.Since(start)
	got := -1
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if got = a.count(); got == 5 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("the version's reload took %s, a's count %s later: %d", took.Round(100*time.Millisecond), time.Since(start).Round(100*time.Millisecond), got)
	if took > 2*time.Second {
		t.Errorf("the version's reload took %s: it waited for a process that doesn't share the table", took)
	}
	if got != 5 {
		t.Errorf("a's count is %d, want 5: the new process didn't learn the table from b", got)
	}
}

// TestReloadToAnotherPeerDoesntWait is a member that left its cluster and
// joins again a moment later: its HAProxy went to janusd's standalone
// section (the loopback bind), then back to the cluster's. The standalone
// process, a second old, hasn't learnt - but it couldn't teach a process
// bound elsewhere anyway: the reload doesn't wait for it, and the new
// process learns the table from b.
func TestReloadToAnotherPeerDoesntWait(t *testing.T) {
	bin, _ := filepath.Abs("../../build/haproxy")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("build/haproxy not built (make haproxy-build)")
	}
	if testing.Short() {
		t.Skip("about 15 s of HAProxy resync timeouts")
	}
	a, b := newMember(t, bin, "a"), newMember(t, bin, "b")
	a.m.PeersSection = "janus"
	a.peersWith(t, b)
	b.peersWith(t, a)
	for _, x := range []*member{a, b} {
		if errs, err := x.m.Apply([]byte(x.config())); err != nil {
			t.Fatalf("Apply %s: %v %v", x.name, err, errs)
		}
	}
	t.Cleanup(func() {
		_ = a.m.Stop(10 * time.Second)
		_ = b.m.Stop(10 * time.Second)
	})
	for range 5 {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", b.front), nil)
		req.Header.Set("x-key", "k")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	waitFor(t, "b to count the key", func() bool { return b.count() == 5 })

	// Left: the standalone section.
	alone := fmt.Sprintf("peers janus\n    bind 127.0.0.1:%d\n    server a\n", freePort(t))
	if err := os.WriteFile(a.m.ExtraConfigs()[0], []byte(alone), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.m.Reload(); err != nil {
		t.Fatal(err)
	}
	if s, err := a.m.ShowPeersSection("janus"); err != nil || s.Learnt {
		t.Fatalf("the standalone process has learnt already (%v) - the window this test needs is gone", err)
	}
	// Back: the cluster's section.
	a.peersWith(t, b)
	start := time.Now()
	if err := a.m.Reload(); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	got := -1
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if got = a.count(); got == 5 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("the reload back took %s, a's count %s later: %d", took.Round(100*time.Millisecond), time.Since(start).Round(100*time.Millisecond), got)
	if took > 2*time.Second {
		t.Errorf("the reload back took %s: it waited for a process bound elsewhere", took)
	}
	if got != 5 {
		t.Errorf("a's count is %d, want 5: the new process didn't learn the table from b", got)
	}
}

// TestReloadPushesNothingBeforeItsLesson is the second cause of #701: a
// new process serves at once, so the keys it counts before the old
// process's lesson arrives start from zero - and HAProxy pushed those
// small values to the remote peers right away, over theirs. A remote
// peer counting the same key meanwhile pushed its bump of the small
// value back, over the lesson: the key reset for good on every member
// (v2026.11.28's lab campaign; haproxy#3613, fixed in HAProxy 3.4.10,
// 3.2.29 and 3.0.33). With the fix, a reloaded process pushes nothing
// before its resync is finished: b never sees a's key below what it
// was before the reloads. a's table holds 50000 entries so that its
// lesson takes a while, and a's key k is hit on new connections all
// through the reloads.
func TestReloadPushesNothingBeforeItsLesson(t *testing.T) {
	bin, _ := filepath.Abs("../../build/haproxy")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("build/haproxy not built (make haproxy-build)")
	}
	if testing.Short() {
		t.Skip("about 20 s of HAProxy resyncs")
	}
	a, b := newMember(t, bin, "a"), newMember(t, bin, "b")
	a.m.PeersSection = "janus"
	a.peersWith(t, b)
	b.peersWith(t, a)
	for _, x := range []*member{a, b} {
		if errs, err := x.m.Apply([]byte(x.config())); err != nil {
			t.Fatalf("Apply %s: %v %v", x.name, err, errs)
		}
	}
	t.Cleanup(func() {
		_ = a.m.Stop(10 * time.Second)
		_ = b.m.Stop(10 * time.Second)
	})
	const entries = 50000
	for i := 0; i < entries; i += 100 {
		var cmd strings.Builder
		for j := i; j < i+100; j++ {
			fmt.Fprintf(&cmd, "set table st key c%d data.http_req_cnt 1;", j)
		}
		if _, err := a.m.statsCommand(cmd.String()); err != nil {
			t.Fatal(err)
		}
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 2 * time.Second}
	hit := func() {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", a.front), nil)
		req.Header.Set("x-key", "k")
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	for range 200 {
		hit()
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		s, err := a.m.ShowPeersSection("janus")
		if err == nil && s.Learnt && b.count() == 200 && b.used() == entries+1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("b never had a's %d entries and k=200 (k=%d, %d entries)", entries, b.count(), b.used())
		}
		time.Sleep(100 * time.Millisecond)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var lowest atomic.Int64
	lowest.Store(200)
	const hitters = 4
	wg.Add(hitters + 1)
	for range hitters { // a's key, hit through the reloads
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					hit()
				}
			}
		}()
	}
	go func() { // b's view of it
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if n := b.count(); n >= 0 && int64(n) < lowest.Load() {
				lowest.Store(int64(n))
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	// Five reloads: one shows the unpatched HAProxy's push about two
	// times out of three (the new process may get its lesson before it
	// counts); three caught it in 3 tests of 4 on the build box.
	time.Sleep(200 * time.Millisecond)
	for range 5 {
		if err := a.m.Reload(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	t.Logf("b's k: lowest %d during a's reloads, %d after", lowest.Load(), b.count())
	if lowest.Load() < 200 {
		t.Errorf("b saw a's key at %d during a's reloads, below the 200 it had: a new process pushed what it counted before its lesson", lowest.Load())
	}
}

// TestPeersOf reads, from HAProxy's -f files, the tables shared in a peers
// section and which peer of it the process is.
func TestPeersOf(t *testing.T) {
	dir := t.TempDir()
	one := filepath.Join(dir, "haproxy.cfg")
	two := filepath.Join(dir, "peers.cfg")
	if err := os.WriteFile(one, []byte(`global
    stats socket /run/x.sock
defaults
    mode http
frontend fe
    bind :80
    stick-table type ip size 1k expire 1h store http_req_cnt peers janus
    http-request track-sc0 src
backend local-only
    stick-table type ip size 1k
backend elsewhere
    stick-table type ip size 1k peers other
listen both
    bind :81
    # stick-table type ip size 1k peers janus
    stick-table type string len 32 size 1k peers janus store gpc0
peers other
    bind 127.0.0.1:20000
`), 0o600); err != nil {
		t.Fatal(err)
	}
	peers := func(bind string) {
		cfg := "backend st\n    stick-table type ip size 1k peers janus\npeers janus\n    bind " + bind + "\n    server lb-1\n    server lb-2 192.168.1.2:10057\n"
		if err := os.WriteFile(two, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	peers("192.168.1.1:10057 ssl crt /etc/haproxy/cluster/member.pem")
	args := []string{"-f", one, "-f", two, "-x", "/run/h.sock", "-L", "lb-1"}
	tables, member := peersOf(args, "janus")
	if strings.Join(tables, ",") != "both,fe,st" {
		t.Errorf("tables shared in janus: %q, want both, fe, st", tables)
	}
	if member != "bind 192.168.1.1:10057 ssl crt /etc/haproxy/cluster/member.pem\n-L lb-1" {
		t.Errorf("the peer: %q", member)
	}
	if _, again := peersOf(args, "janus"); again != member {
		t.Errorf("the same files read as another peer: %q", again)
	}
	if _, other := peersOf([]string{"-f", one, "-f", two, "-L", "lb-9"}, "janus"); other == member {
		t.Error("another local peer name read as the same peer")
	}
	peers("127.0.0.1:10057")
	if _, alone := peersOf(args, "janus"); alone == member || alone == "" {
		t.Errorf("janusd's standalone section read as %q", alone)
	}
	if tables, p := peersOf([]string{"-f", one}, "none"); len(tables) != 0 || p != "" {
		t.Errorf("a section nothing names: %q %q", tables, p)
	}
	if tables, p := peersOf([]string{"-f", filepath.Join(dir, "missing.cfg"), "-f", two}, "janus"); tables != nil || p != "" {
		t.Errorf("a file that can't be read: %q %q", tables, p)
	}
	ps := []Peer{{Name: "lb-1", Local: true, Tables: []PeerTable{{Name: "fe"}}}, {Name: "lb-2", Tables: []PeerTable{{Name: "both"}}}}
	if got := missingTables([]string{"both", "fe", "st"}, ps); strings.Join(got, ",") != "st" {
		t.Errorf("missing: %q, want st", got)
	}
}

// member is one HAProxy of the test's peers section: its Manager, its
// frontend's port and its peers listener's.
type member struct {
	m            *Manager
	name         string
	front, peers int
}

func newMember(t *testing.T, bin, name string) *member {
	t.Helper()
	dir := t.TempDir()
	m := NewManager(bin, filepath.Join(dir, "haproxy.cfg"), filepath.Join(dir, "haproxy.pid"), filepath.Join(dir, "admin.sock"))
	m.Output = &testWriter{t}
	m.LearnWait = DefaultLearnWait
	m.LocalPeer = func() string { return name }
	peers := filepath.Join(dir, "peers.cfg")
	m.ExtraConfigs = func() []string { return []string{peers} }
	return &member{m: m, name: name, front: freePort(t), peers: freePort(t)}
}

// peersWith writes x's peers section as janusd's cluster.PeersConfig
// does: a bind, the local peer without an address, the other one with.
func (x *member) peersWith(t *testing.T, other *member) {
	t.Helper()
	cfg := fmt.Sprintf("peers janus\n    bind 127.0.0.1:%d\n    server %s\n    server %s 127.0.0.1:%d\n", x.peers, x.name, other.name, other.peers)
	if err := os.WriteFile(x.m.ExtraConfigs()[0], []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

// config counts the requests of each x-key in a table the peers share.
func (x *member) config() string {
	return fmt.Sprintf(`global
    stats socket %s mode 600 level admin
defaults
    mode http
    timeout connect 1s
    timeout client 1s
    timeout server 1s
frontend f
    bind 127.0.0.1:%d
    http-request track-sc0 req.hdr(x-key) table st
    http-request return status 200
backend st
    stick-table type string len 32 size 100k expire 1h store http_req_cnt peers janus
`, x.m.StatsSocketPath, x.front)
}

// bare is the bootstrap configuration's kind: a stats socket, no table.
func (x *member) bare() string {
	return fmt.Sprintf(`global
    stats socket %s mode 600 level admin
defaults
    mode http
    timeout connect 1s
    timeout client 1s
    timeout server 1s
frontend f
    bind 127.0.0.1:%d
    http-request return status 200
`, x.m.StatsSocketPath, x.front)
}

// used is the number of entries in x's table, -1 when unknown.
func (x *member) used() int {
	out, err := x.m.statsCommand("show table")
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, "table: st,") {
			continue
		}
		if i := strings.Index(line, "used:"); i >= 0 {
			var n int
			if _, err := fmt.Sscanf(line[i:], "used:%d", &n); err == nil {
				return n
			}
		}
	}
	return -1
}

// count is key k's http_req_cnt in x's table, -1 without it.
func (x *member) count() int {
	out, err := x.m.statsCommand("show table st key k")
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(out), "\n") {
		i := strings.Index(line, "http_req_cnt=")
		if !strings.Contains(line, " key=k ") || i < 0 {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(line[i:], "http_req_cnt=%d", &n); err == nil {
			return n
		}
	}
	return -1
}
