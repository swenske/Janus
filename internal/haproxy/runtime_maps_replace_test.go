package haproxy

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestMapReplace on a real HAProxy (JANUS_HAPROXY, or the PATH's).
func TestMapReplace(t *testing.T) {
	bin := os.Getenv("JANUS_HAPROXY")
	if bin == "" {
		var err error
		if bin, err = exec.LookPath("haproxy"); err != nil {
			t.Skip("no haproxy")
		}
	}
	dir := t.TempDir()
	sock, file, cfg := filepath.Join(dir, "s"), filepath.Join(dir, "c.map"), filepath.Join(dir, "h.cfg")
	if err := os.WriteFile(file, []byte("# header\n9.0.0.0/8 old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	conf := fmt.Sprintf("global\n  stats socket %s level admin\ndefaults\n  mode http\n  timeout client 1s\n  timeout connect 1s\n  timeout server 1s\nfrontend f\n  bind %s\n  http-request return status 200 if { src,map_ip(%s) -m found }\n", sock, addr, file)
	if err := os.WriteFile(cfg, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-f", cfg)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	m := &Manager{StatsSocketPath: sock}
	for range 50 {
		if _, err = m.MapList(); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	// More than one command holds.
	lines := []string{""}
	for i := range 5000 {
		lines = append(lines, fmt.Sprintf("11.%d.%d.0/24 c%d", i/256, i%256, i))
	}
	lines = append(lines, "2a01::/20 fr", "")
	if err := m.MapReplace(file, lines); err != nil {
		t.Fatal(err)
	}
	got, err := m.MapGet(file)
	if err != nil || len(got) != 5001 || got["11.19.135.0/24"] != "c4999" || got["2a01::/20"] != "fr" {
		t.Fatalf("%d entries %v", len(got), err)
	}
	if err := m.MapReplace(file, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := m.MapGet(file); len(got) != 0 {
		t.Errorf("an emptied map holds %v", got)
	}
	if err := m.MapReplace(filepath.Join(dir, "no.map"), lines); !errors.Is(err, ErrNotFound) {
		t.Errorf("a map no configuration reads: %v", err)
	}
}
