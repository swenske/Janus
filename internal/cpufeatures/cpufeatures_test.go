package cpufeatures

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// procFlags reads the first "flags"/"Features" line of a real
// /proc/cpuinfo (internal/api's fixtures).
func procFlags(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile("../api/testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		key, value, _ := strings.Cut(line, ":")
		if k := strings.TrimSpace(key); k == "flags" || k == "Features" {
			return strings.Fields(value)
		}
	}
	t.Fatalf("%s has no flags", file)
	return nil
}

// QEMU's models as Proxmox VE defines them (qemu-server's CPUConfig.pm:
// qemu64 plus flags) and as the kernel then lists them: kvm64 is what a
// Proxmox VE machine without a model gets, x86-64-v2-AES Proxmox's
// form's default.
var (
	kvm64      = strings.Fields("fpu de pse tsc msr pae mce cx8 apic sep mtrr pge mca cmov pat pse36 clflush mmx fxsr sse sse2 ht syscall nx lm constant_tsc nopl xtopology cpuid tsc_known_freq pni cx16 x2apic hypervisor lahf_lm cpuid_fault pti")
	x8664v2AES = append(slices.Clone(kvm64), "ssse3", "sse4_1", "sse4_2", "popcnt", "aes")
	x8664v3    = append(slices.Clone(x8664v2AES), "avx", "avx2", "bmi1", "bmi2", "f16c", "fma", "abm", "movbe", "xsave")
)

func statusesOf(arch string, flags []string) map[string]Status {
	m := map[string]Status{}
	for _, s := range Check(arch, flags) {
		m[s.ID] = s
	}
	return m
}

// idsWhere lists the features present (or missing), sorted.
func idsWhere(m map[string]Status, present bool) (ids []string) {
	for id, s := range m {
		if s.Present == present {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func TestCheckAMD64(t *testing.T) {
	for _, tc := range []struct {
		name             string
		flags            []string
		present, missing []string
	}{
		{"kvm64", kvm64, nil, []string{"aes-gcm", "aes-gcm-avx", "aes-gcm-avx512", "avx2-bmi2", "avx512-ifma", "bmi2-adx", "sha-ni", "ssse3-sse4"}},
		{"x86-64-v2-AES", x8664v2AES, []string{"ssse3-sse4"}, []string{"aes-gcm", "aes-gcm-avx", "aes-gcm-avx512", "avx2-bmi2", "avx512-ifma", "bmi2-adx", "sha-ni"}},
		{"x86-64-v3", x8664v3, []string{"avx2-bmi2", "ssse3-sse4"}, []string{"aes-gcm", "aes-gcm-avx", "aes-gcm-avx512", "avx512-ifma", "bmi2-adx", "sha-ni"}},
		// A Zen 5 has every one.
		{"Zen 5", procFlags(t, "cpuinfo-amd64-ryzen.txt"), []string{"aes-gcm", "aes-gcm-avx", "aes-gcm-avx512", "avx2-bmi2", "avx512-ifma", "bmi2-adx", "sha-ni", "ssse3-sse4"}, nil},
	} {
		m := statusesOf("amd64", tc.flags)
		if len(m) != len(Catalog("amd64")) {
			t.Fatalf("%s: %d statuses, want one per feature (%d)", tc.name, len(m), len(Catalog("amd64")))
		}
		if got := idsWhere(m, true); !slices.Equal(got, tc.present) {
			t.Errorf("%s: present %v, want %v", tc.name, got, tc.present)
		}
		if got := idsWhere(m, false); !slices.Equal(got, tc.missing) {
			t.Errorf("%s: missing %v, want %v", tc.name, got, tc.missing)
		}
	}
	// What's missing is named, in the feature's order.
	if got := statusesOf("amd64", x8664v2AES)[AESGCM].Missing; !slices.Equal(got, []string{"pclmulqdq"}) {
		t.Errorf("x86-64-v2-AES's AES-GCM misses %v, want [pclmulqdq]", got)
	}
	if got := statusesOf("amd64", x8664v3)["bmi2-adx"].Missing; !slices.Equal(got, []string{"adx"}) {
		t.Errorf("x86-64-v3's BMI2 and ADX misses %v, want [adx]", got)
	}
	if !Present(Check("amd64", procFlags(t, "cpuinfo-amd64-ryzen.txt")), AESGCM) || Present(Check("amd64", x8664v2AES), AESGCM) {
		t.Error("Present(AESGCM) is wrong")
	}
}

func TestCheckARM64(t *testing.T) {
	// QEMU's cortex-a72: the ARMv8 crypto extensions, but no SHA-512.
	m := statusesOf("arm64", procFlags(t, "cpuinfo-arm64-qemu-cortex-a72.txt"))
	if got, want := idsWhere(m, true), []string{"aes-gcm", "asimd", "sha2"}; !slices.Equal(got, want) {
		t.Errorf("present %v, want %v", got, want)
	}
	if got, want := idsWhere(m, false), []string{"sha512"}; !slices.Equal(got, want) {
		t.Errorf("missing %v, want %v", got, want)
	}
	// A Raspberry Pi 4's Cortex-A72 has no crypto extensions at all.
	pi4 := strings.Fields("fp asimd evtstrm crc32 cpuid")
	if Present(Check("arm64", pi4), AESGCM) {
		t.Error("a Raspberry Pi 4 has AES-GCM in hardware?")
	}
}

func TestNothingToSay(t *testing.T) {
	// A node from before CPUInfoResponse.flags, or an architecture
	// without a catalog: nothing, rather than every feature missing.
	if s := Check("amd64", nil); s != nil {
		t.Errorf("Check(amd64, no flags) = %v, want nil", s)
	}
	if s := Check("riscv64", kvm64); s != nil {
		t.Errorf("Check(riscv64) = %v, want nil", s)
	}
	if Present(nil, AESGCM) {
		t.Error("Present(nil) = true")
	}
}

func TestVirtual(t *testing.T) {
	if !Virtual(kvm64) || Virtual(strings.Fields("fpu sse sse2 aes pclmulqdq")) {
		t.Error("Virtual is wrong")
	}
}

// The kernel's names for arm64's hwcaps (arch/arm64/kernel/cpuinfo.c,
// hwcap_str) the catalog may use.
var arm64HWCaps = strings.Fields("fp asimd evtstrm aes pmull sha1 sha2 crc32 atomics fphp asimdhp cpuid asimdrdm jscvt fcma lrcpc dcpop sha3 sm3 sm4 asimddp sha512 sve asimdfhm dit uscat ilrcpc flagm ssbs sb paca pacg rng")

func TestCatalogs(t *testing.T) {
	token := regexp.MustCompile(`^[a-z0-9_]+$`)
	zen5 := procFlags(t, "cpuinfo-amd64-ryzen.txt")
	for _, arch := range []string{"amd64", "arm64"} {
		cat := Catalog(arch)
		ids := map[string]bool{}
		for _, f := range cat {
			if ids[f.ID] {
				t.Errorf("%s: %s twice", arch, f.ID)
			}
			ids[f.ID] = true
			if f.Name == "" || f.Speeds == "" || f.Without == "" || len(f.Flags) == 0 {
				t.Errorf("%s: %s says too little: %+v", arch, f.ID, f)
			}
			for _, fl := range f.Flags {
				// A name the kernel really prints: a typo would make the
				// feature missing on every processor.
				known := slices.Contains(zen5, fl)
				if arch == "arm64" {
					known = slices.Contains(arm64HWCaps, fl)
				}
				if !token.MatchString(fl) || !known {
					t.Errorf("%s: %s needs %q, which the kernel doesn't print", arch, f.ID, fl)
				}
			}
		}
		if !ids[AESGCM] {
			t.Errorf("%s has no %s: the TLS verdict rests on it", arch, AESGCM)
		}
	}
}

func TestVulnerabilityState(t *testing.T) {
	for state, want := range map[string]string{
		"Vulnerable": "vulnerable",
		"Vulnerable: Clear CPU buffers attempted, no microcode; SMT vulnerable":  "vulnerable",
		"Vulnerable; IBPB: disabled; STIBP: disabled; PBRSB-eIBRS: Not affected": "vulnerable",
		"Mitigation: PTI":         "mitigated",
		"Not affected":            "not_affected",
		"Unknown: no mitigations": "unknown",
		"":                        "unknown",
	} {
		if got := VulnerabilityState(state); got != want {
			t.Errorf("VulnerabilityState(%q) = %q, want %q", state, got, want)
		}
	}
}
