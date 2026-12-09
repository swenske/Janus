#!/usr/bin/env bash
# Smoke test of a schematic build (image/schematic/build.sh): checks the
# signed cmdline of the UKI the disk boots carries the schematic's ID and
# its console, boots its disk.img under real UEFI firmware (that cmdline,
# SELinux enforcing), and checks HAProxy answers, every extension is
# loaded and none of their services failed, and nothing was denied. The
# full proof of extensions is hack/qemu-extensions-test.sh; this only
# checks that one built image is sound before it's published.
#
# A schematic with the screen console ("console": "screen") writes
# nothing to the serial port past the firmware: its extensions and AVC
# denials can't be read there. The console changes the cmdline only -
# the extensions are the release's, proven on the serial console - so
# such an image is checked for its cmdline, HAProxy and, with the
# qemu-guest-agent extension, the agent's answer.
#
# Usage: hack/qemu-schematic-smoke-test.sh <disk.img> <schematic.json>
set -euo pipefail

SRC_DISK="${1:?usage: $0 <disk.img> <schematic.json>}"
SCHEMATIC_FILE="${2:?}"
HERE="$(cd "$(dirname "$0")" && pwd)"
PORT="${QEMU_SMOKE_PORT:-$((18650 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
TIMEOUT="${QEMU_SMOKE_TIMEOUT:-90}"
OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"

WORKDIR="$(mktemp -d)"
QEMU_PID=""
cleanup() {
  [ -n "$QEMU_PID" ] && kill "$QEMU_PID" 2>/dev/null || true
  rm -rf "$WORKDIR"
}
trap cleanup EXIT
LOG="$WORKDIR/console.log"
fail() {
  echo "Schematic smoke test FAILED: $*" >&2
  [ -f "$LOG" ] && { echo "--- console output ---" >&2; cat "$LOG" >&2; }
  exit 1
}

ID="$(cd "$HERE/.." && go run ./hack/extpack id -schematic "$SCHEMATIC_FILE")"
EXTENSIONS="$(python3 -c 'import json,sys; print(" ".join(json.load(open(sys.argv[1]))["customization"].get("extensions", [])))' "$SCHEMATIC_FILE")"
CONSOLE="$(cd "$HERE/.." && go run ./hack/extpack variant -schematic "$SCHEMATIC_FILE" console)"
cp "$SRC_DISK" "$WORKDIR/disk.img"
cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/OVMF_VARS.fd"

# The cmdline the firmware boots: the ESP's UKI, whose signed .cmdline
# section is plain text in the PE file - grepped, as
# qemu-lifecycle-upgrade-https-test.sh does (no objcopy on the runners).
esp_start="$(sgdisk -i 1 "$WORKDIR/disk.img" | awk -F': ' '/^First sector/ {print $2}' | awk '{print $1}')"
[[ "$esp_start" =~ ^[0-9]+$ ]] || fail "no ESP in partition 1 of the disk"
mcopy -n -i "$WORKDIR/disk.img@@$((esp_start * 512))" ::/EFI/BOOT/BOOTX64.EFI "$WORKDIR/boot.efi" ||
  fail "no EFI/BOOT/BOOTX64.EFI on the disk's ESP"
CMDLINE="$(grep -ao 'console=tty0[^[:cntrl:]]*' "$WORKDIR/boot.efi" | head -1 || true)"
[ -n "$CMDLINE" ] || fail "no kernel command line in the ESP's UKI"
case " $CMDLINE " in
  *" janus.schematic=$ID "*) echo "  ok: the signed cmdline carries schematic $ID" ;;
  *) fail "the signed cmdline doesn't carry janus.schematic=$ID: $CMDLINE" ;;
esac
case "$CONSOLE" in
  serial) [[ " $CMDLINE " == *" console=ttyS0 "* ]] || fail "the serial console isn't on the cmdline: $CMDLINE" ;;
  screen) [[ " $CMDLINE " != *" console=ttyS"* ]] || fail "the screen console's cmdline names a serial console: $CMDLINE" ;;
  *) fail "unknown console $CONSOLE" ;;
esac
echo "  ok: the $CONSOLE console"

qemu-system-x86_64 -accel kvm -accel tcg \
  -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
  -drive if=pflash,format=raw,file="$WORKDIR/OVMF_VARS.fd" \
  -drive file="$WORKDIR/disk.img",format=raw,if=virtio \
  -nographic -display none -m 512M -monitor none -no-reboot \
  -netdev "user,id=net0,hostfwd=tcp::${PORT}-:8080" -device virtio-net-pci,netdev=net0 \
  -device virtio-serial -chardev "socket,path=$WORKDIR/qga.sock,server=on,wait=off,id=qga0" \
  -device virtserialport,chardev=qga0,name=org.qemu.guest_agent.0 \
  -serial file:"$LOG" </dev/null &
QEMU_PID=$!

deadline=$((SECONDS + TIMEOUT))
until [ "$(curl -s -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${PORT}/" || true)" = "200" ]; do
  [ "$SECONDS" -lt "$deadline" ] || fail "no HTTP 200 within ${TIMEOUT}s"
  sleep 1
done
echo "  ok: HAProxy answers"
if [ "$CONSOLE" = screen ]; then
  for ext in $EXTENSIONS; do
    [ "$ext" = qemu-guest-agent ] || continue
    deadline=$((SECONDS + 30))
    until python3 "$HERE/qga-client.py" "$WORKDIR/qga.sock" guest-ping >/dev/null 2>&1; do
      [ "$SECONDS" -lt "$deadline" ] || fail "the guest agent doesn't answer"
      sleep 1
    done
    echo "  ok: qemu-guest-agent answers"
  done
  echo "Schematic smoke test OK: schematic $ID boots and serves on the screen console ([${EXTENSIONS:-no extension}] not read from it: it shows on the screen only)"
  exit 0
fi
# Every extension is loaded. Its services start, or wait for a
# configuration applied through the API (keepalived, bird) - and some
# have none (nftables, run by janusd itself).
for ext in $EXTENSIONS; do
  deadline=$((SECONDS + 30))
  until grep -q "extensions: $ext " "$LOG"; do
    [ "$SECONDS" -lt "$deadline" ] || fail "extension $ext isn't loaded"
    sleep 1
  done
  if grep -q "extensions: started .* ($ext, pid" "$LOG"; then
    echo "  ok: $ext loaded, its service started"
  else
    echo "  ok: $ext loaded (no service running until it's configured, or none at all)"
  fi
done
sleep 5 # let the services run into anything their policy denies
if grep -q "avc:.*denied" "$LOG"; then
  grep "avc:.*denied" "$LOG" >&2
  fail "AVC denials under enforcing"
fi
if grep -Eq "extensions: (.* exited|start [^ ]+: )" "$LOG"; then
  fail "an extension service failed: $(grep -E 'extensions: (.* exited|start [^ ]+: )' "$LOG")"
fi
echo "Schematic smoke test OK: schematic $ID boots, serves, runs [${EXTENSIONS:-no extension}], zero AVC denials"
