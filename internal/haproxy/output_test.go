package haproxy

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// HAProxy prints into one pipe of outputPipeBytes, its stdout and its
// stderr alike.
func TestOutputPipe(t *testing.T) {
	dir := t.TempDir()
	out := &syncBuffer{}
	m := NewManager(fakeHAProxy(t), filepath.Join(dir, "haproxy.cfg"), filepath.Join(dir, "haproxy.pid"), filepath.Join(dir, "sock"))
	m.Output = out
	m.Console = io.Discard
	if err := m.Boot(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Stop(5 * time.Second) })
	waitFor(t, "start", func() bool { return strings.Contains(out.String(), "started") })

	fd := "/proc/" + strconv.Itoa(m.Pid()) + "/fd/"
	var stdout, stderr syscall.Stat_t
	if err := syscall.Stat(fd+"1", &stdout); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat(fd+"2", &stderr); err != nil {
		t.Fatal(err)
	}
	if stdout.Ino != stderr.Ino {
		t.Error("stdout and stderr go to different pipes")
	}
	// Another writer on the same pipe, to ask its size: never read from
	// it (that would take HAProxy's lines).
	f, err := os.OpenFile(fd+"1", os.O_WRONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	size, err := unix.FcntlInt(f.Fd(), unix.F_GETPIPE_SZ, 0)
	if err != nil {
		t.Fatal(err)
	}
	if size != outputPipeBytes {
		t.Errorf("HAProxy's output pipe holds %d bytes, want %d", size, outputPipeBytes)
	}
}

// What HAProxy prints as it exits is all there once its exit is told:
// Stop returns after the copy ended, not merely after the process.
func TestOutputCopiedBeforeExit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "haproxy")
	// 3 MB on its way out: three times the pipe.
	script := "#!/bin/sh\ntrap 'head -c 3000000 /dev/zero | tr \"\\\\000\" x; echo; echo last; exit 0' USR1\necho started\nwhile :; do sleep 0.05; done\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out := &syncBuffer{}
	m := NewManager(path, filepath.Join(dir, "haproxy.cfg"), filepath.Join(dir, "haproxy.pid"), filepath.Join(dir, "sock"))
	m.Output = out
	m.Console = io.Discard
	if err := m.Boot(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "start", func() bool { return strings.Contains(out.String(), "started") })
	if err := m.Stop(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.HasSuffix(got, "\nlast\n") || strings.Count(got, "x") != 3000000 {
		t.Errorf("after Stop, the output has %d bytes, %d x, ends %q", len(got), strings.Count(got, "x"), got[max(0, len(got)-20):])
	}
}
