package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/termui"
)

// A Proxmox VE machine on x86-64-v3 (qemu64 + the level's flags): AVX2
// and BMI2, AES-NI, but neither PCLMULQDQ nor ADX.
var v3Flags = strings.Fields("fpu sse sse2 pni cx16 hypervisor lahf_lm ssse3 sse4_1 sse4_2 popcnt aes avx avx2 bmi1 bmi2 f16c fma abm movbe xsave")

func TestPrintCPUFeatures(t *testing.T) {
	var b bytes.Buffer
	printCPUFeatures(&b, "amd64", v3Flags)
	want := `cpu features Janus uses: 2 of 8
  yes  SSSE3 and SSE4.1 (ssse3 sse4_1)
  no   AES-GCM in hardware: missing pclmulqdq
  no   AES-GCM in one pass: missing pclmulqdq
  no   AES-GCM with VAES and AVX-512: missing vaes vpclmulqdq avx512f avx512dq avx512bw avx512vl
  yes  AVX2 and BMI2 (avx2 bmi2)
  no   BMI2 and ADX: missing adx
  no   SHA extensions: missing sha_ni
  no   AVX-512 IFMA: missing avx512ifma avx512f avx512dq avx512bw avx512vl
tls: no AES-GCM in hardware - HAProxy prefers ChaCha20-Poly1305
`
	if got := b.String(); got != want {
		t.Errorf("off a terminal:\n%s\nwant:\n%s", got, want)
	}

	// A node that doesn't report its flags: nothing at all.
	b.Reset()
	printCPUFeatures(&b, "amd64", nil)
	if b.Len() != 0 {
		t.Errorf("an older node: %q", b.String())
	}
}

func TestPrintCPUMitigations(t *testing.T) {
	vulns := []*janusv1alpha1.CPUVulnerability{
		{Name: "meltdown", State: "Not affected"},
		{Name: "retbleed", State: "Mitigation: untrained return thunk; SMT enabled with STIBP protection"},
		{Name: "spectre_v2", State: "Mitigation: Retpolines; IBPB: conditional; STIBP: always-on; RSB filling"},
	}
	var b bytes.Buffer
	printCPUMitigations(&b, &janusv1alpha1.CPUInfoResponse{Mitigations: janusv1alpha1.CPUMitigations_CPU_MITIGATIONS_ON, Vulnerabilities: vulns})
	want := `cpu mitigations: on - 2 mitigated, 1 not affected
  retbleed: Mitigation: untrained return thunk; SMT enabled with STIBP protection
  spectre_v2: Mitigation: Retpolines; IBPB: conditional; STIBP: always-on; RSB filling
`
	if got := b.String(); got != want {
		t.Errorf("on:\n%s\nwant:\n%s", got, want)
	}

	b.Reset()
	off := []*janusv1alpha1.CPUVulnerability{
		{Name: "meltdown", State: "Not affected"},
		{Name: "retbleed", State: "Vulnerable"},
		{Name: "spectre_v1", State: "Vulnerable: __user pointer sanitization and usercopy barriers only; no swapgs barriers"},
	}
	printCPUMitigations(&b, &janusv1alpha1.CPUInfoResponse{Mitigations: janusv1alpha1.CPUMitigations_CPU_MITIGATIONS_OFF, Vulnerabilities: off})
	want = `cpu mitigations: off (the image's schematic) - 2 vulnerable, 1 not affected
  retbleed: Vulnerable
  spectre_v1: Vulnerable: __user pointer sanitization and usercopy barriers only; no swapgs barriers
`
	if got := b.String(); got != want {
		t.Errorf("off:\n%s\nwant:\n%s", got, want)
	}

	// A node before the field: nothing at all.
	b.Reset()
	printCPUMitigations(&b, &janusv1alpha1.CPUInfoResponse{Vulnerabilities: vulns})
	if b.Len() != 0 {
		t.Errorf("an older node: %q", b.String())
	}
}

func TestAESNote(t *testing.T) {
	ver := &janusv1alpha1.VersionResponse{Arch: "amd64"}
	if got := aesNote(ver, &janusv1alpha1.CPUInfoResponse{Flags: v3Flags}); got != "no AES-GCM" {
		t.Errorf("x86-64-v3: %q", got)
	}
	if got := aesNote(ver, &janusv1alpha1.CPUInfoResponse{Flags: append(v3Flags, "pclmulqdq")}); got != "" {
		t.Errorf("with PCLMULQDQ: %q", got)
	}
	if got := aesNote(ver, &janusv1alpha1.CPUInfoResponse{}); got != "" {
		t.Errorf("an older node: %q", got)
	}
	if got := aesNote(nil, nil); got != "" {
		t.Errorf("nothing yet: %q", got)
	}
}

// The CPU panel's title keeps "no AES-GCM" on the narrowest panel the
// node screen draws (40 columns, 36 for the title), on a node whose
// title is long - load and two sockets: lab 97's x86-64-v2-AES machine
// had it cut off when the note came last.
func TestCPUTitleKeepsTheNote(t *testing.T) {
	v := &nodeView{
		last: point{at: time.Unix(1765000000, 0), cpu: 42, load1: 1.25, load5: 0.75, load15: 0.5},
		slow: slowInfo{
			version: &janusv1alpha1.VersionResponse{Arch: "amd64"},
			cpu:     &janusv1alpha1.CPUInfoResponse{Flags: v3Flags, Cores: 2, Sockets: 2},
		},
	}
	title := cpuTitle(v)
	if !strings.HasPrefix(title, "CPU ") || !strings.Contains(title, "load 1.25") || !strings.Contains(title, "2 sockets") {
		t.Fatalf("title %q", title)
	}
	for _, w := range []int{36, 56} {
		if got := termui.Truncate(title, w); !strings.Contains(got, "no AES-GCM") {
			t.Errorf("cut to %d columns: %q", w, got)
		}
	}
	// With AES-GCM: no note, the rest as before.
	v.slow.cpu.Flags = append(v3Flags, "pclmulqdq")
	if title := cpuTitle(v); strings.Contains(title, "AES") {
		t.Errorf("with AES-GCM: %q", title)
	}
}
