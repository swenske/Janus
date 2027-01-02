#!/usr/bin/env bash
# The security policy as a cluster's domain (docs/guide/clusters.md "The
# security policy"), on real enforcing nodes built with the security
# extension and nftables, in a cluster without a Controller (janusctl
# cluster, from a fleet context).
#
# Three nodes boot, each with a user-mode NIC this machine reaches
# (hostfwd) and a shared multicast LAN where they reach each other.
# alice's machine makes a fleet, adopts them and makes cluster edge of
# lb-1 and lb-2. A version whose security.json holds a credential is
# refused; with the credential masked, the apply stops before any member
# is touched - the cluster has no credential for that list - and says
# which. The credential given to the cluster, the version applies: both
# members run the policy, read it back masked, and fetch the list with
# the credential - its host refuses anyone without it. The lock holds: a
# policy applied on a member is refused, a check and the node's own
# decisions are not. A member released by hand drifts - check says so and
# exits 1 - and the next apply puts it back. The credential replaced
# reaches the members at once, with no new version. lb-3 joins and gets
# the policy with the credential. The credential taken away, the cluster
# says what its version still asks for. No AVC denial.
#
# Where the image has the waf extension too (make's does), the WAF policy
# is a domain the same way (docs/guide/clusters.md "The WAF policy"): a
# broken waf.json never makes a version; applied, the members refuse an
# injection on the path it names and lock the policy; a member released
# by hand drifts and the next apply puts it back; lb-3 gets it on joining.
#
# Usage: hack/qemu-security-cluster-test.sh <disk.img> <janusctl-bin>
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"
export PATH="$PATH:/usr/sbin:/sbin"

SRC_DISK="${1:?usage: $0 <disk.img> <janusctl-bin>}"
CTL_BIN="$(realpath "${2:?usage: $0 <disk.img> <janusctl-bin>}")"
TIMEOUT="${QEMU_SECCLUSTER_TIMEOUT:-150}"
BASE="${QEMU_SECCLUSTER_BASE_PORT:-$((19150 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
MCAST="${QEMU_SECCLUSTER_MCAST:-230.0.0.$((RANDOM % 200 + 20)):$((20000 + RANDOM % 20000))}"
OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"
P_LIST=$((BASE + 1))
HOST=10.0.2.2 # this machine, as each node reaches it
NODES="1 2 3"

WORKDIR="$(mktemp -d)"
declare -A PID
LIST_PID=""
cleanup() {
  for n in "${!PID[@]}"; do kill "${PID[$n]}" 2>/dev/null || true; done
  if [ -n "$LIST_PID" ]; then
    kill "$LIST_PID" 2>/dev/null || true
    wait "$LIST_PID" 2>/dev/null || true
  fi
  if [ "${QEMU_SECCLUSTER_KEEP:-}" = 1 ]; then echo "kept $WORKDIR" >&2; else rm -rf "$WORKDIR"; fi
}
trap cleanup EXIT

fail() {
  echo "Security cluster test FAILED: $*" >&2
  for i in $NODES; do
    [ -f "$WORKDIR/$i.log" ] && { echo "--- console $i ---" >&2; tail -60 "$WORKDIR/$i.log" >&2; }
  done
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

check() { # check DESCRIPTION PATTERN TEXT
  grep -Eq -- "$2" <<<"$3" || fail "$1 (no match for $2 in: $3)"
}

# The list's host: this machine. It gives the list only to who sends the
# key that is in $WORKDIR/key now, and logs the key each request came
# with.
mkdir "$WORKDIR/lists"
printf '198.51.100.0/24\n203.0.113.0/25\n2001:db8:66::/48\n' > "$WORKDIR/lists/ours.txt"
printf 's3cret-key' > "$WORKDIR/key"
python3 - "$P_LIST" "$WORKDIR/lists" "$WORKDIR/key" > "$WORKDIR/lists.log" 2>&1 <<'PY' &
import http.server, os, sys
port, root, keyfile = int(sys.argv[1]), sys.argv[2], sys.argv[3]
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        sent = self.headers.get("X-List-Key", "")
        path = os.path.join(root, os.path.basename(self.path.split("?")[0]))
        country = os.path.basename(path).startswith("country-")
        ok = country or sent == open(keyfile).read()
        if not country: print("%s %s" % ("served" if ok else "refused", "with a key" if sent else "without a key"), flush=True)
        if not ok:
            self.send_error(403, "no key")
            return
        if not os.path.isfile(path):
            self.send_error(404)
            return
        data = open(path, "rb").read()
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def log_message(self, fmt, *args):
        pass
http.server.ThreadingHTTPServer(("127.0.0.1", port), H).serve_forever()
PY
LIST_PID=$!

node() { # node INDEX: http on BASE+10*i, API on +1
  local i=$1
  cp --sparse=always "$SRC_DISK" "$WORKDIR/$i.img"
  cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/$i.vars"
  qemu-system-x86_64 -accel kvm -accel tcg \
    -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
    -drive if=pflash,format=raw,file="$WORKDIR/$i.vars" \
    -drive file="$WORKDIR/$i.img",format=raw,if=virtio \
    -nographic -display none -monitor none -m 768M \
    -netdev "user,id=net0,hostfwd=tcp::$((BASE + 10 * i))-:8080,hostfwd=tcp::$((BASE + 10 * i + 1))-:9505" \
    -device "virtio-net-pci,netdev=net0,mac=52:54:00:aa:04:0$i" \
    -netdev "socket,id=lan,mcast=$MCAST,localaddr=127.0.0.1" \
    -device "virtio-net-pci,netdev=lan,mac=52:54:00:bb:04:0$i" \
    -serial file:"$WORKDIR/$i.log" </dev/null &
  PID[$i]=$!
}
for i in $NODES; do node "$i"; done
for i in $NODES; do
  deadline=$((SECONDS + TIMEOUT))
  until grep -aq "listening on .* (mTLS required)" "$WORKDIR/$i.log" 2>/dev/null; do
    [ "$SECONDS" -lt "$deadline" ] || fail "node $i's janusd never listened"
    sleep 1
  done
done
sleep 2
for n in $NODES; do state_creds "$WORKDIR/$n.img" "$WORKDIR/$n" || fail "node $n's pki/ from STATE"; done
own() { # own INDEX args... - the node's own first-boot admin
  local i=$1
  shift
  "$CTL_BIN" -endpoint "127.0.0.1:$((BASE + 10 * i + 1))" -ca "$WORKDIR/$i-ca.crt" -cert "$WORKDIR/$i-admin.crt" -key "$WORKDIR/$i-admin.key" "$@"
}
for i in $NODES; do
  cat > "$WORKDIR/$i-net.json" <<EOF
{"hostname": "lb-$i", "interfaces": [
  {"name": "eth0", "mac": "52:54:00:aa:04:0$i", "mode": "ADDRESSING_MODE_DHCP"},
  {"name": "eth1", "mac": "52:54:00:bb:04:0$i", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.168.84.$i/24"]}
]}
EOF
  out="$(own "$i" network apply "$WORKDIR/$i-net.json" 2>&1)" || fail "network apply on $i: $out"
  check "node $i has the extension" "security +running" "$(own "$i" system services)"
done
echo "  ok: three nodes up with the security extension, on the LAN as lb-1..3"

# alice's machine: a fleet, the nodes adopted on their first-boot
# credentials; cluster edge of lb-1 and lb-2.
alice() { JANUSCONFIG="$WORKDIR/alice/janusctl.json" "$CTL_BIN" "$@"; }
mkdir -p "$WORKDIR/alice"
alice -context lab fleet init -name lab -issuer alice-laptop -user alice -yes "$WORKDIR/kit.age" >"$WORKDIR/passphrase" 2>/dev/null || fail "fleet init"
for i in $NODES; do
  out="$(alice fleet adopt "lb-$i" -endpoint "127.0.0.1:$((BASE + 10 * i + 1))" -ca "$WORKDIR/$i-ca.crt" -cert "$WORKDIR/$i-admin.crt" -key "$WORKDIR/$i-admin.key" 2>&1)" || fail "adopting lb-$i: $out"
done
cat > "$WORKDIR/v1.cfg" <<'EOF'
global
    chroot /var/empty
    uid 1000
    gid 1000
    stats socket /run/janus/haproxy-admin.sock mode 660 level admin

defaults
    mode http
    timeout connect 2s
    timeout client 10s
    timeout server 10s

frontend fe
    bind :8080
    http-request return status 200 content-type text/plain lf-string "%[var(proc.janus_member)]\n"
EOF
out="$(alice -n lb-1 haproxy apply-config "$WORKDIR/v1.cfg" 2>&1)" || fail "apply-config on lb-1: $out"
DIR="$WORKDIR/edge"
out="$(alice cluster create edge -source lb-1 -address lb-1=192.168.84.1 -address lb-2=192.168.84.2 -dir "$DIR" lb-1 lb-2 2>&1)" || fail "cluster create: $out"
check "lb-2 joined" "lb-2 joined" "$out"
peers_up() { [ "$(alice -n "lb-$1" cluster status 2>/dev/null | grep -cE '^lb-[0-9]+ +192\.168\.84\.[0-9]+:10057 +up ')" = "$2" ]; }
for i in 1 2; do wait_for 60 "lb-$i's peer up" peers_up "$i" 1; done
echo "  ok: alice's fleet, cluster edge of lb-1 and lb-2"

# A version never holds a credential.
policy() { # policy CREDENTIAL MODE
  cat <<EOF
{"mode": "$2", "allow": ["192.0.2.0/24"], "lists": [
  {"name": "ours", "url": "http://$HOST:$P_LIST/ours.txt", "cause": "abuse", "refresh": "5m", "allow_private": true,
   "header": {"name": "X-List-Key", "value": "$1"}}]}
EOF
}
policy s3cret-key block > "$DIR/security.json"
if out="$(alice cluster apply edge "$DIR" -manage haproxy,files,security -m "one policy" 2>&1)"; then fail "a version with a credential was made: $out"; fi
check "the credential refused in a version" "security.json holds a credential \(list ours's X-List-Key header\)" "$out"
if grep -rq "s3cret-key" "$WORKDIR/alice/lab/clusters"; then fail "the credential reached the context's cluster store through a refused version"; fi
# Masked, the cluster must have it: nothing is applied until it does.
policy '********' block > "$DIR/security.json"
if out="$(alice cluster apply edge "$DIR" -manage haproxy,files,security -m "one policy" 2>&1)"; then fail "applied without the list's credential: $out"; fi
check "the missing credential named" "the cluster has no credential for list ours" "$out"
for i in 1 2; do check "lb-$i untouched" "Mode: +off" "$(alice -n "lb-$i" security status)"; done
check "what the cluster still needs" "Missing: +ours" "$(alice cluster security-secret edge)"
echo "  ok: a credential in a version is refused; masked, the apply stops before any member until the cluster has it"

# The credential given: the version applies, both members fetch the list
# with it and give the policy back masked.
alice cluster security-secret edge ours "$WORKDIR/key" >/dev/null || fail "giving the credential"
check "the cluster holds it" "Credentials: +ours" "$(alice cluster security-secret edge)"
if alice cluster security-secret edge | grep -q "Missing"; then fail "still missing once given"; fi
secrets="$(find "$WORKDIR/alice/lab/clusters" -name security.secrets)"
[ -n "$secrets" ] && [ "$(stat -c %a "$secrets")" = 600 ] || fail "the credentials' file isn't 0600: $secrets $(stat -c %a "$secrets" 2>/dev/null)"
if grep -rq "s3cret-key" "$WORKDIR/alice/lab/clusters"/*/versions "$WORKDIR/alice/lab/clusters"/*/journal.jsonl; then fail "the credential is in a version or in the journal"; fi
out="$(alice cluster apply edge "$DIR" -m "one policy" 2>&1)" || fail "apply the policy: $out"
check "the policy's version everywhere" "version [0-9]+ on every member" "$out"
list_loaded() { alice -n "lb-$1" security lists 2>/dev/null | awk -v want="$2" '$1 == "ours" && $3 == want {found = 1} END {exit !found}'; }
for i in 1 2; do
  check "lb-$i runs the policy" "Mode: +block" "$(alice -n "lb-$i" security status)"
  got="$(alice -n "lb-$i" security policy get)"
  check "lb-$i reads its credential back masked" '"value": "\*{8}"' "$got"
  if grep -q "s3cret-key" <<<"$got"; then fail "lb-$i gives the credential back"; fi
  check "lb-$i locks the policy" "security" "$(alice -n "lb-$i" cluster get | grep -i "manage")"
  wait_for 40 "lb-$i's list fetched with the credential" list_loaded "$i" 3
done
grep -q "^served with a key" "$WORKDIR/lists.log" || fail "the list's host served nobody with the key: $(cat "$WORKDIR/lists.log")"
if grep -q "^served without a key" "$WORKDIR/lists.log"; then fail "the list's host served someone without the key"; fi
echo "  ok: the credential given to the cluster, the version applied - both members run the policy, fetch the list with the credential and give it back masked"

# The lock: the policy is the cluster's, what a node blocks is its own.
policy '********' observe > "$WORKDIR/other.json"
out="$(alice -n lb-2 security policy apply "$WORKDIR/other.json" 2>&1 || true)"
check "alice's direct apply refused" "the security policy is managed by cluster edge" "$out"
out="$(own 2 security policy apply "$WORKDIR/other.json" 2>&1 || true)"
check "the node's own admin refused" "the security policy is managed by cluster edge" "$out"
alice -n lb-2 security policy check "$WORKDIR/other.json" >/dev/null || fail "a check refused on a member"
alice -n lb-2 security block -for 1h -note "lb-2's own" 198.18.0.9 >/dev/null || fail "a block refused on a member"
check "lb-2's own decision" "^198.18.0.9 +block " "$(alice -n lb-2 security decisions)"
if alice -n lb-1 security decisions | grep -q "^198.18.0.9 "; then fail "a member's decision reached another through the cluster"; fi
echo "  ok: a policy applied on a member is refused - for the node's own admin too -, a check and the node's own blocks are not"

# Released by hand, a member drifts; the next apply puts it back.
alice -n lb-2 cluster release security >/dev/null || fail "release on lb-2"
policy s3cret-key observe > "$WORKDIR/hand.json"
out="$(alice -n lb-2 security policy apply "$WORKDIR/hand.json" 2>&1)" || fail "a policy on lb-2 once released: $out"
if out="$(alice cluster check edge 2>&1)"; then fail "check passed over a drifted member: $out"; fi
check "lb-2 drifted" "lb-2 .*drifted: security" "$out"
check "lb-2 left as it is" "Mode: +observe" "$(alice -n lb-2 security status)"
out="$(alice cluster apply edge "$DIR" 2>&1)" || fail "the apply that takes lb-2 back: $out"
check "lb-2 back to the cluster's policy" "Mode: +block" "$(alice -n lb-2 security status)"
out="$(alice -n lb-2 security policy apply "$WORKDIR/other.json" 2>&1 || true)"
check "lb-2 locked again" "the security policy is managed by cluster edge" "$out"
clean() { alice cluster check edge >/dev/null 2>&1; }
wait_for 30 "check clean after the apply" clean
echo "  ok: a member released by hand drifts (check exits 1); the next apply puts the policy back, and the lock"

# Rules by country in the cluster's policy: the same on every member, each
# with the countries' addresses, and the lines of HAProxy's configuration
# in the same version.
printf '9.9.9.0/24\n' > "$WORKDIR/lists/country-aq-4.txt"
printf '2a00:aaaa::/32\n' > "$WORKDIR/lists/country-aq-6.txt"
python3 - "$DIR/security.json" "http://$HOST:$P_LIST/country-{country}-{family}.txt" <<'PY'
import json, sys
path, source = sys.argv[1:]
p = json.load(open(path))
p["countries"] = {"source": source, "rules": [
    {"name": "everywhere", "scope": "node", "refuse": ["aq"], "action": "block"},
    {"name": "site", "scope": "frontend", "refuse": ["aq"], "action": "block"}]}
json.dump(p, open(path, "w"))
PY
sed -i '/^    bind :8080/a\
    http-request set-var-fmt(txn.janus_country) "site:%[src,map_ip(/etc/haproxy/janus-security/countries.map,--)]"\
    http-request set-var(txn.janus_country) var(txn.janus_country),map_beg(/etc/haproxy/janus-security/country-rules.map,pass)\
    http-request set-var(proc.janus_country_site) var(proc.janus_country_site,0),add(1) if { var(txn.janus_country) -m str observe refuse }\
    http-request deny deny_status 403 if { var(txn.janus_country) -m str refuse }' "$DIR/haproxy.cfg"
grep -q "country-rules.map" "$DIR/haproxy.cfg" || fail "the frontend's lines weren't added to haproxy.cfg"
out="$(alice cluster apply edge "$DIR" -m "rules by country" 2>&1)" || fail "apply the rules by country: $out"
countries_on() { # countries_on INDEX - its rules, and the addresses of both families
  local out
  out="$(alice -n "lb-$1" security countries 2>/dev/null)" || return 1
  grep -Eq "^everywhere .*aq +block" <<<"$out" && grep -Eq "^site +.*fe .*aq +block" <<<"$out" &&
    [ "$(awk '$2 ~ /^country\.aq\.[46]$/ && $3 == 1' <<<"$out" | wc -l)" = 2 ]
}
for i in 1 2; do
  wait_for 40 "lb-$i to have the cluster's rules by country and their addresses" countries_on "$i"
  check "lb-$i explains a refused country" "country rule everywhere: in aq" "$(alice -n "lb-$i" security explain 9.9.9.9)"
done
wait_for 30 "check clean with rules by country" clean
echo "  ok: rules by country in the cluster's policy: on every member, each with the addresses, and no drift"

# The WAF policy as a domain too (docs/guide/clusters.md "The WAF
# policy"), where the image has the waf extension.
WAF=1
if alice -n lb-1 haproxy waf status 2>/dev/null | grep -Eq "State: +not_enabled"; then WAF=0; fi
# http NODE PATH [curl args...]: the status of one request to a node's
# frontend, by a name - the rule set scores a numeric Host.
http() { curl -s -m 5 -o /dev/null -w '%{http_code}' --resolve "shop.example.test:$((BASE + 10 * $1)):127.0.0.1" "${@:3}" "http://shop.example.test:$((BASE + 10 * $1))$2" || true; }
answers() { [ "$(http "$1" "$2" "${@:4}")" = "$3" ]; } # answers NODE PATH STATUS [curl args...]
SQLI="id=1 UNION SELECT username,password FROM users"
if [ "$WAF" = 1 ]; then
  # The frontend's lines are part of the cluster's haproxy.cfg.
  alice -n lb-1 haproxy waf lines > "$WORKDIR/waf.lines" || fail "the waf's lines"
  awk -v lines="$WORKDIR/waf.lines" '{print} /^    bind :8080$/ {while ((getline l < lines) > 0) print l}' "$DIR/haproxy.cfg" > "$WORKDIR/with-waf.cfg"
  grep -q "filter spoe" "$WORKDIR/with-waf.cfg" || fail "the waf's lines didn't go into the cluster's haproxy.cfg"
  cp "$WORKDIR/with-waf.cfg" "$DIR/haproxy.cfg"
  # A policy a node would refuse never makes a version.
  printf '{"mode": "blok"}\n' > "$DIR/waf.json"
  if out="$(alice cluster apply edge "$DIR" -manage haproxy,files,security,waf -m "the sign-in form" 2>&1)"; then fail "a version with a broken waf policy was made: $out"; fi
  check "the broken policy's complaint" 'waf.json: mode "blok"' "$out"
  printf '{"mode": "block", "inspect": {"paths": ["/login"]}}\n' > "$DIR/waf.json"
  out="$(alice cluster apply edge "$DIR" -manage haproxy,files,security,waf -m "the sign-in form, blocked" 2>&1)" || fail "apply the waf policy: $out"
  for i in 1 2; do
    check "lb-$i runs the waf policy" "Mode: +block" "$(alice -n "lb-$i" haproxy waf status)"
    wait_for 30 "lb-$i to refuse an injection" answers "$i" /login 403 -G --data-urlencode "$SQLI"
    answers "$i" /shop 200 -G --data-urlencode "$SQLI" || fail "lb-$i inspects a path the policy doesn't name"
    check "lb-$i tells the refused request" " {2}refused · score" "$(alice -n "lb-$i" haproxy waf matches)"
  done
  # The lock: the policy is the cluster's; a check, and what the engine
  # matched, stay each member's.
  printf '{"mode": "detect", "inspect": {"paths": ["/login"]}}\n' > "$WORKDIR/waf-other.json"
  out="$(alice -n lb-2 haproxy waf apply "$WORKDIR/waf-other.json" 2>&1 || true)"
  check "alice's direct waf apply refused" "the WAF policy is managed by cluster edge" "$out"
  out="$(own 2 haproxy waf apply "$WORKDIR/waf-other.json" 2>&1 || true)"
  check "the node's own admin's waf apply refused" "the WAF policy is managed by cluster edge" "$out"
  alice -n lb-2 haproxy waf check "$WORKDIR/waf-other.json" >/dev/null || fail "a waf check refused on a member"
  # Released by hand, a member drifts; the next apply puts it back.
  alice -n lb-2 cluster release waf >/dev/null || fail "release waf on lb-2"
  out="$(alice -n lb-2 haproxy waf apply "$WORKDIR/waf-other.json" 2>&1)" || fail "a waf policy on lb-2 once released: $out"
  if out="$(alice cluster check edge 2>&1)"; then fail "check passed over a member whose waf policy drifted: $out"; fi
  check "lb-2's waf policy drifted" "lb-2 .*drifted: waf" "$out"
  check "lb-2 left as it is" "Mode: +detect" "$(alice -n lb-2 haproxy waf status)"
  out="$(alice cluster apply edge "$DIR" 2>&1)" || fail "the apply that takes lb-2's waf policy back: $out"
  check "lb-2 back to the cluster's waf policy" "Mode: +block" "$(alice -n lb-2 haproxy waf status)"
  wait_for 30 "check clean after the apply" clean
  echo "  ok: the WAF policy as a domain - a broken one never makes a version; applied, both members refuse an injection on the path it names and lock it; a drift is reported and put back"
else
  echo "  skipped: the WAF policy as a domain - this image has no waf extension"
fi

# The list's host changes its key: the cluster's credential replaced
# reaches the members at once, with no new version.
printf 'n3w-key' > "$WORKDIR/key"
alice -n lb-1 security refresh ours >/dev/null 2>&1 || true
list_fails() { alice -n "lb-$1" security lists 2>/dev/null | awk '$1 == "ours"' | grep -q "403"; }
wait_for 40 "lb-1's fetch refused with the old key" list_fails 1
list_loaded 1 3 || fail "lb-1's list lost its prefixes when its fetch was refused: $(alice -n lb-1 security lists)"
: > "$WORKDIR/lists.log"
version_of() { alice cluster list | awk '$1 == "edge" {print $4}'; }
before="$(version_of)"
out="$(alice cluster security-secret edge ours "$WORKDIR/key" 2>&1)" || fail "replacing the credential: $out"
list_ok() { alice -n "lb-$1" security lists 2>/dev/null | awk '$1 == "ours" && $NF == "ok" {found = 1} END {exit !found}'; }
for i in 1 2; do
  wait_for 60 "lb-$i's list fetched with the new credential" list_ok "$i"
  list_loaded "$i" 3 || fail "lb-$i's list isn't whole with the new credential: $(alice -n "lb-$i" security lists)"
done
[ "$(grep -c "^served with a key" "$WORKDIR/lists.log")" -ge 2 ] || fail "the members didn't fetch with the new key: $(cat "$WORKDIR/lists.log")"
[ -n "$before" ] && [ "$(version_of)" = "$before" ] || fail "replacing a credential made a version: $before, then $(version_of)"
if grep -rq "n3w-key\|s3cret-key" "$WORKDIR/alice/lab/clusters"/*/journal.jsonl; then fail "the journal holds a credential"; fi
echo "  ok: the credential replaced reached both members at once, with no new version; the journal names the list, never the value"

# A member that joins gets the policy, the credential with it.
out="$(alice cluster add edge lb-3 -address 192.168.84.3 2>&1)" || fail "add lb-3: $out"
check "lb-3 runs the policy" "Mode: +block" "$(alice -n lb-3 security status)"
wait_for 60 "lb-3's list fetched with the credential" list_ok 3
check "lb-3 locks the policy" "the security policy is managed by cluster edge" "$(alice -n lb-3 security policy apply "$WORKDIR/other.json" 2>&1 || true)"
also=""
if [ "$WAF" = 1 ]; then
  also=" - and the WAF policy"
  check "lb-3 runs the waf policy" "Mode: +block" "$(alice -n lb-3 haproxy waf status)"
  wait_for 30 "lb-3 to refuse an injection" answers 3 /login 403 -G --data-urlencode "$SQLI"
  check "lb-3 locks the waf policy" "the WAF policy is managed by cluster edge" "$(alice -n lb-3 haproxy waf apply "$WORKDIR/waf-other.json" 2>&1 || true)"
fi
echo "  ok: lb-3 joined and got the policy, its credential with it$also"

# Taken away: the cluster says what its version still asks for, and
# applies nothing new.
alice cluster security-secret edge ours -remove >/dev/null || fail "taking the credential away"
check "what the cluster needs again" "Missing: +ours" "$(alice cluster security-secret edge)"
sed -i 's/timeout client 10s/timeout client 12s/' "$DIR/haproxy.cfg"
if out="$(alice cluster apply edge "$DIR" -m "a timeout" 2>&1)"; then fail "applied without the credential: $out"; fi
check "the apply stops on the credential" "the cluster has no credential for list ours" "$out"
check "no member touched" "timeout client 10s" "$(alice -n lb-1 haproxy get-config)"
echo "  ok: the credential taken away, the cluster says what its version asks for and applies nothing"

for i in $NODES; do
  if grep -aq "avc:.*denied" "$WORKDIR/$i.log"; then
    grep -a "avc:.*denied" "$WORKDIR/$i.log" | sort | uniq -c >&2
    fail "AVC denials on node $i"
  fi
done
echo "Security cluster test OK: a credential refused in a version and asked of the cluster; the policy applied on every member with it, read back masked, locked there; a drift reported and put back; a credential replaced without a new version; a member joining with the policy and its credential; zero AVC denials"
