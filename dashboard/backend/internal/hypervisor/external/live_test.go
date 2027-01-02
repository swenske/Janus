package external

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/cidata"
	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	janusv1 "github.com/swenske/Janus/gen/janus/v1beta1"
)

// syncBuffer is a console read while the test goes on.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// TestLive runs a node's life on a real external hypervisor - the check
// docs/guide/external-hypervisor.md offers whoever writes one:
//
//	JANUS_EXTERNAL_URL    the API ("http://...": served over TLS by the test itself)
//	JANUS_EXTERNAL_TOKEN  its token
//	JANUS_EXTERNAL_CA     the PEM file of the CA that signs it (https)
//	JANUS_EXTERNAL_NETWORK, JANUS_EXTERNAL_ADDRESS  a network, and a free address on it ("192.0.2.9/24")
//	                      the test reaches: the node answers there
//	JANUS_EXTERNAL_GATEWAY  its gateway, when the test runs on another network
//	JANUS_EXTERNAL_IMAGE  a janus-kvm.qcow2
func TestLive(t *testing.T) {
	base := os.Getenv("JANUS_EXTERNAL_URL")
	if base == "" {
		t.Skip("JANUS_EXTERNAL_URL isn't set")
	}
	network, address := os.Getenv("JANUS_EXTERNAL_NETWORK"), os.Getenv("JANUS_EXTERNAL_ADDRESS")
	cfg := &hypervisor.ExternalConfig{URL: base, Networks: []string{network}}
	if u, err := url.Parse(base); err == nil && u.Scheme == "http" {
		p := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(&url.URL{Scheme: "http", Host: u.Host}) }, FlushInterval: -1}
		srv := httptest.NewTLSServer(p)
		defer srv.Close()
		cfg.URL, cfg.Fingerprint = srv.URL+u.Path, hypervisor.CertificateFingerprint(srv.Certificate().Raw)
	} else {
		ca, err := os.ReadFile(os.Getenv("JANUS_EXTERNAL_CA"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.CACert = string(ca)
	}
	h := &hypervisor.Hypervisor{Name: "live", Kind: hypervisor.KindExternal, TokenSecret: strings.TrimSpace(os.Getenv("JANUS_EXTERNAL_TOKEN")), External: cfg}
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	d, err := New(h, "livetest")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	info, err := d.HostInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("host %s, %s, %d CPUs, %d MiB, %d MiB of disk free", info.Hostname, info.HypervisorVersion, info.CPUs, info.MemoryTotal>>20, info.Storage.Available>>20)
	if len(info.Networks) != 1 || !info.Networks[0].Active || info.CPUs < 1 || info.MemoryTotal == 0 || !info.Storage.Active {
		t.Errorf("host: %+v", info)
	}

	f, err := os.Open(os.Getenv("JANUS_EXTERNAL_IMAGE"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	img := hypervisor.Image{Name: "janus-live-test.qcow2", Size: st.Size()}
	if err := d.UploadImage(ctx, img, f); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.HasImage(ctx, img); !ok || err != nil {
		t.Fatalf("image: %v %v", ok, err)
	}

	const mac = "52:54:00:4a:61:01"
	ci, err := cidata.Build(t.TempDir(), cidata.UserData{Network: &janusv1.NetworkConfig{Hostname: "live-test", Interfaces: []*janusv1.NetworkInterface{
		{Name: "front", Mac: mac, Mode: janusv1.AddressingMode_ADDRESSING_MODE_STATIC, Addresses: []string{address}, Gateway: os.Getenv("JANUS_EXTERNAL_GATEWAY")}}}})
	if err != nil {
		t.Fatal(err)
	}
	spec := hypervisor.MachineSpec{MachineID: "livetest1", Name: "janus-live-test", Hardware: hypervisor.Hardware{VCPUs: 1, MemoryMiB: 768}, Image: img, CIData: ci,
		NICs: []hypervisor.NIC{{Network: network, MAC: mac}}}
	start := time.Now()
	ref, err := d.CreateMachine(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := d.DestroyMachine(ctx, *ref); err != nil {
			t.Errorf("destroy: %v", err)
		}
		if _, err := d.MachineStatus(ctx, *ref); !errors.Is(err, hypervisor.ErrNotFound) {
			t.Errorf("after: %v", err)
		}
	}()
	t.Logf("made in %s, %s", time.Since(start).Round(time.Second), ref.UUID)

	var console syncBuffer
	read := make(chan error, 1)
	go func() { read <- d.Console(ctx, *ref, &console) }()

	ip, _, err := net.ParseCIDR(address)
	if err != nil {
		t.Fatal(err)
	}
	answers := func(what string) {
		t.Helper()
		began := time.Now()
		for time.Since(began) < 2*time.Minute {
			if c, err := net.DialTimeout("tcp", net.JoinHostPort(ip.String(), "9505"), time.Second); err == nil {
				_ = c.Close()
				t.Logf("%s: the node answers after %s", what, time.Since(began).Round(time.Second))
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Fatalf("%s: the node never answers; its console:\n%s", what, console.String())
	}
	power := func(want hypervisor.PowerState) *hypervisor.MachineStatus {
		t.Helper()
		var st *hypervisor.MachineStatus
		for began := time.Now(); time.Since(began) < time.Minute; time.Sleep(time.Second) {
			if st, err = d.MachineStatus(ctx, *ref); err != nil {
				t.Fatal(err)
			}
			if st.Power == want {
				return st
			}
		}
		t.Fatalf("power %s, want %s", st.Power, want)
		return nil
	}
	answers("made")
	if err := d.Reconfigure(ctx, *ref, spec.Hardware, spec.NICs, hypervisor.Settings{}); err == nil {
		t.Error("changed while it runs")
	}
	if err := d.Power(ctx, *ref, hypervisor.PowerShutdown); err != nil {
		t.Fatal(err)
	}
	power(hypervisor.PowerOff)
	select {
	case err := <-read:
		t.Logf("the console ended with the machine (%v), %d bytes", err, len(console.String()))
	case <-time.After(30 * time.Second):
		t.Error("the console outlives the machine")
	}
	if !strings.Contains(console.String(), "janusd") {
		t.Errorf("the console:\n%s", console.String())
	}
	if err := d.Reconfigure(ctx, *ref, hypervisor.Hardware{VCPUs: 2, MemoryMiB: 1024}, spec.NICs, hypervisor.Settings{}); err != nil {
		t.Fatal(err)
	}
	if err := d.Power(ctx, *ref, hypervisor.PowerStart); err != nil {
		t.Fatal(err)
	}
	if st := power(hypervisor.PowerRunning); st.VCPUs != 2 || st.MemoryMiB != 1024 {
		t.Errorf("its new size: %+v", st)
	}
	answers("with another size")
	if err := d.Power(ctx, *ref, hypervisor.PowerReset); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	answers("after a reset")
	other, err := New(h, "another-controller")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.DestroyMachine(ctx, *ref); !errors.Is(err, hypervisor.ErrNotOwned) {
		t.Errorf("another Controller's: %v", err)
	}
}
