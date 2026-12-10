package proxmox

import (
	"strings"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
)

func TestNICParam(t *testing.T) {
	for _, tc := range []struct{ network, want string }{
		{"vmbr0", "virtio=52:54:00:AA:BB:01,bridge=vmbr0"},
		{"vmbr0.20", "virtio=52:54:00:AA:BB:01,bridge=vmbr0,tag=20"},
		{"lan", "virtio=52:54:00:AA:BB:01,bridge=lan"},
	} {
		got, err := nicParam(hypervisor.NIC{Network: tc.network, MAC: "52:54:00:aa:bb:01"})
		if err != nil || got != tc.want {
			t.Errorf("%s: %q %v, want %q", tc.network, got, err, tc.want)
		}
	}
	for _, bad := range []string{"vmbr0.0", "vmbr0.4095", "vm br0", "0vmbr", "vmbr0.20.3"} {
		if _, err := nicParam(hypervisor.NIC{Network: bad, MAC: "52:54:00:aa:bb:01"}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Interfaces are matched by MAC: one gone is deleted, one moved keeps its
// slot and MAC, one new takes the first free slot.
func TestReconfigureParams(t *testing.T) {
	cfg := map[string]any{
		"net0":   "virtio=52:54:00:AA:BB:01,bridge=vmbr0,tag=10",
		"net1":   "virtio=52:54:00:AA:BB:02,bridge=vmbr0,tag=20",
		"net3":   "virtio=52:54:00:AA:BB:04,bridge=vmbr0,tag=30",
		"cores":  1,
		"memory": "1024",
	}
	p, err := reconfigureParams(cfg, hypervisor.Hardware{VCPUs: 2, MemoryMiB: 2048}, []hypervisor.NIC{
		{Network: "vmbr0.10", MAC: "52:54:00:aa:bb:01"}, // kept
		{Network: "vmbr0.30", MAC: "52:54:00:aa:bb:02"}, // moved
		{Network: "vmbr0.10", MAC: "52:54:00:aa:bb:05"}, // new: slot 2
	}, hypervisor.Settings{}, hypervisor.DefaultProxmoxCPUModel)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"cores": "2", "sockets": "1", "memory": "2048",
		"net0":   "virtio=52:54:00:AA:BB:01,bridge=vmbr0,tag=10",
		"net1":   "virtio=52:54:00:AA:BB:02,bridge=vmbr0,tag=30",
		"net2":   "virtio=52:54:00:AA:BB:05,bridge=vmbr0,tag=10",
		"delete": "net3",
		// No CPU model: an older Controller's machine gets today's.
		"cpu": "x86-64-v2-AES",
	}
	for k, v := range want {
		if p.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, p.Get(k), v)
		}
	}
	if len(p) != len(want) {
		t.Errorf("params %v", p)
	}
}

func TestMemoryMiB(t *testing.T) {
	for _, tc := range []struct {
		v    any
		want int
	}{{float64(2048), 2048}, {"1536", 1536}, {"current=4096,min=1024", 4096}, {nil, 0}} {
		if got := (&vmConfig{Memory: tc.v}).memoryMiB(); got != tc.want {
			t.Errorf("%v: %d, want %d", tc.v, got, tc.want)
		}
	}
}

func TestTag(t *testing.T) {
	d := &Driver{controllerID: "ctl1"}
	desc := d.description(hypervisor.MachineSpec{Name: "janus-node1", MachineID: "m1"})
	m := tagRe.FindStringSubmatch(desc)
	if m == nil || m[1] != "ctl1" || m[2] != "m1" {
		t.Errorf("tag not read back from %q", desc)
	}
	if !ownsVolumeName("img:iso/janus-cidata-m1.iso", "m1") || ownsVolumeName("img:iso/janus-cidata-m10.iso", "m1") || ownsVolumeName("img:iso/other.iso", "") {
		t.Error("ownsVolumeName")
	}
}

func TestFingerprint(t *testing.T) {
	fp := Fingerprint([]byte("certificate"))
	if len(fp) != 95 || strings.ToUpper(fp) != fp || strings.Count(fp, ":") != 31 {
		t.Errorf("fingerprint %q", fp)
	}
}

// The image storage: a file storage with import and iso content, else
// why not - said before an upload Proxmox would refuse.
func TestImageStorageProblem(t *testing.T) {
	for _, tc := range []struct {
		typ, content, want string
	}{
		{"dir", "import,iso", ""},
		{"nfs", "iso,import,backup", ""},
		{"lvmthin", "images,rootdir", "its type, lvmthin, takes no upload"},
		{"zfspool", "images", "its type, zfspool, takes no upload"},
		{"dir", "iso,vztmpl,backup", "it doesn't hold import content: pvesm set s --content iso,vztmpl,backup,import"},
		{"dir", "", "it doesn't hold import nor iso content: pvesm set s --content import,iso"},
	} {
		got := imageStorageProblem("s", tc.typ, tc.content)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s %q: %q, want %q", tc.typ, tc.content, got, tc.want)
		}
	}
}

// A new machine's configuration: UEFI on q35, and a CPU model with
// AES-NI - left out, Proxmox's API gives kvm64, which has none (#372):
// its hypervisor's, x86-64-v2-AES by default. The guest agent only with
// the extension (#373).
func TestCreateParams(t *testing.T) {
	d := &Driver{cfg: &hypervisor.ProxmoxConfig{Pool: "janus", Storage: "local-lvm", ImageStorage: "local"}, controllerID: "ctl1"}
	spec := hypervisor.MachineSpec{Name: "janus-node1", MachineID: "m1", Image: hypervisor.Image{Name: "janus.qcow2"}, Hardware: hypervisor.Hardware{VCPUs: 2, MemoryMiB: 1024}}
	if p := d.createParams(spec, "janus-cidata-m1.iso", ""); p.Has("agent") {
		t.Errorf("an agent without the extension: %q", p.Get("agent"))
	}
	spec.GuestAgent = true
	p := d.createParams(spec, "janus-cidata-m1.iso", "")
	if got := p.Get("agent"); got != "enabled=1,type=virtio" || !agentOn(map[string]any{"agent": got}) {
		t.Errorf("agent = %q", got)
	}
	for k, want := range map[string]string{
		"cpu": "x86-64-v2-AES", "machine": "q35", "bios": "ovmf", "pool": "janus", "cores": "2", "memory": "1024",
		"virtio0": "local-lvm:0,import-from=local:import/janus.qcow2", "ide2": "local:iso/janus-cidata-m1.iso,media=cdrom",
	} {
		if got := p.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !tagRe.MatchString(p.Get("description")) {
		t.Errorf("no tag in the description %q", p.Get("description"))
	}
	for _, model := range []string{"x86-64-v3", "x86-64-v4", "host", "EPYC-Rome"} {
		d.cfg.CPUModel = model
		if got := d.createParams(spec, "janus-cidata-m1.iso", "").Get("cpu"); got != model {
			t.Errorf("hypervisor's model %s: cpu = %q", model, got)
		}
	}
}

// What a machine's configuration says about its settings, as Proxmox
// writes it: the CPU model a machine created without one has (kvm64 -
// reported, set by Reconfigure), one the Controller gives that isn't its
// hypervisor's (an earlier setting's: reported), one someone chose
// (theirs), and the guest agent's option in its forms.
func TestSettings(t *testing.T) {
	for _, tc := range []struct {
		cpu   any
		want  string // the hypervisor's model
		drift bool
	}{
		// No model, or Proxmox's own without AES-NI, whatever the setting.
		{nil, "x86-64-v2-AES", true}, {"kvm64", "x86-64-v2-AES", true}, {"qemu64", "x86-64-v2-AES", true},
		{"cputype=kvm64,flags=+pcid", "x86-64-v2-AES", true}, {nil, "host", true}, {"kvm64", "x86-64-v3", true},
		// The hypervisor's model: nothing to do, options added or not.
		{"x86-64-v2-AES", "x86-64-v2-AES", false}, {"cputype=x86-64-v2-AES", "x86-64-v2-AES", false},
		{"host", "host", false}, {"cputype=host,hidden=1", "host", false}, {"x86-64-v3,flags=+pcid", "x86-64-v3", false},
		// Another model the setting may name, alone: the Controller's,
		// from an earlier setting - or set by hand to one of them.
		{"x86-64-v2-AES", "x86-64-v3", true}, {"x86-64-v3", "x86-64-v2-AES", true}, {"x86-64-v3", "host", true},
		{"host", "x86-64-v2-AES", true}, {"cputype=x86-64-v4", "x86-64-v3", true}, {"Skylake-Client-v4", "host", true},
		// Someone's choice, left alone: options added, a model the
		// setting can't name.
		{"cputype=host,hidden=1", "x86-64-v2-AES", false}, {"x86-64-v3,flags=+pcid", "x86-64-v2-AES", false},
		{"custom-janus", "x86-64-v3", false}, {"max", "x86-64-v2-AES", false}, {"x86-64-v2", "x86-64-v3", false},
		{"Nehalem", "host", false},
	} {
		cfg := map[string]any{}
		if tc.cpu != nil {
			cfg["cpu"] = tc.cpu
		}
		d := cpuDrift(cfg, tc.want)
		if (d != nil) != tc.drift || (d != nil && (d.Setting != "cpu" || d.Want != tc.want)) {
			t.Errorf("cpu %v, hypervisor's %s: drift %+v", tc.cpu, tc.want, d)
		}
		p, _ := settingsParams(cfg, hypervisor.Settings{}, tc.want)
		if got := p.Get("cpu"); (got == tc.want) != tc.drift || (!tc.drift && got != "") {
			t.Errorf("cpu %v, hypervisor's %s: Reconfigure sets %q", tc.cpu, tc.want, got)
		}
	}
	if d := cpuDrift(map[string]any{}, "x86-64-v2-AES"); d.Setting != "cpu" || d.Have != "kvm64 (Proxmox's default)" || d.Want != "x86-64-v2-AES" {
		t.Errorf("drift %+v", d)
	}
	if d := cpuDrift(map[string]any{"cpu": "x86-64-v2-AES"}, "x86-64-v3"); d.String() != "cpu x86-64-v2-AES → x86-64-v3" {
		t.Errorf("drift %q", d)
	}

	for agent, on := range map[any]bool{
		nil: false, "0": false, "1": true, float64(1): true, "enabled=1": true, "enabled=1,type=virtio": true,
		"1,fstrim_cloned_disks=1": true, "type=virtio,enabled=1": true, "enabled=0,type=virtio": false,
		"1,type=isa": false, // a port the extension doesn't listen on
	} {
		cfg := map[string]any{"cpu": "host"}
		if agent != nil {
			cfg["agent"] = agent
		}
		if got := agentOn(cfg); got != on {
			t.Errorf("agent %v: on %v", agent, got)
		}
		// Wanted on: set when it isn't, left as it is (its other
		// options too) when it is. Wanted off: deleted when there.
		p, del := settingsParams(cfg, hypervisor.Settings{GuestAgent: true}, "host")
		if (p.Get("agent") == agentParam) == on || len(del) != 0 {
			t.Errorf("agent %v, wanted on: %v, deletes %v", agent, p, del)
		}
		p, del = settingsParams(cfg, hypervisor.Settings{}, "host")
		if len(p) != 0 || (len(del) == 1) != (agent != nil) {
			t.Errorf("agent %v, wanted off: %v, deletes %v", agent, p, del)
		}
	}

	// Through reconfigureParams: one delete list.
	p, err := reconfigureParams(map[string]any{"cpu": "x86-64-v2-AES", "agent": "1", "vcpus": 2}, hypervisor.Hardware{VCPUs: 1, MemoryMiB: 1024}, nil, hypervisor.Settings{}, hypervisor.DefaultProxmoxCPUModel)
	if err != nil || p.Get("delete") != "agent,vcpus" || p.Has("cpu") {
		t.Errorf("reconfigureParams: %v %v", p, err)
	}
}
