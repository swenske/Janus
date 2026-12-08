package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/dashboard/backend/internal/machines"
	"github.com/swenske/Janus/internal/cpufeatures"
)

// /proc/cpuinfo flags, trimmed to what the catalog looks at: a Proxmox VE
// machine with x86-64-v2-AES (AES-NI, no PCLMULQDQ), and a Zen 2 host -
// everything but VAES and AVX-512.
var (
	guestV2AES = strings.Fields("fpu sse sse2 pni cx16 hypervisor lahf_lm ssse3 sse4_1 sse4_2 popcnt aes")
	zen2Host   = strings.Fields("fpu sse sse2 pni cx16 lahf_lm ssse3 sse4_1 sse4_2 popcnt aes pclmulqdq avx avx2 bmi1 bmi2 adx movbe fma f16c sha_ni xsave")
)

func gapIDs(c *machines.CPU) (missing, hidden []string) {
	for _, f := range c.Missing {
		missing = append(missing, f.ID)
		if f.Hidden {
			hidden = append(hidden, f.ID)
		}
	}
	return missing, hidden
}

func TestMachineCPU(t *testing.T) {
	guest := cpufeatures.Check("amd64", guestV2AES)

	// On a Zen 2 host, x86-64-v2-AES hides AES-GCM and everything after
	// it but VAES/AVX-512 and AVX-512 IFMA - the host hasn't them either.
	c := machineCPU(guest, zen2Host)
	missing, hidden := gapIDs(c)
	if !c.HostChecked || !slices.Equal(missing, []string{"aes-gcm", "aes-gcm-avx", "aes-gcm-avx512", "avx2-bmi2", "bmi2-adx", "sha-ni", "avx512-ifma"}) {
		t.Errorf("missing %v (host checked %v)", missing, c.HostChecked)
	}
	if !slices.Equal(hidden, []string{"aes-gcm", "aes-gcm-avx", "avx2-bmi2", "bmi2-adx", "sha-ni"}) {
		t.Errorf("hidden %v", hidden)
	}
	if c.Missing[0].Name != "AES-GCM in hardware" {
		t.Errorf("named %q", c.Missing[0].Name)
	}

	// Without the host's flags (libvirt: host-passthrough), what it lacks
	// is said, nothing hidden.
	c = machineCPU(guest, nil)
	if _, hidden := gapIDs(c); c.HostChecked || hidden != nil || len(c.Missing) != 7 {
		t.Errorf("unknown host: %+v", c)
	}

	// The host's own processor: nothing missing, and an empty list - not
	// null - for the page.
	if c = machineCPU(cpufeatures.Check("amd64", zen2Host), zen2Host); len(c.Missing) != 2 || c.Missing[0].Hidden {
		t.Errorf("host model: %+v", c)
	}
	everything := append(slices.Clone(zen2Host), "vaes", "vpclmulqdq", "avx512f", "avx512dq", "avx512bw", "avx512vl", "avx512ifma")
	if c = machineCPU(cpufeatures.Check("amd64", everything), everything); c.Missing == nil || len(c.Missing) != 0 || cpuGapText(c) != "lacks nothing" {
		t.Errorf("everything: %+v %q", c, cpuGapText(c))
	}
}

// Moved to another node of a Proxmox cluster, a machine isn't compared
// with the node its hypervisor reaches.
func TestHostCPUFlags(t *testing.T) {
	host := &hypervisor.HostInfo{HostID: "pve-a", CPUFlags: zen2Host}
	for _, c := range []struct {
		name string
		host *hypervisor.HostInfo
		hw   *hypervisor.MachineStatus
		want bool
	}{
		{"on it", host, &hypervisor.MachineStatus{HostID: "pve-a"}, true},
		{"status unread", host, nil, true},
		{"host not said", host, &hypervisor.MachineStatus{}, true},
		{"moved", host, &hypervisor.MachineStatus{HostID: "pve-b"}, false},
		{"no flags (libvirt)", &hypervisor.HostInfo{HostID: "pve-a"}, &hypervisor.MachineStatus{HostID: "pve-a"}, false},
		{"no host", nil, nil, false},
	} {
		if got := hostCPUFlags(c.host, c.hw) != nil; got != c.want {
			t.Errorf("%s: compared %v, want %v", c.name, got, c.want)
		}
	}
}

// The sync keeps what the node says, compares it with its host, notes a
// change in its history - not the first reading - and keeps the last
// reading when the node says nothing.
func TestMachineSyncCPU(t *testing.T) {
	a, fake := newTestApp(t)
	h := addTrustedHypervisor(t, a)
	m, f := readyMachine(t, a, h, fake)
	fake.mu.Lock()
	fake.hostCPUFlags = zen2Host
	fake.mu.Unlock()
	sync := func(flags []string) (*machines.Machine, string) {
		t.Helper()
		f.mu.Lock()
		f.cpu = cpufeatures.Check("amd64", flags)
		f.mu.Unlock()
		a.hvStatus.forget(h.ID)
		if err := a.runner.sync(context.Background(), m.ID); err != nil {
			t.Fatal(err)
		}
		got, _ := a.machines.Get(m.ID)
		return got, eventsOf(got)
	}

	got, ev := sync(guestV2AES)
	if got.CPU == nil || !got.CPU.HostChecked || !got.CPU.Missing[0].Hidden || strings.Contains(ev, "CPU ") {
		t.Fatalf("first reading: %+v, history:\n%s", got.CPU, ev)
	}
	if v := a.machineView(got); v.CPU != got.CPU {
		t.Error("the view doesn't carry it")
	}
	// Given the host's model (Apply settings): the change in its history.
	got, ev = sync(zen2Host)
	if missing, _ := gapIDs(got.CPU); !slices.Equal(missing, []string{"aes-gcm-avx512", "avx512-ifma"}) {
		t.Errorf("host model: %v", missing)
	}
	if !strings.Contains(ev, "CPU lacks AES-GCM in hardware, AES-GCM in one pass") || !strings.Contains(ev, "→ lacks AES-GCM with VAES and AVX-512, AVX-512 IFMA") {
		t.Errorf("history:\n%s", ev)
	}
	// A node that says nothing (too old, CPUInfo failed): kept.
	if got, _ = sync(nil); got.CPU == nil || len(got.CPU.Missing) != 2 {
		t.Errorf("a node that doesn't say: %+v", got.CPU)
	}
}
