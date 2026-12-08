# CPU features

The instruction sets a node's processor offers decide how fast its TLS
runs: AWS-LC, the cryptography library HAProxy is built with, and Go's,
in janusd and the Controller, each pick their fastest code for the
processor at hand. A node shows which of those it has, and what the
missing ones cost.

## Where you see it

- The node page's **Overview › Node**: under the processor, what
  HAProxy's TLS gets from it - `TLS: AES-GCM in hardware`, or `TLS: no
  AES-GCM in hardware - HAProxy prefers ChaCha20-Poly1305` - and,
  folded, each instruction set [below](#what-janus-looks-for), present
  or missing, with what it speeds up.
- `janusctl system info`: a `cpu features Janus uses:` line, one line
  per instruction set, then a `tls:` line.
- The Janus exporter: `janus_cpu_feature{feature="aes-gcm"}`, 1 or 0,
  one per instruction set ([metrics](../metrics.md)); the Grafana
  dashboard's **Fleet** table has an **AES-GCM** column - a fleet's
  nodes on a CPU model without it stand out.
- `SystemService/CPUInfo` returns the processor's flags themselves, as
  `/proc/cpuinfo` lists them (`flags`).

A node from an earlier release reports no flags: nothing is shown.

## AES-GCM in hardware

Browsers and most clients ask for AES-GCM first. AWS-LC counts AES
hardware only when the processor has both AES-NI (`aes`) and carry-less
multiplication (`pclmulqdq`), which GCM's authentication needs - `aes`
and `pmull` on arm64. Without both, it serves ChaCha20-Poly1305 whenever
the client offers it, whatever the client's order in TLS 1.3, and first
in its own TLS 1.2 list: in software, ChaCha20-Poly1305 is the faster of
the two. Every connection still works - each costs more processor time.

To see which one HAProxy picks, from any machine with OpenSSL:

```sh
openssl s_client -connect node.example.com:443 -tls1_3 \
  -ciphersuites TLS_AES_128_GCM_SHA256:TLS_CHACHA20_POLY1305_SHA256 </dev/null \
  | grep '^New,'
```

`Cipher is TLS_CHACHA20_POLY1305_SHA256` although the client lists
AES-128-GCM first: the node has no AES-GCM in hardware.

## On a virtual machine

A virtual machine has the processor its CPU model describes, not the
host's: the hypervisor decides which instructions it passes on. QEMU's
default model (`qemu64`) and Proxmox VE's when a machine names none
(`kvm64`) have none of those below; Proxmox VE's form's default,
`x86-64-v2-AES`, has AES-NI but not PCLMULQDQ - so no AES-GCM in
hardware either. On x86, the page tells a virtual machine by the
`hypervisor` flag and says where the CPU model is chosen: for the
machines the Controller makes, see
[The CPU model of Proxmox VE machines](../hypervisors.md#the-cpu-model-of-proxmox-ve-machines);
its libvirt machines get the host's own processor.

## What Janus looks for

Each line is a faster path the code takes when the processor has every
flag listed, as the dispatch code of the AWS-LC and Go that Janus is
built with decides: a missing flag means the next one down runs
instead.

### x86-64

<!-- generated: amd64 - go test ./internal/cpufeatures -run TestCPUFeaturesDoc -update -->

| Instruction sets | Flags | Speeds up | Without them |
|---|---|---|---|
| SSSE3 and SSE4.1 | `ssse3` `sse4_1` | AWS-LC's vector code: AES without AES-NI, GHASH, ChaCha20-Poly1305, SHA-1 and SHA-256 | plain C for all of them - QEMU's and Proxmox VE's kvm64 and qemu64 models have neither |
| AES-GCM in hardware | `aes` `pclmulqdq` | HAProxy's TLS: AWS-LC counts AES hardware and keeps the AES-GCM clients ask for first; janusd's and the Controller's TLS (Go) too | AES-GCM in software, and HAProxy prefers ChaCha20-Poly1305 whenever the client offers it |
| AES-GCM in one pass | `aes` `pclmulqdq` `avx` `movbe` | AWS-LC encrypts and authenticates AES-GCM in a single pass over the data | AES-NI and GHASH in two passes |
| AES-GCM with VAES and AVX-512 | `aes` `vaes` `vpclmulqdq` `avx512f` `avx512dq` `avx512bw` `avx512vl` | AWS-LC's widest AES-GCM: four blocks per instruction | the one-pass AVX code |
| AVX2 and BMI2 | `avx2` `bmi2` | AWS-LC's ChaCha20-Poly1305 and ML-KEM - the post-quantum half of X25519MLKEM768, the key exchange it prefers; Go's ChaCha20-Poly1305 and SHA-256 | the SSE4.1 ChaCha20-Poly1305 and portable ML-KEM |
| BMI2 and ADX | `bmi2` `adx` | AWS-LC's P-256, P-384 and X25519 - every handshake's key exchange and ECDSA signature - and RSA's arithmetic; Go's RSA | the same curves without MULX, ADCX and ADOX: slower handshakes |
| SHA extensions | `sha_ni` | SHA-1 and SHA-256 in AWS-LC (handshakes, certificates) and in Go (janusd's checks of an update) | SHA-256 in SSSE3 or AVX code |
| AVX-512 IFMA | `avx512ifma` `avx512f` `avx512dq` `avx512bw` `avx512vl` | AWS-LC's RSA private-key operations: the handshakes of a site with an RSA-2048, -3072 or -4096 certificate | the BMI2 and ADX code |

<!-- end: amd64 -->

### arm64

<!-- generated: arm64 - go test ./internal/cpufeatures -run TestCPUFeaturesDoc -update -->

| Instruction sets | Flags | Speeds up | Without them |
|---|---|---|---|
| NEON (Advanced SIMD) | `asimd` | AWS-LC's ChaCha20-Poly1305, and its AES and GHASH without the instructions below | plain C |
| AES-GCM in hardware | `aes` `pmull` | HAProxy's TLS: AWS-LC counts AES hardware and keeps the AES-GCM clients ask for first; janusd's and the Controller's TLS (Go) too | AES-GCM in software, and HAProxy prefers ChaCha20-Poly1305 whenever the client offers it - the Raspberry Pi 4's Cortex-A72 has neither |
| SHA-256 instructions | `sha2` | SHA-256 in AWS-LC (handshakes, certificates) and in Go (janusd's checks of an update) | SHA-256 in NEON or plain code |
| SHA-512 instructions | `sha512` | SHA-384 and SHA-512 in AWS-LC (TLS_AES_256_GCM_SHA384, P-384 certificates) and in Go | SHA-512 in NEON or plain code |

<!-- end: arm64 -->
