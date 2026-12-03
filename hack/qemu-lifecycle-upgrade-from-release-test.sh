#!/usr/bin/env bash
# Proves a node of the previous published release updates to this tree's
# default image, and back: the node operators run today, its STATE (PKI,
# applied haproxy.cfg and network configuration) kept - the update that
# moves default nodes from one kernel track or HAProxy branch to the next
# (variants.mk) when the release changes a default.
#
#   1. the release's janus-kvm.qcow2 (checked against the digest GitHub
#      gives for the asset) boots under OVMF, enforcing; a configuration
#      is applied to its HAProxy, and a network configuration like a BGP
#      node's (static, anycast /32 and /128 beside its address);
#   2. this tree's default bundle (unsigned: -insecure-skip-signature-
#      check), put on its STATE before the first boot, is installed with
#      the automatic revert: the node comes back on the default kernel
#      track's kernel, says so (Version: the track, the release's
#      default), confirms itself healthy, still serves its configuration,
#      has the same network configuration in effect (and no interface of
#      its own) and still has its CA (no second first boot);
#   3. a setting the release doesn't know (#771) - a dummy interface,
#      for a release before them (only then: PREV_RELEASE=v2026.12.01-3
#      proves it): Rollback refuses to go back, and so does an update to
#      the release's own bundle (from GitHub: the node needs the
#      internet), each naming it; taken out, the configuration is the
#      release's again;
#   4. Rollback brings the release back, its network configuration too.
#
# Usage: hack/qemu-lifecycle-upgrade-from-release-test.sh <release> <bundle-dir> <janusctl-bin>
# <bundle-dir> is image/release/assemble.sh's output for this tree's
# default image (make release-bundle).
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"

export PATH="$PATH:/usr/sbin:/sbin"

USAGE="usage: $0 <release> <bundle-dir> <janusctl-bin>"
RELEASE="${1:?$USAGE}"
BUNDLE="${2:?$USAGE}"
CTL="${3:?$USAGE}"
REPO="${GITHUB_REPOSITORY:-swenske/Janus}"
HTTP_TIMEOUT_SECS="${QEMU_UPGRADE_HTTP_TIMEOUT:-90}"
REBOOT_TIMEOUT_SECS="${QEMU_UPGRADE_REBOOT_TIMEOUT:-150}"
HOST_HTTP_PORT="$((18097 + ${JANUS_TEST_PORT_OFFSET:-0}))"
HOST_GRPC_PORT="$((18098 + ${JANUS_TEST_PORT_OFFSET:-0}))"
HOST_APP_PORT="$((18099 + ${JANUS_TEST_PORT_OFFSET:-0}))"
MARKER="JANUS_INIT_BOOT_OK"
FIRST_BOOT_MSG="pki: first boot - generated a new CA"

OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"
[ -f "$OVMF_CODE" ] || { echo "OVMF firmware not found at $OVMF_CODE (package: ovmf)" >&2; exit 1; }

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORKDIR="$(mktemp -d)"
QEMU_PID=""
cleanup() {
  [ -n "$QEMU_PID" ] && kill "$QEMU_PID" 2>/dev/null || true
  rm -rf "$WORKDIR"
}
trap cleanup EXIT
fail() { echo "Upgrade-from-release test FAILED: $*" >&2; exit 1; }

# --- the release's image, as published ---
curl -fsSL --retry 6 --retry-delay 20 -H "Accept: application/vnd.github+json" ${GITHUB_TOKEN:+-H "Authorization: Bearer $GITHUB_TOKEN"} \
  "https://api.github.com/repos/$REPO/releases/tags/$RELEASE" > "$WORKDIR/release.json"
read -r URL DIGEST < <(python3 -c '
import json, sys
for a in json.load(open(sys.argv[1]))["assets"]:
    if a["name"] == "janus-kvm.qcow2":
        print(a["browser_download_url"], a["digest"].removeprefix("sha256:"))' "$WORKDIR/release.json")
[ -n "${DIGEST:-}" ] || fail "$RELEASE has no janus-kvm.qcow2 with a digest"
curl -fsSL --retry 6 --retry-delay 20 -o "$WORKDIR/janus.qcow2" "$URL"
echo "$DIGEST  $WORKDIR/janus.qcow2" | sha256sum -c --quiet - || fail "janus-kvm.qcow2 isn't what GitHub says it is"
DISK="$WORKDIR/disk.img"
qemu-img convert -O raw "$WORKDIR/janus.qcow2" "$DISK"
echo "$RELEASE's janus-kvm.qcow2, checked against GitHub's digest"

# --- this tree's bundle on its STATE, before the first boot ---
STATE_START="$(sgdisk -i 6 "$DISK" | awk -F': ' '/^First sector/ {print $2}' | awk '{print $1}')"
STATE_SIZE="$(sgdisk -i 6 "$DISK" | awk -F': ' '/^Partition size/ {print $2}' | awk '{print $1}')"
STATE_IMG="$WORKDIR/state.img"
dd if="$DISK" of="$STATE_IMG" bs=512 skip="$STATE_START" count="$STATE_SIZE" status=none
debugfs -w -R "mkdir upgrade" "$STATE_IMG" >/dev/null 2>&1
for f in rootfs.squashfs rootfs.verity uki-b.efi; do
  debugfs -w -R "write $BUNDLE/$f upgrade/$f" "$STATE_IMG" >/dev/null 2>&1
done
dd if="$STATE_IMG" of="$DISK" bs=512 seek="$STATE_START" conv=notrunc status=none

LOG="$WORKDIR/console.log"
cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/OVMF_VARS.fd"
qemu-system-x86_64 -accel kvm -accel tcg \
  -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
  -drive if=pflash,format=raw,file="$WORKDIR/OVMF_VARS.fd" \
  -drive file="$DISK",format=raw,if=virtio \
  -nographic -display none -m 768M \
  -netdev "user,id=net0,hostfwd=tcp::${HOST_HTTP_PORT}-:8080,hostfwd=tcp::${HOST_GRPC_PORT}-:9505,hostfwd=tcp::${HOST_APP_PORT}-:8081" \
  -device virtio-net-pci,netdev=net0 \
  -serial file:"$LOG" &
QEMU_PID=$!

# HTTP 200 and at least this many boots (the previous boot answers for a
# moment after an update - CLAUDE.md).
wait_boot() {
  local boots="$1" deadline=$((SECONDS + $2))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if [ "$(curl -s -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${HOST_HTTP_PORT}/" || true)" = 200 ] &&
       [ "$(grep -ac "$MARKER" "$LOG" || true)" -ge "$boots" ] &&
       [ "$(grep -ac "listening on" "$LOG" || true)" -ge "$boots" ]; then
      return 0
    fi
    sleep 1
  done
  echo "--- console ---" >&2; cat "$LOG" >&2
  fail "boot $boots didn't come up healthy within $2 s"
}
wait_boot 1 "$HTTP_TIMEOUT_SECS"

state_pki "$DISK" "$WORKDIR" || fail "couldn't extract the node's pki/ from STATE"
ctl() { "$CTL" -endpoint "127.0.0.1:${HOST_GRPC_PORT}" -ca "$WORKDIR/ca.crt" -cert "$WORKDIR/admin.crt" -key "$WORKDIR/admin.key" "$@"; }

RUNNING="$(ctl version | awk '/^Node:/ {print $2}')"
OLD_KERNEL="$(ctl system info | awk '/^kernel version:/ {print $3}')"
# Where the exporter listens on the release: an update never moves it.
OLD_EXPORTER="$(ctl system metrics | grep '^Exporter: ')"
echo "  ok: $RELEASE runs (janusd $RUNNING, kernel $OLD_KERNEL, ${OLD_EXPORTER#Exporter: })"

# A configuration of its own, which the update must keep (STATE).
cat > "$WORKDIR/haproxy.cfg" <<'EOF'
global
    stats socket /run/janus/haproxy-admin.sock mode 660 level admin
    chroot /var/empty
    uid 1000
    gid 1000
defaults
    mode http
    timeout connect 5s
    timeout client 30s
    timeout server 30s
frontend janus-health
    bind *:8080
    http-request return status 200 content-type text/plain string "Janus: up\n"
frontend upgraded-app
    bind *:8081
    http-request return status 200 content-type text/plain string "kept across the update\n"
EOF
ctl haproxy apply-config "$WORKDIR/haproxy.cfg" > /dev/null || fail "applying a configuration on $RELEASE"
[ "$(curl -s -m 5 "http://127.0.0.1:${HOST_APP_PORT}/")" = "kept across the update" ] || fail "the applied configuration doesn't serve"

# A network configuration of its own too, as a BGP node has it: static,
# the anycast addresses (/32, /128) beside the node's own, a gateway and
# DNS (QEMU's user network: 10.0.2.15, router .2, DNS .3). The update
# must keep it as the release applied it - this tree reads what the
# release wrote, and the release reads it again after the rollback -,
# and add no interface of its own (no dummy0: the UKI's
# dummy.numdummies=0).
IFACE="$(ctl network status | awk '$2 == "physical" && /\(up\)/ {print $1; exit}')"
[ -n "$IFACE" ] || fail "no physical interface up on $RELEASE: $(ctl network status)"
cat > "$WORKDIR/net.json" <<EOF
{
  "interfaces": [
    {"name": "$IFACE", "mode": "ADDRESSING_MODE_STATIC",
     "addresses": ["10.0.2.15/24", "192.0.2.100/32", "2001:db8:100::10/128"], "gateway": "10.0.2.2"}
  ],
  "dns": {"servers": ["10.0.2.3"]}
}
EOF
ctl network apply -timeout 30s "$WORKDIR/net.json" > /dev/null || fail "applying a network configuration on $RELEASE"
NET_GET="$(ctl network get)"
network_kept() { # $1: on what
  local st a
  [ "$(ctl network get)" = "$NET_GET" ] || fail "$1: the network configuration isn't the one $RELEASE applied: $(ctl network get)"
  st="$(ctl network status)"
  grep -Eq "^  $IFACE +physical .*\(up\) static$" <<< "$st" || fail "$1: $IFACE isn't up and static: $st"
  for a in 10.0.2.15/24 192.0.2.100/32 2001:db8:100::10/128; do
    grep -Eq "^ +$a$" <<< "$st" || fail "$1: $a isn't on the node: $st"
  done
  grep -Eq "^  default via 10\.0\.2\.2 dev $IFACE " <<< "$st" || fail "$1: no default route via 10.0.2.2: $st"
  if grep -Eq '^  [^ ]+ +dummy ' <<< "$st"; then fail "$1: a dummy interface nobody configured: $st"; fi
  echo "  ok: $1: the network configuration kept ($IFACE static, its anycast /32 and /128, the default route, no dummy)"
}
network_kept "$RELEASE"
# The exporter follows the node's main addresses (its address "auto"):
# where it listens with this configuration is what the update must keep.
OLD_EXPORTER=""
for _ in $(seq 1 10); do
  now="$(ctl system metrics | grep '^Exporter: ')"
  if [ "$now" = "$OLD_EXPORTER" ]; then break; fi
  OLD_EXPORTER="$now"
  sleep 1
done
echo "  ok: with that configuration, ${OLD_EXPORTER#Exporter: }"

ctl lifecycle upgrade -insecure-skip-signature-check -wait-for-health \
  -sha256 "$(cat "$BUNDLE/rootfs.squashfs.sha256" | awk '{print $1}')" /etc/.state/upgrade | tail -3
wait_boot 2 "$REBOOT_TIMEOUT_SECS"
for _ in $(seq 1 60); do grep -aq "bootcommit: confirmed healthy for slot B" "$LOG" && break; sleep 2; done
grep -aq "bootcommit: confirmed healthy for slot B" "$LOG" || fail "the updated node never confirmed itself healthy"
[ "$(grep -ac "$FIRST_BOOT_MSG" "$LOG")" -eq 1 ] || fail "a second first boot: STATE's PKI didn't survive"
[ "$(curl -s -m 5 "http://127.0.0.1:${HOST_APP_PORT}/")" = "kept across the update" ] || fail "the applied configuration was lost"

VERSION_OUT="$(ctl version)"
echo "$VERSION_OUT"
default_track="$(sed -n 's/^KERNEL_DEFAULT_TRACK *:= *//p' "$ROOT/variants.mk")"
kernel_line="$(grep '^Kernel track: ' <<< "$VERSION_OUT" || true)"
case "$kernel_line" in
  "Kernel track: $default_track (version "*", the release's default)") ;;
  *) fail "the updated node says '$kernel_line', not the default $default_track track" ;;
esac
grep -q "^HAProxy: .*, the release's default)$" <<< "$VERSION_OUT" || fail "the updated node doesn't say its HAProxy is the default branch"
NEW_KERNEL="$(ctl system info | awk '/^kernel version:/ {print $3}')"
grep -q "^Kernel track: $default_track (version $NEW_KERNEL, " <<< "$VERSION_OUT" || fail "running kernel $NEW_KERNEL isn't the $default_track track's"
echo "  ok: updated to the $default_track track's kernel $NEW_KERNEL (was $OLD_KERNEL), STATE kept, confirmed healthy"
# The exporter listens where it did on the release: a node set up before
# the exporters listened on the main interface by default keeps them on
# every address (saved at its first boot on this tree, once - the
# listen-default marker); one set up on a release with that default keeps
# the main interface.
METRICS_OUT="$(ctl system metrics)"
grep -qxF "$OLD_EXPORTER" <<< "$METRICS_OUT" || fail "the update moved the exporter: $OLD_EXPORTER, now: $METRICS_OUT"
if grep -q '^Exporter: http://<node>:10056/metrics$' <<< "$OLD_EXPORTER" && grep -q '(default settings)' <<< "$METRICS_OUT"; then
  fail "the updated node's exporter settings weren't saved: $METRICS_OUT"
fi
grep -q '^auto$' <<< "$(ctl system cat /etc/janus/config/listen-default)" || fail "no listen-default marker on the updated node"
echo "  ok: the exporter kept where it listened on $RELEASE (${OLD_EXPORTER#Exporter: })"
network_kept "the updated node"

# A setting the release doesn't know (#771): a dummy interface, which a
# release before them can't read - it reads the network configuration
# whole or not at all, and would come up on its defaults (the first
# interface to get a DHCP lease, the others down). Rollback refuses to go
# back to it; so does an update to its own bundle, once it has written
# the slot - which held that release already, so the rollback after goes
# through. history.json says which releases know it.
release_knows() { # $1: document, $2: key
  python3 -c '
import json, re, sys
h, v, doc, key = json.load(open(sys.argv[1])), sys.argv[2], sys.argv[3], sys.argv[4]
def order(s):
    return tuple(int(x or 0) for x in re.match(r"^v(\d+)\.(\d+)\.(\d+)(?:-(\d+))?", s).groups())
span = h["documents"].get(doc, {}).get(key)
sys.exit(0 if span and order(span["since"]) <= order(v) and (not span.get("until") or order(v) < order(span["until"])) else 1)
' "$ROOT/internal/settingscompat/history.json" "$RELEASE" "$1" "$2"
}
if release_knows network interfaces.dummy; then
  echo "  skipped: $RELEASE knows dummy interfaces - nothing to refuse (PREV_RELEASE=v2026.12.01-3 proves it)"
else
  cat > "$WORKDIR/net-dummy.json" <<JSON
{
  "interfaces": [
    {"name": "$IFACE", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["10.0.2.15/24"], "gateway": "10.0.2.2"},
    {"name": "anycast0", "dummy": true, "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.100/32", "2001:db8:100::10/128"]}
  ],
  "dns": {"servers": ["10.0.2.3"]}
}
JSON
  ctl network apply -timeout 30s "$WORKDIR/net-dummy.json" > /dev/null || fail "applying a dummy interface on the updated node"
  grep -Eq '^  anycast0 +dummy ' <<< "$(ctl network status)" || fail "no dummy interface on the updated node: $(ctl network status)"
  if out="$(ctl lifecycle rollback 2>&1)"; then fail "Rollback to $RELEASE went through with a dummy interface it doesn't know: $out"; fi
  grep -qF "Rollback refused: slot A holds Janus $RELEASE, which doesn't know settings this node uses (the network configuration: interfaces.dummy): it would boot without them, and without the rest of the network configuration" <<< "$out" ||
    fail "Rollback wasn't refused for the dummy interface: $out"
  echo "  ok: Rollback to $RELEASE refused while a dummy interface is configured:"
  tail -1 <<< "$out" | sed 's/^/      /'
  SUM="$(python3 -c '
import json, sys
for a in json.load(open(sys.argv[1]))["assets"]:
    if a["name"] == "rootfs.squashfs":
        print(a["digest"].removeprefix("sha256:"))' "$WORKDIR/release.json")"
  [ -n "$SUM" ] || fail "$RELEASE has no rootfs.squashfs with a digest"
  if out="$(ctl lifecycle upgrade -sha256 "$SUM" "https://github.com/$REPO/releases/download/$RELEASE" 2>&1)"; then
    fail "an update to $RELEASE's bundle went through with a dummy interface it doesn't know: $out"
  fi
  grep -qF "rootfs.squashfs is Janus $RELEASE, which doesn't know settings this node uses (the network configuration: interfaces.dummy)" <<< "$out" ||
    fail "the update to $RELEASE's bundle wasn't refused for the dummy interface: $out"
  echo "  ok: an update to $RELEASE's own bundle refused too, once written:"
  tail -1 <<< "$out" | sed 's/^/      /'
  ctl network apply -timeout 30s "$WORKDIR/net.json" > /dev/null || fail "taking the dummy interface out"
  network_kept "the updated node, its dummy taken out"
fi

ctl lifecycle rollback | tail -2
wait_boot 3 "$REBOOT_TIMEOUT_SECS"
[ "$(ctl system info | awk '/^kernel version:/ {print $3}')" = "$OLD_KERNEL" ] || fail "the rollback didn't bring $RELEASE's kernel back"
[ "$(ctl version | awk '/^Node:/ {print $2}')" = "$RUNNING" ] || fail "the rollback didn't bring $RELEASE back"
grep -qxF "$OLD_EXPORTER" <<< "$(ctl system metrics)" || fail "$RELEASE's exporter doesn't listen where it did: $(ctl system metrics)"
echo "  ok: rolled back to $RELEASE (kernel $OLD_KERNEL), its exporter where it was"
network_kept "back on $RELEASE"

if grep -aq "avc:.*denied" "$LOG"; then
  grep -a "avc:.*denied" "$LOG" >&2
  fail "AVC denials"
fi
echo "Upgrade-from-release test OK: $RELEASE -> this tree's default image ($default_track kernel $NEW_KERNEL) and back, STATE kept (HAProxy and network configurations), zero AVC denials"
