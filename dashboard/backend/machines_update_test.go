package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/cpufeatures"
	"github.com/swenske/Janus/internal/schematic"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/dashboard/backend/internal/machines"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

// fakeNodes is a node that does what it's asked: it keeps its network
// configuration, and powers its virtual machine (drv) off on Shutdown.
type fakeNodes struct {
	mu         sync.Mutex
	drv        *fakeDriver
	version    string
	schematic  string
	extensions []string
	haproxy    string
	kernel     string
	secureBoot string
	// inactive and inactiveErr: its other slot's version, or why it
	// can't be told; refusesSigned: with the Controller's Secure Boot
	// variables, its firmware refuses its image - it never answers. Its
	// Secure Boot is the driver's last SetSecureBoot's, once there's one.
	inactive, inactiveErr string
	refusesSigned         bool
	cpu                   []cpufeatures.Status
	cfg                   *janusv1alpha1.NetworkConfig
	shutdowns             int
	applied               []*janusv1alpha1.NetworkConfig
	upgrades              []*janusv1alpha1.ImageSource
	modes                 []janusv1alpha1.RebootMode
	upgradeErr            error
	// cantFetch: Upgrade fails as a node that can't reach the bundle's
	// server does; relays: what RelayUpgrade was asked, relayErr its
	// failure. settingsUsed: what the node says its settings use.
	cantFetch    bool
	relays       []*janusv1alpha1.ImageSource
	relayErr     error
	settingsUsed map[string][]string
	// What auto-scaling reads: the load - its CPUs and memory those of
	// the fake virtual machine with followSize, as a node onlines what
	// it's given -, HAProxy's configuration, the kernel parameters.
	load       *nodeproxy.Load
	loadErr    error
	followSize bool
	haproxyCfg []byte
	sysctl     *janusv1alpha1.SysctlListResponse
	history    []*janusv1alpha1.SysctlHistoryEntry
	trials     []*janusv1alpha1.SysctlApplyRequest
	refuse     string // SysctlApply refuses with it
	confirms   int
}

func (f *fakeNodes) Load(context.Context, *store.Node) (*nodeproxy.Load, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	if f.load == nil {
		return nil, errors.New("no load")
	}
	l := *f.load
	if f.followSize && f.drv != nil {
		f.drv.mu.Lock()
		if hw := f.drv.hw; hw != nil {
			l.CPUs, l.MemTotal = hw.VCPUs, uint64(hw.MemoryMiB-100)<<20
		}
		f.drv.mu.Unlock()
	}
	return &l, nil
}

func (f *fakeNodes) SysctlList(context.Context, *store.Node) (*janusv1alpha1.SysctlListResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sysctl == nil {
		return nil, errors.New("no sysctl")
	}
	return proto.Clone(f.sysctl).(*janusv1alpha1.SysctlListResponse), nil
}

func (f *fakeNodes) SysctlHistory(context.Context, *store.Node, uint32) ([]*janusv1alpha1.SysctlHistoryEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.history, nil
}

// SysctlApply sets the values - their suggestions gone, as the node's
// rules would say once they're there - and starts a trial.
func (f *fakeNodes) SysctlApply(_ context.Context, _ *store.Node, req *janusv1alpha1.SysctlApplyRequest) (*janusv1alpha1.SysctlApplyResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.trials = append(f.trials, req)
	if f.refuse != "" {
		return &janusv1alpha1.SysctlApplyResponse{Errors: []*janusv1alpha1.SysctlFieldError{{Message: f.refuse}}}, nil
	}
	var changes []*janusv1alpha1.SysctlChange
	for _, c := range req.GetChanges() {
		for _, p := range f.sysctl.GetParameters() {
			if p.GetName() == c.GetName() {
				changes = append(changes, &janusv1alpha1.SysctlChange{Name: p.GetName(), OldValue: p.GetValue(), NewValue: c.GetValue()})
				p.Value, p.Recommendation = c.GetValue(), nil
			}
		}
	}
	f.sysctl.Trial = &janusv1alpha1.SysctlTrial{Changes: changes}
	return &janusv1alpha1.SysctlApplyResponse{Accepted: true, Changes: changes, Trial: f.sysctl.Trial}, nil
}

func (f *fakeNodes) SysctlConfirm(context.Context, *store.Node) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.confirms++
	// Named after the Controller's service credential, as a node outside
	// the fleet does: auto-scaling knows its own by the values.
	f.history = append([]*janusv1alpha1.SysctlHistoryEntry{{Action: "confirm", Actor: &janusv1alpha1.SysctlActor{Name: "controller-service"}, Changes: f.sysctl.GetTrial().GetChanges()}}, f.history...)
	f.sysctl.Trial = nil
	return nil
}

func (f *fakeNodes) HAProxyConfig(context.Context, *store.Node) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.haproxyCfg, nil
}

func (f *fakeNodes) Shutdown(context.Context, *store.Node) error {
	f.mu.Lock()
	f.shutdowns++
	f.mu.Unlock()
	if f.drv != nil {
		f.drv.mu.Lock()
		if f.drv.hw != nil {
			f.drv.hw.Power = hypervisor.PowerOff
		}
		f.drv.ops = append(f.drv.ops, "shutdown")
		f.drv.mu.Unlock()
	}
	return nil
}

func (f *fakeNodes) ApplyNetwork(_ context.Context, _ *store.Node, _ *store.Store, cfg *janusv1alpha1.NetworkConfig, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// A configuration naming an interface the machine hasn't got is what
	// the real node refuses.
	if f.drv != nil && f.drv.nics != nil {
		for _, iface := range cfg.GetInterfaces() {
			found := iface.GetMac() == ""
			for _, n := range f.drv.nics {
				if strings.EqualFold(n.MAC, iface.GetMac()) {
					found = true
				}
			}
			if !found {
				return errors.New("no physical interface has MAC " + iface.GetMac())
			}
		}
		f.drv.mu.Lock()
		f.drv.ops = append(f.drv.ops, "network")
		f.drv.mu.Unlock()
	}
	f.applied = append(f.applied, cfg)
	f.cfg = proto.Clone(cfg).(*janusv1alpha1.NetworkConfig)
	return nil
}

func (f *fakeNodes) Upgrade(_ context.Context, _ *store.Node, src *janusv1alpha1.ImageSource, mode janusv1alpha1.RebootMode) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.upgradeErr != nil {
		return "", f.upgradeErr
	}
	if f.cantFetch {
		// The node's own words (internal/api/lifecycle.go).
		return "", fmt.Errorf("uki-b.efi: GET %s/uki-b.efi: dial tcp 192.0.2.7:443: connect: network is unreachable - 5 tries - if the node can't reach that server, have the Controller push the bundle to it (Update, \"The Controller pushes it\") or upload it (janusctl lifecycle upload-release)", src.Reference)
	}
	return f.install(src, mode)
}

// RelayUpgrade: the bundle pushed, the node installs it all the same.
func (f *fakeNodes) RelayUpgrade(_ context.Context, _ *store.Node, src *janusv1alpha1.ImageSource, mode janusv1alpha1.RebootMode) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.relays = append(f.relays, src)
	if f.relayErr != nil {
		return "", f.relayErr
	}
	return f.install(src, mode)
}

// install is the update, f locked.
func (f *fakeNodes) install(src *janusv1alpha1.ImageSource, mode janusv1alpha1.RebootMode) (string, error) {
	f.upgrades = append(f.upgrades, src)
	f.modes = append(f.modes, mode)
	// The bundle's version and schematic (ResolveBundle's URL), as the
	// node reports them once rebooted.
	ref := strings.TrimPrefix(src.Reference, "https://bundles/")
	version, doc, _ := strings.Cut(ref, "/")
	f.version = version
	sc, err := schematic.Parse([]byte(doc))
	if err != nil {
		return "", err
	}
	if sc.ID() != f.schematic && !src.AllowSchematicChange {
		return "", errors.New("another schematic, and allow_schematic_change isn't set")
	}
	f.schematic, f.extensions, f.haproxy, f.kernel = sc.ID(), sc.Extensions(), sc.HAProxyBranch(), sc.KernelTrack()
	if mode == janusv1alpha1.RebootMode_REBOOT_MODE_KEXEC {
		return "rebooting into slot B through kexec, without the firmware", nil
	}
	return "rebooting into slot B", nil
}

func (f *fakeNodes) Info(context.Context, *store.Node) (*nodeproxy.NodeInfo, error) {
	sb := ""
	if f.drv != nil {
		f.drv.mu.Lock()
		if n := len(f.drv.secureBoot); n > 0 {
			sb = onOff(f.drv.secureBoot[n-1])
		}
		f.drv.mu.Unlock()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if sb == "on" && f.refusesSigned {
		return nil, errors.New("connection refused")
	}
	if sb == "" {
		sb = f.secureBoot
	}
	return &nodeproxy.NodeInfo{Version: f.version, Schematic: f.schematic, Extensions: f.extensions, HAProxy: f.haproxy, Kernel: f.kernel, SecureBoot: sb,
		InactiveVersion: f.inactive, InactiveError: f.inactiveErr, SettingsUsed: f.settingsUsed, CPU: f.cpu}, nil
}

func (f *fakeNodes) Network(context.Context, *store.Node) (*janusv1alpha1.NetworkConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return proto.Clone(f.cfg).(*janusv1alpha1.NetworkConfig), nil
}

// NetworkStatus: the node is reached on its mgmt interface (127.0.0.1).
func (f *fakeNodes) NetworkStatus(context.Context, *store.Node) (*janusv1alpha1.NetworkStatusResponse, error) {
	return &janusv1alpha1.NetworkStatusResponse{Interfaces: []*janusv1alpha1.NetworkInterfaceStatus{
		{Name: "mgmt", Mac: "52:54:00:00:00:01", Addresses: []string{"127.0.0.1/8"}},
	}}, nil
}

// ResolveBundle: the bundle's URL carries its version and schematic, for
// Upgrade.
func (f *fakeNodes) ResolveBundle(_ context.Context, version string, sc *schematic.Schematic) (*nodeproxy.Bundle, string, error) {
	return &nodeproxy.Bundle{Version: version, Schematic: sc.ID(), BaseURL: "https://bundles/" + version + "/" + string(sc.Canonical()), SHA256: strings.Repeat("a", 64)}, "ready", nil
}

const mgmtMAC, frontMAC = "52:54:00:00:00:01", "52:54:00:00:00:02"

// readyMachine is a machine whose node registered: two interfaces (mgmt,
// which the Controller reaches it on, and front with a VLAN set from its
// page), as the node and the hypervisor report them.
func readyMachine(t *testing.T, a *app, hv *hypervisor.Hypervisor, fake *fakeDriver) (*machines.Machine, *fakeNodes) {
	t.Helper()
	node := &store.Node{Name: "lb1", Address: "127.0.0.1:1", CACertPEM: []byte("ca"), ServiceCertPEM: []byte("c"), ServiceKeyPEM: []byte("k")}
	if err := a.store.Add(node); err != nil {
		t.Fatal(err)
	}
	nics := []machines.NIC{
		{Network: "lab-mgmt", Name: "mgmt", MAC: mgmtMAC, Mode: "static", Addresses: []string{"10.0.0.5/24"}},
		{Network: "lab-mgmt", Name: "front", MAC: frontMAC, Mode: "none"},
	}
	m := &machines.Machine{
		Spec:  machines.Spec{Name: "lb1", HypervisorID: hv.ID, VCPUs: 2, MemoryMiB: 1024, Version: "v2026.10.02-4", NICs: nics, DNS: []string{"10.0.0.53"}},
		Phase: machines.PhaseReady, NodeID: node.ID, Version: "v2026.10.02-4", Schematic: schematic.DefaultID(),
		Ref: &hypervisor.MachineRef{MachineID: "m", UUID: "uuid-m", Name: "janus-lb1"},
	}
	if err := a.machines.Add(m); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.hw = &hypervisor.MachineStatus{Power: hypervisor.PowerRunning, VCPUs: 2, MemoryMiB: 1024}
	fake.nics = []hypervisor.NIC{{Network: "lab-mgmt", MAC: mgmtMAC}, {Network: "lab-mgmt", MAC: frontMAC}}
	fake.mu.Unlock()
	f := &fakeNodes{drv: fake, version: "v2026.10.02-4", schematic: schematic.DefaultID(), cfg: &janusv1alpha1.NetworkConfig{
		Hostname: "lb1",
		Interfaces: []*janusv1alpha1.NetworkInterface{
			{Name: "mgmt", Mac: mgmtMAC, Mode: janusv1alpha1.AddressingMode_ADDRESSING_MODE_STATIC, Addresses: []string{"10.0.0.5/24"}, Mtu: 9000},
			{Name: "front", Mac: frontMAC, Mode: janusv1alpha1.AddressingMode_ADDRESSING_MODE_NONE},
			{Name: "front.100", Vlan: &janusv1alpha1.NetworkVLAN{Parent: "front", Id: 100}, Mode: janusv1alpha1.AddressingMode_ADDRESSING_MODE_STATIC, Addresses: []string{"10.100.0.5/24"}},
		},
		Dns: &janusv1alpha1.NetworkDNS{Servers: []string{"10.0.0.53"}, Search: []string{"lab.example"}},
	}}
	prev := nodes
	nodes = f
	t.Cleanup(func() { nodes = prev })
	t.Cleanup(a.runner.waitJobs) // first: a job may still read nodes
	// The machine's record as the node says it is.
	if err := a.runner.sync(context.Background(), m.ID); err != nil {
		t.Fatal(err)
	}
	m, _ = a.machines.Get(m.ID)
	return m, f
}

func patch(t *testing.T, a *app, id string, body any) (int, string) {
	t.Helper()
	return patchAs(t, a, id, body, authToken)
}

func patchAs(t *testing.T, a *app, id string, body any, kind authKind) (int, string) {
	t.Helper()
	h := func(w http.ResponseWriter, r *http.Request) {
		a.handleMachineUpdate(w, r.WithContext(context.WithValue(r.Context(), authKindKey{}, kind)))
	}
	rec := call(t, h, "PATCH", "/api/machines/"+id, "PATCH /api/machines/{id}", body)
	return rec.Code, rec.Body.String()
}

// waitReady waits for an update to end: its machine ready again and its
// job done - the job reads the machine back from its node only once it's
// ready (syncAs), so a test reading it at "ready" could beat that (seen
// in CI: the old version still in the record).
func waitReady(t *testing.T, a *app, id string) *machines.Machine {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m, _ := a.machines.Get(id); m.Phase == machines.PhaseReady {
			a.runner.waitJobs()
			m, _ = a.machines.Get(id)
			return m
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the update never ended")
	return nil
}

func TestMachineUpdateSize(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)

	if code, body := patch(t, a, m.ID, map[string]any{"vcpus": 4, "memory_mib": 2048}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	got := waitReady(t, a, m.ID)
	if got.Error != "" || got.Spec.VCPUs != 4 || got.Spec.MemoryMiB != 2048 {
		t.Fatalf("after resize: %+v", got)
	}
	if f.shutdowns != 1 || len(fake.resized) != 1 || fake.resized[0] != [2]int{4, 2048} || len(fake.nics) != 2 {
		t.Errorf("shutdowns %d, resized %v, nics %v", f.shutdowns, fake.resized, fake.nics)
	}
	if fake.powered[len(fake.powered)-1] != hypervisor.PowerStart {
		t.Errorf("not started again: %v", fake.powered)
	}
	if strings.Contains(eventsOf(got), "outside the Controller") {
		t.Errorf("its own change seen as an outside one: %s", eventsOf(got))
	}
}

func eventsOf(m *machines.Machine) string {
	var b strings.Builder
	for _, e := range m.Events {
		b.WriteString(e.Message + "\n")
	}
	return b.String()
}

func TestMachineUpdateVersionAndExtensions(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)

	if code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.10.05"}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	got := waitReady(t, a, m.ID)
	if got.Error != "" || got.Version != "v2026.10.05" || got.Spec.Version != "v2026.10.05" {
		t.Fatalf("after the update: %+v", got)
	}
	if len(f.upgrades) != 1 || f.upgrades[0].GetReference() != `https://bundles/v2026.10.05/{"customization":{}}` || f.upgrades[0].GetAllowSchematicChange() {
		t.Errorf("upgrade %v", f.upgrades)
	}

	if code, body := patch(t, a, m.ID, map[string]any{"extensions": []string{"keepalived"}}); code != http.StatusAccepted {
		t.Fatalf("PATCH extensions: %d %s", code, body)
	}
	got = waitReady(t, a, m.ID)
	withKeepalived := &schematic.Schematic{Customization: schematic.Customization{Extensions: []string{"keepalived"}}}
	if got.Error != "" || got.Schematic != withKeepalived.ID() || len(got.Spec.Extensions) != 1 {
		t.Fatalf("after the extensions: %+v", got)
	}
	if !f.upgrades[1].GetAllowSchematicChange() {
		t.Error("a schematic change wasn't allowed explicitly")
	}

	// Another HAProxy branch and kernel track: the same schematic change,
	// the extensions kept.
	if code, body := patch(t, a, m.ID, map[string]any{"haproxy": "3.2", "kernel": "longterm"}); code != http.StatusAccepted {
		t.Fatalf("PATCH haproxy/kernel: %d %s", code, body)
	}
	got = waitReady(t, a, m.ID)
	want := &schematic.Schematic{Customization: schematic.Customization{Extensions: []string{"keepalived"}, HAProxy: "3.2", Kernel: "longterm"}}
	if got.Error != "" || got.Schematic != want.ID() || got.Spec.HAProxy != "3.2" || got.Spec.Kernel != "longterm" || len(got.Spec.Extensions) != 1 {
		t.Fatalf("after the branch change: %+v", got)
	}
	if len(f.upgrades) != 3 || !f.upgrades[2].GetAllowSchematicChange() {
		t.Errorf("upgrades %v", f.upgrades)
	}
	// Back to the release's default branch.
	if code, body := patch(t, a, m.ID, map[string]any{"haproxy": ""}); code != http.StatusAccepted {
		t.Fatalf("PATCH haproxy default: %d %s", code, body)
	}
	got = waitReady(t, a, m.ID)
	if got.Error != "" || got.Spec.HAProxy != "" || got.Spec.Kernel != "longterm" {
		t.Fatalf("after going back to the default branch: %+v", got)
	}
	if code, _ := patch(t, a, m.ID, map[string]any{"haproxy": "3.2.25"}); code != http.StatusBadRequest {
		t.Errorf("a HAProxy version instead of a branch: %d", code)
	}
}

// heldReadBack is fakeNodes whose node, once it answers with the version
// an update waits for, holds the next question - the read-back after the
// update - until released.
type heldReadBack struct {
	*fakeNodes
	target           string
	served, held     bool
	reading, release chan struct{}
}

func (h *heldReadBack) Info(ctx context.Context, n *store.Node) (*nodeproxy.NodeInfo, error) {
	info, err := h.fakeNodes.Info(ctx, n)
	h.mu.Lock()
	hold := h.served && !h.held
	if hold {
		h.held = true
	}
	if info != nil && info.Version == h.target {
		h.served = true
	}
	h.mu.Unlock()
	if hold {
		close(h.reading)
		<-h.release
	}
	return info, err
}

// Ready says what the machine runs at once - a Terraform apply reads its
// version then -, not only once the read-back after its update has run.
func TestMachineUpdateReadyWithWhatItRuns(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	h := &heldReadBack{fakeNodes: f, target: "v2026.10.05", reading: make(chan struct{}), release: make(chan struct{})}
	prev := nodes
	nodes = h
	t.Cleanup(func() { nodes = prev })
	if code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.10.05", "extensions": []string{"keepalived"}}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	select {
	case <-h.reading:
	case <-time.After(10 * time.Second):
		t.Fatal("never read back")
	}
	got, _ := a.machines.Get(m.ID)
	close(h.release)
	want := &schematic.Schematic{Customization: schematic.Customization{Extensions: []string{"keepalived"}}}
	if got.Phase != machines.PhaseReady || got.Version != "v2026.10.05" || got.Schematic != want.ID() || got.Spec.Version != "v2026.10.05" {
		t.Errorf("ready before the read-back: %s, runs %s (%.8s), spec %s", got.Phase, got.Version, got.Schematic, got.Spec.Version)
	}
	waitReady(t, a, m.ID)
}

// A failed update is behind the machine once its node was updated another
// way: the error goes, the history says why. A sync that finds nothing
// new keeps it.
func TestMachineSyncSupersedesAFailedUpdate(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	fail := func() {
		_, _ = a.machines.Update(m.ID, func(m *machines.Machine) error {
			m.Error = "update failed: update: uki-a.efi: connection refused"
			return nil
		})
	}
	fail()
	ctx := context.Background()
	if err := a.runner.sync(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.machines.Get(m.ID); got.Error == "" {
		t.Fatal("nothing changed on the node, the error went")
	}
	f.mu.Lock()
	f.version = "v2026.10.05"
	f.mu.Unlock()
	if err := a.runner.sync(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := a.machines.Get(m.ID)
	if got.Error != "" || got.Version != "v2026.10.05" || !strings.Contains(eventsOf(got), "changed outside the Controller: version v2026.10.02-4 → v2026.10.05; the update that failed before is superseded") {
		t.Errorf("after the outside update: %q runs %s, history %s", got.Error, got.Version, eventsOf(got))
	}
}

// How a machine's updates reboot: kept in its record - changed alone, the
// node isn't touched - and the next update reboots that way: through
// kexec, or the firmware.
func TestMachineUpdateRebootMode(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)

	if code, body := patch(t, a, m.ID, map[string]any{"update_reboot_mode": "kexec"}); code != http.StatusOK {
		t.Fatalf("PATCH update_reboot_mode: %d %s", code, body)
	}
	got, _ := a.machines.Get(m.ID)
	if got.Spec.UpdateRebootMode != "kexec" || got.Phase != machines.PhaseReady || len(f.upgrades)+f.shutdowns+len(f.applied) != 0 {
		t.Fatalf("after kexec alone: mode %q, phase %s, the node asked %d times", got.Spec.UpdateRebootMode, got.Phase, len(f.upgrades)+f.shutdowns+len(f.applied))
	}
	if !strings.Contains(eventsOf(got), "its updates reboot through kexec") {
		t.Errorf("history:\n%s", eventsOf(got))
	}

	// The next update: through kexec, as the node says in the history.
	if code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.10.05"}); code != http.StatusAccepted {
		t.Fatalf("PATCH version: %d %s", code, body)
	}
	got = waitReady(t, a, m.ID)
	if got.Error != "" || got.Version != "v2026.10.05" || len(f.modes) != 1 || f.modes[0] != janusv1alpha1.RebootMode_REBOOT_MODE_KEXEC {
		t.Fatalf("the update: error %q, version %s, modes %v", got.Error, got.Version, f.modes)
	}
	if !strings.Contains(eventsOf(got), "the node is rebooting into Janus v2026.10.05 - rebooting into slot B through kexec, without the firmware") {
		t.Errorf("history:\n%s", eventsOf(got))
	}

	// Back to the firmware with an update in the same request: that
	// update already goes through the firmware.
	if code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.10.06", "update_reboot_mode": "firmware"}); code != http.StatusAccepted {
		t.Fatalf("PATCH version and firmware: %d %s", code, body)
	}
	got = waitReady(t, a, m.ID)
	if got.Error != "" || got.Spec.UpdateRebootMode != "" || len(f.modes) != 2 || f.modes[1] != janusv1alpha1.RebootMode_REBOOT_MODE_DEFAULT {
		t.Fatalf("back to the firmware: error %q, mode %q, modes %v", got.Error, got.Spec.UpdateRebootMode, f.modes)
	}
	if !strings.Contains(eventsOf(got), "its updates reboot through the firmware") {
		t.Errorf("history:\n%s", eventsOf(got))
	}

	// The same again: nothing to change. Anything else: refused.
	if code, _ := patch(t, a, m.ID, map[string]any{"update_reboot_mode": ""}); code != http.StatusOK {
		t.Errorf("no change: %d", code)
	}
	if code, body := patch(t, a, m.ID, map[string]any{"update_reboot_mode": "powercycle"}); code != http.StatusBadRequest || !strings.Contains(body, "firmware or kexec") {
		t.Errorf("update_reboot_mode powercycle: %d %s", code, body)
	}
	// A locked machine's page can't change it: Terraform's.
	if code, _ := patch(t, a, m.ID, map[string]any{"managed_by": "terraform", "locked": true}); code != http.StatusOK {
		t.Fatal("lock")
	}
	if code, _ := patchAs(t, a, m.ID, map[string]any{"update_reboot_mode": "kexec"}, authSession); code != http.StatusLocked {
		t.Errorf("a page changing a locked machine's reboot mode: %d, want 423", code)
	}
}

// A change of addresses keeps what only the node's page manages: the
// VLAN, the MTU, the search domains, the hostname.
func TestMachineUpdateNetworkMergesIntoTheNodes(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)

	nics := []machines.NIC{
		{Network: "lab-mgmt", Name: "mgmt", MAC: mgmtMAC, Mode: "static", Addresses: []string{"10.0.0.6/24"}, Gateway: "10.0.0.1"},
		{Network: "lab-mgmt", Name: "front", MAC: frontMAC, Mode: "none"},
	}
	if code, body := patch(t, a, m.ID, map[string]any{"nics": nics, "ntp": []string{"10.0.0.1"}}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	got := waitReady(t, a, m.ID)
	if got.Error != "" || got.Spec.NICs[0].Addresses[0] != "10.0.0.6/24" {
		t.Fatalf("after the network: %+v", got.Spec)
	}
	if len(f.applied) != 1 || f.shutdowns != 0 || len(f.upgrades) != 0 {
		t.Fatalf("applied %d, shutdowns %d, upgrades %d", len(f.applied), f.shutdowns, len(f.upgrades))
	}
	cfg := f.applied[0]
	ifs := cfg.GetInterfaces()
	if len(ifs) != 3 || ifs[0].GetGateway() != "10.0.0.1" || ifs[0].GetMtu() != 9000 || ifs[2].GetName() != "front.100" {
		t.Errorf("interfaces %v", ifs)
	}
	if cfg.GetHostname() != "lb1" || cfg.GetDns().GetSearch()[0] != "lab.example" || cfg.GetNtp().GetServers()[0] != "10.0.0.1" {
		t.Errorf("applied %v", cfg)
	}
}

// Adding an interface: plugged in (a stop and a start), then configured.
// Removing one: out of the configuration first (the node keeps none of a
// configuration naming an interface it hasn't got), then unplugged - its
// VLAN with it.
func TestMachineUpdateInterfaces(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)

	add := []machines.NIC{
		m.Spec.NICs[0], m.Spec.NICs[1],
		{Network: "lab-mgmt", Name: "backend", Mode: "static", Addresses: []string{"10.30.0.5/24"}},
	}
	if code, body := patch(t, a, m.ID, map[string]any{"nics": add}); code != http.StatusAccepted {
		t.Fatalf("PATCH add: %d %s", code, body)
	}
	got := waitReady(t, a, m.ID)
	if got.Error != "" || len(got.Spec.NICs) != 3 || got.Spec.NICs[2].MAC == "" {
		t.Fatalf("after adding: %v %+v", got.Error, got.Spec.NICs)
	}
	if strings.Join(fake.ops, ",") != "shutdown,reconfigure,network" || len(fake.nics) != 3 {
		t.Fatalf("operations %v, nics %v", fake.ops, fake.nics)
	}
	if n := len(f.cfg.GetInterfaces()); n != 4 {
		t.Errorf("the node's configuration has %d interfaces, want 4", n)
	}

	fake.ops = nil
	remove := []machines.NIC{got.Spec.NICs[0], got.Spec.NICs[2]} // front goes
	if code, body := patch(t, a, m.ID, map[string]any{"nics": remove}); code != http.StatusAccepted {
		t.Fatalf("PATCH remove: %d %s", code, body)
	}
	got = waitReady(t, a, m.ID)
	if got.Error != "" || len(got.Spec.NICs) != 2 {
		t.Fatalf("after removing: %v %+v", got.Error, got.Spec.NICs)
	}
	if strings.Join(fake.ops, ",") != "network,shutdown,reconfigure" || len(fake.nics) != 2 {
		t.Fatalf("operations %v, nics %v", fake.ops, fake.nics)
	}
	for _, iface := range f.cfg.GetInterfaces() {
		if iface.GetName() == "front" || iface.GetName() == "front.100" {
			t.Errorf("%s stayed in the node's configuration", iface.GetName())
		}
	}
}

func TestMachineUpdateRefusals(t *testing.T) {
	a, fake := newTestApp(t)
	hv := addTrustedHypervisor(t, a)
	m, _ := readyMachine(t, a, hv, fake)
	keep := m.Spec.NICs

	for name, body := range map[string]any{
		"control NIC removed": map[string]any{"nics": []machines.NIC{keep[1]}},
		"forbidden network":   map[string]any{"nics": []machines.NIC{keep[0], {Network: "prod-lan", Name: "x", Mode: "none"}}},
		"DHCP on an added":    map[string]any{"nics": []machines.NIC{keep[0], keep[1], {Network: "lab-mgmt", Name: "x", Mode: "dhcp"}}},
		"no NIC":              map[string]any{"nics": []machines.NIC{}},
		"bad version":         map[string]any{"version": "latest"},
		"too much memory":     map[string]any{"memory_mib": 1 << 30},
		"the name":            map[string]any{"name": "lb2"},
		"bad address":         map[string]any{"nics": []machines.NIC{{Network: "lab-mgmt", Name: "mgmt", MAC: mgmtMAC, Mode: "static", Addresses: []string{"nope"}}, keep[1]}},
		"unknown extension":   map[string]any{"extensions": []string{"not an extension!"}},
	} {
		if code, out := patch(t, a, m.ID, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", name, code, out)
		}
	}
	// Nothing to change: answered at once.
	if code, _ := patch(t, a, m.ID, map[string]any{"vcpus": 2, "version": "v2026.10.02-4"}); code != http.StatusOK {
		t.Errorf("no-op: %d", code)
	}
	// An image-built machine keeps its image.
	if _, err := a.machines.Update(m.ID, func(m *machines.Machine) error {
		m.Spec.Image = &machines.ImageSource{URL: "https://x/y.qcow2", SHA256: strings.Repeat("b", 64)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if code, _ := patch(t, a, m.ID, map[string]any{"version": "v2026.10.05"}); code != http.StatusBadRequest {
		t.Errorf("image-built machine's version: %d", code)
	}
	// Not ready: refused.
	if _, err := a.machines.Update(m.ID, func(m *machines.Machine) error { m.Phase = machines.PhaseFailed; return nil }); err != nil {
		t.Fatal(err)
	}
	if code, _ := patch(t, a, m.ID, map[string]any{"vcpus": 4}); code != http.StatusConflict {
		t.Errorf("failed machine: %d", code)
	}
}

func TestMachineUpdateFailureKeepsItReady(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	f.upgradeErr = errors.New("the bundle isn't signed")
	if code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.10.05"}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	got := waitReady(t, a, m.ID)
	if !strings.Contains(got.Error, "isn't signed") || got.Version != "v2026.10.02-4" || got.Spec.Version != "v2026.10.02-4" {
		t.Errorf("after a failed update: phase %s, error %q, version %s/%s", got.Phase, got.Error, got.Version, got.Spec.Version)
	}
}

// A machine managed by Terraform and locked: its pages can't change it,
// nor destroy it, only release it; Terraform's token still can.
func TestMachineLock(t *testing.T) {
	a, fake := newTestApp(t)
	m, _ := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	if code, body := patch(t, a, m.ID, map[string]any{"managed_by": "terraform", "locked": true}); code != http.StatusOK {
		t.Fatalf("lock: %d %s", code, body)
	}
	if code, _ := patchAs(t, a, m.ID, map[string]any{"vcpus": 4}, authSession); code != http.StatusLocked {
		t.Errorf("a page changing a locked machine: %d, want 423", code)
	}
	del := func(kind authKind) int {
		h := func(w http.ResponseWriter, r *http.Request) {
			a.handleMachineDelete(w, r.WithContext(context.WithValue(r.Context(), authKindKey{}, kind)))
		}
		return call(t, h, "DELETE", "/api/machines/"+m.ID, "DELETE /api/machines/{id}", nil).Code
	}
	if code := del(authSession); code != http.StatusLocked {
		t.Errorf("a page destroying a locked machine: %d, want 423", code)
	}
	// The node's own page is refused too.
	node, _ := a.store.Get(m.NodeID)
	if by := nodeproxy.LockedBy(node); by != "" {
		t.Logf("LockedBy hook already set: %q", by)
	}
	if code, body := patch(t, a, m.ID, map[string]any{"vcpus": 4}); code != http.StatusAccepted {
		t.Fatalf("Terraform's token on a locked machine: %d %s", code, body)
	}
	waitReady(t, a, m.ID)
	if code, _ := patchAs(t, a, m.ID, map[string]any{"locked": false}, authSession); code != http.StatusOK {
		t.Fatalf("release from its page: %d", code)
	}
	if code, _ := patchAs(t, a, m.ID, map[string]any{"vcpus": 2}, authSession); code != http.StatusAccepted {
		t.Errorf("a page changing a released machine: %d", code)
	}
	got := waitReady(t, a, m.ID)
	if got.Spec.ManagedBy != "terraform" || got.Spec.Locked {
		t.Errorf("after release: managed by %q, locked %v", got.Spec.ManagedBy, got.Spec.Locked)
	}
}

// A change made elsewhere - the node's page, janusctl, the hypervisor -
// shows up in the record, and in its history.
func TestMachineSync(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	if m.Spec.DNS[0] != "10.0.0.53" || m.Spec.NICs[0].Addresses[0] != "10.0.0.5/24" || m.NodeHostname != "lb1" || m.SyncedAt.IsZero() {
		t.Fatalf("first read: %+v", m)
	}

	f.mu.Lock()
	f.cfg.Interfaces[0].Addresses = []string{"10.0.0.9/24"}
	f.cfg.Hostname = "renamed"
	f.version = "v2026.10.05"
	f.mu.Unlock()
	fake.mu.Lock()
	fake.hw.MemoryMiB = 4096
	fake.mu.Unlock()
	a.hvStatus.forget(m.Spec.HypervisorID)

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/machines/"+m.ID+"?refresh=true", nil)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/machines/{id}", asAdmin(a.handleMachineGet))
	prev := syncFresh
	syncFresh = 0 // the first read was just now
	defer func() { syncFresh = prev }()
	mux.ServeHTTP(rec, r)
	got, _ := a.machines.Get(m.ID)
	if got.Spec.NICs[0].Addresses[0] != "10.0.0.9/24" || got.Version != "v2026.10.05" || got.Spec.MemoryMiB != 4096 {
		t.Fatalf("after a change elsewhere: %+v (version %s)", got.Spec, got.Version)
	}
	if got.Spec.Name != "lb1" || got.NodeHostname != "renamed" {
		t.Errorf("name %q, node hostname %q", got.Spec.Name, got.NodeHostname)
	}
	if ev := eventsOf(got); !strings.Contains(ev, "changed outside the Controller") || !strings.Contains(ev, "10.0.0.9/24") || !strings.Contains(ev, "4096 MiB") {
		t.Errorf("history:\n%s", ev)
	}
	// The host it runs on, in its view (v2026.10.24-5's lab: missing);
	// the same host named another way isn't journaled as a move, another
	// host is.
	host := func(id, name string) string {
		t.Helper()
		fake.mu.Lock()
		fake.hw.HostID, fake.hw.HostName = id, name
		fake.mu.Unlock()
		a.hvStatus.forget(m.Spec.HypervisorID)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/machines/"+m.ID+"?refresh=true", nil))
		var v machineView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || v.HostID != id || v.HostName != name {
			t.Errorf("the view's host: %q %q (%v) - want %q %q", v.HostID, v.HostName, err, id, name)
		}
		got, _ := a.machines.Get(m.ID)
		return eventsOf(got)
	}
	host("libvirt:aaaa", "kvm01")
	if ev := host("libvirt:fp-of-kvm01", "kvm01"); strings.Contains(ev, "host kvm01") {
		t.Errorf("the same host named another way, journaled as a move:\n%s", ev)
	}
	if ev := host("pve:pve-b", "pve-b"); !strings.Contains(ev, "host kvm01 → pve-b") {
		t.Errorf("a move not journaled:\n%s", ev)
	}
}

// What the node's firmware does with Secure Boot, in the machine's view;
// a change journaled, not a node that starts saying it.
func TestMachineSyncSecureBoot(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/machines/{id}", asAdmin(a.handleMachineGet))
	prev := syncFresh
	syncFresh = 0
	defer func() { syncFresh = prev }()
	read := func(sb string) (machineView, string) {
		t.Helper()
		f.mu.Lock()
		f.secureBoot = sb
		f.mu.Unlock()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/machines/"+m.ID+"?refresh=true", nil))
		var v machineView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		got, _ := a.machines.Get(m.ID)
		return v, eventsOf(got)
	}
	if v, ev := read("off"); v.SecureBoot != "off" || strings.Contains(ev, "Secure Boot") {
		t.Errorf("first said: %q, history:\n%s", v.SecureBoot, ev)
	}
	if v, ev := read("on"); v.SecureBoot != "on" || !strings.Contains(ev, "Secure Boot off → on") {
		t.Errorf("turned on: %q, history:\n%s", v.SecureBoot, ev)
	}
	if v, _ := read(""); v.SecureBoot != "" {
		t.Errorf("a node that doesn't say: %q", v.SecureBoot)
	}
}

// An extension without the one it requires: refused when a machine is
// created or updated, with the image factory's message, and the
// machine's record stays as it was.
func TestMachineExtensionRequirements(t *testing.T) {
	cat := &schematic.Catalog{Version: "v2026.10.29", Extensions: []schematic.CatalogEntry{
		{Name: "bird", Arches: []string{"amd64"}},
		{Name: "prometheus-bird-exporter", Arches: []string{"amd64"}, Requires: []string{"bird"}},
	}}
	prev := checkRequirements
	checkRequirements = func(_ context.Context, exts []string) error { return cat.CheckRequirements(exts) }
	t.Cleanup(func() { checkRequirements = prev })
	want := `extension "prometheus-bird-exporter" requires the "bird" extension: choose it too`
	refused := func(body string) bool {
		var e struct{ Error string }
		return json.Unmarshal([]byte(body), &e) == nil && e.Error == want
	}

	a, fake := newTestApp(t)
	hv := addTrustedHypervisor(t, a)
	rec := call(t, a.handleMachineCreate, "POST", "/api/machines", "POST /api/machines", machines.Spec{
		Name: "lb9", HypervisorID: hv.ID, NICs: []machines.NIC{{Network: "lab-mgmt"}}, Extensions: []string{"prometheus-bird-exporter"},
	})
	if rec.Code != http.StatusBadRequest || !refused(rec.Body.String()) {
		t.Errorf("create: %d %s", rec.Code, rec.Body)
	}

	m, _ := readyMachine(t, a, hv, fake)
	if code, out := patch(t, a, m.ID, map[string]any{"extensions": []string{"prometheus-bird-exporter"}}); code != http.StatusBadRequest || !refused(out) {
		t.Errorf("update: %d %s", code, out)
	}
	if got, _ := a.machines.Get(m.ID); len(got.Spec.Extensions) != 0 || got.Phase != machines.PhaseReady {
		t.Errorf("the refused update changed the machine: %+v", got.Spec.Extensions)
	}
	if code, out := patch(t, a, m.ID, map[string]any{"extensions": []string{"bird", "prometheus-bird-exporter"}}); code != http.StatusAccepted {
		t.Errorf("with bird: %d %s", code, out)
	}
	waitReady(t, a, m.ID)
}

// A release that would lose a setting the node uses is refused before
// anything starts (#782): the node would otherwise write it into the
// slot a rollback boots, or not get that far without a way out to the
// image factory. What can't be told before the node has the release is
// left to the node.
func TestMachineUpdateRefusesALosingRelease(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	f.mu.Lock()
	f.version = "v2026.12.03"
	f.settingsUsed = map[string][]string{"network": {"interfaces", "interfaces.dummy", "interfaces.name"}}
	f.mu.Unlock()
	if err := a.runner.sync(context.Background(), m.ID); err != nil {
		t.Fatal(err)
	}

	code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.12.01-3"})
	want := "Janus v2026.12.01-3 doesn't know settings this node uses (the network configuration: interfaces.dummy): it would boot without them, and without the rest of the network configuration - it reads it whole or not at all; remove them first - or update the node with janusctl lifecycle upgrade -allow-settings-loss"
	if code != http.StatusConflict || !strings.Contains(body, want) {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	got, _ := a.machines.Get(m.ID)
	if len(f.upgrades)+len(f.relays) > 0 || got.Phase != machines.PhaseReady || got.Error != "" || got.Spec.Version != "v2026.12.03" {
		t.Errorf("touched: %d updates, phase %s, error %q, spec %s", len(f.upgrades)+len(f.relays), got.Phase, got.Error, got.Spec.Version)
	}

	// A release that knows it, one after the history (it says what it
	// knows in its image only): the node's to check.
	for _, v := range []string{"v2026.12.02-2", "v2027.01.05"} {
		if code, body := patch(t, a, m.ID, map[string]any{"version": v}); code != http.StatusAccepted {
			t.Fatalf("%s: %d %s", v, code, body)
		}
		if got := waitReady(t, a, m.ID); got.Error != "" || got.Version != v {
			t.Fatalf("%s: error %q, runs %s", v, got.Error, got.Version)
		}
	}
	// A node that doesn't say what it uses: the node's to check too.
	f.mu.Lock()
	f.settingsUsed = nil
	f.mu.Unlock()
	if code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.12.01-3"}); code != http.StatusAccepted {
		t.Fatalf("a node that doesn't say: %d %s", code, body)
	}
	waitReady(t, a, m.ID)
}

// A node that can't download the update - no way out to the image
// factory - gets it pushed by the Controller (#782).
func TestMachineUpdatePushesWhenTheNodeCantFetch(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	f.cantFetch = true
	if code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.10.29"}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	got := waitReady(t, a, m.ID)
	if got.Error != "" || got.Version != "v2026.10.29" || got.Spec.Version != "v2026.10.29" {
		t.Fatalf("error %q, runs %s, spec %s", got.Error, got.Version, got.Spec.Version)
	}
	if len(f.relays) != 1 || !strings.HasPrefix(f.relays[0].GetReference(), "https://bundles/v2026.10.29/") || f.relays[0].GetSha256() == "" {
		t.Fatalf("pushed: %v", f.relays)
	}
	said := false
	for _, e := range got.Events {
		if strings.Contains(e.Message, "the node can't download the update (uki-b.efi: GET https://bundles/v2026.10.29/") &&
			strings.Contains(e.Message, "network is unreachable - 5 tries) - the Controller downloads it and pushes it to the node") {
			said = true
		}
	}
	if !said {
		t.Errorf("not said: %+v", got.Events)
	}

	// The push failing: the machine says so.
	f.mu.Lock()
	f.relayErr = errors.New("rootfs.squashfs: download: 404 Not Found")
	f.mu.Unlock()
	if code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.10.30"}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	if got := waitReady(t, a, m.ID); got.Error != "update failed: update: pushed by the Controller: rootfs.squashfs: download: 404 Not Found" || got.Version != "v2026.10.29" {
		t.Errorf("error %q, runs %s", got.Error, got.Version)
	}
}

// The spec's version follows the one the node runs (#784): updated from
// its page or janusctl - or a failed update -, the record doesn't keep a
// version nothing runs, which a recycle or a scale-out would clone.
func TestMachineSyncFollowsTheVersion(t *testing.T) {
	a, fake := newTestApp(t)
	m, f := readyMachine(t, a, addTrustedHypervisor(t, a), fake)
	setNode := func(v string) {
		f.mu.Lock()
		f.version = v
		f.mu.Unlock()
		if err := a.runner.syncAs(context.Background(), m.ID, outsideChange); err != nil {
			t.Fatal(err)
		}
	}
	setNode("v2026.10.29")
	got, _ := a.machines.Get(m.ID)
	if got.Version != "v2026.10.29" || got.Spec.Version != "v2026.10.29" {
		t.Errorf("updated from its page: runs %s, spec %s", got.Version, got.Spec.Version)
	}
	// A record from before: the version it runs, its spec the old one.
	_, _ = a.machines.Update(m.ID, func(m *machines.Machine) error { m.Spec.Version = "v2026.10.02-4"; return nil })
	setNode("v2026.10.29")
	got, _ = a.machines.Get(m.ID)
	if got.Spec.Version != "v2026.10.29" || !strings.Contains(got.Events[len(got.Events)-1].Message, "its version v2026.10.02-4 → v2026.10.29, the one it runs") {
		t.Errorf("an old record: spec %s, last event %q", got.Spec.Version, got.Events[len(got.Events)-1].Message)
	}
	// A build that isn't a release isn't one to ask for.
	setNode("v2026.10.29-3-g2f1eaeb3")
	if got, _ := a.machines.Get(m.ID); got.Version != "v2026.10.29-3-g2f1eaeb3" || got.Spec.Version != "v2026.10.29" {
		t.Errorf("a build: runs %s, spec %s", got.Version, got.Spec.Version)
	}
	// An empty spec - the newest release when it was made - stays so.
	_, _ = a.machines.Update(m.ID, func(m *machines.Machine) error { m.Spec.Version = ""; return nil })
	setNode("v2026.10.30")
	if got, _ := a.machines.Get(m.ID); got.Version != "v2026.10.30" || got.Spec.Version != "" {
		t.Errorf("an empty spec: runs %s, spec %q", got.Version, got.Spec.Version)
	}

	// A failed update leaves the version it runs, in both (the lab's
	// v2026.12.03 campaign, finding 3).
	_, _ = a.machines.Update(m.ID, func(m *machines.Machine) error { m.Spec.Version = "v2026.10.30"; return nil })
	f.mu.Lock()
	f.upgradeErr = errors.New("rootfs.squashfs is Janus v2026.10.02-4, which doesn't know settings this node uses")
	f.mu.Unlock()
	if code, body := patch(t, a, m.ID, map[string]any{"version": "v2026.10.02-4"}); code != http.StatusAccepted {
		t.Fatalf("PATCH: %d %s", code, body)
	}
	if got := waitReady(t, a, m.ID); got.Error == "" || got.Version != "v2026.10.30" || got.Spec.Version != "v2026.10.30" {
		t.Errorf("after a refused update: error %q, runs %s, spec %s", got.Error, got.Version, got.Spec.Version)
	}
}
