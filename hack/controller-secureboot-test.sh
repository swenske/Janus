#!/usr/bin/env bash
# Secure Boot on the Controller's libvirt machines, end to end and for
# real (docs/guide/secure-boot.md, "From the Controller"): the libvirt
# host in a container (hack/libvirt-host: Debian 13's libvirt and OVMF),
# the Controller trusting a throwaway test certificate besides Janus's
# release one (dashboardd -secure-boot-certs) - an image signed with its
# key stands for a release's:
#
#   1. a machine created with secure_boot from the signed image: libvirt
#      gives it OVMF's 4 MiB Secure Boot build - the flash not locked to
#      SMM -, SMM, and its own variable store, a volume of the pool, with
#      the Controller's variables in it; the node registers, its kernel
#      says Secure Boot is enabled and so does the node;
#   2. turned off: the plain firmware without a store again, the volume
#      gone, the node says off; turned on again: on;
#   3. a machine from the unsigned image, Secure Boot turned on: its
#      firmware refuses the image ("Access Denied" on its console), the
#      node never answers, and the Controller turns Secure Boot off again
#      after 5 minutes - the node back, its setting off, the change
#      failed saying so with what the firmware said (the Controller read
#      the console itself, #954); a console followed all along
#      (?follow=1) is one stream through both restarts, with the
#      firmware's line in it;
#   4. destroyed, each leaves nothing but the base images - the variable
#      store's volume gone with its machine.
#
# Usage: hack/controller-secureboot-test.sh <signed janus-kvm.qcow2> \
#   <unsigned janus-kvm.qcow2> <test cert.pem> <dashboardd-bin>
set -euo pipefail

SIGNED_REL="${1:?usage: $0 <signed qcow2> <unsigned qcow2> <cert.pem> <dashboardd-bin>}"
UNSIGNED_REL="${2:?usage: $0 <signed qcow2> <unsigned qcow2> <cert.pem> <dashboardd-bin>}"
CERT_REL="${3:?usage: $0 <signed qcow2> <unsigned qcow2> <cert.pem> <dashboardd-bin>}"
DASHBOARDD_REL="${4:?usage: $0 <signed qcow2> <unsigned qcow2> <cert.pem> <dashboardd-bin>}"
abs() { echo "$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"; }
IMAGE="$(abs "$SIGNED_REL")"
UNSIGNED="$(abs "$UNSIGNED_REL")"
CERT="$(abs "$CERT_REL")"
DASHBOARDD="$(abs "$DASHBOARDD_REL")"
[ -c /dev/kvm ] || { echo "controller-secureboot test needs /dev/kvm" >&2; exit 1; }
if [ ! -c /dev/net/tun ]; then
  # As controller-libvirt-test: a runner's unprivileged LXC may pass only
  # /dev/kvm through - no machine can be plugged into a network.
  echo "::warning::controller-secureboot test: no /dev/net/tun on this host, so no machine boots here - skipped"
  exit 0
fi

HOST_PORT="${CONTROLLER_SECUREBOOT_TEST_PORT:-$((18290 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
TEST_NAME=controller-secureboot
EXTRA_DOCKER_ARGS="-v $UNSIGNED:/images/janus-kvm-unsigned.qcow2:ro -v $CERT:/work-certs/test-cert.pem:ro"
LH_DASHBOARDD_ARGS="-secure-boot-certs /work-certs/test-cert.pem"
# shellcheck source=libvirt-host/lib.sh
. "$(dirname "$0")/libvirt-host/lib.sh"

lh_start
grep -q "secure-boot-certs" <(in_host cat /proc/"$(in_host pgrep -x dashboardd)"/cmdline | tr '\0' ' ') || fail "dashboardd runs without -secure-boot-certs"

# The hypervisor, as controller-libvirt-test adds it.
api -X POST "$API/api/hypervisors" -H 'Content-Type: application/json' \
  -d '{"name":"testhost","kind":"libvirt","libvirt":{"host":"127.0.0.1","user":"janus-ctl","pool":"janus","networks":["janus-test"]}}' >"$WORKDIR/hv.json"
HV="$(json "d['id']" <"$WORKDIR/hv.json")"
json "d['authorized_key']" <"$WORKDIR/hv.json" | in_host_i sh -c 'cat >> /home/janus-ctl/.ssh/authorized_keys && chown janus-ctl: /home/janus-ctl/.ssh/authorized_keys && chmod 600 /home/janus-ctl/.ssh/authorized_keys'
probed="$(api -X POST "$API/api/hypervisors/$HV/probe" | json "d['fingerprint']")"
api -X POST "$API/api/hypervisors/$HV/trust" -H 'Content-Type: application/json' -d "{\"fingerprint\":\"$probed\"}" | json "d['trusted']" | grep -q True || fail "trust didn't pin the host key"

SUM="$(sha256sum "$IMAGE" | cut -d' ' -f1)"
USUM="$(sha256sum "$UNSIGNED" | cut -d' ' -f1)"

# create NAME FILE SUM SECURE_BOOT: a machine; its ID.
create() {
  api -X POST "$API/api/machines" -H 'Content-Type: application/json' -d "{
    \"name\": \"$1\", \"hypervisor_id\": \"$HV\", \"vcpus\": 1, \"memory_mib\": 1024, \"secure_boot\": $4,
    \"image\": {\"url\": \"http://127.0.0.1:8000/$2\", \"sha256\": \"$3\"},
    \"nics\": [{\"network\": \"janus-test\", \"name\": \"lan\", \"mode\": \"dhcp\"}]}" >"$WORKDIR/$1.json"
  json "d['id']" <"$WORKDIR/$1.json" || fail "create $1: $(cat "$WORKDIR/$1.json")"
}
# settle ID: waits for the machine to be ready or failed; its phase.
settle() {
  local phase=""
  for _ in $(seq 1 300); do
    phase="$(api "$API/api/machines/$1" | json "d['phase']")"
    case "$phase" in ready | failed) break ;; esac
    sleep 2
  done
  echo "$phase"
}
# node_says ID WANT: waits until the machine's record - read from its
# node - says Secure Boot is WANT.
node_says() {
  local sb=""
  for _ in $(seq 1 30); do
    sb="$(api "$API/api/machines/$1?refresh=true" | json "d.get('secure_boot','')")"
    [ "$sb" = "$2" ] && return 0
    sleep 2
  done
  fail "the node of machine $1 says Secure Boot is '$sb', not $2: $(api "$API/api/machines/$1")"
}
# console_follow ID OUT: the machine's console appended to OUT, followed
# as a page does (?follow=1) until console_stop: stopping the machine
# closes its console, and the Controller opens it again - one stream.
# CONSOLE_PID is the follower.
#
# A console gives only what is printed while someone reads it, and a
# firmware that refuses its image says so once, 1.7 to 3 s after libvirt
# has the machine's console (measured): v2026.12.24's first build, whose
# follower came back by itself a second after each refusal, never read
# the firmware's "Access Denied". Should the stream itself break, it is
# asked for again at once.
console_follow() {
  rm -f "$WORKDIR/console-stop"
  (
    while [ ! -e "$WORKDIR/console-stop" ]; do
      curl -skN --max-time 900 -b "$JAR" "$API/api/machines/$1/console?follow=1" >>"$2" 2>/dev/null &
      echo $! >"$WORKDIR/console.pid"
      wait $! || true
      sleep 0.1
    done
  ) &
  CONSOLE_PID=$!
}
console_stop() {
  touch "$WORKDIR/console-stop"
  kill "$(cat "$WORKDIR/console.pid" 2>/dev/null)" 2>/dev/null || true
  wait "$CONSOLE_PID" 2>/dev/null || true
}
# console_text OUT: the console's output as OUT's stream gave it, its
# chunks decoded and joined - a line can be cut across two of them.
console_text() {
  python3 - "$1" <<'PYEOF'
import json, sys
name, out = "", []
for line in open(sys.argv[1], errors="replace"):
    line = line.rstrip("\n")
    if line.startswith("event: "):
        name = line[7:]
    elif line.startswith("data: ") and not name:
        try:
            out.append(json.loads(line[6:]))
        except ValueError:
            pass
    elif not line:
        name = ""
sys.stdout.write("".join(out))
PYEOF
}
# after_stop OUT: what the follower got from the machine's stop on - why
# its console closed or the stream ended (a line each, however many
# times), then the first 3000 bytes the console gave again: the
# firmware's part, for a failure to show.
after_stop() {
  awk '
    /^event: (closed|failure)/ { on = 1; getline; tries[$0]++; next }
    on && /^data: "/ { n += length($0) + 1; if (n <= 3000) out = out $0 "\n" }
    END {
      for (t in tries) printf "%d x %s\n", tries[t], t
      printf "%s", out
    }' "$1"
}

# =========================================================================
# 1. Created with Secure Boot.
# =========================================================================
M1="$(create sb1 janus-kvm.qcow2 "$SUM" true)"
for _ in $(seq 1 120); do
  [ -n "$(api "$API/api/machines/$M1" | json "d.get('vm_uuid','')")" ] && break
  sleep 0.5
done
console_follow "$M1" "$WORKDIR/console1.sse"
[ "$(settle "$M1")" = ready ] || fail "sb1 didn't get ready: $(api "$API/api/machines/$M1")"
[ "$(api "$API/api/machines/$M1" | json "d['spec'].get('secure_boot')")" = True ] || fail "sb1's spec: $(api "$API/api/machines/$M1")"
node_says "$M1" on
xml="$(in_host virsh dumpxml --inactive janus-sb1)"
grep -q "<loader readonly='yes' secure='no' type='pflash'[^>]*>/usr/share/OVMF/OVMF_CODE_4M.secboot.fd</loader>" <<<"$xml" || fail "sb1's firmware: $(grep -A4 '<os' <<<"$xml")"
nvram="$(sed -n 's|.*<nvram[^>]*>\(.*\)</nvram>.*|\1|p' <<<"$xml")"
[ -n "$nvram" ] && grep -q "<smm state='on'" <<<"$xml" || fail "sb1 has no variable store of its own, or no SMM: $(grep -A6 '<os' <<<"$xml")"
in_host virsh vol-list janus | grep -q "janus-sb1-.*-nvram.fd" || fail "sb1's store isn't a volume of the pool: $(in_host virsh vol-list janus)"
# The store holds the Controller's variables: the release certificate
# and the test one, Secure Boot on - checked with the hack's checker
# against both (the machine's firmware wrote boot entries beside them).
docker cp "$NAME:$nvram" "$WORKDIR/nvram.fd"
(cd "$(dirname "$0")/.." && go run ./hack/ovmfvars -check "$WORKDIR/nvram.fd" internal/releasetrust/certs/*.pem "$CERT") || fail "sb1's store doesn't hold the Controller's variables"
for _ in $(seq 1 30); do
  grep -q "Secure boot enabled" <<<"$(console_text "$WORKDIR/console1.sse")" && break
  sleep 1
done
console_stop
grep -q "Secure boot enabled" <<<"$(console_text "$WORKDIR/console1.sse")" || fail "sb1's kernel didn't say Secure Boot is enabled: $(console_text "$WORKDIR/console1.sse" | tail -c 2000)"
echo "Part 1 OK: sb1 created with Secure Boot - OVMF's Secure Boot build unlocked, SMM, its own store in the pool holding the Controller's variables; its kernel and its node say Secure Boot is on"

# =========================================================================
# 2. Off, then on again.
# =========================================================================
patch_sb() { api -o "$WORKDIR/patch.out" -w '%{http_code}' -X PATCH "$API/api/machines/$1" -H 'Content-Type: application/json' -d "{\"secure_boot\": $2}"; }
code="$(patch_sb "$M1" false)"
[ "$code" = 202 ] || fail "turning Secure Boot off: $code $(cat "$WORKDIR/patch.out")"
[ "$(settle "$M1")" = ready ] || fail "sb1 after off: $(api "$API/api/machines/$M1")"
[ -z "$(api "$API/api/machines/$M1" | json "d.get('error','')")" ] || fail "turning it off failed: $(api "$API/api/machines/$M1")"
node_says "$M1" off
xml="$(in_host virsh dumpxml --inactive janus-sb1)"
grep -Eq "<loader readonly='yes' type='pflash' stateless='yes'( format='raw')?>/usr/share/OVMF/OVMF_CODE_4M.fd</loader>" <<<"$xml" || fail "sb1 off isn't on the stateless plain code: $(grep -A4 '<os' <<<"$xml")"
if grep -q '<nvram' <<<"$xml" || in_host virsh vol-list janus | grep -q nvram; then fail "sb1 off kept a variable store"; fi
code="$(patch_sb "$M1" true)"
[ "$code" = 202 ] || fail "turning Secure Boot on: $code $(cat "$WORKDIR/patch.out")"
[ "$(settle "$M1")" = ready ] || fail "sb1 after on: $(api "$API/api/machines/$M1")"
[ -z "$(api "$API/api/machines/$M1" | json "d.get('error','')")" ] || fail "turning it on failed: $(api "$API/api/machines/$M1")"
node_says "$M1" on
api "$API/api/machines/$M1" | json "'\n'.join(e['message'] for e in d['events'])" | grep -q "the node runs with Secure Boot on" || fail "sb1's history: $(api "$API/api/machines/$M1")"
echo "Part 2 OK: Secure Boot off - stateless plain firmware, the store gone - and on again, the node saying so each time"

# =========================================================================
# 3. An unsigned image: turned off again.
# =========================================================================
M2="$(create plain janus-kvm-unsigned.qcow2 "$USUM" false)"
[ "$(settle "$M2")" = ready ] || fail "plain didn't get ready: $(api "$API/api/machines/$M2")"
node_says "$M2" off
console_follow "$M2" "$WORKDIR/console2.sse"
started=$(date +%s)
code="$(patch_sb "$M2" true)"
[ "$code" = 202 ] || fail "turning Secure Boot on for the unsigned image: $code $(cat "$WORKDIR/patch.out") - a build that isn't a release passes with -secure-boot-certs"
[ "$(settle "$M2")" = ready ] || fail "plain after the failed change: $(api "$API/api/machines/$M2")"
api "$API/api/machines/$M2" >"$WORKDIR/m2.json"
grep -q "turned off again, the node is back" <<<"$(json "d.get('error','')" <"$WORKDIR/m2.json")" || fail "the change didn't fail saying Secure Boot was turned off again: $(cat "$WORKDIR/m2.json")"
# What the firmware said, read by the Controller itself while it waited:
# in the failure and in the machine's history, whoever read the console.
said='its firmware said: BdsDxe: failed to load Boot[0-9A-F]* .*: Access Denied (with Secure Boot on, an image that isn.t signed by a certificate its variables trust)'
grep -q -- "- $said - turned off again, the node is back" <<<"$(json "d.get('error','')" <"$WORKDIR/m2.json")" || fail "the failure doesn't say what the firmware said: $(json "d.get('error','')" <"$WORKDIR/m2.json") - the console since its stop: $(after_stop "$WORKDIR/console2.sse")"
grep -q -- "- $said; turning Secure Boot off again" <<<"$(json "'\n'.join(e['message'] for e in d['events'])" <"$WORKDIR/m2.json")" || fail "plain's history doesn't say what the firmware said: $(cat "$WORKDIR/m2.json")"
[ "$(json "d['spec'].get('secure_boot', False)" <"$WORKDIR/m2.json")" = False ] || fail "plain's setting stayed on: $(cat "$WORKDIR/m2.json")"
node_says "$M2" off
took=$(($(date +%s) - started))
[ "$took" -ge 300 ] || fail "turned off again after ${took} s, before the node had its 5 minutes"
# The followed console: the node back with Secure Boot off is the second
# restart it went through.
for _ in $(seq 1 30); do
  [ "$(grep -c '^event: closed' "$WORKDIR/console2.sse")" -ge 2 ] && grep -q "listening on :9505" <<<"$(console_text "$WORKDIR/console2.sse" | tail -c 20000)" && break
  sleep 1
done
console_stop
console_text "$WORKDIR/console2.sse" >"$WORKDIR/console2.txt"
grep -q "Access Denied" "$WORKDIR/console2.txt" || fail "plain's firmware didn't refuse its image on its followed console - since its stop: $(after_stop "$WORKDIR/console2.sse")"
streams="$(grep -c '^: console$' "$WORKDIR/console2.sse" || true)"
closed="$(grep -c '^event: closed' "$WORKDIR/console2.sse" || true)"
if [ "$streams" != 1 ] || [ "$closed" -lt 2 ]; then
  fail "plain's followed console: $streams stream(s), closed $closed time(s) - one stream through both restarts expected: $(after_stop "$WORKDIR/console2.sse")"
fi
if grep -q '^event: failure' "$WORKDIR/console2.sse"; then
  fail "plain's followed console ended: $(after_stop "$WORKDIR/console2.sse")"
fi
grep -q "listening on :9505" <<<"$(tail -c 20000 "$WORKDIR/console2.txt")" || fail "plain's followed console doesn't show the node back: $(tail -c 2000 "$WORKDIR/console2.txt")"
echo "Part 3 OK: the unsigned image refused by the firmware (Access Denied) - the failure and the history quote it -, Secure Boot turned off again after ${took} s, the node back; its console followed in one stream through both restarts ($closed closings)"

# =========================================================================
# 4. Destroyed: nothing but the base images.
# =========================================================================
for id in "$M1" "$M2"; do
  code="$(api -o /dev/null -w '%{http_code}' -X DELETE "$API/api/machines/$id")"
  [ "$code" = 202 ] || fail "destroy returned $code"
done
for id in "$M1" "$M2"; do
  for _ in $(seq 1 90); do
    [ "$(api -o /dev/null -w '%{http_code}' "$API/api/machines/$id")" = 404 ] && break
    sleep 1
  done
  [ "$(api -o /dev/null -w '%{http_code}' "$API/api/machines/$id")" = 404 ] || fail "machine $id was never destroyed"
done
vols="$(in_host virsh vol-list janus | awk 'NR>2 && $1 {print $1}' | sort | tr '\n' ' ')"
want="$(printf '%s\n' "janus-base-sha256-${SUM:0:16}.qcow2" "janus-base-sha256-${USUM:0:16}.qcow2" | sort | tr '\n' ' ')"
[ "$vols" = "$want" ] || fail "volumes left in the pool: $vols"
if in_host sh -c 'ls /var/lib/libvirt/qemu/nvram/ 2>/dev/null' | grep -q .; then fail "a variable store is left: $(in_host ls /var/lib/libvirt/qemu/nvram/)"; fi
echo "Part 4 OK: both destroyed - their volumes and variable stores gone, the base images kept"
echo "controller-secureboot test PASSED"
