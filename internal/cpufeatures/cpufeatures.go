// Package cpufeatures says which of a processor's instruction sets the
// code on a node takes a faster path with - HAProxy's TLS (AWS-LC), and
// janusd's and the Controller's (Go) - from the flags /proc/cpuinfo
// lists (SystemService.CPUInfo's flags): what a node has, what it lacks
// and what that costs. VulnerabilityState sorts what the kernel says of
// the processor's vulnerabilities (CPUInfo's vulnerabilities).
//
// Every entry comes from the dispatch code of the AWS-LC versions.mk
// pins (AWSLC_VERSION, 5.16.0) and of the Go toolchain go.mod names
// (1.27): the CPU checks that pick one implementation over another
// (crypto/fipsmodule/cpucap, modes/gcm.c, cipher/e_aes.c, ssl/s3_both.cc;
// Go's crypto/internal/fips140, crypto/tls). Check them again when one
// of the two moves.
package cpufeatures

import (
	"slices"
	"strings"
)

// Feature is a faster path, taken when the processor has every one of
// its flags.
type Feature struct {
	// ID names it for good: the janus_cpu_feature metric's label.
	ID string `json:"id"`
	// Name is what it is, for people.
	Name string `json:"name"`
	// Flags are /proc/cpuinfo's names for what it needs, all of them.
	Flags []string `json:"flags"`
	// Speeds says what runs faster with it.
	Speeds string `json:"speeds"`
	// Without says what runs instead.
	Without string `json:"without"`
}

// AESGCM is the feature that decides HAProxy's cipher: without it,
// AWS-LC counts no AES hardware (EVP_has_aes_hardware) and prefers
// ChaCha20-Poly1305 whenever the client offers it.
const AESGCM = "aes-gcm"

var avx512 = []string{"avx512f", "avx512dq", "avx512bw", "avx512vl"}

// amd64 is x86-64's: /proc/cpuinfo's "flags".
var amd64 = []Feature{
	{
		ID:      "ssse3-sse4",
		Name:    "SSSE3 and SSE4.1",
		Flags:   []string{"ssse3", "sse4_1"},
		Speeds:  "AWS-LC's vector code: AES without AES-NI, GHASH, ChaCha20-Poly1305, SHA-1 and SHA-256",
		Without: "plain C for all of them - QEMU's and Proxmox VE's kvm64 and qemu64 models have neither",
	},
	{
		ID:      AESGCM,
		Name:    "AES-GCM in hardware",
		Flags:   []string{"aes", "pclmulqdq"},
		Speeds:  "HAProxy's TLS: AWS-LC counts AES hardware and keeps the AES-GCM clients ask for first; janusd's and the Controller's TLS (Go) too",
		Without: "AES-GCM in software, and HAProxy prefers ChaCha20-Poly1305 whenever the client offers it",
	},
	{
		ID:      "aes-gcm-avx",
		Name:    "AES-GCM in one pass",
		Flags:   []string{"aes", "pclmulqdq", "avx", "movbe"},
		Speeds:  "AWS-LC encrypts and authenticates AES-GCM in a single pass over the data",
		Without: "AES-NI and GHASH in two passes",
	},
	{
		ID:      "aes-gcm-avx512",
		Name:    "AES-GCM with VAES and AVX-512",
		Flags:   append([]string{"aes", "vaes", "vpclmulqdq"}, avx512...),
		Speeds:  "AWS-LC's widest AES-GCM: four blocks per instruction",
		Without: "the one-pass AVX code",
	},
	{
		ID:      "avx2-bmi2",
		Name:    "AVX2 and BMI2",
		Flags:   []string{"avx2", "bmi2"},
		Speeds:  "AWS-LC's ChaCha20-Poly1305 and ML-KEM - the post-quantum half of X25519MLKEM768, the key exchange it prefers; Go's ChaCha20-Poly1305 and SHA-256",
		Without: "the SSE4.1 ChaCha20-Poly1305 and portable ML-KEM",
	},
	{
		ID:      "bmi2-adx",
		Name:    "BMI2 and ADX",
		Flags:   []string{"bmi2", "adx"},
		Speeds:  "AWS-LC's P-256, P-384 and X25519 - every handshake's key exchange and ECDSA signature - and RSA's arithmetic; Go's RSA",
		Without: "the same curves without MULX, ADCX and ADOX: slower handshakes",
	},
	{
		ID:      "sha-ni",
		Name:    "SHA extensions",
		Flags:   []string{"sha_ni"},
		Speeds:  "SHA-1 and SHA-256 in AWS-LC (handshakes, certificates) and in Go (janusd's checks of an update)",
		Without: "SHA-256 in SSSE3 or AVX code",
	},
	{
		ID:      "avx512-ifma",
		Name:    "AVX-512 IFMA",
		Flags:   append([]string{"avx512ifma"}, avx512...),
		Speeds:  "AWS-LC's RSA private-key operations: the handshakes of a site with an RSA-2048, -3072 or -4096 certificate",
		Without: "the BMI2 and ADX code",
	},
}

// arm64 is AArch64's: /proc/cpuinfo's "Features".
var arm64 = []Feature{
	{
		ID:      "asimd",
		Name:    "NEON (Advanced SIMD)",
		Flags:   []string{"asimd"},
		Speeds:  "AWS-LC's ChaCha20-Poly1305, and its AES and GHASH without the instructions below",
		Without: "plain C",
	},
	{
		ID:      AESGCM,
		Name:    "AES-GCM in hardware",
		Flags:   []string{"aes", "pmull"},
		Speeds:  "HAProxy's TLS: AWS-LC counts AES hardware and keeps the AES-GCM clients ask for first; janusd's and the Controller's TLS (Go) too",
		Without: "AES-GCM in software, and HAProxy prefers ChaCha20-Poly1305 whenever the client offers it - the Raspberry Pi 4's Cortex-A72 has neither",
	},
	{
		ID:      "sha2",
		Name:    "SHA-256 instructions",
		Flags:   []string{"sha2"},
		Speeds:  "SHA-256 in AWS-LC (handshakes, certificates) and in Go (janusd's checks of an update)",
		Without: "SHA-256 in NEON or plain code",
	},
	{
		ID:      "sha512",
		Name:    "SHA-512 instructions",
		Flags:   []string{"sha512"},
		Speeds:  "SHA-384 and SHA-512 in AWS-LC (TLS_AES_256_GCM_SHA384, P-384 certificates) and in Go",
		Without: "SHA-512 in NEON or plain code",
	},
}

// Catalog is what Janus's code looks for on an architecture (GOARCH's
// names, as VersionResponse.arch gives them): nil for another one.
func Catalog(arch string) []Feature {
	switch arch {
	case "amd64":
		return amd64
	case "arm64":
		return arm64
	}
	return nil
}

// Status is a feature on one processor.
type Status struct {
	Feature
	Present bool `json:"present"`
	// Missing are the flags it lacks, in Flags' order.
	Missing []string `json:"missing,omitempty"`
}

// Check says, for each feature of the architecture's catalog, whether
// a processor with these flags has it. nil without flags (a node from
// before CPUInfoResponse.flags) or for an architecture without a
// catalog: nothing to say.
func Check(arch string, flags []string) []Status {
	cat := Catalog(arch)
	if len(flags) == 0 || cat == nil {
		return nil
	}
	out := make([]Status, 0, len(cat))
	for _, f := range cat {
		s := Status{Feature: f}
		for _, need := range f.Flags {
			if !slices.Contains(flags, need) {
				s.Missing = append(s.Missing, need)
			}
		}
		s.Present = len(s.Missing) == 0
		out = append(out, s)
	}
	return out
}

// Present says whether the feature id is among statuses and present.
func Present(statuses []Status, id string) bool {
	for _, s := range statuses {
		if s.ID == id {
			return s.Present
		}
	}
	return false
}

// Virtual says whether the flags are a virtual machine's: x86's
// "hypervisor" - the CPU model its hypervisor gives decides them, not
// the host's processor. arm64 has no such flag.
func Virtual(flags []string) bool {
	return slices.Contains(flags, "hypervisor")
}

// VulnerabilityState sorts what the kernel says of a vulnerability:
// "vulnerable" (unmitigated, whatever follows - "Vulnerable: Clear
// buffers attempted, no microcode" too), "mitigated", "not_affected", or
// "unknown" for words the kernel may add one day.
func VulnerabilityState(state string) string {
	switch {
	case strings.HasPrefix(state, "Vulnerable"):
		return "vulnerable"
	case strings.HasPrefix(state, "Mitigation"):
		return "mitigated"
	case state == "Not affected":
		return "not_affected"
	}
	return "unknown"
}
