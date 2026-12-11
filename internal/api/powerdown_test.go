package api

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/swenske/Janus/internal/haproxy"
)

func TestStepTimer(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tm := newStepTimer(func() time.Time { return now })
	now = now.Add(4712345 * time.Microsecond)
	tm.done("haproxy stopped")
	now = now.Add(3 * time.Millisecond)
	tm.done("shutdown hooks")
	now = now.Add(57 * time.Second)
	tm.done("sync")
	if got, want := tm.String(), "haproxy stopped 4.712s, shutdown hooks 3ms, sync 57s"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestPowerVerb(t *testing.T) {
	for cmd, want := range map[int]string{
		syscall.LINUX_REBOOT_CMD_RESTART:   "rebooting",
		syscall.LINUX_REBOOT_CMD_KEXEC:     "rebooting through kexec",
		syscall.LINUX_REBOOT_CMD_POWER_OFF: "powering off",
	} {
		if got := powerVerb(cmd); got != want {
			t.Errorf("powerVerb(%#x) = %q, want %q", cmd, got, want)
		}
	}
}

// Presses a moment apart each run PowerButton in their own goroutine
// (cmd/janusd's powerbutton.go): one takes the node down and says so,
// the others are only logged - even when they all check at once.
func TestPowerButtonPressedTogether(t *testing.T) {
	var buf syncBuffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&buf)
	var mu sync.Mutex
	downs := 0
	release := make(chan struct{})
	defer func(old func(string, *haproxy.Manager, int)) { goDown = old }(goDown)
	goDown = func(who string, _ *haproxy.Manager, cmd int) {
		mu.Lock()
		downs++
		mu.Unlock()
		if who != "power button" || cmd != syscall.LINUX_REBOOT_CMD_POWER_OFF {
			t.Errorf("goDown(%q, %#x)", who, cmd)
		}
		<-release
	}
	defer goingDown.Store(false)

	const presses = 20
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range presses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			PowerButton(nil, "LNXPWRBN:00")
		}()
	}
	close(start)
	// All but the first return at once; the first waits in goDown.
	deadline := time.Now().Add(10 * time.Second)
	for strings.Count(buf.String(), "already going down") < presses-1 {
		if time.Now().After(deadline) {
			t.Fatalf("the other presses weren't logged:\n%s", buf.String())
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	out := buf.String()
	if n := strings.Count(out, "power button: LNXPWRBN:00 pressed - shutting down"); n != 1 {
		t.Errorf("%d presses said they shut the node down, want 1:\n%s", n, out)
	}
	if n := strings.Count(out, "power button: LNXPWRBN:00 pressed - already going down"); n != presses-1 {
		t.Errorf("%d presses only logged, want %d:\n%s", n, presses-1, out)
	}
	if downs != 1 {
		t.Errorf("the node went down %d times, want 1", downs)
	}
}

// syncBuffer is a bytes.Buffer log can write to from several goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
