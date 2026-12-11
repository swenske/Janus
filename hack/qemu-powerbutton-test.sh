#!/usr/bin/env bash
# Proves a node answers the hypervisor's shutdown without a guest agent
# (#828): QMP system_powerdown - the ACPI power button virsh shutdown,
# libvirt-guests at its host's shutdown and Proxmox VE's Shutdown press -
# powers an enforcing node with no qemu-guest-agent off in seconds,
# through the Shutdown RPC's steps (internal/api/powerdown.go): HAProxy
# soft-stopped, the extension services stopped (node_exporter here), the
# shutdown hooks run - the event log saved to STATE says why it went down
# -, the disks synced. A second press meanwhile is only logged. No AVC
# denial. Before, nothing listened: the hypervisor waited for its timeout
# (300 s for libvirt-guests), then killed the node.
#
# Usage: hack/qemu-powerbutton-test.sh <disk.img> <janusctl-bin>
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"

export PATH="$PATH:/usr/sbin:/sbin"

SRC_DISK="${1:?usage: $0 <disk.img> <janusctl-bin>}"
CTL_BIN="${2:?usage: $0 <disk.img> <janusctl-bin>}"
TIMEOUT="${QEMU_POWERBUTTON_TIMEOUT:-120}"
# What the power-off may take, from the press to QEMU's exit.
OFF_WITHIN="${QEMU_POWERBUTTON_OFF_WITHIN:-30}"
P_HTTP="${QEMU_POWERBUTTON_HTTP_PORT:-$((18481 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_GRPC="${QEMU_POWERBUTTON_GRPC_PORT:-$((18482 + ${JANUS_TEST_PORT_OFFSET:-0}))}"

OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"

WORKDIR="$(mktemp -d)"
QEMU_PID=""
cleanup() {
  [ -n "$QEMU_PID" ] && kill "$QEMU_PID" 2>/dev/null || true
  rm -rf "$WORKDIR"
}
trap cleanup EXIT
LOG="$WORKDIR/boot.log"
fail() {
  echo "Power button test FAILED: $*" >&2
  [ -f "$LOG" ] && { echo "--- console output ---" >&2; cat "$LOG" >&2; }
  exit 1
}

DISK="$WORKDIR/disk.img"
cp "$SRC_DISK" "$DISK"
cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/OVMF_VARS.fd"
QMP="$WORKDIR/qmp.sock"

# q35, as libvirt and Proxmox VE make their machines: the ACPI power
# button is the chipset's fixed-hardware one (LNXPWRBN).
qemu-system-x86_64 -machine q35 -accel kvm -accel tcg -m 1G \
  -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
  -drive if=pflash,format=raw,file="$WORKDIR/OVMF_VARS.fd" \
  -drive file="$DISK",format=raw,if=virtio \
  -nographic -display none \
  -netdev "user,id=net0,hostfwd=tcp::${P_HTTP}-:8080,hostfwd=tcp::${P_GRPC}-:9505" \
  -device virtio-net-pci,netdev=net0 \
  -serial file:"$LOG" \
  -qmp unix:"$QMP",server=on,wait=off \
  </dev/null &
QEMU_PID=$!

ctl() { "$CTL_BIN" -endpoint "127.0.0.1:${P_GRPC}" -ca "$WORKDIR/ca.crt" -cert "$WORKDIR/admin.crt" -key "$WORKDIR/admin.key" "$@"; }

deadline=$((SECONDS + TIMEOUT))
until grep -aq "listening on" "$LOG" 2>/dev/null; do
  [ "$SECONDS" -lt "$deadline" ] || fail "janusd never listened"
  kill -0 "$QEMU_PID" 2>/dev/null || fail "QEMU exited during the boot"
  sleep 1
done
state_pki "$DISK" "$WORKDIR" || fail "couldn't extract the node's pki/ from STATE"
deadline=$((SECONDS + TIMEOUT))
until ctl version >/dev/null 2>&1; do
  [ "$SECONDS" -lt "$deadline" ] || fail "janusd never answered"
  sleep 1
done
grep -aq "power button: watched (ACPI events)" "$LOG" || fail "janusd doesn't watch the power button"
[ "$(ctl system cat /sys/fs/selinux/enforce)" = 1 ] || fail "SELinux isn't enforcing"
# node_exporter runs: an extension service the power-off stops.
deadline=$((SECONDS + 60))
until ctl system services 2>/dev/null | grep -E 'node-exporter|node_exporter' | grep -q running; do
  [ "$SECONDS" -lt "$deadline" ] || fail "node_exporter never ran: $(ctl system services 2>&1)"
  sleep 1
done
code="$(curl -s -m 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${P_HTTP}/" || true)"
[ "$code" = 200 ] || fail "HAProxy didn't answer before the press: $code"
echo "  ok: an enforcing node without qemu-guest-agent, node_exporter running, the power button watched"

# The press, twice: the hypervisor's shutdown. The second lands while the
# node goes down: on the same QMP connection, as soon as janusd logs the
# first (the console polled every 10 ms) - the node is off a few hundred
# milliseconds after the press, and a poll every 0.2 s plus a new
# connection came too late (v2026.12.11-2's first build).
t0=$SECONDS
ns0="$(date +%s%N)"
presses="$(python3 - "$QMP" "$LOG" 2>&1 <<'PYEOF'
import json, socket, sys, time
sock = socket.socket(socket.AF_UNIX)
sock.settimeout(10)
sock.connect(sys.argv[1])
f = sock.makefile("rw")
f.readline()  # the greeting

def call(execute):
    f.write(json.dumps({"execute": execute}) + "\n")
    f.flush()
    while True:
        reply = json.loads(f.readline())
        if "event" not in reply:
            return reply

def logged(what):
    with open(sys.argv[2], "rb") as console:
        return what in console.read()

call("qmp_capabilities")
reply = call("system_powerdown")
if "error" in reply:
    sys.exit("QMP system_powerdown refused: " + json.dumps(reply["error"]))
seen = b"power button: LNXPWRBN:00 pressed - shutting down"
deadline = time.monotonic() + 10
while not logged(seen):
    if time.monotonic() > deadline:
        sys.exit("janusd didn't see the press")
    time.sleep(0.01)
try:
    reply = call("system_powerdown")
except (OSError, ValueError) as e:
    sys.exit("the second press came too late, QEMU gone: %s" % e)
if "error" in reply:
    sys.exit("the second system_powerdown refused: " + json.dumps(reply["error"]))
PYEOF
)" || fail "${presses:-the presses failed}"
deadline=$((t0 + OFF_WITHIN))
while kill -0 "$QEMU_PID" 2>/dev/null; do
  [ "$SECONDS" -lt "$deadline" ] || fail "the node didn't power off within ${OFF_WITHIN} s of the press"
  sleep 0.2
done
wait "$QEMU_PID" 2>/dev/null || true
QEMU_PID=""
took="$(awk -v a="$ns0" -v b="$(date +%s%N)" 'BEGIN { printf "%.1f", (b - a) / 1e9 }')"
echo "  ok: powered off ${took} s after the press"

line="$(grep -a "power button: powering off now - " "$LOG" | tail -1)"
[ -n "$line" ] || fail "no powerdown timing line"
for step in "haproxy stopped" "extension services" "shutdown hooks" "sync"; do
  grep -q "$step" <<<"$line" || fail "the timing line lacks '$step': $line"
done
echo "  ok: through the Shutdown RPC's steps - ${line#*power button: }"
grep -aqE "power button: (LNXPWRBN:00 pressed - already going down|the node is already going down)" "$LOG" \
  || fail "the second press wasn't only logged"
echo "  ok: the second press only logged"

# The event log the shutdown hook saved on STATE says why the node went
# down, and what stopped.
STATE_READ_TIMEOUT=0 state_read "$DISK" "$WORKDIR" events/events.jsonl || fail "no event log on STATE"
python3 - "$WORKDIR/events.jsonl" <<'PYEOF' || fail "the saved events: $(tail -5 "$WORKDIR/events.jsonl")"
import json, sys
evs = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
types = [e.get("type") for e in evs]
shut = [i for i, e in enumerate(evs) if e.get("type") == "system.shutdown" and (e.get("payload") or e.get("data") or {}).get("by") == "power button"]
assert shut, "no system.shutdown by the power button: %s" % types[-8:]
after = types[shut[-1]:]
assert "haproxy.exited" in after, "no haproxy.exited after it: %s" % after
stopped = [e for e in evs[shut[-1]:] if e.get("type") == "service.stopped"]
assert any("node" in json.dumps(e) for e in stopped), "node_exporter's service.stopped missing: %s" % after
print("  ok: the events saved: " + ", ".join(after))
PYEOF

if grep -aq "avc:  denied" "$LOG"; then
  grep -a "avc:  denied" "$LOG" >&2
  fail "AVC denials"
fi
echo "  ok: no AVC denial"
echo "Power button test PASSED: the hypervisor's shutdown powers an enforcing node off in $took s, the Shutdown RPC's way"
