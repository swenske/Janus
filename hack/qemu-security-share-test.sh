#!/usr/bin/env bash
# The security extension's blocks shared across a fleet
# (docs/guide/security-extension.md "Across a fleet"), on two real
# enforcing nodes built with the extension and a native dashboardd.
#
# The nodes get the Controller's fleet and a blocking policy each. With
# the sharing on, an address blocked on lb-1 is refused by lb-2 within
# seconds - recorded there as the fleet's, by lb-1, with its cause and its
# note - and nothing comes back to lb-1: a received block is never passed
# on. Unblocked on lb-1, it lapses on lb-2 by itself within the time it
# was lent for; nobody tells lb-2 to unblock. With the sharing off, a
# block stays where it was made. No AVC denial.
#
# Usage: hack/qemu-security-share-test.sh <disk.img> <dashboardd-bin> <janusctl-bin>
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"
export PATH="$PATH:/usr/sbin:/sbin"

SRC_DISK="${1:?usage: $0 <disk.img> <dashboardd-bin> <janusctl-bin>}"
DASHBOARDD="${2:?usage: $0 <disk.img> <dashboardd-bin> <janusctl-bin>}"
CTL_BIN="${3:?usage: $0 <disk.img> <dashboardd-bin> <janusctl-bin>}"
TIMEOUT="${QEMU_SECSHARE_TIMEOUT:-150}"
BASE="${QEMU_SECSHARE_BASE_PORT:-$((19110 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"
NODES="1 2"
P_DASH=$BASE
P_REG=$((BASE + 1))
API="https://127.0.0.1:$P_DASH"

WORKDIR="$(mktemp -d)"
declare -A PID
cleanup() {
  for n in "${!PID[@]}"; do kill "${PID[$n]}" 2>/dev/null || true; done
  for n in "${!PID[@]}"; do wait "${PID[$n]}" 2>/dev/null || true; done
  if [ "${QEMU_SECSHARE_KEEP:-}" = 1 ]; then echo "kept $WORKDIR" >&2; else rm -rf "$WORKDIR"; fi
}
trap cleanup EXIT

fail() {
  echo "Security sharing test FAILED: $*" >&2
  for i in $NODES; do
    [ -f "$WORKDIR/$i.log" ] && { echo "--- console $i ---" >&2; tail -40 "$WORKDIR/$i.log" >&2; }
  done
  [ -f "$WORKDIR/dash.log" ] && { echo "--- dashboardd ---" >&2; tail -40 "$WORKDIR/dash.log" >&2; }
  exit 1
}

# wait_for SECONDS WHAT COMMAND...: polls COMMAND every second.
wait_for() {
  local timeout=$1 what=$2
  shift 2
  local deadline=$((SECONDS + timeout))
  until "$@"; do
    [ "$SECONDS" -lt "$deadline" ] || fail "$what - not within ${timeout}s"
    sleep 1
  done
}
has() { # has DESCRIPTION PATTERN TEXT
  grep -Eq -- "$2" <<<"$3" || fail "$1 (no match for $2 in: $3)"
}

for i in $NODES; do
  cp --sparse=always "$SRC_DISK" "$WORKDIR/$i.img"
  cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/$i.vars"
  qemu-system-x86_64 -accel kvm -accel tcg \
    -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
    -drive if=pflash,format=raw,file="$WORKDIR/$i.vars" \
    -drive file="$WORKDIR/$i.img",format=raw,if=virtio \
    -nographic -display none -monitor none -m 512M \
    -netdev "user,id=net0,hostfwd=tcp::$((BASE + 10 * i))-:8080,hostfwd=tcp::$((BASE + 10 * i + 1))-:9505" \
    -device "virtio-net-pci,netdev=net0,mac=52:54:00:ac:00:0$i" \
    -serial file:"$WORKDIR/$i.log" </dev/null &
  PID[$i]=$!
done
listening() { grep -aq "listening on .* (mTLS required)" "$1" 2>/dev/null; }
for i in $NODES; do wait_for "$TIMEOUT" "node $i's janusd" listening "$WORKDIR/$i.log"; done
sleep 2
for n in $NODES; do state_creds "$WORKDIR/$n.img" "$WORKDIR/$n" || fail "node $n's pki/ from STATE"; done
ctl() { # ctl INDEX args... - the node's own admin, straight to it
  local i=$1
  shift
  "$CTL_BIN" -endpoint "127.0.0.1:$((BASE + 10 * i + 1))" -ca "$WORKDIR/$i-ca.crt" -cert "$WORKDIR/$i-admin.crt" -key "$WORKDIR/$i-admin.key" "$@"
}

# The Controller, its fleet, the nodes.
"$DASHBOARDD" -addr "127.0.0.1:$P_DASH" -register-addr "127.0.0.1:$P_REG" -data-dir "$WORKDIR/data" -image-factory "" > "$WORKDIR/dash.log" 2>&1 &
PID[dash]=$!
for _ in $(seq 30); do curl -sk -o /dev/null "$API/api/auth/status" && break; sleep 1; done
JAR="$WORKDIR/jar"
api() { # api METHOD PATH [JSON] - the body; fails on an HTTP error
  local out code
  out="$(curl -sk -b "$JAR" -c "$JAR" -X "$1" -H 'Content-Type: application/json' ${3:+--data-binary "$3"} -w '\n%{http_code}' "$API$2")"
  code="${out##*$'\n'}"
  out="${out%$'\n'*}"
  [ "${code:0:1}" = 2 ] || { echo "$1 $2: $code $out" >&2; return 1; }
  printf '%s' "$out"
}
jq_() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
api POST /api/auth/setup '{"password":"sharing-test-admin-pw","mfa_required":"nobody"}' >/dev/null || fail "setup"
declare -A ID
for i in $NODES; do
  body="$(python3 - "$WORKDIR" "$i" "$((BASE + 10 * i + 1))" <<'PY'
import json, sys
w, i, port = sys.argv[1:]
r = lambda n: open(f"{w}/{i}-{n}").read()
print(json.dumps({"name": f"lb-{i}", "address": f"127.0.0.1:{port}", "ca_cert_pem": r("ca.crt"), "bootstrap_cert_pem": r("admin.crt"), "bootstrap_key_pem": r("admin.key")}))
PY
)"
  ID[$i]="$(api POST /api/nodes "$body" | jq_ 'd["id"]')" || fail "add lb-$i"
done
fleet="$(api POST /api/fleet/setup)" || fail "fleet setup"
kit="$(api GET /api/fleet/recovery-kit)" || fail "recovery kit"
pass="$(jq_ 'd["passphrase"]' <<<"$fleet")"
api POST /api/fleet/confirm "$(python3 -c 'import json,sys; print(json.dumps({"kit": sys.argv[1], "passphrase": sys.argv[2]}))' "$kit" "$pass")" >/dev/null || fail "fleet confirm"
trusted() {
  [ "$(api GET /api/fleet | python3 -c "import json,sys; d=json.load(sys.stdin); print(sum(1 for i in sys.argv[1:] if d.get('nodes',{}).get(i,{}).get('state')=='trusted'))" "${ID[@]}")" = 2 ]
}
wait_for 120 "the nodes to trust the fleet" trusted
echo "  ok: two nodes with the security extension, in the Controller's fleet"

echo '{"mode": "block"}' > "$WORKDIR/block.json"
for i in $NODES; do
  out="$(ctl "$i" security policy apply "$WORKDIR/block.json" 2>&1)" || fail "policy on lb-$i: $out"
  has "lb-$i's policy confirmed" "confirmed over a new connection" "$out"
done

# Off: a block stays where it was made.
view="$(api GET /api/security-sharing)" || fail "GET /api/security-sharing"
[ "$(jq_ 'd["settings"]["enabled"]' <<<"$view")" = False ] || fail "the sharing is on before anyone turned it on: $view"
ctl 2 security block -for 1h 198.51.100.200 >/dev/null || fail "block on lb-2"
sleep 20
has "lb-1 with the sharing off" "no decision" "$(ctl 1 security decisions)"
ctl 2 security unblock 198.51.100.200 >/dev/null
echo "  ok: with the sharing off, a block stays on the node that made it"

# On, a block lent for a minute at a time.
if out="$(api PUT /api/security-sharing '{"enabled": true, "lend": "10s"}' 2>&1)"; then fail "a lend of ten seconds was accepted"; fi
api PUT /api/security-sharing '{"enabled": true, "lend": "1m"}' >/dev/null || fail "turning the sharing on"
seen() { [ "$(api GET /api/security-sharing | jq_ 'sum(1 for n in d["nodes"] if n.get("extension"))')" = 2 ]; }
wait_for 40 "the Controller to see both nodes' extension" seen
ctl 1 security block -for 1h -note "scanning the shop" 198.51.100.7 >/dev/null || fail "block on lb-1"
received() { ctl 2 security decisions | grep -Eq "^198\.51\.100\.7 +block +manual +lb-1 "; }
wait_for 40 "lb-2 to refuse what lb-1 blocked" received
out="$(ctl 2 security decisions)"
has "the note that says where it comes from" "blocked by lb-1: scanning the shop" "$out"
out="$(ctl 2 security explain 198.51.100.7)"
has "lb-2's verdict" "Verdict: +block" "$out"
has "lb-2's reason" "a decision blocks 198.51.100.7 \(manual, by lb-1\)" "$out"
grep -aq "security: 198.51.100.7 blocked by lb-1 (manual) is now refused by 1 other node(s): \[lb-2\]" "$WORKDIR/dash.log" || fail "the Controller's log doesn't say what it shared"
# Nothing comes back: lb-1 holds its own decision, and that one only.
sleep 20
out="$(ctl 1 security decisions)"
[ "$(grep -Ec '^198\.51\.100\.7 ' <<<"$out")" = 1 ] || fail "lb-1's decisions: $out"
if grep -Eq "^198\.51\.100\.7 +block +manual +lb-[12] " <<<"$out"; then fail "lb-1's own block came back to it as the fleet's: $out"; fi
view="$(api GET /api/security-sharing)"
[ "$(python3 -c 'import json,sys; d=json.load(sys.stdin); n={x["name"]: x for x in d["nodes"]}; print(n["lb-1"]["gives"], n["lb-2"]["receives"], n["lb-1"]["receives"])' <<<"$view")" = "1 1 0" ] || fail "the sharing's status: $view"
echo "  ok: an address blocked on lb-1 is refused by lb-2, as the fleet's, with its cause and its note - and nothing comes back"

# It is renewed while lb-1 holds it: still there after more than a lend.
sleep 75
received || fail "the shared block lapsed on lb-2 while lb-1 still holds it"
# Unblocked on lb-1: it lapses on lb-2 by itself.
ctl 1 security unblock 198.51.100.7 >/dev/null || fail "unblock on lb-1"
lapsed() { ! ctl 2 security decisions | grep -q "^198\.51\.100\.7 "; }
wait_for 100 "the shared block to lapse on lb-2 once lb-1 unblocked" lapsed
echo "  ok: renewed while its origin holds it; unblocked there, it lapses on the other by itself"

for i in $NODES; do
  if grep -aq "avc:.*denied" "$WORKDIR/$i.log"; then
    grep -a "avc:.*denied" "$WORKDIR/$i.log" | sort | uniq -c >&2
    fail "AVC denials on node $i"
  fi
done
echo "Security sharing test OK: off by default; on, a block made on one node is refused by the other as the fleet's, never passed on again, renewed while its origin holds it and lapsed by itself once unblocked there; zero AVC denials"
