#!/usr/bin/env bash
# The security extension's lists on a node without Internet
# (docs/guide/security-extension.md "A node without Internet"), on a real
# enforcing node built with the extension and a native dashboardd.
#
# The node's network is closed (QEMU's restrict=on): it reaches nothing,
# but an HTTP proxy when its policy names one. A list that is pushed waits
# until it is given: by janusctl from a file, then by the Controller once
# an admin turned that on - which refuses to fetch from a private address
# nobody listed, and says so on the node's list. The list given is the one
# the kernel refuses a client by; with the Controller gone the node keeps
# it. Through the proxy, with a user and a password, the node fetches over
# http and https from hosts whose names only the proxy knows; a wrong
# password leaves the list as it was. No AVC denial.
#
# Usage: hack/qemu-security-lists-test.sh <disk.img> <dashboardd-bin> <janusctl-bin>
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"
export PATH="$PATH:/usr/sbin:/sbin"

SRC_DISK="${1:?usage: $0 <disk.img> <dashboardd-bin> <janusctl-bin>}"
DASHBOARDD="${2:?usage: $0 <disk.img> <dashboardd-bin> <janusctl-bin>}"
CTL_BIN="${3:?usage: $0 <disk.img> <dashboardd-bin> <janusctl-bin>}"
TIMEOUT="${QEMU_SECLISTS_TIMEOUT:-150}"
BASE="${QEMU_SECLISTS_BASE_PORT:-$((19210 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"
P_DASH=$BASE
P_REG=$((BASE + 1))
P_HTTP=$((BASE + 2))
P_GRPC=$((BASE + 3))
P_LIST=$((BASE + 4))
P_TLS=$((BASE + 5))
P_PROXY=$((BASE + 6))
API="https://127.0.0.1:$P_DASH"
CLIENT=10.0.2.2     # this machine, as the node sees it
PROXY=10.0.2.100    # the proxy, as the node sees it
LISTS="http://127.0.0.1:$P_LIST" # as the Controller sees it

WORKDIR="$(mktemp -d)"
declare -A PID
cleanup() {
  for n in "${!PID[@]}"; do kill "${PID[$n]}" 2>/dev/null || true; done
  for n in "${!PID[@]}"; do wait "${PID[$n]}" 2>/dev/null || true; done
  if [ "${QEMU_SECLISTS_KEEP:-}" = 1 ]; then echo "kept $WORKDIR" >&2; else rm -rf "$WORKDIR"; fi
}
trap cleanup EXIT
LOG="$WORKDIR/boot.log"
fail() {
  echo "Security lists test FAILED: $*" >&2
  for f in "$LOG" "$WORKDIR/dash.log" "$WORKDIR/lists.log"; do
    [ -f "$f" ] && { echo "--- $(basename "$f") ---" >&2; tail -40 "$f" >&2; }
  done
  exit 1
}
wait_for() { # wait_for SECONDS WHAT COMMAND...: polls COMMAND every second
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

# The lists' host, over http and https, and the proxy, which alone knows
# the names lists.test and secure.test.
mkdir "$WORKDIR/lists"
printf '%s\n198.51.100.0/24\n' "$CLIENT" > "$WORKDIR/lists/bad.txt"
# Public ranges: a list leaves the reserved ones out, documentation's too.
printf '1.1.1.0/24\n8.8.8.0/24\n9.9.9.0/24\n' > "$WORKDIR/lists/other.txt"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=secure.test" -days 2 \
  -addext "subjectAltName=DNS:secure.test" -keyout "$WORKDIR/list.key" -out "$WORKDIR/list.crt" 2>/dev/null
python3 - "$WORKDIR" "$P_LIST" "$P_TLS" "$P_PROXY" > "$WORKDIR/lists.log" 2>&1 <<'PY' &
import base64, http.server, os, select, socket, ssl, sys, threading, urllib.request
work, plain, tls, proxy = sys.argv[1], *map(int, sys.argv[2:])
def say(*a): print(*a, flush=True)
class Lists(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        path = os.path.join(work, "lists", os.path.basename(self.path))
        if not os.path.isfile(path):
            self.send_error(404)
            return
        data = open(path, "rb").read()
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def log_message(self, fmt, *args): say("lists", self.headers.get("User-Agent", "-"), fmt % args)
class Proxy(http.server.BaseHTTPRequestHandler):
    def allowed(self):
        want = "Basic " + base64.b64encode(b"node:s3cret-pw").decode()
        if self.headers.get("Proxy-Authorization") == want: return True
        self.send_response(407)
        self.send_header("Proxy-Authenticate", 'Basic realm="proxy"')
        self.send_header("Content-Length", "0")
        self.end_headers()
        return False
    def do_GET(self):
        if not self.allowed(): return
        if not self.path.startswith("http://lists.test/"):
            self.send_error(502)
            return
        req = urllib.request.Request("http://127.0.0.1:%d/%s" % (plain, self.path.split("/", 3)[3]), headers={"User-Agent": "proxy"})
        data = urllib.request.urlopen(req, timeout=10).read()
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def do_CONNECT(self):
        if not self.allowed(): return
        if self.path != "secure.test:443":
            self.send_error(502)
            return
        up = socket.create_connection(("127.0.0.1", tls), timeout=10)
        self.send_response(200)
        self.end_headers()
        pair = {self.connection: up, up: self.connection}
        while True:
            ready, _, _ = select.select(list(pair), [], [], 20)
            if not ready: break
            for s in ready:
                data = s.recv(65536)
                if not data:
                    self.close_connection = True
                    return
                pair[s].sendall(data)
    def log_message(self, fmt, *args): say("proxy", fmt % args)
S = http.server.ThreadingHTTPServer
secure = S(("127.0.0.1", tls), Lists)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(work + "/list.crt", work + "/list.key")
secure.socket = ctx.wrap_socket(secure.socket, server_side=True)
for s in (secure, S(("127.0.0.1", proxy), Proxy)):
    threading.Thread(target=s.serve_forever, daemon=True).start()
S(("127.0.0.1", plain), Lists).serve_forever()
PY
PID[lists]=$!
# What QEMU runs for each connection the node makes to the proxy: its
# input and output carried to the proxy's port.
cat > "$WORKDIR/to-proxy.py" <<'PY'
import os, socket, sys, threading
s = socket.create_connection(("127.0.0.1", int(sys.argv[1])))
def up():
    while True:
        data = os.read(0, 65536)
        if not data: break
        s.sendall(data)
    s.shutdown(socket.SHUT_WR)
threading.Thread(target=up, daemon=True).start()
while True:
    data = s.recv(65536)
    if not data: break
    while data: data = data[os.write(1, data):]
PY

cp --sparse=always "$SRC_DISK" "$WORKDIR/disk.img"
cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/vars.fd"
qemu-system-x86_64 -accel kvm -accel tcg \
  -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
  -drive if=pflash,format=raw,file="$WORKDIR/vars.fd" \
  -drive file="$WORKDIR/disk.img",format=raw,if=virtio \
  -nographic -display none -monitor none -m 512M \
  -netdev "user,id=net0,restrict=on,hostfwd=tcp::$P_HTTP-:8080,hostfwd=tcp::$P_GRPC-:9505,guestfwd=tcp:$PROXY:3128-cmd:python3 $WORKDIR/to-proxy.py $P_PROXY" \
  -device virtio-net-pci,netdev=net0 \
  -serial file:"$LOG" </dev/null &
PID[qemu]=$!
listening() { grep -aq "listening on .* (mTLS required)" "$LOG" 2>/dev/null; }
wait_for "$TIMEOUT" "janusd to listen" listening
sleep 2
state_creds "$WORKDIR/disk.img" "$WORKDIR/n" || fail "the node's pki/ from STATE"
ctl() { "$CTL_BIN" -endpoint "127.0.0.1:$P_GRPC" -ca "$WORKDIR/n-ca.crt" -cert "$WORKDIR/n-admin.crt" -key "$WORKDIR/n-admin.key" "$@"; }
http() { curl -s -m 3 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$P_HTTP/" || true; }
answers() { [ "$(http)" = 200 ]; }
refused() { [ "$(http)" = 000 ]; }
apply() { # apply FILE - confirmed
  local out
  out="$(ctl security policy apply "$1" 2>&1)" || fail "apply $(basename "$1"): $out"
  has "$(basename "$1") confirmed" "confirmed over a new connection" "$out"
}
loaded() { ctl security lists | awk -v n="$1" -v want="$2" '$1 == n && $3 == want {found = 1} END {exit !found}'; }
says() { ctl security lists | grep -E "^$1 " | grep -Eq "$2"; }
wait_for 30 "HAProxy to answer" answers

# A list the node fetches itself: it can't. (The address is the lists'
# host as this machine has it - to the node, itself.)
cat > "$WORKDIR/direct.json" <<JSON
{"mode": "block", "lists": [{"name": "bad", "url": "http://$CLIENT:$P_LIST/bad.txt", "allow_private": true, "refresh": "5m"}]}
JSON
apply "$WORKDIR/direct.json"
wait_for 60 "the fetch to fail on a node without a way out" says bad "fetching"
if out="$(ctl security list-put bad "$WORKDIR/lists/bad.txt" 2>&1)"; then fail "a list the node fetches itself was given to it"; fi
has "why it is refused" "isn't a pushed one" "$out"
echo "  ok: the node has no way out, and a list it fetches itself isn't taken from anyone"

# Pushed: it waits, then janusctl gives it.
cat > "$WORKDIR/pushed.json" <<JSON
{"mode": "block", "fetch": {"via": "pushed"}, "lists": [{"name": "bad", "url": "$LISTS/bad.txt", "allow_private": true, "refresh": "5m"}]}
JSON
apply "$WORKDIR/pushed.json"
wait_for 20 "the node to wait for the list" says bad "waiting to be given it"
answers || fail "a list nobody gave refuses a client"
if out="$(ctl security list-put bad - <<<"<html>please sign in</html>" 2>&1)"; then fail "a page was taken for a list"; fi
has "why the page is refused" "no address in it" "$out"
out="$(ctl security list-put bad "$WORKDIR/lists/bad.txt" 2>&1)" || fail "list-put: $out"
has "what the node kept" "bad: 2 prefix\(es\), 0 left out" "$out"
wait_for 10 "HAProxy's port to be refused by the list given" refused
ctl version >/dev/null || fail "the API doesn't answer an address the list blocks"
printf '198.51.100.0/24\n' | ctl security list-put bad - >/dev/null || fail "list-put from the standard input"
wait_for 10 "HAProxy's port to answer once the list no longer holds the client" answers
echo "  ok: a pushed list waits to be given; janusctl gives it, the kernel refuses by it, and a page isn't taken for it"

# The Controller.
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
api POST /api/auth/setup '{"password":"lists-test-admin-pw","mfa_required":"nobody"}' >/dev/null || fail "setup"
body="$(python3 - "$WORKDIR" "$P_GRPC" <<'PY'
import json, sys
w, port = sys.argv[1:]
r = lambda n: open(f"{w}/n-{n}").read()
print(json.dumps({"name": "lb-1", "address": f"127.0.0.1:{port}", "ca_cert_pem": r("ca.crt"), "bootstrap_cert_pem": r("admin.crt"), "bootstrap_key_pem": r("admin.key")}))
PY
)"
api POST /api/nodes "$body" >/dev/null || fail "add the node"
# In its fleet: the node then knows the Controller's lists by their name,
# with an operator's role and no more.
fleet="$(api POST /api/fleet/setup)" || fail "fleet setup"
kit="$(api GET /api/fleet/recovery-kit)" || fail "recovery kit"
pass="$(jq_ 'd["passphrase"]' <<<"$fleet")"
api POST /api/fleet/confirm "$(python3 -c 'import json,sys; print(json.dumps({"kit": sys.argv[1], "passphrase": sys.argv[2]}))' "$kit" "$pass")" >/dev/null || fail "fleet confirm"
trusted() { [ "$(api GET /api/fleet | jq_ '[n.get("state") for n in d.get("nodes",{}).values()]')" = "['trusted']" ]; }
wait_for 60 "the node to trust the fleet" trusted
[ "$(api GET /api/security-lists | jq_ 'd["enabled"]')" = False ] || fail "the lists are on before anyone turned them on"
gets() { grep -c "^lists janus-controller" "$WORKDIR/lists.log" || true; }
ctl security refresh bad >/dev/null || fail "refresh"
wait_for 10 "the node to wait for the list again" says bad "waiting to be given it"
sleep 5
[ "$(gets)" = 0 ] || fail "the Controller fetched a list while that is off"
if api PUT /api/security-lists '{"enabled": true, "private_addresses": ["intranet"]}' 2>/dev/null; then fail "a name was taken for a private address"; fi
# On, without this machine's address: refused, and the node says why.
api PUT /api/security-lists '{"enabled": true}' >/dev/null || fail "turning the lists on"
wait_for 40 "the node's list to say the address isn't allowed" says bad "private address: an admin must list it"
[ "$(gets)" = 0 ] || fail "the Controller reached a private address nobody listed"
loaded bad 1 || fail "the failure emptied the list: $(ctl security lists)"
echo "  ok: off at first; on, a private address nobody listed isn't reached, and the node's list says so"

api PUT /api/security-lists '{"enabled": true, "private_addresses": ["127.0.0.1:'"$P_LIST"'"]}' >/dev/null || fail "allowing the lists' host"
# The failure is kept a minute, then the list is fetched.
wait_for 150 "the Controller to give the node its list" loaded bad 2
[ "$(gets)" = 1 ] || fail "$(gets) fetches by the Controller, want 1"
wait_for 10 "HAProxy's port to be refused by the Controller's list" refused
view="$(api GET /api/security-lists)"
[ "$(jq_ 'd["sources"][0]["nodes"]["lb-1"]["entries"]' <<<"$view")" = 2 ] || fail "what the Controller says it gave: $view"
has "the node's audit names the Controller's lists, an operator" "SecurityListPut.security-lists \(os:operator" "$(timeout 5 "$CTL_BIN" -endpoint "127.0.0.1:$P_GRPC" -ca "$WORKDIR/n-ca.crt" -cert "$WORKDIR/n-admin.crt" -key "$WORKDIR/n-admin.key" system audit 2>&1 || true)"
kill "${PID[dash]}"
wait "${PID[dash]}" 2>/dev/null || true
unset 'PID[dash]'
sleep 3
loaded bad 2 || fail "the node lost its list with the Controller"
refused || fail "the list no longer refuses once the Controller is gone"
echo "  ok: the Controller fetches the list once and gives it; the node refuses by it, and keeps it without the Controller"

# Through a proxy that asks for a password, to names only it knows.
cat > "$WORKDIR/proxy.json" <<JSON
{"mode": "block", "fetch": {"via": "proxy", "proxy": {"url": "http://$PROXY:3128", "username": "node", "password": "s3cret-pw"}}, "lists": [
  {"name": "other", "url": "http://lists.test/other.txt", "refresh": "5m"},
  {"name": "secure", "url": "https://secure.test/other.txt", "ca_cert": $(python3 -c 'import json,sys; print(json.dumps(open(sys.argv[1]).read()))' "$WORKDIR/list.crt")}
]}
JSON
apply "$WORKDIR/proxy.json"
wait_for 40 "the list fetched over http through the proxy" loaded other 3
wait_for 40 "the list fetched over https through the proxy" loaded secure 3
grep -q 'proxy "CONNECT secure.test:443' "$WORKDIR/lists.log" || fail "the proxy saw no tunnel"
out="$(ctl security policy get)"
if grep -q "s3cret-pw" <<<"$out"; then fail "the policy read back shows the proxy's password"; fi
has "the password's mask" '"password": "\*{8}"' "$out"
# Read back and applied: the password is kept.
ctl security policy get > "$WORKDIR/back.json"
apply "$WORKDIR/back.json"
ctl security refresh >/dev/null || fail "refresh"
sleep 5
loaded other 3 || fail "the list after the policy was applied back: $(ctl security lists)"
if says other "407"; then fail "the masked password was sent to the proxy"; fi
sed 's/s3cret-pw/mistyped/' "$WORKDIR/proxy.json" > "$WORKDIR/wrong.json"
apply "$WORKDIR/wrong.json"
wait_for 30 "the proxy's refusal on the list" says other "407"
loaded other 3 || fail "a wrong password emptied the list: $(ctl security lists)"
echo "  ok: http and https lists through a proxy with a password, never read back; a wrong one leaves the lists as they were"

if grep -aq "avc:.*denied" "$LOG"; then
  grep -a "avc:.*denied" "$LOG" | sort | uniq -c >&2
  fail "AVC denials"
fi
echo "Security lists test OK: on a node without a way out, lists given by janusctl and by the Controller - off by default, no private address unless listed - and fetched through a proxy; zero AVC denials"
