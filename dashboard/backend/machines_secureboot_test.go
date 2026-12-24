package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/swenske/Janus/internal/ovmfvars"
	"github.com/swenske/Janus/internal/releasetrust"
	"github.com/swenske/Janus/internal/schematic"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/dashboard/backend/internal/machines"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
)

// The store the Controller's machines get: Janus's release certificate
// alone by default - what hack/qemu-secureboot-test.sh's store holds -,
// the operator's own besides with -secure-boot-certs.
func TestSecureBootConfig(t *testing.T) {
	s, err := newSecureBootConfig("")
	if err != nil {
		t.Fatal(err)
	}
	release, _ := releasetrust.Trusted()
	vars, err := ovmfvars.Parse(s.vars)
	if err != nil || ovmfvars.SecureBootOn(vars, release...) != nil || len(s.own) != 0 {
		t.Fatalf("default store: %v", err)
	}
	own := t.TempDir() + "/own.pem"
	mine, _, _ := testCA(t)
	if err := os.WriteFile(own, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err = newSecureBootConfig(own)
	if err != nil || len(s.own) != 1 {
		t.Fatalf("with my certificate: %v", err)
	}
	vars, _ = ovmfvars.Parse(s.vars)
	if err := ovmfvars.SecureBootOn(vars, append(release, s.own...)...); err != nil {
		t.Errorf("with my certificate: %v", err)
	}
	if err := os.WriteFile(own, []byte("nothing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newSecureBootConfig(own); err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Errorf("a file without a certificate: %v", err)
	}

	// Which images boot with it.
	def, _ := newSecureBootConfig("")
	for v, want := range map[string]string{
		"v2026.10.31":         "",
		"v2026.12.10-5":       "",
		"v2026.10.30-2":       "before signed images",
		"v2026.12.10-5-3-gab": "isn't a Janus release",
		"":                    "can't be told",
	} {
		if got := def.unsigned(v); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", v, got, want)
		}
	}
	if s.unsigned("v2026.12.10-5-3-gab") != "" || s.unsigned("v2026.10.30") == "" {
		t.Error("with my certificate: my builds boot, an older release still doesn't")
	}

	// A node, both its slots.
	ok := &nodeproxy.NodeInfo{Version: "v2026.12.10-5", InactiveVersion: "v2026.12.08-2", SecureBoot: "off"}
	if why := def.refusal(ok, ""); why != "" {
		t.Errorf("a node with two signed slots: %s", why)
	}
	for name, tc := range map[string]struct {
		edit   func(*nodeproxy.NodeInfo)
		target string
		want   string
	}{
		"no UEFI":        {func(i *nodeproxy.NodeInfo) { i.SecureBoot = "none" }, "", "doesn't boot through UEFI"},
		"too old to say": {func(i *nodeproxy.NodeInfo) { i.SecureBoot = "" }, "", "update it first"},
		"runs unsigned":  {func(i *nodeproxy.NodeInfo) { i.Version = "v2026.10.20" }, "", "the node runs an image"},
		"other slot":     {func(i *nodeproxy.NodeInfo) { i.InactiveVersion = "v2026.10.20" }, "", "other A/B slot"},
		"slot unknown":   {func(i *nodeproxy.NodeInfo) { i.InactiveVersion, i.InactiveError = "", "built before image.json" }, "", "built before image.json"},
		"slot unsaid":    {func(i *nodeproxy.NodeInfo) { i.InactiveVersion = "" }, "", "doesn't say"},
		"update to dev":  {func(*nodeproxy.NodeInfo) {}, "v2026.12.10-5-3-gab", "the update it's asked for"},
	} {
		info := *ok
		tc.edit(&info)
		if got := def.refusal(&info, tc.target); !strings.Contains(got, tc.want) || got == "" {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// secureBootMachine is a ready machine whose node runs a signed release
// in both slots, Secure Boot off.
func secureBootMachine(t *testing.T) (*app, *fakeDriver, *machines.Machine, *fakeNodes) {
	t.Helper()
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	f.mu.Lock()
	f.version, f.inactive, f.secureBoot = "v2026.12.10-5", "v2026.12.08-2", "off"
	f.mu.Unlock()
	if err := a.runner.sync(context.Background(), m.ID); err != nil {
		t.Fatal(err)
	}
	m, _ = a.machines.Get(m.ID)
	if m.SecureBoot != "off" {
		t.Fatalf("the record says Secure Boot %q", m.SecureBoot)
	}
	return a, fake, m, f
}

// Secure Boot turned on, then off: each a stop, the other store, a start
// - the node saying it runs with it.
func TestMachineSecureBootOnAndOff(t *testing.T) {
	a, fake, m, f := secureBootMachine(t)
	if code, body := patch(t, a, m.ID, map[string]any{"secure_boot": true}); code != http.StatusAccepted {
		t.Fatalf("PATCH on: %d %s", code, body)
	}
	got := waitReady(t, a, m.ID)
	if got.Error != "" || !got.Spec.SecureBoot || got.SecureBoot != "on" {
		t.Fatalf("on: %q spec %v node %q\n%s", got.Error, got.Spec.SecureBoot, got.SecureBoot, eventsOf(got))
	}
	fake.mu.Lock()
	ops := slices.Clone(fake.ops)
	fake.mu.Unlock()
	if i := slices.Index(ops, "secure-boot true"); i < 1 || ops[i-1] != "shutdown" {
		t.Errorf("not stopped first: %v", ops)
	}
	if fake.powered[len(fake.powered)-1] != hypervisor.PowerStart {
		t.Errorf("not started again: %v", fake.powered)
	}
	if !strings.Contains(eventsOf(got), "the node runs with Secure Boot on") {
		t.Errorf("history:\n%s", eventsOf(got))
	}

	// Off: no check of the slots - an unsigned one is what it's for.
	f.mu.Lock()
	f.inactive = "v2026.10.20"
	f.mu.Unlock()
	if code, body := patch(t, a, m.ID, map[string]any{"secure_boot": false}); code != http.StatusAccepted {
		t.Fatalf("PATCH off: %d %s", code, body)
	}
	got = waitReady(t, a, m.ID)
	if got.Error != "" || got.Spec.SecureBoot || got.SecureBoot != "off" || !slices.Equal(fake.secureBoot, []bool{true, false}) {
		t.Fatalf("off: %q spec %v node %q driver %v", got.Error, got.Spec.SecureBoot, got.SecureBoot, fake.secureBoot)
	}
	// Asked again: nothing to do.
	if code, body := patch(t, a, m.ID, map[string]any{"secure_boot": false}); code != http.StatusOK {
		t.Fatalf("PATCH off again: %d %s", code, body)
	}
}

// Refused before anything stops: a slot that wouldn't boot, a cluster
// member in service is the apply-settings test's.
func TestMachineSecureBootRefusals(t *testing.T) {
	a, fake, m, f := secureBootMachine(t)
	f.mu.Lock()
	f.inactive = "v2026.10.20"
	f.mu.Unlock()
	code, body := patch(t, a, m.ID, map[string]any{"secure_boot": true})
	if code != http.StatusConflict || !strings.Contains(body, "other A/B slot") {
		t.Fatalf("an unsigned other slot: %d %s", code, body)
	}
	// With an update to a build that isn't a release, in the same request.
	f.mu.Lock()
	f.inactive = "v2026.12.08-2"
	f.mu.Unlock()
	if code, body = patch(t, a, m.ID, map[string]any{"secure_boot": true, "version": "v2026.10.20"}); code != http.StatusConflict || !strings.Contains(body, "the update it's asked for") {
		t.Fatalf("with an update to an unsigned release: %d %s", code, body)
	}
	if f.shutdowns != 0 || len(fake.secureBoot) != 0 {
		t.Errorf("stopped anyway: %d %v", f.shutdowns, fake.secureBoot)
	}
}

// A node whose firmware refuses its image with Secure Boot on never
// answers: Secure Boot goes off again, the node comes back, the update
// fails saying so, and the spec stays off.
func TestMachineSecureBootTurnedOffAgain(t *testing.T) {
	prev := secureBootBootTimeout
	secureBootBootTimeout = 50 * time.Millisecond
	t.Cleanup(func() { secureBootBootTimeout = prev })
	a, fake, m, f := secureBootMachine(t)
	f.mu.Lock()
	f.refusesSigned = true
	f.mu.Unlock()
	if code, body := patch(t, a, m.ID, map[string]any{"secure_boot": true}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	got := waitReady(t, a, m.ID)
	if !strings.Contains(got.Error, "turned off again, the node is back") || got.Spec.SecureBoot || got.SecureBoot != "off" {
		t.Fatalf("%q spec %v node %q", got.Error, got.Spec.SecureBoot, got.SecureBoot)
	}
	if !slices.Equal(fake.secureBoot, []bool{true, false}) {
		t.Errorf("driver %v", fake.secureBoot)
	}
	// Its console said nothing of a firmware: neither does the failure.
	if strings.Contains(got.Error, "firmware") || strings.Contains(eventsOf(got), "firmware") || strings.Contains(eventsOf(got), "its console says why") {
		t.Errorf("a firmware nobody heard:\n%s\n%s", got.Error, eventsOf(got))
	}
}

// What the firmware said of the image it refused is in the failure and
// in the machine's history (#954): the Controller reads the console
// itself from the start on - refused twice, as a machine being started
// refuses it - and nobody else was reading.
func TestMachineSecureBootFailureSaysTheFirmware(t *testing.T) {
	prev, prevRetry := secureBootBootTimeout, firmwareRetry
	secureBootBootTimeout, firmwareRetry = 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() { secureBootBootTimeout, firmwareRetry = prev, prevRetry })
	a, fake, m, f := secureBootMachine(t)
	const refusal = `BdsDxe: failed to load Boot0001 "UEFI Misc Device" from PciRoot(0x0)/Pci(0x2,0x3)/Pci(0x0,0x0): Access Denied`
	fake.mu.Lock()
	first := fake.consoles
	fake.consoleFn = func(ctx context.Context, n int, w io.Writer) error {
		switch n - first {
		case 1:
			return errors.New("Requested operation is not valid: domain is not running")
		case 2:
			return errors.New("operation failed: PTY device is not yet assigned")
		}
		// The firmware, as OVMF prints it: the screen cleared first, the
		// line in two packets.
		for _, p := range []string{
			"\x1b[2J\x1b[01;01H\x1b[=3h\x1b[2J\x1b[01;01HBdsDxe: loading Boot0001 \"UEFI Misc Device\" from PciRoot(0x0)/Pci(0x2,0x3)/Pci(0x0,0x0)\r\n",
			refusal[:40], refusal[40:] + "\r\n",
			"BdsDxe: No bootable option or device was found.\r\nBdsDxe: Press any key to enter the Boot Manager Menu.\r\n",
		} {
			if _, err := io.WriteString(w, p); err != nil {
				return err
			}
		}
		<-ctx.Done()
		return nil
	}
	fake.mu.Unlock()
	f.mu.Lock()
	f.refusesSigned = true
	f.mu.Unlock()
	if code, body := patch(t, a, m.ID, map[string]any{"secure_boot": true}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	got := waitReady(t, a, m.ID)
	want := " - its firmware said: " + refusal + " (with Secure Boot on, an image that isn't signed by a certificate its variables trust) - turned off again, the node is back"
	if !strings.HasSuffix(got.Error, want) || got.Spec.SecureBoot || got.SecureBoot != "off" {
		t.Fatalf("%q spec %v node %q", got.Error, got.Spec.SecureBoot, got.SecureBoot)
	}
	if h := eventsOf(got); !strings.Contains(h, "its firmware said: "+refusal) || !strings.Contains(h, "; turning Secure Boot off again") {
		t.Errorf("history:\n%s", h)
	}
	// It stopped listening before the machine was stopped again: the
	// console it had is the last one opened.
	fake.mu.Lock()
	opened := fake.consoles - first
	fake.mu.Unlock()
	if opened != 3 {
		t.Errorf("%d consoles opened, 3 expected (refused twice, then the firmware's)", opened)
	}
}

// What a firmware says, as a failure ends with it.
func TestFirmwareEar(t *testing.T) {
	const denied = `BdsDxe: failed to load Boot0001 "UEFI Misc Device" from PciRoot(0x0)/Pci(0x2,0x3)/Pci(0x0,0x0): Access Denied`
	const notFound = `BdsDxe: failed to start Boot0002 "UEFI PXEv4 (MAC:525400123456)" from PciRoot(0x0)/Pci(0x3,0x0)/MAC(525400123456,0x1)/IPv4(0.0.0.0,0x0,DHCP,0.0.0.0,0.0.0.0,0.0.0.0): Not Found`
	var ear firmwareEar
	if got := ear.words(true); got != "" {
		t.Errorf("nothing heard: %q", got)
	}
	for _, l := range []string{
		`BdsDxe: loading Boot0001 "UEFI Misc Device" from PciRoot(0x0)/Pci(0x2,0x3)/Pci(0x0,0x0)`,
		"BdsDxe: No bootable option or device was found.",
		"BdsDxe: Press any key to enter the Boot Manager Menu.",
		"2026/12/24 07:50:40 netmgr: hostname plain",
		"",
	} {
		ear.hear(l)
	}
	if got := ear.words(true); got != "" {
		t.Errorf("nothing it failed at: %q", got)
	}
	ear.hear(notFound)
	if got := ear.words(true); got != " - its firmware said: "+notFound {
		t.Errorf("not found is no refusal: %q", got)
	}
	ear.hear("  " + denied + " ")
	ear.hear(denied)
	if got, want := ear.words(false), " - its firmware said: "+notFound+"; "+denied; got != want {
		t.Errorf("Secure Boot off:\n got %q\nwant %q", got, want)
	}
	if got := ear.words(true); !strings.HasSuffix(got, denied+" (with Secure Boot on, an image that isn't signed by a certificate its variables trust)") {
		t.Errorf("Secure Boot on: %q", got)
	}
	// Three lines at most, none longer than a line.
	ear.hear("BdsDxe: failed to load Boot0003 " + strings.Repeat("x", 1000) + ": Not Found")
	ear.hear("BdsDxe: failed to load Boot0004: Not Found")
	if ear.mu.Lock(); len(ear.said) != maxFirmwareLines || len(ear.said[2]) > maxFirmwareLine+len("…") {
		t.Errorf("%d lines, the last one %d bytes", len(ear.said), len(ear.said[len(ear.said)-1]))
	}
	ear.mu.Unlock()
	// A violation is a refusal too.
	var other firmwareEar
	other.hear(`BdsDxe: failed to start Boot0001 "UEFI Misc Device" from PciRoot(0x0)/Pci(0x2,0x3)/Pci(0x0,0x0): Security Violation`)
	if got := other.words(true); !strings.Contains(got, "isn't signed by a certificate") {
		t.Errorf("a security violation: %q", got)
	}
}

// A node that already has it - turned on by hand on its hypervisor -:
// the spec follows, nothing restarts.
func TestMachineSecureBootAlreadyOn(t *testing.T) {
	a, fake, m, f := secureBootMachine(t)
	f.mu.Lock()
	f.secureBoot = "on"
	f.mu.Unlock()
	if err := a.runner.sync(context.Background(), m.ID); err != nil {
		t.Fatal(err)
	}
	code, body := patch(t, a, m.ID, map[string]any{"secure_boot": true})
	if code != http.StatusOK {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	got, _ := a.machines.Get(m.ID)
	if !got.Spec.SecureBoot || f.shutdowns != 0 || len(fake.secureBoot) != 0 {
		t.Errorf("spec %v, shutdowns %d, driver %v", got.Spec.SecureBoot, f.shutdowns, fake.secureBoot)
	}
}

// A new machine with Secure Boot: its hypervisor gets the Controller's
// store; one asking for a release from before signed images is refused.
func TestMachineCreateSecureBoot(t *testing.T) {
	a, fake := newTestApp(t)
	fake.console = "booting\n"
	h := addTrustedHypervisor(t, a)
	image := append([]byte("QFI\xfb\x00\x00\x00\x03"), make([]byte, 4096)...)
	sum := sha256.Sum256(image)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(image) }))
	defer srv.Close()
	prev := resolveVMImage
	t.Cleanup(func() { resolveVMImage = prev })
	resolveVMImage = func(_ context.Context, version string, sc *schematic.Schematic, _ string) (*nodeproxy.VMImage, error) {
		return &nodeproxy.VMImage{State: "ready", Version: "v2026.12.10-5", Schematic: sc.ID(), URL: srv.URL + "/janus.qcow2", SHA256: hex.EncodeToString(sum[:])}, nil
	}
	nic := []machines.NIC{{Network: "lab-mgmt", Name: "mgmt"}}
	rec := call(t, a.handleMachineCreate, "POST", "/api/machines", "POST /api/machines", machines.Spec{Name: "old", HypervisorID: h.ID, NICs: nic, Version: "v2026.10.20", SecureBoot: true})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "before signed images") {
		t.Fatalf("an unsigned release: %d %s", rec.Code, rec.Body)
	}
	want, _ := defaultSecureBoot()
	for _, sb := range []bool{true, false} {
		rec = call(t, a.handleMachineCreate, "POST", "/api/machines", "POST /api/machines", machines.Spec{Name: "lb-" + onOff(sb), HypervisorID: h.ID, NICs: nic, SecureBoot: sb})
		if rec.Code != http.StatusAccepted {
			t.Fatalf("create: %d %s", rec.Code, rec.Body)
		}
		var v machineView
		_ = json.Unmarshal(rec.Body.Bytes(), &v)
		if v.Spec.SecureBoot != sb {
			t.Errorf("the view's spec: %v", v.Spec.SecureBoot)
		}
		m := waitPhase(t, a, v.ID, machines.PhaseRegistering)
		fake.mu.Lock()
		got := fake.vms[m.Ref.UUID].SecureBootVars
		fake.mu.Unlock()
		if sb != (got != nil) || (sb && !bytes.Equal(got, want.vars)) {
			t.Errorf("Secure Boot %v: the hypervisor got %d bytes", sb, len(got))
		}
	}
}
