package firewall

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestReadsInNetns: reading the ruleset never reads what the tables
// janusd keeps itself hold (see tables). Run it as TestInNetns.
func TestReadsInNetns(t *testing.T) {
	nft := os.Getenv("JANUS_NFT")
	if nft == "" {
		t.Skip("set JANUS_NFT to an nft binary and run under `unshare -rn`")
	}
	old := Binary
	t.Cleanup(func() { Binary = old })
	// A wrapper that keeps what nft was asked and how much it answered.
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	Binary = filepath.Join(dir, "nft")
	script := fmt.Sprintf("#!/bin/sh\n%s \"$@\" > %s/out.$$; r=$?\necho \"$(wc -c < %s/out.$$) $*\" >> %s\ncat %s/out.$$; exit $r\n", nft, dir, dir, calls, dir)
	if err := os.WriteFile(Binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	Dir, RunDir = t.TempDir(), t.TempDir()

	var el []string
	for i := range 20000 {
		el = append(el, fmt.Sprintf("10.%d.%d.%d", i/250/250, i/250%250, i%250*1+1))
	}
	doc := "table inet janus_security {\n\tset l_big {\n\t\ttype ipv4_addr\n\t\telements = { " + strings.Join(el, ", ") + " }\n\t}\n}\n" +
		"table inet mine {\n\tset few {\n\t\ttype ipv4_addr\n\t\telements = { 192.0.2.1, 192.0.2.2 }\n\t}\n}\n"
	if _, stderr, err := run(doc, "-f", "-"); err != nil {
		t.Fatal(err, stderr)
	}
	t.Cleanup(func() {
		_, _, _ = run("delete table inet janus_security\ndelete table inet mine\n", "-f", "-")
	})
	_ = os.Remove(calls)

	m := &Manager{}
	sets, err := m.Sets()
	if err != nil || len(sets) != 1 || sets[0].Table != "mine" || len(sets[0].Elements) != 2 {
		t.Fatalf("Sets = %+v %v, want only the ruleset's own", sets, err)
	}
	live, err := Live()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"table inet janus_security {", "set l_big {", "table inet mine {", "192.0.2.1"} {
		if !strings.Contains(live, want) {
			t.Errorf("Live lacks %q", want)
		}
	}
	if strings.Contains(live, "10.0.0.1") {
		t.Error("Live reads the elements of a reserved table")
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var n int
		if _, err := fmt.Sscan(line, &n); err != nil || n > 4096 {
			t.Errorf("nft answered too much: %q", line)
		}
	}
}

// TestShared: readings asked for at once are one, never one begun before
// the question, and never two at a time.
func TestShared(t *testing.T) {
	var s shared[int]
	var reads, running atomic.Int32
	read := func() (int, error) {
		if running.Add(1) > 1 {
			t.Error("two readings at once")
		}
		defer running.Add(-1)
		time.Sleep(20 * time.Millisecond)
		return int(reads.Add(1)), nil
	}
	first := make(chan int)
	go func() { v, _ := s.get(read); first <- v }()
	for running.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if v, _ := s.get(read); v < 2 {
				t.Errorf("given reading %d, begun before it asked", v)
			}
		})
	}
	wg.Wait()
	if v := <-first; v != 1 {
		t.Errorf("first reading = %d", v)
	}
	if n := reads.Load(); n > 3 {
		t.Errorf("%d readings for 21 questions", n)
	}
}
