package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor/external"
	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor/external/externaltest"
	"github.com/swenske/Janus/dashboard/backend/internal/machines"
)

// An external hypervisor, from its addition to a machine destroyed on it.
func TestExternalHypervisor(t *testing.T) {
	a, _ := newTestApp(t)
	before := newDriver
	newDriver = func(h *hypervisor.Hypervisor, id string) (hypervisor.Driver, error) { return external.New(h, id) }
	t.Cleanup(func() { newDriver = before })
	p := &externaltest.Platform{Token: "s3cr3t"}
	srv := httptest.NewTLSServer(p.Handler())
	defer srv.Close()

	settings := map[string]any{"url": srv.URL + "/janus/v1", "networks": []string{"front"}, "fingerprint": "AA"}
	create := func(body map[string]any) (int, string) {
		rec := call(t, a.handleHypervisorCreate, "POST", "/api/hypervisors", "POST /api/hypervisors", body)
		return rec.Code, rec.Body.String()
	}
	if code, body := create(map[string]any{"name": "x1", "external": settings}); code != http.StatusBadRequest || !strings.Contains(body, "token") {
		t.Errorf("without a token: %d %s", code, body)
	}
	code, body := create(map[string]any{"name": "x1", "external": settings, "token_secret": "s3cr3t"})
	var hv hypervisorView
	if err := json.Unmarshal([]byte(body), &hv); err != nil || code != http.StatusCreated || hv.Kind != hypervisor.KindExternal || hv.Trusted || !hv.HasTokenSecret || strings.Contains(body, "s3cr3t") {
		t.Fatalf("add: %d %s", code, body)
	}
	if rec := call(t, a.handleHypervisorPreparation, "POST", "/p", "POST /p", map[string]any{"name": "x1", "external": settings}); rec.Code != http.StatusBadRequest {
		t.Errorf("preparation: %d", rec.Code)
	}

	// Its certificate: read, then trusted by the fingerprint confirmed.
	rec := call(t, a.handleHypervisorProbe, "POST", "/api/hypervisors/"+hv.ID+"/probe", "POST /api/hypervisors/{id}/probe", nil)
	var seen hostKeyView
	if err := json.Unmarshal(rec.Body.Bytes(), &seen); err != nil || seen.Fingerprint == "" {
		t.Fatalf("probe: %d %s", rec.Code, rec.Body)
	}
	trust := func(fp string) int {
		return call(t, a.handleHypervisorTrust, "POST", "/api/hypervisors/"+hv.ID+"/trust", "POST /api/hypervisors/{id}/trust", map[string]string{"fingerprint": fp}).Code
	}
	if code := trust(strings.Repeat("AA:", 31) + "AA"); code != http.StatusConflict {
		t.Errorf("another fingerprint: %d", code)
	}
	if code := trust(strings.ToLower(seen.Fingerprint)); code != http.StatusOK {
		t.Fatalf("trust: %d", code)
	}
	rec = call(t, a.handleHypervisorStatus, "GET", "/api/hypervisors/"+hv.ID+"/status", "GET /api/hypervisors/{id}/status", nil)
	if !strings.Contains(rec.Body.String(), `"hostname":"platform"`) || !strings.Contains(rec.Body.String(), `"cpu_percent":25`) {
		t.Errorf("status: %s", rec.Body)
	}

	image := append([]byte("QFI\xfb\x00\x00\x00\x03"), make([]byte, 4096)...)
	sum := sha256.Sum256(image)
	images := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(image) }))
	defer images.Close()
	rec = call(t, a.handleMachineCreate, "POST", "/api/machines", "POST /api/machines", machines.Spec{
		Name: "lb1", HypervisorID: hv.ID, Image: &machines.ImageSource{URL: images.URL + "/janus-kvm.qcow2", SHA256: hex.EncodeToString(sum[:])},
		NICs: []machines.NIC{{Network: "front", Name: "front", Mode: "dhcp"}},
	})
	var v machineView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != http.StatusAccepted {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	m := waitPhase(t, a, v.ID, machines.PhaseRegistering)
	p.With(func() {
		made := p.Machines[v.ID]
		if made == nil || made.Name != "janus-lb1" || made.UUID != m.Ref.UUID || len(made.CIData) == 0 || len(made.NICs) != 1 || made.NICs[0].MAC != m.Spec.NICs[0].MAC {
			t.Errorf("made %+v, recorded %+v", made, m.Ref)
		}
	})

	// Another address is another platform, to trust again; the token stays.
	settings["url"] = "https://elsewhere.example.net/janus/v1"
	rec = call(t, a.handleHypervisorUpdate, "PATCH", "/api/hypervisors/"+hv.ID, "PATCH /api/hypervisors/{id}", map[string]any{"external": settings})
	if err := json.Unmarshal(rec.Body.Bytes(), &hv); err != nil || hv.Trusted || !hv.HasTokenSecret {
		t.Errorf("another address: %d %s", rec.Code, rec.Body)
	}
}
