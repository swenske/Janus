package proxmox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/internal/ovmfvars"
	"github.com/swenske/Janus/internal/releasetrust"
)

// TestLive drives a real Proxmox VE node with a token prepared as
// docs/hypervisors.md says - skipped unless JANUS_PVE_URL is set. It
// creates one machine in the token's pool and removes it, and reads -
// only reads - one virtual machine outside the pool
// (JANUS_PVE_FOREIGN_VMID) to check the token can't see it. The machine
// is made scalable and resized while it runs: JANUS_PVE_IMAGE must be
// an image whose kernel takes hot-plugged memory (2026-10-14 or later).
// It's created with the guest agent's option (#373), its CPU model
// checked (#372) - the hypervisor's, JANUS_PVE_CPU_MODEL (x86-64-v3,
// host...; unset: the default) -, and the option goes with a
// Reconfigure. Another model the Controller gives is reported and set
// back; one with options added by hand is left alone. With
// JANUS_PVE_SECURE_BOOT set - JANUS_PVE_IMAGE then a release's
// janus.qcow2, v2026.10.31 or later: its UKIs signed by the release key
// -, the machine is created with Secure Boot (the release certificate
// enrolled, as the Controller does), its kernel says so; turned off
// (a blank EFI disk) its next boot says disabled, and on again enabled -
// the replaced EFI disk never left behind.
//
//	JANUS_PVE_URL=https://pve:8006 JANUS_PVE_NODE=pve JANUS_PVE_TOKEN_ID=janus-ctl@pve!controller
//	JANUS_PVE_TOKEN_SECRET=... JANUS_PVE_FINGERPRINT=AA:BB:... JANUS_PVE_POOL=janus
//	JANUS_PVE_STORAGE=local-lvm JANUS_PVE_IMAGE_STORAGE=janus-images JANUS_PVE_NETWORK=vmbr0.10
//	JANUS_PVE_VMIDS=9100-9189 JANUS_PVE_IMAGE=janus.qcow2 JANUS_PVE_FOREIGN_VMID=100 [JANUS_PVE_CPU_MODEL=x86-64-v3]
//	[JANUS_PVE_SECURE_BOOT=1]
func TestLive(t *testing.T) {
	env := func(k string) string { return os.Getenv("JANUS_PVE_" + k) }
	if env("URL") == "" {
		t.Skip("JANUS_PVE_URL unset: no Proxmox to test against")
	}
	h := &hypervisor.Hypervisor{Kind: hypervisor.KindProxmox, Name: "live", TokenSecret: env("TOKEN_SECRET"), Proxmox: &hypervisor.ProxmoxConfig{
		URL: env("URL"), Node: env("NODE"), TokenID: env("TOKEN_ID"), Fingerprint: env("FINGERPRINT"), Pool: env("POOL"),
		Storage: env("STORAGE"), ImageStorage: env("IMAGE_STORAGE"), Networks: []string{env("NETWORK")}, VMIDs: env("VMIDS"),
		CPUModel: env("CPU_MODEL"),
	}}
	cpuModel := h.Proxmox.CPU()
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	d, err := New(h, "ctl-live-test")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	host, err := d.HostInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("host: %s, %s, %d CPUs, %d running machines it may see, pool storage %s %v, networks %+v",
		host.Hostname, host.HypervisorVersion, host.CPUs, host.RunningMachines, host.Storage.Name, host.Storage.Active, host.Networks)
	if host.Storage.Error != "" || !host.Storage.Active || len(host.Networks) != 1 || host.Networks[0].Error != "" || host.MachineCPUError != "" {
		t.Fatalf("host: %+v", host)
	}

	img := hypervisor.Image{Name: "janus-base-live-test.qcow2"}
	raw, err := os.ReadFile(env("IMAGE"))
	if err != nil {
		t.Fatal(err)
	}
	img.Size = int64(len(raw))
	if err := d.UploadImage(ctx, img, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.HasImage(ctx, img); !ok || err != nil {
		t.Fatalf("HasImage after upload: %v %v", ok, err)
	}
	defer func() { _ = d.deleteVolume(context.Background(), d.volume("import", img.Name)) }()

	spec := hypervisor.MachineSpec{
		MachineID: "live" + time.Now().Format("150405"), Name: "janus-live-test", Hardware: hypervisor.Hardware{VCPUs: 1, MemoryMiB: 512}, Image: img,
		CIData:   bytes.Repeat([]byte{0}, 64<<10),
		NICs:     []hypervisor.NIC{{Network: env("NETWORK"), MAC: "52:54:00:4a:4e:01"}},
		Settings: hypervisor.Settings{GuestAgent: true},
	}
	secureBoot := env("SECURE_BOOT") != ""
	if secureBoot {
		certs, err := releasetrust.Trusted()
		if err != nil {
			t.Fatal(err)
		}
		if spec.SecureBootVars, err = ovmfvars.SecureBoot4M(certs...); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = d.deleteVolume(context.Background(), d.volume("import", secureBootVolumeName(spec.SecureBootVars)))
		}()
	}
	ref, err := d.CreateMachine(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	destroyed := false
	defer func() {
		if !destroyed {
			_ = d.DestroyMachine(context.Background(), *ref)
		}
	}()
	t.Logf("created VM %s", ref.UUID)
	if _, c, err := d.owned(ctx, *ref); err != nil || c.CPU != cpuModel || !agentOn(c.raw) {
		t.Errorf("CPU model and guest agent: %+v %v", c, err)
	}

	// Its console shows the boot - with Secure Boot, the kernel saying
	// so. A console ends with its machine's run, and none opens on a
	// stopped machine: it's opened again, as the Controller's readers do.
	boots := func(power hypervisor.PowerAction, want string) {
		t.Helper()
		var out lockedBuffer
		cctx, ccancel := context.WithTimeout(ctx, 60*time.Second)
		defer ccancel()
		go func() {
			for cctx.Err() == nil {
				_ = d.Console(cctx, *ref, &out)
				time.Sleep(200 * time.Millisecond)
			}
		}()
		time.Sleep(2 * time.Second)
		if err := d.Power(ctx, *ref, power); err != nil {
			t.Fatal(err)
		}
		for cctx.Err() == nil && !strings.Contains(out.String(), want) {
			time.Sleep(time.Second)
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("%q not on the console: %q", want, out.String())
		}
	}
	firstBoot := "Linux version"
	if secureBoot {
		firstBoot = "Secure boot enabled"
	}
	boots(hypervisor.PowerReset, firstBoot)
	// Its volumes on the disks' storage, counted: a Secure Boot change
	// replaces the EFI disk, never adds one.
	disks := func() []string {
		t.Helper()
		var vols []struct {
			VolID string `json:"volid"`
		}
		if err := d.api.do(ctx, http.MethodGet, d.nodePath("/storage/%s/content", url.PathEscape(d.cfg.Storage)), url.Values{"vmid": {ref.UUID}}, &vols); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, v := range vols {
			ids = append(ids, v.VolID)
		}
		sort.Strings(ids)
		return ids
	}
	disksAtFirst := disks()
	// secureBootTo turns the stopped machine's Secure Boot on or off:
	// a new EFI disk, the previous one gone, no unused disk left.
	secureBootTo := func(on bool) {
		t.Helper()
		_, before, _ := d.owned(ctx, *ref)
		var vars []byte
		if on {
			vars = spec.SecureBootVars
		}
		if err := d.SetSecureBoot(ctx, *ref, vars); err != nil {
			t.Fatal(err)
		}
		_, after, err := d.owned(ctx, *ref)
		if err != nil {
			t.Fatal(err)
		}
		was, now := option(before.raw["efidisk0"], "file", "file"), option(after.raw["efidisk0"], "file", "file")
		if now == "" || now == was || len(unusedKeys(after.raw, was)) != 0 || !strings.Contains(fmt.Sprint(after.raw["efidisk0"]), "pre-enrolled-keys=0") {
			t.Errorf("EFI disk %s -> %v, unused disks %v", was, after.raw["efidisk0"], unusedKeys(after.raw, was))
		}
		if got := disks(); len(got) != len(disksAtFirst) {
			t.Errorf("volumes %v, at first %v", got, disksAtFirst)
		}
	}

	st, err := d.MachineStatus(ctx, *ref)
	if err != nil || st.Power != hypervisor.PowerRunning || st.VCPUs != 1 || st.MemoryMiB != 512 || len(st.Drift) != 0 || st.GuestAgent == nil || !*st.GuestAgent {
		t.Fatalf("status: %+v %v", st, err)
	}
	if secureBoot {
		if err := d.SetSecureBoot(ctx, *ref, nil); err == nil || !strings.Contains(err.Error(), "must be stopped") {
			t.Errorf("SetSecureBoot on a running machine: %v", err)
		}
	}
	if err := d.Power(ctx, *ref, hypervisor.PowerForceOff); err != nil {
		t.Fatal(err)
	}
	if secureBoot {
		secureBootTo(false)
	}
	nics := append(spec.NICs, hypervisor.NIC{Network: env("NETWORK"), MAC: "52:54:00:4a:4e:02"})
	if err := d.Reconfigure(ctx, *ref, hypervisor.Hardware{VCPUs: 2, MemoryMiB: 768}, nics, hypervisor.Settings{}); err != nil {
		t.Fatal(err)
	}
	vmid, c, err := d.owned(ctx, *ref)
	if err != nil || c.Cores != 2 || c.memoryMiB() != 768 || c.raw["net1"] == nil || c.raw["agent"] != nil || c.CPU != cpuModel {
		t.Fatalf("after Reconfigure: %d %+v %v", vmid, c, err)
	}
	// An older Controller's machine: no CPU model - reported, and set
	// again by the next Reconfigure.
	if err := d.api.do(ctx, http.MethodPut, d.nodePath("/qemu/%d/config", vmid), url.Values{"delete": {"cpu"}}, nil); err != nil {
		t.Fatal(err)
	}
	if st, err := d.MachineStatus(ctx, *ref); err != nil || len(st.Drift) != 1 || st.Drift[0].Setting != "cpu" || st.GuestAgent == nil || *st.GuestAgent {
		t.Fatalf("status without a CPU model: %+v %v", st, err)
	}
	if err := d.Reconfigure(ctx, *ref, hypervisor.Hardware{VCPUs: 2, MemoryMiB: 768}, spec.NICs, spec.Settings); err != nil {
		t.Fatal(err)
	}
	if _, c, _ = d.owned(ctx, *ref); c.raw["net1"] != nil || c.CPU != cpuModel || !agentOn(c.raw) {
		t.Errorf("net1 still there, or no CPU model or agent: %v", c.raw)
	}
	// An earlier setting's model: reported, and set back.
	earlier := "x86-64-v2-AES"
	if cpuModel == earlier {
		earlier = "x86-64-v3"
	}
	for model, drift := range map[string]bool{earlier: true, earlier + ",flags=+pcid": false} {
		if err := d.api.do(ctx, http.MethodPut, d.nodePath("/qemu/%d/config", vmid), url.Values{"cpu": {model}}, nil); err != nil {
			t.Fatal(err)
		}
		if st, err := d.MachineStatus(ctx, *ref); err != nil || (len(st.Drift) == 1) != drift || (drift && st.Drift[0] != hypervisor.Drift{Setting: "cpu", Have: earlier, Want: cpuModel}) {
			t.Fatalf("status with the model %s: %+v %v", model, st, err)
		}
		if err := d.Reconfigure(ctx, *ref, hypervisor.Hardware{VCPUs: 2, MemoryMiB: 768}, spec.NICs, spec.Settings); err != nil {
			t.Fatal(err)
		}
		want := cpuModel
		if !drift {
			want = model // someone's choice: left alone
		}
		if _, c, _ = d.owned(ctx, *ref); c.CPU != want {
			t.Errorf("model %s after Reconfigure: %s, want %s", model, c.CPU, want)
		}
	}
	if err := d.api.do(ctx, http.MethodPut, d.nodePath("/qemu/%d/config", vmid), url.Values{"cpu": {cpuModel}}, nil); err != nil {
		t.Fatal(err)
	}

	// Scalable: started at its nominal size, resized while it runs - up,
	// then back - and fixed again.
	scalable := hypervisor.Hardware{VCPUs: 1, MemoryMiB: 1024, MaxVCPUs: 4, MaxMemoryMiB: 2048}
	if err := d.Reconfigure(ctx, *ref, scalable, spec.NICs, spec.Settings); err != nil {
		t.Fatal(err)
	}
	if secureBoot {
		boots(hypervisor.PowerStart, "Secure boot disabled")
	} else if err := d.Power(ctx, *ref, hypervisor.PowerStart); err != nil {
		t.Fatal(err)
	}
	st, err = d.MachineStatus(ctx, *ref)
	if err != nil || st.VCPUs != 1 || st.MaxVCPUs != 4 || st.MemoryMiB != 1024 || st.MaxMemoryMiB != 0 || st.MemoryStepMiB != 512 {
		t.Fatalf("scalable status: %+v %v", st, err)
	}
	time.Sleep(40 * time.Second) // the node boots: it takes back its memory modules itself
	if err := d.Resize(ctx, *ref, 3, 2048); err != nil {
		t.Fatal(err)
	}
	if st, err = d.MachineStatus(ctx, *ref); err != nil || st.VCPUs != 3 || st.MemoryMiB != 2048 {
		t.Fatalf("resized up: %+v %v", st, err)
	}
	if err := d.Resize(ctx, *ref, 1, 1024); err != nil {
		t.Fatal(err)
	}
	if st, err = d.MachineStatus(ctx, *ref); err != nil || st.VCPUs != 1 || st.MemoryMiB != 1024 {
		t.Fatalf("resized back: %+v %v", st, err)
	}
	if err := d.Resize(ctx, *ref, 1, 1300); err == nil {
		t.Error("a memory between two modules accepted")
	}
	if err := d.Power(ctx, *ref, hypervisor.PowerForceOff); err != nil {
		t.Fatal(err)
	}
	if err := d.Reconfigure(ctx, *ref, hypervisor.Hardware{VCPUs: 2, MemoryMiB: 768}, spec.NICs, spec.Settings); err != nil {
		t.Fatal(err)
	}
	if _, c, _ = d.owned(ctx, *ref); c.raw["vcpus"] != nil || c.raw["hotplug"] != nil || c.Cores != 2 {
		t.Errorf("fixed again: %+v", c.raw)
	}
	if secureBoot {
		secureBootTo(true)
		boots(hypervisor.PowerStart, "Secure boot enabled")
		if err := d.Power(ctx, *ref, hypervisor.PowerForceOff); err != nil {
			t.Fatal(err)
		}
	}

	// Another Controller's record of the same machine: not ours.
	other := *ref
	other.MachineID = "someone-else"
	if _, err := d.MachineStatus(ctx, other); !errors.Is(err, hypervisor.ErrNotOwned) {
		t.Errorf("another machine ID: %v, want ErrNotOwned", err)
	}
	// A machine outside the pool: invisible.
	if id := env("FOREIGN_VMID"); id != "" {
		if _, err := d.MachineStatus(ctx, hypervisor.MachineRef{MachineID: spec.MachineID, UUID: id}); !errors.Is(err, hypervisor.ErrNotFound) {
			t.Errorf("VM %s outside the pool: %v, want ErrNotFound", id, err)
		}
	}

	if err := d.DestroyMachine(ctx, *ref); err != nil {
		t.Fatal(err)
	}
	destroyed = true
	if _, err := d.MachineStatus(ctx, *ref); !errors.Is(err, hypervisor.ErrNotFound) {
		t.Errorf("after DestroyMachine: %v", err)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
