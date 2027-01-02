#!/usr/bin/env bash
# The security extension's rules by country (docs/guide/security-extension.md
# "By country") on a real enforcing node.
#
# QEMU's user network gets a public range here, so that this machine is a
# client some "country" has: rules never judge a private address. This
# machine also serves the countries' files, and changes them: a rule of
# the whole node that observes, then refuses in the kernel with the API
# left open; the docs' example, a service kept for some countries over
# HTTP by host name and over TCP, whose addresses change without a reload
# of HAProxy; countries kept across a reboot with their source gone; a
# rule that lets only some countries in and knows none of their addresses
# yet, which refuses nobody; a country given by janusctl. No AVC denial.
#
# Usage: hack/qemu-security-countries-test.sh <disk.img> <janusctl-bin>
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"
export PATH="$PATH:/usr/sbin:/sbin"

SRC_DISK="${1:?usage: $0 <disk.img> <janusctl-bin>}"
CTL_BIN="${2:?usage: $0 <disk.img> <janusctl-bin>}"
EXAMPLES="$(dirname "$0")/../examples/security"
TIMEOUT="${QEMU_SECCOUNTRIES_TIMEOUT:-150}"
BASE="${QEMU_SECCOUNTRIES_BASE_PORT:-$((19230 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"
P_HTTP=$BASE
P_GRPC=$((BASE + 1))
P_LIST=$((BASE + 2))
P_TCP=$((BASE + 3))
P_METRICS=$((BASE + 4))
CLIENT=45.0.5.2 # this machine, as the node sees it; nothing leaves QEMU

WORKDIR="$(mktemp -d)"
declare -A PID
cleanup() {
  for n in "${!PID[@]}"; do kill "${PID[$n]}" 2>/dev/null || true; done
  for n in "${!PID[@]}"; do wait "${PID[$n]}" 2>/dev/null || true; done
  if [ "${QEMU_SECCOUNTRIES_KEEP:-}" = 1 ]; then echo "kept $WORKDIR" >&2; else rm -rf "$WORKDIR"; fi
}
trap cleanup EXIT
LOG="$WORKDIR/boot.log"
fail() {
  echo "Security countries test FAILED: $*" >&2
  ctl security countries >&2 2>/dev/null || true
  for f in "$LOG" "$WORKDIR/lists.log"; do
    [ -f "$f" ] && { echo "--- $(basename "$f") ---" >&2; tail -40 "$f" >&2; }
  done
  exit 1
}
wait_for() { # wait_for SECONDS WHAT COMMAND...: polls COMMAND every half second
  local timeout=$1 what=$2
  shift 2
  local deadline=$((SECONDS + timeout))
  until "$@"; do
    [ "$SECONDS" -lt "$deadline" ] || fail "$what - not within ${timeout}s"
    sleep 0.5
  done
}
has() { # has DESCRIPTION PATTERN TEXT
  grep -Eq -- "$2" <<<"$3" || fail "$1 (no match for $2 in: $3)"
}

# The countries' files: aq has this machine at first. be has none.
mkdir "$WORKDIR/lists"
country() { # country CODE PREFIX4 PREFIX6
  printf '# Country: %s\n%s\n' "$1" "$2" > "$WORKDIR/lists/$1-4.txt"
  printf '# Country: %s\n%s\n' "$1" "$3" > "$WORKDIR/lists/$1-6.txt"
}
HERE=45.0.5.0/24
AWAY=9.9.9.0/24
country aq "$HERE" 2a00:aaaa::/32
country fr "$AWAY" 2a00:ffff::/32
lists() {
  python3 -m http.server --bind 127.0.0.1 --directory "$WORKDIR/lists" "$P_LIST" > "$WORKDIR/lists.log" 2>&1 &
  PID[lists]=$!
}
lists

cp --sparse=always "$SRC_DISK" "$WORKDIR/disk.img"
cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/vars.fd"
qemu-system-x86_64 -accel kvm -accel tcg \
  -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
  -drive if=pflash,format=raw,file="$WORKDIR/vars.fd" \
  -drive file="$WORKDIR/disk.img",format=raw,if=virtio \
  -nographic -display none -monitor none -m 512M \
  -netdev "user,id=net0,net=45.0.5.0/24,host=$CLIENT,dhcpstart=45.0.5.15,hostfwd=tcp::$P_HTTP-:8080,hostfwd=tcp::$P_GRPC-:9505,hostfwd=tcp::$P_TCP-:6690,hostfwd=tcp::$P_METRICS-:10056" \
  -device virtio-net-pci,netdev=net0 \
  -serial file:"$LOG" </dev/null &
PID[qemu]=$!
boots() {
  [ -f "$LOG" ] && [ "$(grep -ac "listening on .* (mTLS required)" "$LOG" || true)" -ge "$1" ]
}
wait_for "$TIMEOUT" "janusd to listen" boots 1
sleep 2
state_creds "$WORKDIR/disk.img" "$WORKDIR/n" || fail "the node's pki/ from STATE"
ctl() { "$CTL_BIN" -endpoint "127.0.0.1:$P_GRPC" -ca "$WORKDIR/n-ca.crt" -cert "$WORKDIR/n-admin.crt" -key "$WORKDIR/n-admin.key" "$@"; }
http() { # http PORT HOST
  curl -s -m 2 -o /dev/null -w '%{http_code}' -H "Host: $2" "http://127.0.0.1:$1/" || true
}
web() { [ "$(http "$P_HTTP" www.example.net)" = "$1" ]; }
files() { [ "$(http "$P_HTTP" files.example.net)" = "$1" ] && [ "$(http "$P_TCP" www.example.net)" = "$2" ]; }
apply() { # apply FILE - confirmed
  local out
  out="$(ctl security policy apply "$1" 2>&1)" || fail "apply $(basename "$1"): $out"
  has "$(basename "$1") confirmed" "confirmed over a new connection" "$out"
  printf '%s\n' "$out" > "$WORKDIR/applied"
}
rule() { # rule NAME PATTERN: what its line says
  ctl security countries | grep -E "^$1 " | grep -E "$2" >/dev/null
}
data() { ctl security countries | awk -v n="$1" -v want="$2" '$2 == n && $3 == want {found = 1} END {exit !found}'; }
# When the running HAProxy started, on this machine's clock.
started() { echo $(($(date +%s) - $(ctl haproxy show-info | sed -n 's/^Uptime: *\([0-9]*\)s/\1/p'))); }

has "the example is valid on the node" "^valid" "$(ctl security policy check "$EXAMPLES/policy-countries.json" 2>&1)"
ctl haproxy apply-config "$EXAMPLES/haproxy-countries.cfg" > "$WORKDIR/out" 2>&1 || fail "the example's haproxy.cfg: $(cat "$WORKDIR/out")"
wait_for 20 "a frontend that asks a rule the policy doesn't have to let everyone in" files 200 200

# policy FILE NODE-ACTION SERVICE-ACTION [EXTRA-RULES]
policy() {
  cat > "$WORKDIR/$1" <<JSON
{"mode": "block", "countries": {"source": "http://$CLIENT:$P_LIST/{country}-{family}.txt", "rules": [
  {"name": "everywhere", "scope": "node", "refuse": ["aq"], "action": "$2"},
  {"name": "files", "scope": "frontend", "only": ["fr"], "action": "$3"}${4:-}]}}
JSON
}
policy observe.json observe observe
apply "$WORKDIR/observe.json"
has "the note on what the node's rule reaches" "every service of the node at once" "$(cat "$WORKDIR/applied")"
wait_for 20 "the countries' addresses" data country.aq.4 1
wait_for 20 "the countries' addresses" data country.fr.6 1
files 200 200 || fail "a rule that observes refuses"
wait_for 10 "the node's rule to count" rule everywhere "aq +observe +[1-9]"
# The addresses come to a running HAProxy, which judges nobody by them
# until then: a request each time.
counted() { files 200 200 && rule files "web, passthrough +only fr +observe +[1-9]"; }
wait_for 10 "the service's rule to count" counted
out="$(ctl security explain "$CLIENT")"
has "why, for this machine" "country rule everywhere: in aq, and it only observes; country rule files: not in fr" "$out"
echo "  ok: both rules observe: counted, explained, nobody refused"

policy node.json block observe
apply "$WORKDIR/node.json"
wait_for 10 "every port to be refused in the kernel" web 000
files 000 000 || fail "a service is open to a country refused on the whole node"
ctl version >/dev/null || fail "the API doesn't answer a country refused everywhere"
named() { ctl security status | grep -E "country:everywhere +refused" >/dev/null; }
wait_for 10 "the last matches to name the rule" named
echo "  ok: a country refused on the whole node: every port in the kernel, the API left open"

# This machine moves to France: the source changes, HAProxy isn't reloaded.
was="$(started)"
country aq "$AWAY" 2a00:aaaa::/32
country fr "$HERE" 2a00:ffff::/32
ctl security refresh >/dev/null || fail "refresh"
wait_for 20 "the ports to answer a country no longer refused" web 200
policy service.json block block
apply "$WORKDIR/service.json"
wait_for 10 "the service to let its country in" files 200 200
country fr 8.8.8.0/24 2a00:ffff::/32
ctl security refresh country.fr.4 >/dev/null || fail "refresh one"
wait_for 20 "the service to refuse a client of no country it lets in" files 403 000
web 200 || fail "the other host name is refused too"
is="$(started)"
[ $((is - was)) -le 2 ] || fail "HAProxy was reloaded for a country's addresses: started $((is - was))s later"
wait_for 10 "the service's refusals" rule files "block +[1-9]"

# A HAProxy that starts has the rules from its first connection to its
# last, a large country's addresses (a second to load) included.
{ echo 8.8.8.0/24; for a in $(seq 0 199); do for b in $(seq 0 199); do echo "11.$a.$b.0/25"; done; done; } > "$WORKDIR/lists/fr-4.txt"
ctl security refresh country.fr.4 >/dev/null || fail "refresh with a large country"
wait_for 30 "the large country's addresses" data country.fr.4 40001
files 403 000 || fail "refused no more with a large country"
python3 - "$P_HTTP" > "$WORKDIR/hammer" <<'PY' &
import collections, http.client, sys, threading, time
seen, end = collections.Counter(), time.time() + 12
def ask():
    while time.time() < end:
        try:
            c = http.client.HTTPConnection("127.0.0.1", int(sys.argv[1]), timeout=2)
            c.request("GET", "/", headers={"Host": "files.example.net"})
            seen[c.getresponse().status] += 1
            c.close()
        except OSError:
            seen["none"] += 1
        except http.client.HTTPException:
            seen["none"] += 1
ts = [threading.Thread(target=ask) for _ in range(4)]
[t.start() for t in ts]; [t.join() for t in ts]
print(" ".join(f"{k}={v}" for k, v in sorted(seen.items(), key=str)))
PY
hammer=$!
sleep 1; ctl haproxy reload >/dev/null || fail "reload"
sleep 5; ctl haproxy reload >/dev/null || fail "reload again"
wait "$hammer"
has "the refused client asked all along" '403=[0-9]{3}' "$(cat "$WORKDIR/hammer")"
if grep -q '200=' "$WORKDIR/hammer"; then fail "a refused client got in while HAProxy reloaded: $(cat "$WORKDIR/hammer")"; fi
echo "  ok: two reloads of HAProxy never let a refused client in ($(cat "$WORKDIR/hammer"))"
country fr 8.8.8.0/24 2a00:ffff::/32
ctl security refresh country.fr.4 >/dev/null || fail "refresh back"
wait_for 20 "the small country again" data country.fr.4 1
metrics="$(curl -s -m 5 "http://127.0.0.1:$P_METRICS/metrics")"
has "the rule's metric" 'janus_security_country_matches_total\{rule="files",scope="frontend"\} [1-9]' "$metrics"
has "the country's metric" 'janus_security_country_entries\{country="fr",family="4"\} 1' "$metrics"
echo "  ok: a service kept for a country, by host name and over TCP; its addresses change in the running HAProxy"

# An allowed address, whatever its country.
ctl security allow "$CLIENT" >/dev/null || fail "allow"
wait_for 10 "an allowed address to be let in" files 200 200
ctl security unblock "$CLIENT" >/dev/null || fail "unblock"
wait_for 10 "the service to refuse again" files 403 000

# A reboot, and the source gone.
kill "${PID[lists]}"
wait "${PID[lists]}" 2>/dev/null || true
unset 'PID[lists]'
ctl system reboot >/dev/null 2>&1 || true
wait_for "$TIMEOUT" "the node to start again" boots 2
wait_for 60 "HAProxy to answer after the reboot" web 200
files 403 000 || fail "after a reboot without the source, the rule no longer holds"
data country.fr.4 1 || fail "the countries weren't kept: $(ctl security countries)"
echo "  ok: an allowed address is let in; the rules hold after a reboot with their source gone"

# Nothing known of a country let in: nobody is refused for it. Then
# janusctl gives it.
cat > "$WORKDIR/pushed.json" <<JSON
{"mode": "block", "countries": {"via": "pushed", "rules": [
  {"name": "files", "scope": "frontend", "only": ["be"], "action": "block"},
  {"name": "nas", "scope": "node", "only": ["be"], "ports": [6690], "action": "block"}]}}
JSON
apply "$WORKDIR/pushed.json"
waits() { ctl security countries | grep "waiting to be given it" >/dev/null; }
wait_for 20 "the node to wait for the country" waits
wait_for 10 "a rule that knows no address to let everyone in" files 200 200
rule files "until the countries' addresses come" || fail "the rule doesn't say that it waits"
printf '%s\n' "$AWAY" | ctl security list-put country.be.4 - >/dev/null || fail "list-put"
wait_for 20 "the rules to refuse once they know the country" files 403 000
web 200 || fail "a rule on one port refuses another"
rule nas "ports 6690 +only be +block +[1-9]" || fail "the rule on a port didn't count"
echo "  ok: a rule that knows no address of its country refuses nobody; given by janusctl, it judges"

if grep -aq "avc:.*denied" "$LOG"; then
  grep -a "avc:.*denied" "$LOG" | sort | uniq -c >&2
  fail "AVC denials"
fi
echo "Security countries test OK: countries refused on the whole node in the kernel, a service kept for some by HAProxy without a reload, kept across a reboot, given by janusctl; zero AVC denials"
