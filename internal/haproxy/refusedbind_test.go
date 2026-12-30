package haproxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestRefusedBind runs the real build/haproxy: a TCP frontend chained to
// an abns@ one, a UNIX socket frontend, and a configuration that adds a
// bind on a port another process holds - `haproxy -c` doesn't bind, so it
// checks out. Apply refuses it with HAProxy's reason, and right after it
// every listener of the previous configuration answers, the admin socket
// too (#971: the previous process didn't get its abns@ names and its
// admin socket back, and nothing started it again).
func TestRefusedBind(t *testing.T) {
	bin, _ := filepath.Abs("../../build/haproxy")
	if _, err := os.Stat(bin); err != nil {
		t.Skip("build/haproxy not built (make haproxy-build)")
	}
	for _, handover := range []bool{false, true} {
		t.Run(fmt.Sprintf("handover %v", handover), func(t *testing.T) {
			dir := t.TempDir()
			m := NewManager(bin, filepath.Join(dir, "haproxy.cfg"), filepath.Join(dir, "haproxy.pid"), filepath.Join(dir, "admin.sock"))
			// Not testWriter: a process a reload replaced may print its end
			// once the test is over.
			out := &syncBuffer{}
			m.Output = out
			t.Cleanup(func() {
				if t.Failed() {
					t.Log(out.String())
				}
			})
			if handover {
				m.Handover = HandoverSocketFor(m.StatsSocketPath)
			}
			port, sock := freePort(t), filepath.Join(dir, "web.sock")
			cfg := func(more string) []byte {
				return fmt.Appendf(nil, `global
    stats socket %s mode 600 level admin
defaults
    mode http
    timeout connect 1s
    timeout client 1s
    timeout server 1s
listen front
    mode tcp
    bind 127.0.0.1:%d
    server web abns@janus-test-%d
frontend web
    bind abns@janus-test-%d
    bind unix@%s
    http-request return status 200 content-type text/plain string web
%s`, m.StatsSocketPath, port, port, port, sock, more)
			}
			get := func(dial func() (net.Conn, error)) string {
				client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
					DialContext: func(context.Context, string, string) (net.Conn, error) { return dial() }}}
				resp, err := client.Get("http://web/")
				if err != nil {
					return err.Error()
				}
				defer resp.Body.Close()
				b := make([]byte, 64)
				n, _ := resp.Body.Read(b)
				return string(b[:n])
			}
			serves := func(when string) {
				t.Helper()
				if got := get(func() (net.Conn, error) { return net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)) }); got != "web" {
					t.Errorf("%s, through the abns@ frontend: %q", when, got)
				}
				if got := get(func() (net.Conn, error) { return net.Dial("unix", sock) }); got != "web" {
					t.Errorf("%s, on the UNIX socket frontend: %q", when, got)
				}
				if info, err := m.ShowInfo(); err != nil {
					t.Errorf("%s, show info: %v", when, err)
				} else if info.Pid != m.Pid() {
					t.Errorf("%s, show info: pid %d, want %d", when, info.Pid, m.Pid())
				}
				if !m.Running() || !m.Serving() {
					t.Errorf("%s: running %v, serving %v", when, m.Running(), m.Serving())
				}
			}
			if errs, err := m.Apply(cfg("")); err != nil {
				t.Fatal(errs, err)
			}
			t.Cleanup(func() { _ = m.Stop(5 * time.Second) })
			serves("started")

			taken, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer taken.Close()
			more := fmt.Sprintf("frontend more\n    bind %s\n    http-request deny\n", taken.Addr())
			errs, err := m.Apply(cfg(more))
			if !errors.As(err, new(*StartError)) || !strings.Contains(strings.Join(errs, "\n"), "cannot bind socket") {
				t.Fatalf("a bind on a taken port: %v %v", errs, err)
			}
			serves("after the refusal")
			// Refused again: a new incident, its first wait the first one.
			if _, err := m.Apply(cfg(more)); !errors.As(err, new(*StartError)) {
				t.Fatalf("refused again: %v", err)
			}
			serves("after a second refusal")
			m.mu.Lock()
			if m.restartDelay != restartFirst {
				t.Errorf("the wait after a second refusal: %s, want %s", m.restartDelay, restartFirst)
			}
			m.mu.Unlock()
			if disk, _ := os.ReadFile(m.ConfigPath); string(disk) != string(cfg("")) {
				t.Error("the refused configuration stayed on disk")
			}

			// The port freed, the same configuration goes through.
			taken.Close()
			if errs, err := m.Apply(cfg(more)); err != nil {
				t.Fatal(errs, err)
			}
			serves("after the next apply")

			// A reload has no configuration to put back: refused, it's
			// tried again, and HAProxy is whole once the port is free.
			m.RestartFirst = 100 * time.Millisecond
			again, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer again.Close()
			moved := cfg(fmt.Sprintf("frontend more\n    bind %s\n    http-request deny\n", again.Addr()))
			if err := os.WriteFile(m.ConfigPath, moved, 0o644); err != nil {
				t.Fatal(err)
			}
			var se *StartError
			if err := m.Reload(); !errors.As(err, &se) || !slices.Contains(se.Lost, "unix@"+sock) {
				t.Fatalf("a reload onto a taken port: %+v (%v)", se, err)
			}
			_ = again.Close()
			waitFor(t, "HAProxy started again", func() bool { return m.Counters().Restarts.Load() > 0 })
			serves("after the restart")

			// A janusd that restarted: the running HAProxy isn't its child.
			// Refused, it stays the one to take over from - no second
			// HAProxy beside it.
			last, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer last.Close()
			before := m.Pid()
			// The first janusd is gone: its Manager doesn't start HAProxy
			// again once the second one's took over.
			m.mu.Lock()
			m.cur.stopping = true
			m.mu.Unlock()
			m2 := NewManager(bin, m.ConfigPath, m.PidPath, m.StatsSocketPath)
			m2.Output, m2.Handover, m2.RestartFirst = m.Output, m.Handover, 100*time.Millisecond
			if err := os.WriteFile(m2.ConfigPath, cfg(fmt.Sprintf("frontend more\n    bind %s\n    http-request deny\n", last.Addr())), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := m2.Boot(); !errors.As(err, new(*StartError)) {
				t.Fatalf("a restarted janusd onto a taken port: %v", err)
			}
			if got := readPID(t, m2.PidPath); got != before {
				t.Errorf("the pid file names %d, want the running HAProxy %d", got, before)
			}
			t.Cleanup(func() { _ = m2.Stop(5 * time.Second) })
			_ = last.Close()
			waitFor(t, "taken over", func() bool { return m2.Counters().Restarts.Load() > 0 })
			waitFor(t, "the first HAProxy gone", func() bool { return !m.Running() })
			m = m2
			serves("after the takeover")
		})
	}
}

// A process killed while it starts - the OOM killer - says nothing: the
// refusal does.
func TestKilledStart(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "haproxy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1\" = -c ] && exit 0\nkill -9 $$\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := NewManager(bin, filepath.Join(dir, "haproxy.cfg"), filepath.Join(dir, "haproxy.pid"), filepath.Join(dir, "admin.sock"))
	m.Output = &syncBuffer{}
	t.Cleanup(func() { _ = m.Stop(time.Second) })
	errs, err := m.Apply([]byte("global\n"))
	if !errors.As(err, new(*StartError)) || !strings.Contains(err.Error(), "was killed while it started (killed): out of memory") || !strings.Contains(strings.Join(errs, "\n"), "out of memory") {
		t.Errorf("a killed start: %v %q", err, errs)
	}
}

func TestUnixListener(t *testing.T) {
	for _, c := range []struct{ line, inode, addr string }{
		{"Num       RefCount Protocol Flags    Type St Inode Path", "", ""},
		{"0000000000000000: 00000002 00000000 00010000 0001 01 30146 /run/janus/haproxy-admin.sock.131.tmp", "30146", "unix@/run/janus/haproxy-admin.sock"},
		{"0000000000000000: 00000002 00000000 00010000 0001 01 30147 @janus-https@@@@@@", "30147", "abns@janus-https"},
		{"0000000000000000: 00000002 00000000 00010000 0001 01 30148 /run/with space.sock", "30148", "unix@/run/with space.sock"},
		{"0000000000000000: 00000003 00000000 00000000 0001 03 30149 /run/connected.sock", "", ""},
		{"0000000000000000: 00000002 00000000 00010000 0001 01 30150", "", ""},
	} {
		if inode, addr, ok := unixListener(c.line); inode != c.inode || addr != c.addr || ok != (c.inode != "") {
			t.Errorf("%s: %q %q %v", c.line, inode, addr, ok)
		}
	}
}

func TestWarnings(t *testing.T) {
	old := ProcRoot
	ProcRoot = t.TempDir()
	t.Cleanup(func() { ProcRoot = old })
	dir := filepath.Join(ProcRoot, "sys/net/ipv4")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{"ip_local_port_range": "10240\t65023\n", "ip_local_reserved_ports": "20000\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := &Manager{}
	quiet := "frontend a\n  bind :80,:443 ssl\n  bind [::]:20000\n  bind abns@x\n  bind unix@/run/x.sock\n  # bind :30000\n  bind :${PORT}\n  server s 10.0.0.1:40000\n"
	if w := m.Warnings([]byte(quiet)); len(w) != 0 {
		t.Errorf("warned: %q", w)
	}
	w := m.Warnings([]byte(quiet + "  bind 0.0.0.0:55536-55899\n  bind :443,[::]:30000 v6only\n"))
	if len(w) != 1 || !strings.HasPrefix(w[0], "bind on 30000,55536-55899, inside") || !strings.Contains(w[0], "10240-65023") {
		t.Errorf("got %q", w)
	}
}
