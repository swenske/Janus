# Single source of truth for every pinned upstream version used by the
# build system (kernel/, pkgs/*, extensions/*). Bumping a version here is
# the entire "montée de version" workflow: edit the number + its sha256,
# open a PR, let ci.yml build the control plane and image-build.yml
# (manual) build+boot-test the image before merging. Every download is
# checked against the sha256 pinned here; how each one was trusted when
# it was pinned (GPG signature, signed checksum list, cross-check with a
# distribution) is noted next to it.

# Linux, one pin per kernel track an image can be built with (variants.mk):
# the newest release of kernel.org's "longterm" and "stable" monikers.
# sha256 of the .tar.xz, pinned after checking the tarball's signature
# (.tar.sign, over the uncompressed tar) by Greg Kroah-Hartman's key
# 647F28654894E3BD457199BE38DBBDC86092693E and kernel.org's signed
# sha256sums.asc (Kernel.org checksum autosigner,
# B8868C80BA62A1FFFAF5FDA9632D3A06589DA6B1), which agree. Every track is
# built with kernel/patches/ applied - its README says which and why.
KERNEL_LONGTERM_VERSION := 6.18.71
KERNEL_LONGTERM_SHA256  := d11c81147c62c5e79497a5b21c53e157cc76ffca768b677f52d8433664896536
KERNEL_STABLE_VERSION   := 7.3.11
KERNEL_STABLE_SHA256    := 8113b22d40f3b971283e134e5c666b3ad7f3874d9c1e9bbc0356ca3ff6cfc65e

# HAProxy, one pin per LTS branch an image can be built with (variants.mk,
# haproxy.org). HAProxy doesn't sign its tarballs: sha256 as published by
# haproxy.org (the .sha256 file and the branch's releases.json, over
# HTTPS).
HAPROXY_3_4_VERSION := 3.4.11
HAPROXY_3_4_SHA256  := 1aa2b702e4a8a9ee59840cfc93ee267df0184b8d8405807c54795ef91972efb7
HAPROXY_3_2_VERSION := 3.2.31
HAPROXY_3_2_SHA256  := 74779f18382b71097b422342cdf336bffc31a306a8934049706ba4090a17f83d
HAPROXY_3_0_VERSION := 3.0.35
HAPROXY_3_0_SHA256  := d4e04fdf9a57244d524309857c7a4c0dc39fdc03a81d90135b5e1843e858ce88

# Single Board Computer tranche follow-up: pkgs/musl-toolchain builds a
# real aarch64-linux-musl cross-toolchain (musl-cross-make, pinned by
# commit - upstream has no version tags at all, just a rolling repo
# versioned by the GCC/musl/binutils releases its own Makefile embeds:
# GCC 9.4.0, musl 1.2.6, binutils 2.44 at this commit) - needed once a
# QEMU-user-mode-emulated `docker build --platform=linux/arm64` (the
# first approach tried) turned out to fail outright on the self-hosted
# runner specifically (`exec format error`, confirmed the runner itself
# is an LXC container whose confinement blocks a nested `docker run
# --privileged`'s own binfmt_misc registration from actually taking
# effect - not fixable by more privilege flags from inside the LXC).
MUSL_CROSS_MAKE_REF := 227df8b99103f9c59f6570babf892978e293082f

# zlib, linked statically into HAProxy on both architectures (built from
# source, not Alpine's package). sha256 pinned after checking its
# signature by Mark Adler (5ED46A6721D365587791E2AA783FCD8E58BCAFBA);
# it also matches Alpine's pinned sha512 for the same version.
ZLIB_VERSION := 1.4
ZLIB_SHA256  := 02dd159783677a749c04adbdd02b55b8a2bcc7e054f51b76b549199a916ad584

# AWS-LC, HAProxy's TLS library on both architectures (pkgs/haproxy, built
# from source and linked statically). AWS-LC publishes no signed release
# artifact (the tag's commit only carries GitHub's merge signature):
# sha256 of GitHub's tag archive.
AWSLC_VERSION := 5.19.0
AWSLC_SHA256  := c11806b5b53c781916d31e1e966ba68ee76d5c3ec30e0b11fab25702736a2929

# Optional extensions (extensions/<name>/, see docs/image-factory.md).
# node_exporter: built from source with this tree's Go (the pinned golang
# image), not upstream's release binary - 1.12.1's was built with Go
# 1.26.5, and carries seven standard library vulnerabilities. The source
# is the module's zip on proxy.golang.org: sha256 pinned after go mod
# download checked it against Go's checksum database, the build checks
# it again the same way.
NODE_EXPORTER_VERSION := 1.13.1
NODE_EXPORTER_SHA256  := e922454b88493e8a4170a696af4edf4d520dc3b9429cb2503a6d31ab48dbbcd5
# coraza-spoa for the waf extension: the Coraza engine and the OWASP Core
# Rule Set its go.mod pins, built from source the same way - the module's
# zip on proxy.golang.org, sha256 pinned after go mod download checked it
# against Go's checksum database. A new Core Rule Set comes with a new
# coraza-spoa.
CORAZA_SPOA_VERSION := 0.9.2
CORAZA_SPOA_SHA256  := 2c7130fd9a7c54cffd9d6925e38301a8a6ee413e7f2326fe62e6175735958e86
# nftables for the firewall extension: netfilter.org release tarballs,
# sha256 pinned after checking their GPG signatures - libnftnl and
# nftables by the Netfilter Core Team key
# 8C5F7146A1757A65E2422A94D70D1A666ACF2B21 (certified by its predecessor
# 37D964ACC04981C75500FB9BD55D978A8A1420E4, which signed libmnl 1.0.5;
# also the key Debian's nftables package pins).
LIBMNL_VERSION   := 1.0.5
LIBMNL_SHA256    := 274b9b919ef3152bfb3da3a13c950dd60d6e2bcd54230ffeca298d03b40d0525
LIBNFTNL_VERSION := 1.3.2
LIBNFTNL_SHA256  := c97abc3409f8fa396b4462b2bb7f147a3a47a4ddc97cfa0b2f18890c9cfde8b0
NFTABLES_VERSION := 1.1.7
NFTABLES_SHA256  := a6fbf060d8d4fff001517a2b94f356bb4366bfbf0ba366366f9d27cc38caa58f
# jansson, for nft's JSON output: signed by its author, Petri Lehtinen
# (B5D6953E6D5059ED7ADA0F2FD3657D24D058434C).
JANSSON_VERSION  := 2.15.1
JANSSON_SHA256   := 0c7114dc0b2d22a670724a1f95922029d7077c19dbf79a584cb8084d2f267f2f

# keepalived for the VRRP extension. keepalived signs neither its
# releases nor its tags: this tarball (keepalived.org) is pinned when
# Alpine's sha512 matches it, or when every file it shares with the git
# tag on GitHub is identical and it adds only autotools' outputs
# (extensions/keepalived/generated.txt), which the build regenerates.
KEEPALIVED_VERSION := 2.4.3
KEEPALIVED_SHA256  := a0faef8e401c143487b131b526df7541c1e33d9b8814642fa9dfe8bb250a9632

# QEMU source for qemu-ga: sha256 of the tarball, pinned after checking its
# GPG signature (release key CEACC9E15534EBABB82D3FA03353C9CEF108B584,
# Michael Roth).
QEMU_VERSION := 11.2.0
QEMU_SHA256  := baae6eac4a6dbeffaff194e23f0fe7f72514480071bb2d0f0e9b70c3b4aaded5

# BIRD for the BGP extension: the 2.x branch, single-threaded and still
# maintained - BIRD 3.3.2 (multithreaded) aborted on an assertion
# (birdloop_inside, nest/proto.c) when reconfigured with a protocol
# disabled from its CLI, which janusd's HAProxy gate does. BIRD doesn't
# sign its releases: this tarball (bird.nic.cz) matches FreeBSD ports'
# pinned sha256 and size for the same version.
BIRD_VERSION := 2.20.1
BIRD_SHA256  := 553dca02a9b324e3787b1d71334896d7f4afe00dad4c758c401a532bb3e86be2

# Real Raspberry Pi 4/5 hardware follow-up (2026-09-29): the SBBR-
# compliant (UEFI+ACPI) firmware image/rpi-uefi/assemble.sh bundles
# alongside this project's own UKI - see that file's own header for the
# full reasoning (why UEFI+ACPI rather than the project's existing
# devicetree-based QEMU boots, and the real maturity gap between the
# two boards' firmware ecosystems this pinning reflects).
#
# pftf/RPi4 is the well-established, actively-maintained standard (the
# official EDK2 Raspberry Pi 4 platform, pftf's own CI-built releases) -
# pinned to its latest release as of this date. Checksum is the
# release's own published sha256 digest (`gh api repos/pftf/RPi4/
# releases/latest`), not recomputed - GitHub's own release-asset digest
# field, confirmed to match a real local download before being trusted
# here.
PFTF_RPI4_UEFI_VERSION := v1.53
PFTF_RPI4_UEFI_SHA256  := ca9973e2a7a546b3df871cfb7382e656829114b6dfa424f40dc67cc90a217d88

# Raspberry Pi 5 (BCM2712) has no equivalent pftf release at all (no
# pftf/RPi5 repository exists) - the most current, actively-developed
# community alternative found is NumberOneGit/rpi5-uefi (a fork lineage
# of worproject/rpi5-uefi, which is itself archived/no-longer-
# maintained and explicitly warns its firmware may not work on current
# "D0"-stepping boards at all). NumberOneGit's own v0.1 release is
# explicitly the "D0"-targeted build (every Pi 5 board sold from late
# 2024 onward). Genuinely less mature than pftf/RPi4 - a single
# prerelease-tagged version, not a long-running, widely-used project -
# pinned anyway since it's the best available option, with that
# maturity gap documented here and in image/rpi-uefi/'s own header
# rather than hidden.
RPI5_UEFI_VERSION := v0.1
RPI5_UEFI_SHA256  := c4fbbec9cd0d1115c9adab884923061b960de42b4ca6d65ba5f08cb6b46c6fad

# Docker Compose's standalone binary, shipped in the Controller's image
# for janus-controller-updater (dashboard/updater), which updates the
# Controller with it - checked against the release's own .sha256 assets
# (github.com/docker/compose/releases).
DOCKER_COMPOSE_VERSION      := v5.8.1
DOCKER_COMPOSE_SHA256_AMD64 := cf2713394ca63900da5d00e0be12045634cea93a504e1ab2f2ae24eed7f2d359
DOCKER_COMPOSE_SHA256_ARM64 := e169103deb35aa6633a78eca0a2a0658275d573dd689a33c839c71badfa00cce

# OpenTofu, which hack/terraform-provider-test.sh drives the Janus
# Terraform provider (terraform-provider-janus) with - never shipped.
# Checked against these, from tofu_<version>_SHA256SUMS, whose signature
# by OpenTofu's key E3E6 E43D 84CB 852E ADB0 051D 0C0A F313 E5FD 9F80
# was checked when pinning.
OPENTOFU_VERSION      := 1.13.14
OPENTOFU_SHA256_AMD64 := 6edc1135bf241ebed97821e0e818fdc0ce4e374e1650af6591002811b3a8b09c

# Pebble, Let's Encrypt's ACME test server, and its DNS test server: the
# CA hack/qemu-acme-test.sh issues certificates from (go install'ed at
# this tag - never shipped in an image).
PEBBLE_VERSION := v2.10.3

# MikroTik RouterOS, its Cloud Hosted Router image: the router
# hack/routeros-hook-test.sh boots under QEMU for a cluster's RouterOS
# balancer to keep its routes on (never shipped). Checked against the
# sha256 MikroTik publishes beside it (chr-<version>.img.zip.sha256, over
# HTTPS); the newest stable is upgrade.mikrotik.com's NEWESTa7.stable.
ROUTEROS_CHR_VERSION := 7.25.3
ROUTEROS_CHR_SHA256  := ef2a64816834a4b178a7e21e2976377b3dd5c79dff4cba9d2e3deb3b0518b1d5

# versitygw, Versity's S3 gateway: the bucket hack/qemu-dashboard-test.sh
# backs the Controller up to and restores it from - it checks S3's
# signatures for real (go install'ed at this tag - never shipped).
VERSITYGW_VERSION := v1.12.0

# The Consul agent (consul extension): HashiCorp's release zip, checked
# against these (from consul_<version>_SHA256SUMS, whose signature by
# HashiCorp's release key C874 011F 0AB4 0511 0D02 1055 3436 5D94 72D7
# 468F was checked when pinning). Consul is under the Business Source
# License 1.1.
CONSUL_VERSION      := 2.1.1
CONSUL_SHA256_amd64 := af7da1643d57c7283c6c87a38de587a29ee81d2e6d96596e5afd3234e5d5be60
CONSUL_SHA256_arm64 := 9cd72f44d1bbaad083f84f2cb99fa96d00bc53bfc8a84c45b5b963a776a2ef56
