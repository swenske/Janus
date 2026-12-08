#!/usr/bin/env bash
# Proves a node says which instruction sets its processor gives Janus's
# code (CPUInfoResponse.flags, internal/cpufeatures,
# docs/guide/cpu-features.md) - and that what it says is what HAProxy
# does. Two nodes boot the same image under real OVMF, SELinux
# enforcing, with two CPU models:
#
#   A - Proxmox VE's x86-64-v2-AES as qemu-server defines it (qemu64 plus
#       aes, popcnt, pni, sse4.1, sse4.2, ssse3): AES-NI but no
#       PCLMULQDQ, so AWS-LC counts no AES hardware;
#   B - the host's own processor (-cpu host under KVM; QEMU's "max"
#       without: TCG emulates AES-NI and PCLMULQDQ too).
#
# On each: `janusctl system info`'s cpu features and tls lines, the
# exporter's janus_cpu_feature{feature="aes-gcm"}, and the cipher HAProxy
# picks for a TLS 1.3 client listing AES-128-GCM first - ChaCha20 on A,
# AES-128-GCM on B - then no AVC denial on either console.
#
# Usage: hack/qemu-cpu-features-test.sh <disk.img> <janusctl-bin>
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"

export PATH="$PATH:/usr/sbin:/sbin"

DISK="${1:?usage: $0 <disk.img> <janusctl-bin>}"
CTL="${2:?usage: $0 <disk.img> <janusctl-bin>}"
BOOT_TIMEOUT_SECS="${QEMU_CPUFEAT_BOOT_TIMEOUT:-120}"
BASE=$((19560 + ${JANUS_TEST_PORT_OFFSET:-0}))

OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"
[ -f "$OVMF_CODE" ] || { echo "OVMF firmware not found at $OVMF_CODE (package: ovmf) - set \$OVMF_CODE to override" >&2; exit 1; }
[ -f "$OVMF_VARS_TEMPLATE" ] || { echo "OVMF vars template not found at $OVMF_VARS_TEMPLATE - set \$OVMF_VARS_TEMPLATE to override" >&2; exit 1; }

CPU_A="qemu64,+aes,+popcnt,+pni,+sse4.1,+sse4.2,+ssse3"
CPU_B="max"
if [ -w /dev/kvm ]; then CPU_B="host"; fi

WORKDIR="$(mktemp -d)"
PIDS=()
cleanup() {
  for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

fail() {
  echo "CPU features test FAILED: $*" >&2
  for n in a b; do
    echo "--- node $n console (last 40 lines) ---" >&2
    tail -n 40 "$WORKDIR/$n.log" >&2 || true
  done
  exit 1
}

# boot NAME CPU OFFSET: the API, the exporter and a TLS port forwarded
# from BASE+OFFSET on.
boot() {
  local grpc=$((BASE + $3)) metrics=$((BASE + $3 + 1)) tls=$((BASE + $3 + 2))
  cp --sparse=always "$DISK" "$WORKDIR/$1.img"
  cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/$1.vars"
  qemu-system-x86_64 -accel kvm -accel tcg -cpu "$2" \
    -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
    -drive if=pflash,format=raw,file="$WORKDIR/$1.vars" \
    -drive file="$WORKDIR/$1.img",format=raw,if=virtio \
    -nographic -display none -m 512M \
    -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$grpc-:9505,hostfwd=tcp:127.0.0.1:$metrics-:10056,hostfwd=tcp:127.0.0.1:$tls-:8443" \
    -device virtio-net-pci,netdev=net0 \
    -serial file:"$WORKDIR/$1.log" </dev/null &
  PIDS+=($!)
}
boot a "$CPU_A" 0
boot b "$CPU_B" 3

listening() { grep -aq "listening on" "$WORKDIR/$1.log" 2>/dev/null; }
deadline=$((SECONDS + BOOT_TIMEOUT_SECS))
until listening a && listening b; do
  [ "$SECONDS" -lt "$deadline" ] || fail "the nodes didn't start within ${BOOT_TIMEOUT_SECS}s"
  sleep 1
done
echo "Boot OK: node A on $CPU_A, node B on $CPU_B"

mkdir -p "$WORKDIR/pki-a" "$WORKDIR/pki-b"
state_pki "$WORKDIR/a.img" "$WORKDIR/pki-a" || fail "couldn't read node A's PKI off its STATE"
state_pki "$WORKDIR/b.img" "$WORKDIR/pki-b" || fail "couldn't read node B's PKI off its STATE"
ctl() { # ctl NODE OFFSET ARGS...
  local d="$WORKDIR/pki-$1" port=$((BASE + $2))
  shift 2
  "$CTL" -endpoint "127.0.0.1:$port" -ca "$d/ca.crt" -cert "$d/admin.crt" -key "$d/admin.key" "$@"
}

# --- what janusctl says ---
INFO_A="$(ctl a 0 system info)" || fail "system info on node A"
INFO_B="$(ctl b 3 system info)" || fail "system info on node B"
echo "--- node A ---"
grep -A 20 '^cpu features' <<<"$INFO_A" | sed '/^load average/,$d'
echo "--- node B ---"
grep -A 20 '^cpu features' <<<"$INFO_B" | sed '/^load average/,$d'
expect() { # expect NODE OUTPUT PATTERN WHAT
  grep -qE "$3" <<<"$2" || fail "node $1: expected $4 (pattern: $3)"
}
expect A "$INFO_A" '^tls: no AES-GCM in hardware - HAProxy prefers ChaCha20-Poly1305$' "no AES-GCM in hardware"
expect A "$INFO_A" '^  no   AES-GCM in hardware: missing pclmulqdq$' "AES-GCM missing PCLMULQDQ alone"
expect A "$INFO_A" '^  yes  SSSE3 and SSE4\.1 \(ssse3 sse4_1\)$' "SSSE3 and SSE4.1"
expect A "$INFO_A" '^  no   BMI2 and ADX: missing bmi2 adx$' "neither BMI2 nor ADX"
expect B "$INFO_B" '^tls: AES-GCM in hardware$' "AES-GCM in hardware"
expect B "$INFO_B" '^  yes  AES-GCM in hardware \(aes pclmulqdq\)$' "AES-GCM's flags"
echo "janusctl OK: node A has no AES-GCM in hardware (no PCLMULQDQ), node B has it"

# --- what the exporter says ---
aes_metric() { curl -fsS -m 5 "http://127.0.0.1:$1/metrics" | awk '$1 == "janus_cpu_feature{feature=\"aes-gcm\"}" {print $2}'; }
[ "$(aes_metric $((BASE + 1)))" = 0 ] || fail "node A's janus_cpu_feature{feature=\"aes-gcm\"} is '$(aes_metric $((BASE + 1)))', want 0"
[ "$(aes_metric $((BASE + 4)))" = 1 ] || fail "node B's janus_cpu_feature{feature=\"aes-gcm\"} is '$(aes_metric $((BASE + 4)))', want 1"
echo "Exporter OK: janus_cpu_feature{feature=\"aes-gcm\"} 0 on node A, 1 on node B"

# --- what HAProxy does: a TLS 1.3 client listing AES-128-GCM first ---
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj "/CN=cpu.example.test" -keyout "$WORKDIR/site.key" -out "$WORKDIR/site.crt" 2>/dev/null
cat "$WORKDIR/site.crt" "$WORKDIR/site.key" > "$WORKDIR/site.pem"
cipher() { # cipher NODE OFFSET
  ctl "$1" "$2" haproxy file-put certs/site.pem "$WORKDIR/site.pem" >/dev/null || fail "node $1: file-put the certificate"
  ctl "$1" "$2" haproxy get-config > "$WORKDIR/$1.cfg" || fail "node $1: get-config"
  cat >> "$WORKDIR/$1.cfg" <<'EOF'

frontend cpu-features-test
    bind *:8443 ssl crt /etc/haproxy/files/certs/site.pem
    http-request return status 200 content-type text/plain string "ok\n"
EOF
  ctl "$1" "$2" haproxy apply-config "$WORKDIR/$1.cfg" >/dev/null || fail "node $1: apply-config"
  local port=$((BASE + $2 + 2)) line="" _
  for _ in $(seq 1 20); do
    line="$(openssl s_client -connect "127.0.0.1:$port" -tls1_3 \
      -ciphersuites TLS_AES_128_GCM_SHA256:TLS_CHACHA20_POLY1305_SHA256 </dev/null 2>/dev/null | grep '^New,' || true)"
    [ -n "$line" ] && break
    sleep 1
  done
  echo "$line"
}
GOT_A="$(cipher a 0)"
GOT_B="$(cipher b 3)"
echo "node A: $GOT_A"
echo "node B: $GOT_B"
[ "$GOT_A" = "New, TLSv1.3, Cipher is TLS_CHACHA20_POLY1305_SHA256" ] || fail "node A's HAProxy negotiated '$GOT_A', want ChaCha20-Poly1305"
[ "$GOT_B" = "New, TLSv1.3, Cipher is TLS_AES_128_GCM_SHA256" ] || fail "node B's HAProxy negotiated '$GOT_B', want AES-128-GCM"
echo "HAProxy OK: ChaCha20-Poly1305 on node A although the client lists AES-128-GCM first, AES-128-GCM on node B"

# --- SELinux: enforcing, nothing denied ---
for n in a:1 b:4; do
  enforcing="$(curl -fsS -m 5 "http://127.0.0.1:$((BASE + ${n#*:}))/metrics" | awk '$1 == "janus_selinux_enforcing" {print $2}')"
  [ "$enforcing" = 1 ] || fail "node ${n%:*}: SELinux isn't enforcing (janus_selinux_enforcing '$enforcing')"
  if grep -aq "avc:  denied" "$WORKDIR/${n%:*}.log"; then
    grep -a "avc:  denied" "$WORKDIR/${n%:*}.log" >&2
    fail "node ${n%:*}: SELinux denials (above)"
  fi
done
echo "CPU features test OK: each node reports what its processor gives HAProxy's TLS, and HAProxy does what it says"
