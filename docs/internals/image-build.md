# How an image is built

A Janus image is built from source, LFS-style, by an ordinary toolchain -
Docker, Go, the kernel's own build - none of which ships in the image:
the node only ever receives built bytes. Every upstream is pinned
(`versions.mk`, base images by digest), and no step needs root or a loop
device, so the self-hosted runners build it unprivileged.

```mermaid
flowchart TB
    accTitle: The pipeline that builds a Janus image
    accDescr: The kernel, HAProxy with AWS-LC, the Go binaries, the SELinux policy and the extensions are built in Docker from pinned sources. They are layered into a root tree, which becomes a squashfs with its dm-verity hash tree. The kernel and a command line carrying that tree's root hash become a signed unified kernel image. The disk image takes both slots, the EFI partition and STATE, and is converted to qcow2, VMDK, the installer ISO and SD card images; the root filesystem, its hash tree and the kernel images form the update bundle.
    subgraph sources [Built in Docker, pinned]
        kernel["Linux kernel - janus_TRACK_defconfig"]
        haproxy["HAProxy - static, musl, AWS-LC"]
        gobin["janusd, init, janus-acme - static Go"]
        policy[SELinux policy]
        ext["Extensions - keepalived, BIRD, nftables..."]
    end
    gobin --> tree[root tree]
    haproxy --> tree
    policy --> tree
    ext -->|"a schematic's choice"| tree
    tree --> squash["rootfs.squashfs + rootfs.verity - dm-verity"]
    kernel --> uki["UKI: systemd-stub + kernel + command line with the root hash - signed"]
    squash -->|root hash| uki
    squash --> disk["disk image: ESP, slot A, slot B, STATE"]
    uki --> disk
    disk --> fmt["janus.qcow2, janus-kvm.qcow2, janus.vmdk, janus.iso, Pi SD images"]
    squash --> bundle["update bundle: rootfs.squashfs, .sha256, rootfs.verity, uki-a.efi, uki-b.efi"]
    uki --> bundle
```

## The pieces

| Piece | Built by | Notes |
|---|---|---|
| The kernel | `make kernel-build` (`kernel/`) | One per kernel track (`variants.mk`): `kernel/configs/janus_<track>_defconfig`, made with `make kernel-menuconfig KERNEL_TRACK=<track>`, never hand-edited, every track's saying what the others' say (`go test ./hack/kconfig`): KSPP hardening, SELinux, dm-verity, nf_tables, no io_uring (nothing on a node uses it), the devices of a KVM/QEMU virtual machine (`variants.mk`'s `KERNEL_DRIVERS`, in each image's `image.json`) - no firmware files. Janus's own patches (`kernel/patches/`, each one sent upstream - ours, or a maintainer's fix before a release carries it) applied to every track. `kernel/built-files-<track>-*.txt` list what each build reads, for the vulnerability checks |
| HAProxy | `make haproxy-build` (`pkgs/haproxy`) | One per LTS branch (`variants.mk`, `make haproxy-build-<branch>`), laid onto the base tree as a layer of its own. Static, against musl and [AWS-LC](../haproxy-config.md#tls-aws-lc) built from source, with its Prometheus exporter; no PCRE2, no Lua. Janus's own patches (`pkgs/haproxy/patches/<branch>/`, each meant for upstream) applied to every branch |
| janusd, init, janus-acme | `make build`, statically | No C library anywhere in the base system: Go is static |
| The SELinux policy | `make selinux-policy` (`selinux/`) | Monolithic, hand-written: a domain per daemon, every rule from a real denial |
| Extensions | `make extensions-amd64` (`extensions/<name>/`) | A manifest and a Dockerfile each, packed into a tar layered onto the root tree - never replacing a file |
| The root filesystem | `rootfs/assemble.sh` | squashfs and its dm-verity hash tree (`veritysetup format`). The SELinux labels of the executables and `/var/empty`'s mode go in as mksquashfs pseudo-files: no root needed |
| The kernel image (UKI) | `image/uki/assemble.sh` | `ukify`, with systemd's stub from a pinned Debian - never the build host's. The command line: the dm-verity table with its root hash, `enforcing=1`, the consoles, `ipv6.disable_ipv6=1` (init turns IPv6 on once hardened), `dummy.numdummies=0` (no `dummy0` at boot: janusd creates the dummies the network configuration lists), `janus.schematic=`. Signed when the release key is given |
| The disk | `image/disk/assemble.sh` | `sgdisk`, `mtools`, `dd seek=`, `debugfs` - no `mount`, no loop device. Both slots, the ESP with both UKIs, an empty STATE |
| The formats | `image/{kvm-proxmox,kvm,vmware,iso,rpi-uefi}` | `qemu-img` for qcow2 and VMDK; `xorriso` for the hybrid installer ISO, with the release bundle inside. VMDK, ISO and SD card images are [suspended](#suspended-targets) |
| The update bundle | `image/release/assemble.sh` | Exactly these names - `rootfs.squashfs`, `.sha256`, `rootfs.verity`, `uki-a.efi`, `uki-b.efi` - which an upgrade fetches under a base URL |

## Signing

The release key signs the UKIs of the release bundle and those on the
images' ESPs (the qcow2s, the VMDK, the ISO: `SIGNING_KEY`/
`SIGNING_CERT` for every image `make release-images` builds) - and they
are built only once, in the publishing job, in one `make`: the UKIs pin
the root filesystem's dm-verity root hash. The private key lives only in
a CI secret, used on the publishing runner and verified against the
committed certificate,
[`image/secureboot/production-cert.pem`](../../image/secureboot/production-cert.pem),
before anything is published - `sbverify` on the bundle,
`hack/uki-verify.sh` on every EFI binary of every image's ESP; janusd
carries a copy of that certificate to check every update. A schematic's
images are signed and checked the same way, on the same runner. A node
installed from a signed image can boot with
[Secure Boot](../guide/secure-boot.md) on.

## Images with extensions

Every release also publishes what its images are made of - the kernel,
the base root tree, each extension's tar and the catalog of extensions -
so an image with extensions is assembled from those, never compiled
again: `rootfs/assemble-from-base.sh` layers the extensions onto the
base tree, then the same squashfs, UKI and disk steps. The image
factory runs it on demand (`schematic-build.yml`), and
`image/schematic/build.sh` does it locally
([images and extensions](../image-factory.md#how-a-custom-image-is-built)).

## Proven before it's published

`image-build.yml`, on the self-hosted runners, dispatched by hand:

- **The boot chain**: QEMU with OVMF, SELinux enforcing - dm-verity,
  A/B, Secure Boot, bare-metal hardware (the ISO, PXE and arm64 while
  they're [suspended](#suspended-targets): not).
- **Lifecycle**: install, upgrades by every path, rollbacks, the
  automatic revert.
- **Features**: the API, the network, the firewall, VRRP, BGP, Let's
  Encrypt, Consul, metrics, packet captures, the Controller, the
  hypervisors, Terraform.
- **Then publish**: the images as workflow artifacts, the Controller's
  image to Docker Hub, and - for a release - the GitHub release, its
  signed bundle, `janusctl` packages, the Terraform provider, the
  security notes and the SBOM.

Every test, and how to run one: [testing](../contributing/testing.md).

## Suspended targets

An image target never verified on real hardware can be suspended: one
line, `SUSPENDED_TARGETS` in
[`variants.mk`](../../variants.mk). Since 2026-10-30 it reads `vmware
baremetal raspberry-pi` - none of the three was ever run on a real ESXi
host, a physical machine or a real Raspberry Pi - waiting for testers.
A suspended target keeps its recipes, its tests and its docs; what
builds images automatically leaves it out:

| Target | What it suspends |
|---|---|
| `vmware` | The VMDK (`janus.vmdk`): neither built nor released; `qemu-baremetal-test` skips its VMware devices |
| `baremetal` | The installer ISO (`janus.iso`), `qemu-iso-boot-test`, `qemu-iso-install-test`, `qemu-pxe-fetch-test`, and `qemu-baremetal-test`'s ISO install. The release bundle is built alone (`make release-bundle`), in the same make invocation as the qcow2s |
| `raspberry-pi` | Everything arm64: the Pi 4/5 SD cards, `qemu-raspi4-*` and `qemu-arm64-*`, the arm64 kernel config check, and the arm64 build inputs - a release's catalog then offers amd64 alone. janusctl's arm64 package isn't an image: it's still built |

- `image-build.yml` asks `hack/target-suspended.sh` and skips those
  steps; the publish job builds `make release-images` and releases what
  `make release-image-files` lists.
- `image/schematic/build.sh` builds none of them for a custom image, and
  the site's builder shows them greyed out with a "Need tester" link -
  an issue form per target (`.github/ISSUE_TEMPLATE/`); it starts no
  arm64 build.
- They still build by hand: `make vmware-image`, `make
  iso-image-with-bundle`, `make pi4-sdcard-image`...

To lift one, take it off the line - nothing else changes, but for
`vmware` and `baremetal` the kernel: it is built for KVM/QEMU virtual
machines (`variants.mk`'s `KERNEL_FLAVOR` virt), without their disks'
and network cards' drivers - they come back with a kernel of their own,
whose images name the drivers it has. For
`raspberry-pi`, first run `make rpi4-kernel-config-refresh
kernel-built-files` and commit the result: the arm64 kernel config and
its list of built files aren't refreshed while it's suspended. Also
enable what the x86 tracks gained meanwhile and arm64 lacks: `CONFIG_DUMMY`
(the network configuration's dummy interfaces, added 2026-12-02 - on
arm64 one is accepted, then fails at apply: `create dummy: operation not
supported`). The next release publishes the target again; say so in
its notes.
