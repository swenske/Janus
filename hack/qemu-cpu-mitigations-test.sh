#!/usr/bin/env bash
# Proves an image's CPU mitigations choice reaches its kernel and the node
# says so (schematic "cpu_mitigations", image/uki/assemble.sh's
# UKI_CPU_MITIGATIONS, CPUInfoResponse.mitigations/vulnerabilities,
# docs/architecture.md "CPU mitigations"). Two nodes boot under real
# OVMF, SELinux enforcing, on the host's own processor (-cpu host under
# KVM; QEMU's "max" without):
#
#   A - the image as a schematic naming nothing builds it: mitigations on;
#   B - the same rootfs and kernel, its UKI built with mitigations=off.
#
# On each: the signed command line (/proc/cmdline), `janusctl system
# info`'s cpu mitigations lines - Spectre v2, which every x86 processor
# the kernel knows of is affected by, mitigated on A and not on B - the
# exporter's janus_cpu_vulnerabilities, then no AVC denial on either
# console.
#
# Usage: hack/qemu-cpu-mitigations-test.sh <disk-on.img> <disk-off.img> <janusctl-bin>
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"

export PATH="$PATH:/usr/sbin:/sbin"

usage="usage: $0 <disk-on.img> <disk-off.img> <janusctl-bin>"
DISK_ON="${1:?$usage}"
DISK_OFF="${2:?$usage}"
CTL="${3:?$usage}"
BOOT_TIMEOUT_SECS="${QEMU_MITIGATIONS_BOOT_TIMEOUT:-120}"
BASE=$((19580 + ${JANUS_TEST_PORT_OFFSET:-0}))

OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"
[ -f "$OVMF_CODE" ] || { echo "OVMF firmware not found at $OVMF_CODE (package: ovmf) - set \$OVMF_CODE to override" >&2; exit 1; }
[ -f "$OVMF_VARS_TEMPLATE" ] || { echo "OVMF vars template not found at $OVMF_VARS_TEMPLATE - set \$OVMF_VARS_TEMPLATE to override" >&2; exit 1; }

CPU="max"
if [ -w /dev/kvm ]; then CPU="host"; fi

WORKDIR="$(mktemp -d)"
PIDS=()
cleanup() {
  for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

fail() {
  echo "CPU mitigations test FAILED: $*" >&2
  for n in a b; do
    echo "--- node $n console (last 40 lines) ---" >&2
    tail -n 40 "$WORKDIR/$n.log" >&2 || true
  done
  exit 1
}

# boot NAME DISK OFFSET: the API and the exporter forwarded from
# BASE+OFFSET on.
boot() {
  local grpc=$((BASE + $3)) metrics=$((BASE + $3 + 1))
  cp --sparse=always "$2" "$WORKDIR/$1.img"
  cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/$1.vars"
  qemu-system-x86_64 -accel kvm -accel tcg -cpu "$CPU" -smp 2 \
    -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
    -drive if=pflash,format=raw,file="$WORKDIR/$1.vars" \
    -drive file="$WORKDIR/$1.img",format=raw,if=virtio \
    -nographic -display none -m 512M \
    -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$grpc-:9505,hostfwd=tcp:127.0.0.1:$metrics-:10056" \
    -device virtio-net-pci,netdev=net0 \
    -serial file:"$WORKDIR/$1.log" </dev/null &
  PIDS+=($!)
}
boot a "$DISK_ON" 0
boot b "$DISK_OFF" 3

listening() { grep -aq "listening on" "$WORKDIR/$1.log" 2>/dev/null; }
deadline=$((SECONDS + BOOT_TIMEOUT_SECS))
until listening a && listening b; do
  [ "$SECONDS" -lt "$deadline" ] || fail "the nodes didn't start within ${BOOT_TIMEOUT_SECS}s"
  sleep 1
done
echo "Boot OK: node A (mitigations on) and node B (mitigations off), on -cpu $CPU"

mkdir -p "$WORKDIR/pki-a" "$WORKDIR/pki-b"
state_pki "$WORKDIR/a.img" "$WORKDIR/pki-a" || fail "couldn't read node A's PKI off its STATE"
state_pki "$WORKDIR/b.img" "$WORKDIR/pki-b" || fail "couldn't read node B's PKI off its STATE"
ctl() { # ctl NODE OFFSET ARGS...
  local d="$WORKDIR/pki-$1" port=$((BASE + $2))
  shift 2
  "$CTL" -endpoint "127.0.0.1:$port" -ca "$d/ca.crt" -cert "$d/admin.crt" -key "$d/admin.key" "$@"
}

# --- the signed command line ---
CMD_A="$(ctl a 0 system cat /proc/cmdline)" || fail "node A: read /proc/cmdline"
CMD_B="$(ctl b 3 system cat /proc/cmdline)" || fail "node B: read /proc/cmdline"
case " $CMD_A " in *" mitigations="*) fail "node A's command line names mitigations=: $CMD_A" ;; esac
case " $CMD_B " in *" mitigations=off "*) ;; *) fail "node B's command line lacks mitigations=off: $CMD_B" ;; esac
echo "Command lines OK: no mitigations= on node A, mitigations=off on node B"

# --- what janusctl says ---
INFO_A="$(ctl a 0 system info)" || fail "system info on node A"
INFO_B="$(ctl b 3 system info)" || fail "system info on node B"
for n in A B; do
  echo "--- node $n ---"
  v="INFO_$n"
  sed -n '/^cpu mitigations/,/^[^ ]/p' <<<"${!v}" | sed '$d'
done
expect() { # expect NODE OUTPUT PATTERN WHAT
  grep -qE "$3" <<<"$2" || fail "node $1: expected $4 (pattern: $3)"
}
expect A "$INFO_A" '^cpu mitigations: on( - |$)' "mitigations on"
expect A "$INFO_A" '^  spectre_v2: Mitigation' "Spectre v2 mitigated"
expect B "$INFO_B" "^cpu mitigations: off \\(the image's schematic\\) - [0-9]+ vulnerable" "mitigations off, with what is left unmitigated"
expect B "$INFO_B" '^  spectre_v2: Vulnerable' "Spectre v2 unmitigated"
echo "janusctl OK: node A mitigates Spectre v2, node B leaves it open and says why"

# --- what the exporter says ---
vulnerable() { curl -fsS -m 5 "http://127.0.0.1:$1/metrics" | awk '$1 == "janus_cpu_vulnerabilities{state=\"vulnerable\"}" {print $2}'; }
VA="$(vulnerable $((BASE + 1)))"
VB="$(vulnerable $((BASE + 4)))"
[[ "$VA" =~ ^[0-9]+$ && "$VB" =~ ^[0-9]+$ ]] || fail "janus_cpu_vulnerabilities{state=\"vulnerable\"}: '$VA' on node A, '$VB' on node B"
if [ "$VB" -eq 0 ] || [ "$VB" -le "$VA" ]; then
  fail "janus_cpu_vulnerabilities{state=\"vulnerable\"} is $VA on node A, $VB on node B: want more on B"
fi
echo "Exporter OK: janus_cpu_vulnerabilities{state=\"vulnerable\"} $VA on node A, $VB on node B"

# --- SELinux: enforcing, nothing denied ---
for n in a:1 b:4; do
  enforcing="$(curl -fsS -m 5 "http://127.0.0.1:$((BASE + ${n#*:}))/metrics" | awk '$1 == "janus_selinux_enforcing" {print $2}')"
  [ "$enforcing" = 1 ] || fail "node ${n%:*}: SELinux isn't enforcing (janus_selinux_enforcing '$enforcing')"
  if grep -aq "avc:  denied" "$WORKDIR/${n%:*}.log"; then
    grep -a "avc:  denied" "$WORKDIR/${n%:*}.log" >&2
    fail "node ${n%:*}: SELinux denials (above)"
  fi
done
echo "CPU mitigations test OK: each image's choice reaches its kernel, and each node says what it is left open to"
