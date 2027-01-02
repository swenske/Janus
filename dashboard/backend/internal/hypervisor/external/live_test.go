package external

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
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
	"github.com/swenske/Janus/internal/ovmfvars"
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
//	JANUS_EXTERNAL_SECURE_BOOT_CERT  the PEM certificate the image is signed by: also tries
//	                      Secure Boot, and a size that changes while the node runs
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
	if cert := os.Getenv("JANUS_EXTERNAL_SECURE_BOOT_CERT"); cert != "" {
		grows(ctx, t, d, *ref, spec.NICs, cert, power, answers)
	}
	other, err := New(h, "another-controller")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.DestroyMachine(ctx, *ref); !errors.Is(err, hypervisor.ErrNotOwned) {
		t.Errorf("another Controller's: %v", err)
	}
}

// grows gives the node Secure Boot with cert's keys, and room to grow: it
// must still start, and see what it's given while it runs.
func grows(ctx context.Context, t *testing.T, d *Driver, ref hypervisor.MachineRef, nics []hypervisor.NIC, cert string,
	power func(hypervisor.PowerState) *hypervisor.MachineStatus, answers func(string),
) {
	t.Helper()
	raw, err := os.ReadFile(cert)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatalf("%s: no PEM certificate", cert)
	}
	trusted, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	vars, err := ovmfvars.SecureBoot4M(trusted)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Power(ctx, ref, hypervisor.PowerShutdown); err != nil {
		t.Fatal(err)
	}
	power(hypervisor.PowerOff)
	room := hypervisor.Hardware{VCPUs: 1, MemoryMiB: 1024, MaxVCPUs: 3, MaxMemoryMiB: 3072}
	if err := d.Reconfigure(ctx, ref, room, nics, hypervisor.Settings{}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSecureBoot(ctx, ref, vars); err != nil {
		t.Fatal(err)
	}
	if err := d.Power(ctx, ref, hypervisor.PowerStart); err != nil {
		t.Fatal(err)
	}
	if st := power(hypervisor.PowerRunning); st.VCPUs != 1 || st.MemoryMiB != 1024 || st.MaxVCPUs != 3 || st.MaxMemoryMiB != 3072 {
		t.Errorf("with room to grow: %+v", st)
	}
	answers("with Secure Boot, and room to grow")
	var console syncBuffer
	go func() { _ = d.Console(ctx, ref, &console) }()
	// The node says itself what it was given: "hotplug: 1 CPUs -> 3 - ...",
	// "hotplug: memory 885 MiB -> 1909 MiB".
	says := func(text string) {
		t.Helper()
		for began := time.Now(); time.Since(began) < time.Minute; time.Sleep(time.Second) {
			if _, after, ok := strings.Cut(console.String(), text); ok {
				line, _, _ := strings.Cut(after, "\n")
				t.Logf("the node: %s%s", text, strings.TrimSpace(line))
				return
			}
		}
		t.Errorf("no %q on its console:\n%s", text, console.String())
	}
	for _, to := range []struct {
		vcpus, memoryMiB int
		cpus             string
	}{{3, 2048, "hotplug: 1 CPUs -> 3"}, {1, 1024, "hotplug: 3 CPUs -> 1"}} {
		if err := d.Resize(ctx, ref, to.vcpus, to.memoryMiB); err != nil {
			t.Fatalf("resize to %d vCPUs, %d MiB: %v", to.vcpus, to.memoryMiB, err)
		}
		if st := power(hypervisor.PowerRunning); st.VCPUs != to.vcpus || st.MemoryMiB != to.memoryMiB {
			t.Errorf("resized to %d vCPUs, %d MiB: %+v", to.vcpus, to.memoryMiB, st)
		}
		says(to.cpus)
		if to.memoryMiB > 1024 {
			says("hotplug: memory ")
		}
	}
	answers("after both")
}
