#!/usr/bin/env bash
# Proves Secure Boot signing actually works, both directions - not just
# that `ukify --secureboot-private-key/--secureboot-certificate`
# produces *a* signature, but that real UEFI firmware, with Secure Boot
# genuinely enabled and only our own test key enrolled (--no-microsoft
# is deliberately not even needed here - see image/secureboot/
# enroll-vars.sh: only our cert ever goes into db at all), enforces it:
#
#   1. a UKI signed with the project's (test) key must boot.
#   2. an *unsigned* UKI, on the exact same enrolled vars, must be
#      refused by firmware itself ("Access Denied" in OVMF's own BDS
#      log) - never even reaching the kernel, let alone HTTP.
#   3. a whole disk image as a release publishes them (image/disk/
#      assemble.sh, what the qcow2s and the VMDK are converted from),
#      its UKIs signed through UKI_SIGNING_KEY/CERT as the Makefile
#      signs them: hack/uki-verify.sh accepts its ESP against the test
#      certificate and refuses it against another, and it boots under
#      Secure Boot with the kernel saying so - and, given janusctl, the
#      node itself: `janusctl version` says "Secure Boot: on" (janusd
#      reading its UEFI variables), with zero AVC denials.
#
# Needs the secboot-capable OVMF firmware variant (OVMF_CODE_4M.secboot.fd,
# not the plain OVMF_CODE_4M.fd every other boot test here uses) *and*
# `-machine q35,smm=on -global driver=cfi.pflash01,property=secure,value=on`
# - the plain i440fx machine type this project's other tests use
# produces zero console output at all with the secboot firmware binary
# (confirmed empirically: identical command, only the machine type
# changed, before it worked at all).
#
# Usage: hack/qemu-secureboot-test.sh <bzImage> <rootfs-dir> [janusctl-bin]
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"

# sgdisk, e2fsck and debugfs (state-read.sh) live in /usr/sbin.
export PATH="$PATH:/usr/sbin:/sbin"

KERNEL="${1:?usage: $0 <bzImage> <rootfs-dir> [janusctl-bin]}"
ROOTFS_DIR="${2:?usage: $0 <bzImage> <rootfs-dir> [janusctl-bin]}"
CTL_BIN="${3:-}"
HOST_GRPC_PORT="$((18330 + ${JANUS_TEST_PORT_OFFSET:-0}))"
BOOT_TIMEOUT_SECS="${QEMU_SECUREBOOT_TIMEOUT:-30}"
MARKER="JANUS_INIT_BOOT_OK"

OVMF_CODE="${OVMF_CODE_SECBOOT:-/usr/share/OVMF/OVMF_CODE_4M.secboot.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"
[ -f "$OVMF_CODE" ] || { echo "Secure Boot-capable OVMF firmware not found at $OVMF_CODE (package: ovmf) - set \$OVMF_CODE_SECBOOT to override" >&2; exit 1; }
[ -f "$OVMF_VARS_TEMPLATE" ] || { echo "OVMF vars template not found at $OVMF_VARS_TEMPLATE - set \$OVMF_VARS_TEMPLATE to override" >&2; exit 1; }

SELF_DIR="$(cd "$(dirname "$0")" && pwd)"
WORKDIR="$(mktemp -d)"
# The unsigned UKI below must be unsigned whatever the caller's
# environment holds.
unset UKI_SIGNING_KEY UKI_SIGNING_CERT
QEMU_PID=""
cleanup() {
  [ -n "$QEMU_PID" ] && kill "$QEMU_PID" 2>/dev/null || true
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

"$SELF_DIR/../image/secureboot/gen-test-key.sh" "$WORKDIR"
# The variable store the Controller gives a machine (internal/ovmfvars,
# docs/guide/secure-boot.md) - checked to be, byte for byte, what
# virt-fw-vars writes for the same certificate and owner, then booted.
(cd "$SELF_DIR/.." && go run ./hack/ovmfvars "$WORKDIR/vars.fd" "$WORKDIR/cert.pem")
ENROLL_OWNER_GUID=49962684-302f-4dd7-8daf-c2f3024d00ea \
  "$SELF_DIR/../image/secureboot/enroll-vars.sh" "$WORKDIR/vars-virt-fw.fd" "$WORKDIR/cert.pem" "$OVMF_VARS_TEMPLATE" >/dev/null
if ! cmp "$WORKDIR/vars.fd" "$WORKDIR/vars-virt-fw.fd"; then
  echo "Secure Boot test FAILED: internal/ovmfvars' store differs from virt-fw-vars' for the same certificate" >&2
  exit 1
fi
echo "Variable store OK: internal/ovmfvars writes what virt-fw-vars does"

# Data/hash devices here are /dev/vdb/vdc (ESP takes vda), same
# reasoning as hack/qemu-uefi-boot-test.sh.
"$SELF_DIR/../image/uki/assemble.sh" "$WORKDIR/signed.efi" "$KERNEL" "$ROOTFS_DIR" /dev/vdb /dev/vdc "$WORKDIR/key.pem" "$WORKDIR/cert.pem"
"$SELF_DIR/../image/uki/assemble.sh" "$WORKDIR/unsigned.efi" "$KERNEL" "$ROOTFS_DIR" /dev/vdb /dev/vdc

"$SELF_DIR/../image/uki/esp-image.sh" "$WORKDIR/esp-signed.img" "$WORKDIR/signed.efi" 64
"$SELF_DIR/../image/uki/esp-image.sh" "$WORKDIR/esp-unsigned.img" "$WORKDIR/unsigned.efi" 64

SQUASHFS="$ROOTFS_DIR/rootfs.squashfs"
VERITY="$ROOTFS_DIR/rootfs.verity"

# Boots $1 (an ESP image) under Secure Boot with $WORKDIR/vars.fd and
# writes the console log to $2 - with the flash locked to SMM (libvirt's
# <loader secure='yes'>), or, with a third argument "unlocked", without:
# how Proxmox VE runs it, and the Controller's libvirt machines (kexec
# fails on the locked flash under Debian 13's OVMF).
boot() {
  # shellcheck disable=SC2054 # one QEMU argument, its commas its own
  local esp="$1" log="$2" lock=(-global driver=cfi.pflash01,property=secure,value=on)
  [ "${3:-}" = unlocked ] && lock=()
  cp "$WORKDIR/vars.fd" "$WORKDIR/vars-boot.fd"
  timeout "${BOOT_TIMEOUT_SECS}" qemu-system-x86_64 -accel kvm -accel tcg \
    -machine q35,smm=on \
    "${lock[@]}" \
    -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
    -drive if=pflash,format=raw,file="$WORKDIR/vars-boot.fd" \
    -drive file="$esp",format=raw,if=virtio \
    -drive file="$SQUASHFS",format=raw,if=virtio,readonly=on \
    -drive file="$VERITY",format=raw,if=virtio,readonly=on \
    -nographic -no-reboot -display none -m 512M \
    -serial file:"$log" \
    >/dev/null 2>&1 || true
}

SIGNED_LOG="$WORKDIR/signed.log"
boot "$WORKDIR/esp-signed.img" "$SIGNED_LOG"
if ! grep -q "$MARKER" "$SIGNED_LOG"; then
  echo "Secure Boot test FAILED: a UKI signed with the enrolled key was refused (or never booted) - $MARKER never appeared" >&2
  echo "--- console output ---" >&2
  cat "$SIGNED_LOG" >&2
  exit 1
fi
echo "Signed UKI OK: booted successfully under Secure Boot with the matching key enrolled"

UNSIGNED_LOG="$WORKDIR/unsigned.log"
boot "$WORKDIR/esp-unsigned.img" "$UNSIGNED_LOG"
if grep -q "$MARKER" "$UNSIGNED_LOG"; then
  echo "Secure Boot test FAILED: an UNSIGNED UKI booted successfully - Secure Boot enforcement isn't actually working" >&2
  echo "--- console output ---" >&2
  cat "$UNSIGNED_LOG" >&2
  exit 1
fi
if ! grep -qi "Access Denied" "$UNSIGNED_LOG"; then
  echo "Secure Boot test FAILED: the unsigned UKI didn't boot, but no 'Access Denied' message explains why - can't tell this apart from an unrelated failure" >&2
  echo "--- console output ---" >&2
  cat "$UNSIGNED_LOG" >&2
  exit 1
fi
echo "Unsigned UKI OK: refused by firmware (Access Denied) - Secure Boot enforcement confirmed"

# The same two without the flash locked to SMM: Secure Boot is the
# firmware's check, not the lock's.
boot "$WORKDIR/esp-signed.img" "$SIGNED_LOG" unlocked
grep -q "$MARKER" "$SIGNED_LOG" || { echo "Secure Boot test FAILED: the signed UKI didn't boot with the flash unlocked" >&2; cat "$SIGNED_LOG" >&2; exit 1; }
boot "$WORKDIR/esp-unsigned.img" "$UNSIGNED_LOG" unlocked
if grep -q "$MARKER" "$UNSIGNED_LOG" || ! grep -qi "Access Denied" "$UNSIGNED_LOG"; then
  echo "Secure Boot test FAILED: with the flash unlocked, the unsigned UKI wasn't refused (Access Denied)" >&2
  cat "$UNSIGNED_LOG" >&2
  exit 1
fi
echo "Unlocked flash OK: the signed UKI boots, the unsigned one is refused"

"$SELF_DIR/../rootfs/state-image.sh" "$WORKDIR/state.img" 128 >/dev/null
LOGS_MB=0 UKI_SIGNING_KEY="$WORKDIR/key.pem" UKI_SIGNING_CERT="$WORKDIR/cert.pem" \
  "$SELF_DIR/../image/disk/assemble.sh" "$WORKDIR/disk.img" "$KERNEL" "$ROOTFS_DIR" "$WORKDIR/state.img" A >/dev/null
"$SELF_DIR/uki-verify.sh" "$WORKDIR/cert.pem" "$WORKDIR/disk.img"
if "$SELF_DIR/uki-verify.sh" "$SELF_DIR/../image/secureboot/production-cert.pem" "$WORKDIR/disk.img" >/dev/null 2>&1; then
  echo "Secure Boot test FAILED: hack/uki-verify.sh accepted the test key's disk against the production certificate" >&2
  exit 1
fi
DISK_LOG="$WORKDIR/disk.log"
disk_fail() {
  echo "Secure Boot test FAILED: $*" >&2
  echo "--- console output ---" >&2
  cat "$DISK_LOG" >&2
  exit 1
}
: >"$DISK_LOG"
qemu-system-x86_64 -accel kvm -accel tcg \
  -machine q35,smm=on \
  -global driver=cfi.pflash01,property=secure,value=on \
  -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
  -drive if=pflash,format=raw,file="$WORKDIR/vars.fd" \
  -drive file="$WORKDIR/disk.img",format=raw,if=virtio \
  -nographic -no-reboot -display none -m 1G \
  -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:${HOST_GRPC_PORT}-:9505" \
  -device virtio-net-pci,netdev=net0 \
  -serial file:"$DISK_LOG" \
  </dev/null >/dev/null 2>&1 &
QEMU_PID=$!
deadline=$((SECONDS + BOOT_TIMEOUT_SECS))
until grep -aq "$MARKER" "$DISK_LOG"; do
  [ "$SECONDS" -lt "$deadline" ] || disk_fail "the signed disk image didn't boot under Secure Boot: no $MARKER within ${BOOT_TIMEOUT_SECS}s"
  sleep 0.5
done
grep -aq "Secure boot enabled" "$DISK_LOG" || disk_fail "the signed disk image booted, but the kernel didn't say \"Secure boot enabled\""
echo "Signed disk image OK: hack/uki-verify.sh checks its ESP, and it boots under Secure Boot"

if [ -n "$CTL_BIN" ]; then
  deadline=$((SECONDS + 90))
  until grep -aq "janusd .* listening on" "$DISK_LOG"; do
    [ "$SECONDS" -lt "$deadline" ] || disk_fail "janusd never listened within 90s"
    sleep 0.5
  done
  state_pki "$WORKDIR/disk.img" "$WORKDIR" || disk_fail "the first boot's credentials never reached STATE"
  ctl() { "$CTL_BIN" -endpoint "127.0.0.1:${HOST_GRPC_PORT}" -ca "$WORKDIR/ca.crt" -cert "$WORKDIR/admin.crt" -key "$WORKDIR/admin.key" "$@"; }
  deadline=$((SECONDS + 60))
  until version="$(ctl version 2>&1)"; do
    [ "$SECONDS" -lt "$deadline" ] || disk_fail "janusd's API never answered: $version"
    sleep 1
  done
  grep -qx "Secure Boot: on" <<<"$version" || disk_fail "janusctl version doesn't say Secure Boot: on: $version"
  if grep -a "avc:.*denied" "$DISK_LOG"; then disk_fail "AVC denials"; fi
  grep -aq "SELinux:  Initializing" "$DISK_LOG" || disk_fail "no SELinux initialization in the console log"
  echo "Node OK: janusctl version says Secure Boot: on, zero AVC denials"
fi
echo "Secure Boot test OK: only correctly signed images boot"
