# Kernel patches

Janus's own changes to the kernel source, as `git format-patch` files
named `NNNN-short-description.patch`. `kernel/Dockerfile` applies them in
order to every track and architecture (`patch -p1 --forward --fuzz=0`),
right after checking the tarball: a patch that no longer applies exactly
- or that a release already carries - fails the build. That is the cue to
drop it (or rebase it), not to loosen the check.

Each patch is one sent upstream, in the form it was sent - ours, or a
maintainer's commit taken from their tree before a release carries it:
its message says what it fixes and how. Drop it once every pinned track
(`versions.mk`) carries the fix.

None at the moment.

## Dropped

| Patch | Fixes | Dropped |
|---|---|---|
| `0001-x86-efi-Disregard-the-INITRD-and-MEMATTR-config-tables-after-kexec.patch` | A kexec'd kernel read the INITRD config table the EFI stub installed at the first boot and cleared 16 bytes there, in memory the first kernel had reused - its own text under Debian's Secure Boot capable OVMF (7.2.10: `qemu-kexec-secboot-test` oopsed in `tcp_parse_options`). #374 | 7.3.8 and 6.18.67 carry Ard Biesheuvel's [6863183e8b65](https://git.kernel.org/pub/scm/linux/kernel/git/torvalds/linux.git/commit/?id=6863183e8b65e833f8140e20d526282a725e040e), the commit Janus carried since 2026-11-24 (with cc919b0db7d3, which disregards the TPM event log after kexec too - no TPM in Janus's kernels) |
