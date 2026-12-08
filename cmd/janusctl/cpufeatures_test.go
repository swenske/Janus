package main

import (
	"bytes"
	"strings"
	"testing"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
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
