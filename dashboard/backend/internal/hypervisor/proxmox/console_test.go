package proxmox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
)

// consolePVE is VM 101's console as Proxmox VE serves it: termproxy's
// ticket, then a websocket that answers "OK" and the console's output -
// and stays open whatever happens to the machine, as termproxy's does
// once "qm terminal" is gone.
type consolePVE struct {
	mu     sync.Mutex
	status string
	pid    int
}

func (f *consolePVE) set(status string, pid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.pid = status, pid
}

func (f *consolePVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var data any
	switch p := strings.TrimPrefix(r.URL.Path, "/api2/json"); {
	case r.Method == http.MethodGet && p == "/nodes/pve1/qemu/101/config":
		data = map[string]any{"name": "janus-lb1",
			"description": "Janus node lb1, created by a Janus Controller - change it there, not here.\n\njanus-controller=ctl1 janus-machine=m1"}
	case r.Method == http.MethodGet && p == "/nodes/pve1/qemu/101/status/current":
		f.mu.Lock()
		st := map[string]any{"status": f.status}
		if f.pid != 0 {
			st["pid"] = f.pid
		}
		f.mu.Unlock()
		data = st
	case r.Method == http.MethodPost && p == "/nodes/pve1/qemu/101/termproxy":
		data = map[string]any{"port": 5900, "ticket": "PVEVNC:ticket", "user": "janus-ctl@pve!controller"}
	case r.Method == http.MethodGet && p == "/nodes/pve1/qemu/101/vncwebsocket":
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		if _, _, err := c.Read(r.Context()); err != nil { // the ticket
			return
		}
		if err := c.Write(r.Context(), websocket.MessageBinary, []byte("OKBdsDxe: loading Boot0001\r\n")); err != nil {
			return
		}
		for { // keepalives, until the client leaves
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
		}
	default:
		w.WriteHeader(http.StatusNotImplemented)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// syncBuffer is a console's output, read while it's written.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A console ends when its machine stops or starts again - termproxy's
// websocket doesn't -, and none opens on a stopped machine.
func TestConsoleEndsWithItsRun(t *testing.T) {
	defer func(d time.Duration) { consoleCheck = d }(consoleCheck)
	consoleCheck = 20 * time.Millisecond
	pve := &consolePVE{status: "stopped"}
	srv := httptest.NewTLSServer(pve)
	t.Cleanup(srv.Close)
	h := &hypervisor.Hypervisor{Kind: hypervisor.KindProxmox, Name: "pve1", TokenSecret: "s3cr3t", Proxmox: &hypervisor.ProxmoxConfig{
		URL: srv.URL, Node: "pve1", TokenID: "janus-ctl@pve!controller", Pool: "janus", Storage: "local-lvm", ImageStorage: "janus-images",
		Networks: []string{"vmbr0"}, Fingerprint: Fingerprint(srv.Certificate().Raw),
	}}
	d, err := New(h, "ctl1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ref := hypervisor.MachineRef{MachineID: "m1", UUID: "101", Name: "janus-lb1"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := d.Console(ctx, ref, &syncBuffer{}); err == nil || !strings.Contains(err.Error(), "isn't running") {
		t.Fatalf("a stopped machine's console: %v", err)
	}

	for _, end := range []struct {
		name   string
		status string
		pid    int
	}{{"stopped", "stopped", 0}, {"restarted", "running", 4243}} {
		pve.set("running", 4242)
		out := &syncBuffer{}
		done := make(chan error, 1)
		go func() { done <- d.Console(ctx, ref, out) }()
		for !strings.Contains(out.String(), "Boot0001") {
			select {
			case err := <-done:
				t.Fatalf("%s: the console ended before its output: %v", end.name, err)
			case <-time.After(10 * time.Millisecond):
			}
		}
		select {
		case err := <-done:
			t.Fatalf("%s: the console ended while the machine ran: %v", end.name, err)
		case <-time.After(5 * consoleCheck):
		}
		pve.set(end.status, end.pid)
		select {
		case err := <-done:
			if !errors.Is(err, errRunEnded) {
				t.Errorf("%s: the console ended with %v", end.name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the console stayed open", end.name)
		}
	}

	// Its reader leaving ends it without an error.
	pve.set("running", 4244)
	cctx, ccancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- d.Console(cctx, ref, &syncBuffer{}) }()
	time.Sleep(5 * consoleCheck)
	ccancel()
	if err := <-done; err != nil {
		t.Errorf("a console its reader left: %v", err)
	}
}
