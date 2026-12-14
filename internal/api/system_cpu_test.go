package api

import (
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/cpufeatures"
)

// The fixtures are real /proc/cpuinfo content: an x86 host (Linux 6.18,
// first two logical CPUs) and a Janus arm64 kernel booted under QEMU
// virt with -cpu cortex-a72 -smp 4 (no "model name", no "cpu MHz").

func TestParseCPUInfoAMD64(t *testing.T) {
	f, err := os.Open("testdata/cpuinfo-amd64-ryzen.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cpus, flags := parseCPUInfo(f)
	if len(cpus) != 2 {
		t.Fatalf("parseCPUInfo = %d CPUs, want 2", len(cpus))
	}
	// The first CPU's "flags" line, whole: 119 of them on this Zen 5,
	// seen from a Hyper-V guest ("hypervisor" is among them).
	if len(flags) != 119 || flags[0] != "fpu" || flags[len(flags)-1] != "avx512_vp2intersect" ||
		!slices.Contains(flags, "pclmulqdq") || !slices.Contains(flags, "hypervisor") {
		t.Errorf("flags = %d: %v", len(flags), flags)
	}
	for i, c := range cpus {
		if c.GetProcessor() != uint32(i) || c.GetModelName() != "AMD Ryzen AI 9 HX 370 w/ Radeon 890M" || c.GetMhz() < 1000 {
			t.Errorf("cpu %d = %+v", i, c)
		}
	}
}

func TestParseCPUInfoARM64(t *testing.T) {
	f, err := os.Open("testdata/cpuinfo-arm64-qemu-cortex-a72.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cpus, flags := parseCPUInfo(f)
	if len(cpus) != 4 {
		t.Fatalf("parseCPUInfo = %d CPUs, want 4", len(cpus))
	}
	// arm64 calls them "Features".
	if want := []string{"fp", "asimd", "aes", "pmull", "sha1", "sha2", "crc32", "cpuid"}; !slices.Equal(flags, want) {
		t.Errorf("flags = %v, want %v", flags, want)
	}
	for i, c := range cpus {
		if c.GetProcessor() != uint32(i) || c.GetModelName() != "ARM Cortex-A72" || c.GetMhz() != 0 {
			t.Errorf("cpu %d = %+v", i, c)
		}
	}
}

func TestARMCoreName(t *testing.T) {
	for _, tc := range []struct{ impl, part, want string }{
		{"0x41", "0xd0b", "ARM Cortex-A76"},
		{"0x41", "0xfff", "ARM part 0xfff"},
		{"0x61", "0x022", "Apple part 0x22"},
		{"0x99", "0xd08", "implementer 0x99 part 0xd08"},
		{"0x41", "", "ARM"},
		{"bogus", "0xd08", ""},
	} {
		if got := armCoreName(tc.impl, tc.part); got != tc.want {
			t.Errorf("armCoreName(%q, %q) = %q, want %q", tc.impl, tc.part, got, tc.want)
		}
	}
}

func TestCPUTopology(t *testing.T) {
	cpus := []*janusv1alpha1.CPUInfo{{Processor: 0}, {Processor: 1}, {Processor: 2}, {Processor: 3}}
	// Two packages of one core with two threads each (SMT).
	smt := fstest.MapFS{}
	for i, pc := range [][2]string{{"0", "0"}, {"0", "0"}, {"1", "0"}, {"1", "0"}} {
		dir := "cpu" + string(rune('0'+i)) + "/topology/"
		smt[dir+"physical_package_id"] = &fstest.MapFile{Data: []byte(pc[0] + "\n")}
		smt[dir+"core_id"] = &fstest.MapFile{Data: []byte(pc[1] + "\n")}
	}
	if s, c := cpuTopology(smt, cpus); s != 2 || c != 2 {
		t.Errorf("cpuTopology(SMT) = %d sockets, %d cores; want 2, 2", s, c)
	}
	// A CPU without topology files: the kernel doesn't say, so neither do we.
	delete(smt, "cpu3/topology/core_id")
	if s, c := cpuTopology(smt, cpus); s != 0 || c != 0 {
		t.Errorf("cpuTopology(incomplete) = %d, %d; want 0, 0", s, c)
	}
}

func TestFillMaxMHz(t *testing.T) {
	cpus := []*janusv1alpha1.CPUInfo{{Processor: 0}, {Processor: 1, Mhz: 2400}, {Processor: 2}}
	fillMaxMHz(fstest.MapFS{
		"cpu0/cpufreq/cpuinfo_max_freq": {Data: []byte("1800000\n")},
		"cpu1/cpufreq/cpuinfo_max_freq": {Data: []byte("1500000\n")},
	}, cpus)
	if cpus[0].Mhz != 1800 || cpus[1].Mhz != 2400 || cpus[2].Mhz != 0 {
		t.Errorf("fillMaxMHz = %v, %v, %v; want 1800, 2400 (kept), 0", cpus[0].Mhz, cpus[1].Mhz, cpus[2].Mhz)
	}
}

// vulnerabilitiesFS lays a fixture - "name<TAB>state" lines, what
// /sys/devices/system/cpu/vulnerabilities held on a real machine - out
// as that directory.
func vulnerabilitiesFS(t *testing.T, fixture string) fstest.MapFS {
	t.Helper()
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{}
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		name, state, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("%s: %q", fixture, line)
		}
		fsys["vulnerabilities/"+name] = &fstest.MapFile{Data: []byte(state + "\n")}
	}
	return fsys
}

// The fixture is a Ryzen 7 5700U's (Zen 2) under Debian 13's 6.12, the
// kernel's own choice of mitigations.
func TestCPUVulnerabilities(t *testing.T) {
	got := cpuVulnerabilities(vulnerabilitiesFS(t, "testdata/cpu-vulnerabilities-amd64-zen2.txt"))
	if len(got) != 17 || got[0].GetName() != "gather_data_sampling" || got[16].GetName() != "vmscape" {
		t.Fatalf("got %d: %v", len(got), got)
	}
	states := map[string]int{}
	for _, v := range got {
		states[cpufeatures.VulnerabilityState(v.GetState())]++
		if v.GetName() == "spectre_v2" && !strings.HasPrefix(v.GetState(), "Mitigation: Retpolines; IBPB: conditional;") {
			t.Errorf("spectre_v2 = %q", v.GetState())
		}
	}
	if states["not_affected"] != 11 || states["mitigated"] != 6 || len(states) != 2 {
		t.Errorf("states = %v", states)
	}
	// A kernel that lists none (a container's /sys, an old kernel).
	if v := cpuVulnerabilities(fstest.MapFS{}); v != nil {
		t.Errorf("no directory: %v", v)
	}
}

func TestCmdlineMitigations(t *testing.T) {
	on, off := janusv1alpha1.CPUMitigations_CPU_MITIGATIONS_ON, janusv1alpha1.CPUMitigations_CPU_MITIGATIONS_OFF
	for cmdline, want := range map[string]janusv1alpha1.CPUMitigations{
		"console=tty0 console=ttyS0 panic=-1 ro":                                 on,
		"console=tty0 panic=-1 ro mitigations=off enforcing=1 janus.schematic=x": off,
		"mitigations=off mitigations=auto":                                       on, // the kernel takes the last
		"mitigations=auto,nosmt\n":                                               on,
		"nomitigations=off":                                                      on,
	} {
		if got := cmdlineMitigations(cmdline); got != want {
			t.Errorf("cmdlineMitigations(%q) = %v, want %v", cmdline, got, want)
		}
	}
}
