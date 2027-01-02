package external

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor/external/externaltest"
)

func setup(t *testing.T) (*externaltest.Platform, *hypervisor.Hypervisor, *Driver) {
	t.Helper()
	pollEvery = time.Millisecond
	p := &externaltest.Platform{Token: "secret", Console: "booting\nlogin:"}
	srv := httptest.NewTLSServer(p.Handler())
	t.Cleanup(srv.Close)
	h := &hypervisor.Hypervisor{Name: "x", Kind: hypervisor.KindExternal, TokenSecret: "secret", External: &hypervisor.ExternalConfig{
		URL: srv.URL + "/janus/v1/", Fingerprint: hypervisor.CertificateFingerprint(srv.Certificate().Raw), Networks: []string{"front", "gone"}}}
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	d, err := New(h, "ctl1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return p, h, d
}

var spec = hypervisor.MachineSpec{MachineID: "m1", Name: "janus-a", Hardware: hypervisor.Hardware{VCPUs: 2, MemoryMiB: 1024, MaxVCPUs: 4, MaxMemoryMiB: 2048},
	Image: hypervisor.Image{Name: "base.qcow2", Size: 5}, CIData: []byte("iso"), NICs: []hypervisor.NIC{{Network: "front", MAC: "52:54:00:00:00:01"}},
	Settings: hypervisor.Settings{GuestAgent: true}, SecureBootVars: []byte("vars")}

func TestLife(t *testing.T) {
	p, _, d := setup(t)
	ctx := t.Context()
	info, err := d.HostInfo(ctx)
	if err != nil || info.HostID != "external:rack-1" || info.CPUUsage == nil || *info.CPUUsage != 0.25 || len(info.Networks) != 2 || !info.Networks[0].Active || info.Networks[1].Error == "" {
		t.Errorf("host: %+v %v", info, err)
	}
	if _, err := d.CreateMachine(ctx, spec); err == nil {
		t.Error("made without its image")
	}
	if ok, err := d.HasImage(ctx, spec.Image); ok || err != nil {
		t.Errorf("image before: %v %v", ok, err)
	}
	if err := d.UploadImage(ctx, spec.Image, strings.NewReader("qcow2")); err != nil {
		t.Fatal(err)
	}
	if err := d.UploadImage(ctx, hypervisor.Image{Name: "cut", Size: 9}, strings.NewReader("qcow2")); err == nil {
		t.Error("a cut image was taken")
	}
	if ok, err := d.HasImage(ctx, spec.Image); !ok || err != nil {
		t.Errorf("image: %v %v", ok, err)
	}

	ref, err := d.CreateMachine(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if plan := d.Plan(spec); ref.UUID == "" || ref.MachineID != plan.MachineID || ref.Name != plan.Name {
		t.Errorf("ref %+v, planned %+v", ref, plan)
	}
	p.With(func() {
		if m := p.Machines["m1"]; m.Controller != "ctl1" || string(m.CIData) != "iso" || string(m.Vars) != "vars" || !m.GuestAgent || !slices.Equal(m.NICs, spec.NICs) || m.MaxVCPUs != 4 {
			t.Errorf("made %+v", m)
		}
	})
	st, err := d.MachineStatus(ctx, *ref)
	if err != nil || st.Power != hypervisor.PowerRunning || st.VCPUs != 2 || st.MaxMemoryMiB != 2048 {
		t.Errorf("status: %+v %v", st, err)
	}
	if err := d.Resize(ctx, *ref, 4, 2048); err != nil {
		t.Error(err)
	}
	if err := d.Resize(ctx, *ref, 5, 2048); err == nil || !strings.Contains(err.Error(), "maxima") {
		t.Errorf("beyond its maxima: %v", err)
	}
	var out bytes.Buffer
	if err := d.Console(ctx, *ref, &out); err != nil || out.String() != p.Console {
		t.Errorf("console: %q %v", out.String(), err)
	}
	if err := d.Reconfigure(ctx, *ref, spec.Hardware, nil, hypervisor.Settings{}); err == nil {
		t.Error("changed while it runs")
	}
	if err := d.Power(ctx, *ref, hypervisor.PowerShutdown); err != nil {
		t.Error(err)
	}
	nics := []hypervisor.NIC{{Network: "gone", MAC: "52:54:00:00:00:02"}}
	if err := d.Reconfigure(ctx, *ref, hypervisor.Hardware{VCPUs: 1, MemoryMiB: 512}, nics, hypervisor.Settings{}); err != nil {
		t.Error(err)
	}
	if err := d.SetSecureBoot(ctx, *ref, nil); err != nil {
		t.Error(err)
	}
	p.With(func() {
		if m := p.Machines["m1"]; m.VCPUs != 1 || m.MaxVCPUs != 1 || m.GuestAgent || m.Vars != nil || !slices.Equal(m.NICs, nics) {
			t.Errorf("changed to %+v", m)
		}
	})
	p.With(func() { p.Stuck = "its disk is busy" })
	if err := d.DestroyMachine(ctx, *ref); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("not removed: %v", err)
	}
	p.With(func() { p.Stuck = "" })
	for range 2 { // one already gone isn't an error
		if err := d.DestroyMachine(ctx, *ref); err != nil {
			t.Error(err)
		}
	}
	if _, err := d.MachineStatus(ctx, *ref); !errors.Is(err, hypervisor.ErrNotFound) {
		t.Errorf("gone: %v", err)
	}
}

// Another Controller's machine, or a record that points at another one.
func TestNotOwned(t *testing.T) {
	p, h, d := setup(t)
	p.Images = map[string][]byte{"base.qcow2": []byte("qcow2")}
	ref, err := d.CreateMachine(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(h, "ctl2")
	if err != nil {
		t.Fatal(err)
	}
	forged := *ref
	forged.UUID = "11111111-0000-4000-8000-000000000000"
	for name, c := range map[string]struct {
		d   *Driver
		ref hypervisor.MachineRef
	}{"another Controller": {other, *ref}, "another machine's record": {d, forged}} {
		for what, err := range map[string]error{
			"power":   c.d.Power(t.Context(), c.ref, hypervisor.PowerForceOff),
			"destroy": c.d.DestroyMachine(t.Context(), c.ref),
			"change":  c.d.Reconfigure(t.Context(), c.ref, spec.Hardware, nil, hypervisor.Settings{}),
			"console": c.d.Console(t.Context(), c.ref, &bytes.Buffer{}),
		} {
			if !errors.Is(err, hypervisor.ErrNotOwned) {
				t.Errorf("%s, %s: %v", name, what, err)
			}
		}
	}
	p.With(func() {
		if m := p.Machines["m1"]; m == nil || m.Power != "running" {
			t.Errorf("touched: %+v", m)
		}
	})
}

func TestRefusals(t *testing.T) {
	p, h, d := setup(t)
	p.Images, p.NoSecureBoot = map[string][]byte{"base.qcow2": []byte("qcow2")}, true
	if _, err := d.CreateMachine(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "no Secure Boot") {
		t.Errorf("unsupported: %v", err)
	}
	plain := spec
	plain.SecureBootVars, p.Fail = nil, "no room"
	if _, err := d.CreateMachine(t.Context(), plain); err == nil || !strings.Contains(err.Error(), "no room") {
		t.Errorf("a failure: %v", err)
	}
	plain.NICs = []hypervisor.NIC{{Network: "other"}}
	if _, err := d.CreateMachine(t.Context(), plain); err == nil || !strings.Contains(err.Error(), "allows") {
		t.Errorf("a network it may not use: %v", err)
	}
	h.TokenSecret = "another"
	d, err := New(h, "ctl1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.HostInfo(t.Context()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("another token: %v", err)
	}
	h.External.Fingerprint = strings.Repeat("AA:", 31) + "AA"
	if d, err = New(h, "ctl1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.HostInfo(t.Context()); err == nil || !strings.Contains(err.Error(), "not the trusted") {
		t.Errorf("another certificate: %v", err)
	}
	h.External.Fingerprint = ""
	if _, err := New(h, "ctl1"); err == nil {
		t.Error("connected to an API nobody trusts")
	}
}

// The token stays with the address the operator trusted.
func TestNoRedirect(t *testing.T) {
	followed := false
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer other.Close()
	srv := httptest.NewTLSServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer srv.Close()
	d, err := New(&hypervisor.Hypervisor{TokenSecret: "s", External: &hypervisor.ExternalConfig{URL: srv.URL, Fingerprint: hypervisor.CertificateFingerprint(srv.Certificate().Raw)}}, "c")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.HostInfo(context.Background()); err == nil || followed {
		t.Errorf("followed: %v, %v", followed, err)
	}
}

func TestValidate(t *testing.T) {
	good := hypervisor.ExternalConfig{URL: "https://platform.example.net/janus/v1", Networks: []string{"front"}}
	if good.Address() != "platform.example.net:443" {
		t.Error(good.Address())
	}
	for name, change := range map[string]func(*hypervisor.ExternalConfig){
		"http":          func(c *hypervisor.ExternalConfig) { c.URL = "http://platform.example.net" },
		"a password":    func(c *hypervisor.ExternalConfig) { c.URL = "https://a:b@platform.example.net" },
		"a query":       func(c *hypervisor.ExternalConfig) { c.URL += "?a=b" },
		"no network":    func(c *hypervisor.ExternalConfig) { c.Networks = nil },
		"a bad network": func(c *hypervisor.ExternalConfig) { c.Networks = []string{"a b"} },
		"a bad prefix":  func(c *hypervisor.ExternalConfig) { c.NamePrefix = "-" },
		"a bad CA":      func(c *hypervisor.ExternalConfig) { c.CACert = "x" },
	} {
		c := good
		change(&c)
		if err := (&hypervisor.Hypervisor{Name: "x", Kind: hypervisor.KindExternal, External: &c}).Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
