#!/usr/bin/env bash
# Proves the security extension (docs/guide/security-extension.md) on a real node
# built with it and nftables: UEFI, SELinux enforcing. The node sees one
# client, QEMU's own address (10.0.2.2): it is who gets blocked.
#
# A broken policy is refused with what is wrong; a valid one is applied on
# trial and confirmed over a new connection. Blocking one's own address
# needs force; once blocked, HAProxy's port is refused in the kernel while
# the node's API still answers and says why; unblocked, or its time over,
# the port answers again. Observing refuses nothing and counts. A list
# the node fetches from the client's address blocks it - the node still
# reaches the list's host, a refused address is only refused what it
# opens -, a source's credential is never read back, and the list
# refreshed without the address lets it in again. A policy left
# unconfirmed reverts by itself. With the documented lines in haproxy.cfg
# the node blocks by itself whoever probes it, an AI crawler is denied
# while the policy blocks and let in while it only observes,
# the ladder gives the second block a longer time, and clients are counted
# and refused by TLS fingerprint - on a frontend that ends TLS and on TCP
# passed through. Behind the PROXY protocol - the example's pair of
# frontends, and the test playing the proxy in front of the node - the
# client the header names is the one counted and blocked, and HAProxy
# refuses it where the kernel only ever sees the proxy. An application
# behind TCP passed through, which sees
# only the node, sends its log by syslog: its refused sign-ins are held
# against the one client that had just connected to it, which the node
# blocks. The decisions and
# the mode survive a reboot; an operator's firewall ruleset leaves the
# module's table in place and may not use its name. A list of fifty
# thousand addresses, the metrics scraped and the firewall read many times
# at once: the kernel kills nothing for lack of memory. No AVC denial.
#
# Usage: hack/qemu-security-test.sh <disk.img> <janusctl-bin>
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"

export PATH="$PATH:/usr/sbin:/sbin"

SRC_DISK="${1:?usage: $0 <disk.img> <janusctl-bin>}"
CTL_BIN="${2:?usage: $0 <disk.img> <janusctl-bin>}"
TIMEOUT="${QEMU_SECURITY_TIMEOUT:-60}"
P_HTTP="${QEMU_SECURITY_HTTP_PORT:-$((18471 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_GRPC="${QEMU_SECURITY_GRPC_PORT:-$((18472 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_LIST="${QEMU_SECURITY_LIST_PORT:-$((18473 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_TLS="${QEMU_SECURITY_TLS_PORT:-$((18474 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_HTTPS="${QEMU_SECURITY_HTTPS_PORT:-$((18475 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_PASS="${QEMU_SECURITY_PASS_PORT:-$((18476 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_APP="${QEMU_SECURITY_APP_PORT:-$((18477 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_DRIVE="${QEMU_SECURITY_DRIVE_PORT:-$((18478 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_SYSLOG="${QEMU_SECURITY_SYSLOG_PORT:-$((18479 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_SHARED="${QEMU_SECURITY_SHARED_PORT:-$((18480 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_PROXY="${QEMU_SECURITY_PROXY_PORT:-$((18483 + ${JANUS_TEST_PORT_OFFSET:-0}))}" # 18481-18482: qemu-powerbutton-test
P_METRICS="${QEMU_SECURITY_METRICS_PORT:-$((18484 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
CLIENT=10.0.2.2 # what the node sees every connection of this test come from
NODE=10.0.2.15  # the node's own address, as an application behind it sees its clients

OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"

WORKDIR="$(mktemp -d)"
QEMU_PID=""
LIST_PID=""
APP_PID=""
cleanup() {
  [ -n "$QEMU_PID" ] && kill "$QEMU_PID" 2>/dev/null || true
  for pid in $LIST_PID $APP_PID; do
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  if [ "${QEMU_SECURITY_KEEP:-}" = 1 ]; then echo "kept $WORKDIR" >&2; else rm -rf "$WORKDIR"; fi
}
trap cleanup EXIT
LOG="$WORKDIR/boot.log"
fail() {
  echo "Security test FAILED: $*" >&2
  [ -f "$LOG" ] && { echo "--- console output (last lines) ---" >&2; tail -80 "$LOG" >&2; }
  exit 1
}

# The lists' host: this machine, which the node reaches at the client's
# address. One list asks for a credential.
mkdir "$WORKDIR/lists"
printf '# a list\n%s\n198.51.100.0/24\n8.8.8.8 ; someone else\nnot-an-address\n0.0.0.0/0\n' "$CLIENT" > "$WORKDIR/lists/bad.txt"
printf '{"cidr":"203.0.113.0/24"}\n{"cidr":"2001:db8:5::/48"}\n' > "$WORKDIR/lists/private.json"
# The same lists over HTTPS, under an authority of the test's own.
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=security test CA" -days 2 \
  -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign" \
  -keyout "$WORKDIR/ca-list.key" -out "$WORKDIR/ca-list.crt" 2>/dev/null
openssl req -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=lists" -keyout "$WORKDIR/list.key" -out "$WORKDIR/list.csr" 2>/dev/null
printf 'subjectAltName=IP:%s\nextendedKeyUsage=serverAuth\n' "$CLIENT" > "$WORKDIR/list.ext"
openssl x509 -req -in "$WORKDIR/list.csr" -CA "$WORKDIR/ca-list.crt" -CAkey "$WORKDIR/ca-list.key" -CAcreateserial -days 2 \
  -extfile "$WORKDIR/list.ext" -out "$WORKDIR/list.crt" 2>/dev/null
python3 - "$P_LIST" "$WORKDIR/lists" "$P_TLS" "$WORKDIR/list.crt" "$WORKDIR/list.key" > "$WORKDIR/lists.log" 2>&1 <<'PY' &
import http.server, os, ssl, sys, threading
port, root, tls_port, cert, key = int(sys.argv[1]), sys.argv[2], int(sys.argv[3]), sys.argv[4], sys.argv[5]
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        name = os.path.basename(self.path.split("?")[0])
        path = os.path.join(root, name)
        if name == "private.json" and self.headers.get("X-List-Key") != "s3cret-key":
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
        sys.stdout.write("%s %s\n" % (self.headers.get("User-Agent", "-"), fmt % args))
        sys.stdout.flush()
secure = http.server.ThreadingHTTPServer(("127.0.0.1", tls_port), H)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(cert, key)
secure.socket = ctx.wrap_socket(secure.socket, server_side=True)
threading.Thread(target=secure.serve_forever, daemon=True).start()
http.server.ThreadingHTTPServer(("127.0.0.1", port), H).serve_forever()
PY
LIST_PID=$!

# An application behind the node, on this machine: it takes a sign-in on
# each connection, and logs the ones it refuses by syslog - to the node,
# naming the only client it ever sees, the node. "named ADDRESS" has it
# name that address instead; "... tcp" sends the line over TCP.
python3 - "$P_APP" "$P_SYSLOG" "$NODE" > "$WORKDIR/app.log" 2>&1 <<'PY' &
import socket, socketserver, sys, time
port, syslog, node = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3]
def log(who, tcp):
    line = "<86>Dec 31 09:00:00 nas Connection: User [admin] from [%s] failed to sign in to [Drive] via [password] due to authorization failure" % who
    if tcp:
        with socket.create_connection(("127.0.0.1", syslog), timeout=5) as c:
            c.sendall(("%d %s" % (len(line), line)).encode())
    else:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as c:
            c.sendto(line.encode(), ("127.0.0.1", syslog))
class H(socketserver.StreamRequestHandler):
    timeout = 10
    def handle(self):
        words = self.rfile.readline().decode(errors="replace").split()
        print(words, flush=True)
        if not words or words[0] == "good":
            self.wfile.write(b"welcome\n")
            return
        who = words[1] if words[0] == "named" else node
        log(who, words[-1] == "tcp")
        self.wfile.write(b"refused\n")
        # The connection outlives the refusal, as a browser's or a sync
        # client's does: the node looks at who is connected when the line
        # reaches it, and on a loaded runner that once took more than the
        # half second this used to leave (v2026.12.31-3's first build).
        time.sleep(3)
class S(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True
S(("127.0.0.1", port), H).serve_forever()
PY
APP_PID=$!

DISK="$WORKDIR/disk.img"
cp "$SRC_DISK" "$DISK"
cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/OVMF_VARS.fd"
boot() {
  qemu-system-x86_64 -accel kvm -accel tcg \
    -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
    -drive if=pflash,format=raw,file="$WORKDIR/OVMF_VARS.fd" \
    -drive file="$DISK",format=raw,if=virtio \
    -nographic -display none -m 512M \
    -netdev "user,id=net0,hostfwd=tcp::${P_HTTP}-:8080,hostfwd=tcp::${P_GRPC}-:9505,hostfwd=tcp::${P_HTTPS}-:8443,hostfwd=tcp::${P_PASS}-:6690,hostfwd=tcp::${P_DRIVE}-:6691,hostfwd=udp::${P_SYSLOG}-:5514,hostfwd=tcp::${P_SYSLOG}-:5514,hostfwd=tcp::${P_SHARED}-:443,hostfwd=tcp::${P_PROXY}-:8444,hostfwd=tcp::${P_METRICS}-:10056" \
    -device virtio-net-pci,netdev=net0 \
    -serial file:"$LOG" </dev/null &
  QEMU_PID=$!
}
boot

http() { curl -s -m 3 -o /dev/null -w '%{http_code}' "$@" "http://127.0.0.1:${P_HTTP}/" || true; }
get() { curl -s -m 3 -o /dev/null -w '%{http_code}' "${@:2}" "http://127.0.0.1:${P_HTTP}$1" || true; }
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
answers() { [ "$(http)" = "200" ]; }
refused() { [ "$(http)" = "000" ]; }
wait_for "$TIMEOUT" "HAProxy to answer" answers
wait_for "$TIMEOUT" "janusd to listen" grep -aq "listening on .* (mTLS required)" "$LOG"

state_pki "$DISK" "$WORKDIR" || fail "couldn't extract the node's pki/ from STATE"
ctl() { "$CTL_BIN" -endpoint "127.0.0.1:${P_GRPC}" -ca "$WORKDIR/ca.crt" -cert "$WORKDIR/admin.crt" -key "$WORKDIR/admin.key" "$@"; }
has() { # has DESCRIPTION PATTERN TEXT
  grep -Eq -- "$2" <<<"$3" || fail "$1 (no match for $2 in: $3)"
}

daemon_answers() { ctl security status | grep -Eq "Daemon: +janus-guard "; }
wait_for 20 "the daemon to answer janusd" daemon_answers
out="$(ctl security status)"
has "the module before any policy" "State: +stopped" "$out"
has "the module before any policy" "Mode: +off" "$out"
has "the module before any policy" "Saved: +no" "$out"
has "the security service runs" "security +running" "$(ctl system services)"
echo "  ok: the module is there and off, its daemon runs"

# A broken policy says what is wrong, every complaint at once.
cat > "$WORKDIR/bad.json" <<'JSON'
{"mode": "blok", "allow": ["example.org"], "lists": [{"name": "A B", "url": "ftp://x.example/l"}], "detection": {"ban": ["1h", "10m"]}}
JSON
if out="$(ctl security policy check "$WORKDIR/bad.json" 2>&1)"; then fail "a broken policy passed the check"; fi
has "the mode's complaint" 'mode "blok": off, observe or block' "$out"
has "the allow list's complaint" "isn't an address or a prefix" "$out"
has "the list's complaint" "lowercase letters, digits and dashes" "$out"
has "the ladder's complaint" "shorter than the block before it" "$out"
echo "  ok: a broken policy is refused, with everything that is wrong"

# Blocking mode, applied on trial and confirmed over a new connection.
echo '{"mode": "block"}' > "$WORKDIR/block.json"
out="$(ctl security policy apply "$WORKDIR/block.json" 2>&1)" || fail "apply: $out"
has "the policy's confirmation" "confirmed over a new connection" "$out"
out="$(ctl security status)"
has "blocking mode" "State: +running" "$out"
has "blocking mode" "Mode: +block" "$out"
has "blocking mode" "Saved: +yes" "$out"
answers || fail "HAProxy's port doesn't answer with an empty policy in blocking mode"
echo "  ok: a policy applied on trial and confirmed over a new connection"

# One's own address: only with force. Then the kernel refuses it
# HAProxy's port; the API still answers, and says why.
if out="$(ctl security block "$CLIENT" 2>&1)"; then fail "blocked the address the request came from without force"; fi
has "the refusal to block oneself" "say force to block yourself" "$out"
if out="$(ctl security block 127.0.0.1 2>&1)"; then fail "blocked the loopback"; fi
if out="$(ctl security block 10.0.2.15 2>&1)"; then fail "blocked the node's own address"; fi
has "the refusal to block the node" "an address of this node" "$out"
if out="$(ctl security block 16.0.0.0/7 2>&1)"; then fail "blocked a /7"; fi
out="$(ctl security block -force -for 1h -note "the test's own client" "$CLIENT" 2>&1)" || fail "block: $out"
has "the decision as recorded" "^$CLIENT +block +manual " "$out"
wait_for 10 "HAProxy's port to be refused" refused
ctl version >/dev/null || fail "the API doesn't answer a blocked address: the node would be cut from its operators"
out="$(ctl security explain "$CLIENT")"
has "the verdict" "Verdict: +block" "$out"
has "the reason" "a decision blocks $CLIENT \(manual, by " "$out"
http >/dev/null
http >/dev/null
out="$(ctl security decisions)"
has "the decision" "^$CLIENT +block +manual .*the test's own client" "$out"
decision_matched() { ctl security decisions | awk -v c="$CLIENT" '$1 == c && $7 + 0 > 0 {found = 1} END {exit !found}'; }
wait_for 10 "the decision's own count of refusals" decision_matched
status_refused() { ctl security status | grep -Eq "Refused: +[1-9][0-9]* by decisions"; }
wait_for 10 "the status to count the refusals" status_refused
recent() { ctl security status | grep -Eq "$CLIENT +8080 +decision +refused"; }
wait_for 15 "the last matches to show the refusal" recent
echo "  ok: blocked with force - HAProxy's port refused in the kernel, the API open, the reason told, the refusals counted and shown"

out="$(ctl security unblock "$CLIENT")"
has "the unblock" "1 decision\(s\) ended" "$out"
wait_for 10 "HAProxy's port to answer once unblocked" answers
out="$(ctl security block -force -for 6s "$CLIENT" 2>&1)" || fail "block for 6s: $out"
wait_for 5 "HAProxy's port to be refused" refused
wait_for 15 "HAProxy's port to answer once the block's time is over" answers
has "the decisions once it ended" "no decision" "$(ctl security decisions)"
echo "  ok: unblocked at once; a block of six seconds ends by itself"

# Observing: nothing is refused, everything is counted.
echo '{"mode": "observe"}' > "$WORKDIR/observe.json"
out="$(ctl security policy apply "$WORKDIR/observe.json" 2>&1)" || fail "apply observe: $out"
# No detection, no list: the node takes the policy and says it finds
# nothing by itself.
has "the note of a policy that detects nothing" "note: nothing is detected: the policy has no detection on" "$out"
out="$(ctl security block -force "$CLIENT" 2>&1)" || fail "block while observing: $out"
has "the warning that nothing is refused" "nothing is refused: the module's mode is observe" "$out"
http >/dev/null
answers || fail "observe mode refused a connection"
has "the verdict while observing" "Verdict: +observe" "$(ctl security explain "$CLIENT")"
observed() { ctl security status | grep -Eq "; [1-9][0-9]* observed without refusing"; }
wait_for 10 "the observed count" observed
# What is only observed isn't counted as refused - in the status nor in
# the metric a graph or an alert reads.
has "nothing counted as refused while observing" "Refused: +0 by decisions, 0 by lists; [1-9]" "$(ctl security status)"
ctl security unblock "$CLIENT" >/dev/null
echo "  ok: observe mode refuses nothing and counts what it would have"

# A list fetched from the client's own address: the node still reaches
# it, the client is refused. A source's credential is never read back.
cat > "$WORKDIR/lists.json" <<JSON
{"mode": "block", "lists": [
  {"name": "bad", "url": "http://$CLIENT:$P_LIST/bad.txt", "allow_private": true, "cause": "attack", "refresh": "5m"},
  {"name": "private", "url": "http://$CLIENT:$P_LIST/private.json", "action": "observe", "allow_private": true,
   "header": {"name": "X-List-Key", "value": "s3cret-key"}},
  {"name": "gone", "url": "http://$CLIENT:$P_LIST/nothing.txt"},
  {"name": "ours", "url": "https://$CLIENT:$P_TLS/private.json", "action": "observe", "allow_private": true,
   "header": {"name": "X-List-Key", "value": "s3cret-key"}, "ca_cert": $(python3 -c 'import json,sys; print(json.dumps(open(sys.argv[1]).read()))' "$WORKDIR/ca-list.crt")},
  {"name": "untrusted", "url": "https://$CLIENT:$P_TLS/bad.txt"},
  {"name": "nowhere", "url": "http://lists.janus-security-test.invalid/list.txt"}
]}
JSON
out="$(ctl security policy apply "$WORKDIR/lists.json" 2>&1)" || fail "apply lists: $out"
has "the lists' policy confirmed" "confirmed over a new connection" "$out"
list_loaded() { ctl security lists | awk -v n="$1" -v want="$2" '$1 == n && $3 == want {found = 1} END {exit !found}'; }
wait_for 30 "list bad's three prefixes" list_loaded bad 3
wait_for 30 "list private's two prefixes" list_loaded private 2
out="$(ctl security lists)"
has "what list bad left out" "^bad +block +3 +2 " "$out"
has "the missing list's error" "^gone .*404" "$out"
# A source of one's own, under its own authority; the same host without
# it isn't trusted; and a name is asked of the node's resolver.
wait_for 30 "the list fetched over HTTPS under its own authority" list_loaded ours 2
list_says() { ctl security lists | grep -E "^$1 " | grep -Eq "$2"; }
wait_for 30 "the untrusted source's error" list_says untrusted "certificate"
wait_for 60 "the unknown host's error" list_says nowhere "lookup|no such host"
grep -q "janus-guard/" "$WORKDIR/lists.log" || fail "the daemon doesn't name itself to the lists' host"
wait_for 10 "HAProxy's port to be refused by the list" refused
ctl version >/dev/null || fail "the API doesn't answer an address a list blocks"
out="$(ctl security explain "$CLIENT")"
has "the list's verdict" "Verdict: +block" "$out"
has "the list's reason" "list bad holds it" "$out"
has "an address of the observing list" "Verdict: +observe" "$(ctl security explain 203.0.113.9)"
out="$(ctl security policy get)"
if grep -q "s3cret-key" <<<"$out"; then fail "the policy read back shows a source's credential"; fi
has "the credential's mask" '"value": "\*{8}"' "$out"
if out="$(ctl system cat /etc/janus/config/security.json 2>&1)"; then fail "the file calls serve the policy and its credential: $out"; fi
if out="$(ctl system cat /run/janus/security/policy.json 2>&1)"; then fail "the file calls serve the daemon's copy of the policy: $out"; fi
# The policy read back, changed and applied: the credential is kept.
ctl security policy get | sed 's/"refresh": "5m"/"refresh": "10m"/' > "$WORKDIR/back.json"
out="$(ctl security policy apply "$WORKDIR/back.json" 2>&1)" || fail "the policy applied back with its mask: $out"
wait_for 30 "list private fetched again with its kept credential" list_loaded private 2
# The list without the client, fetched now: let in again.
printf '198.51.100.0/24\n' > "$WORKDIR/lists/bad.txt"
ctl security refresh bad >/dev/null || fail "refresh"
wait_for 30 "list bad's one prefix" list_loaded bad 1
wait_for 10 "HAProxy's port to answer once the list has no such address" answers
if out="$(ctl security refresh nosuch 2>&1)"; then fail "refreshed a list the policy doesn't have"; fi
echo "  ok: a list blocks its addresses and the node still reaches the list's host; its credential stays on the node; refreshed, the list lets the address in again"

# Left unconfirmed, a policy reverts by itself.
out="$(ctl security policy apply -no-confirm -timeout 10s "$WORKDIR/observe.json" 2>&1)" || fail "apply -no-confirm: $out"
has "the trial" "On trial: +reverts at" "$(ctl security status)"
has "the mode on trial" "Mode: +observe" "$(ctl security status)"
reverted() { ctl security status | grep -Eq "Mode: +block"; }
wait_for 20 "the unconfirmed policy to revert" reverted
grep -aq "security: not confirmed in time - reverted to the previous policy" "$LOG" || fail "the revert isn't in the node's log"
echo "  ok: a policy left unconfirmed reverts by itself"

# Detection: the documented lines in haproxy.cfg, and a policy that
# blocks whoever probes. Six requests for /.env are a score of 30.
# The example the docs show, its backends replaced: an answer of HAProxy's
# own - this node has no server behind it - and, for the TCP it passes
# through, its own TLS frontend. Two things of the test's own on the
# frontend that takes its clients by the PROXY protocol: a bind where the
# test plays the proxy in front of the node, and names clients that
# aren't its own address; and a name whose clients stay out of the count,
# as the guide shows.
sed -e 's|^    default_backend app$|    http-request return status 200 content-type text/plain string "ok\\n"|' \
  -e 's|^    server nas 192.0.2.20:6690 check$|    server self 127.0.0.1:8443|' \
  -e 's|^    bind abns@sites accept-proxy ssl crt /etc/haproxy/files/certs/site.pem$|&\n    bind :8444 accept-proxy|' \
  -e 's|^    tcp-request session track-sc2 src,ipmask(32,64) table janus_security$|& unless { ssl_fc_sni -i private.example.net }|' \
  "$(dirname "$0")/../examples/security/haproxy.cfg" > "$WORKDIR/haproxy.cfg"
[ "$(grep -c 'http-request return status 200' "$WORKDIR/haproxy.cfg")" = 3 ] || fail "the example's default_backend lines weren't found"
grep -q 'server self 127.0.0.1:8443' "$WORKDIR/haproxy.cfg" || fail "the example's pass-through server wasn't found"
grep -q '^    bind :8444 accept-proxy$' "$WORKDIR/haproxy.cfg" || fail "the example's frontend behind the PROXY protocol wasn't found"
grep -q '^    tcp-request session track-sc2 .* unless { ssl_fc_sni -i private.example.net }$' "$WORKDIR/haproxy.cfg" || fail "the example's session rule wasn't found"
# The certificate its TLS frontend names.
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=site.test" -days 2 \
  -keyout "$WORKDIR/site.key" -out "$WORKDIR/site.crt" 2>/dev/null
cat "$WORKDIR/site.crt" "$WORKDIR/site.key" > "$WORKDIR/site.pem"
ctl haproxy file-put certs/site.pem "$WORKDIR/site.pem" >/dev/null || fail "file-put the site's certificate"
out="$(ctl haproxy apply-config "$WORKDIR/haproxy.cfg" 2>&1)" || fail "apply-config with the security lines: $out"
# The crawlers of AI companies are denied only while the policy blocks:
# the deny line reads a map the node fills then, and HAProxy reads a map
# when it starts - the node reloads it a moment after the mode changed.
crawler_gets() { [ "$(http -A 'Mozilla/5.0 (compatible; GPTBot/1.2; +https://openai.com/gptbot)')" = "$1" ]; }
wait_for 20 "an AI crawler to be denied while the policy blocks" crawler_gets 403
out="$(ctl security policy apply "$WORKDIR/observe.json" 2>&1)" || fail "apply observe with the security lines: $out"
wait_for 20 "an AI crawler to be let in while the policy only observes" crawler_gets 200
cat > "$WORKDIR/detect.json" <<'JSON'
{"mode": "block", "detection": {"probes": {"over": 20}, "ban": ["10m", "1h"], "rules": {"paths": {"/my-trap": 30}}}}
JSON
out="$(ctl security policy apply "$WORKDIR/detect.json" 2>&1)" || fail "apply detection: $out"
has "the detection's policy confirmed" "confirmed over a new connection" "$out"
wait_for 20 "HAProxy to answer with the new configuration" answers
out="$(ctl security status)"
has "the protected frontends" "tracked in HAProxy: web, secure, passthrough, sites" "$out"
has "the frontend in front of the one that counts, left out" "not tracked .*: shared" "$out"
wait_for 20 "an AI crawler to be denied once the policy blocks again" crawler_gets 403
[ "$(http -A 'Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0')" = "200" ] || fail "a browser is denied"
for _ in 1 2 3 4 5 6; do get /.env >/dev/null; done
has "the score HAProxy counts" "Counted: .*probe [1-9]" "$(ctl security explain "$CLIENT")"
# The policy's rules changed: the node reloads HAProxy a moment after the
# apply has returned, and what the process it replaces had counted goes
# with it. Six probes the reload cut in two aren't enough (the runners,
# v2026.12.31-3's build): the next six all reach the new process.
wait_refused() {
  local deadline=$((SECONDS + $1))
  until refused; do
    [ "$SECONDS" -lt "$deadline" ] || return 1
    sleep 1
  done
}
if ! wait_refused 10; then
  for _ in 1 2 3 4 5 6; do get /.env >/dev/null; done
  wait_refused 20 || fail "the node to block whoever probes it - not after two rounds of probes, 30s"
fi
out="$(ctl security decisions)"
has "the engine's decision" "^$CLIENT +block +probe +detection .*of known probes in a minute \(more than 20\)" "$out"
grep -aq "security: $CLIENT blocked until .*: probe, .* (time 1)" "$LOG" || fail "the block isn't in the node's log"
ctl version >/dev/null || fail "the API doesn't answer an address the detection blocked"
ctl security unblock "$CLIENT" >/dev/null
wait_for 10 "HAProxy's port to answer once unblocked" answers
# The policy's own rule, and the ladder: a second time is an hour.
# Unblocked by hand, it is left alone for a minute and a half: what
# HAProxy still counts against it doesn't block it again.
sleep 15
answers || fail "an address unblocked by hand was blocked again by what HAProxy still counted against it"
sleep 80 # past the time it is forgiven for
get /my-trap/x >/dev/null
wait_for 30 "the node to block the second probe" refused
until_of() { ctl security decisions | awk -v c="$CLIENT" '$1 == c {print $6}'; }
left=$(( $(date -d "$(until_of)" +%s) - $(date +%s) ))
[ "$left" -gt 3000 ] && [ "$left" -le 3600 ] || fail "the second block lasts ${left}s, want about an hour"
ctl security unblock "$CLIENT" >/dev/null
wait_for 10 "HAProxy's port to answer once unblocked" answers
echo "  ok: with the documented lines, an AI crawler is denied while the policy blocks and let in while it observes, and whoever probes is blocked by the node itself - ten minutes, then an hour"

# A crawler that isn't who it says: the policy has TestBot's published
# ranges, and the client isn't in them.
printf '{"prefixes": [{"ipv4Prefix": "198.51.100.0/27"}, {"ipv6Prefix": "2001:db8:77::/64"}]}\n' > "$WORKDIR/lists/testbot.json"
cat > "$WORKDIR/crawler.json" <<JSON
{"mode": "block", "detection": {"probes": {"over": 20}, "ban": ["10m", "1h"]},
 "lists": [{"name": "testbot", "url": "http://$CLIENT:$P_LIST/testbot.json", "action": "allow", "crawler": "testbot", "allow_private": true}]}
JSON
out="$(ctl security policy apply "$WORKDIR/crawler.json" 2>&1)" || fail "apply the crawler's policy: $out"
wait_for 30 "the crawler's ranges" list_loaded testbot 2
wait_for 30 "HAProxy to answer with the crawlers' maps" answers
sleep 95 # the reload that loads the maps, and the time the last unblock forgives the client for
[ "$(http -A 'Mozilla/5.0 (compatible; SomeBot/1.0)')" = "200" ] || fail "a crawler the policy doesn't know is refused"
get / -A 'Mozilla/5.0 (compatible; TestBot/2.1; +http://testbot.example/bot.html)' >/dev/null
has "the fake crawler's score" "Counted: .*probe (2[5-9]|[3-9][0-9])" "$(ctl security explain "$CLIENT")"
wait_for 30 "the node to block a crawler that isn't who it says" refused
has "the fake crawler's decision" "^$CLIENT +block +probe +detection " "$(ctl security decisions)"
ctl security unblock "$CLIENT" >/dev/null
wait_for 10 "HAProxy's port to answer once unblocked" answers
echo "  ok: a client that says it is a crawler, from an address outside the crawler's published ranges, is blocked"

# Fingerprints: the same program from any address. curl with TLS 1.3 and
# curl held to TLS 1.2 greet the server differently - two fingerprints;
# one refused, the other still gets in. Then the same on TCP passed
# through, where HAProxy never ends TLS.
# Both by a name: whether a client names the server is part of how it
# greets it (JA3), whatever the name.
https() { curl -sk -m 5 -o /dev/null -w '%{http_code}' --resolve "site.example.net:${P_HTTPS}:127.0.0.1" "$@" "https://site.example.net:${P_HTTPS}/" || true; }
# The TCP passed through is asked for by its name, as the example wants.
pass() { curl -sk -m 5 -o /dev/null -w '%{http_code}' --resolve "files.example.net:${P_PASS}:127.0.0.1" "$@" "https://files.example.net:${P_PASS}/" || true; }
[ "$(https)" = "200" ] || fail "the TLS frontend doesn't answer"
[ "$(https --tls-max 1.2)" = "200" ] || fail "the TLS frontend doesn't answer TLS 1.2"
https >/dev/null
fps="$(ctl security fingerprints)"
[ "$(grep -Ec '^[0-9a-f]{32} ' <<<"$fps")" = 2 ] || fail "two fingerprints expected on the TLS frontend: $fps"
busy="$(awk '$1 ~ /^[0-9a-f]{32}$/ {print $1; exit}' <<<"$fps")" # the busiest first: TLS 1.3, seen twice
has "the busiest fingerprint's count" "^$busy +2 " "$fps"
out="$(ctl security fingerprint-block -for 1h -note "the test's curl" "$busy" 2>&1)" || fail "fingerprint-block: $out"
[ "$(https)" = "403" ] || fail "a refused fingerprint still gets in"
[ "$(https --tls-max 1.2)" = "200" ] || fail "another fingerprint was refused with it"
has "the refused fingerprint listed" "^$busy .* refused .*the test's curl" "$(ctl security fingerprints)"
if out="$(ctl security fingerprint-block nonsense 2>&1)"; then fail "refused a fingerprint that isn't one"; fi
ctl security fingerprint-unblock "$busy" >/dev/null || fail "fingerprint-unblock"
[ "$(https)" = "200" ] || fail "a fingerprint let in again is still refused"
# One published elsewhere, that no client here ever showed: listed while
# refused, gone from the list once let in again.
unseen=00000000000000000000000000000001
ctl security fingerprint-block "$unseen" >/dev/null || fail "fingerprint-block of one never seen"
has "the never-seen fingerprint listed as refused" "^$unseen +0 .* refused" "$(ctl security fingerprints)"
ctl security fingerprint-unblock "$unseen" >/dev/null || fail "fingerprint-unblock of one never seen"
if ctl security fingerprints | grep -q "^$unseen "; then fail "a fingerprint never seen stays listed once let in again"; fi
[ "$(pass)" = "200" ] || fail "TCP passed through doesn't reach the TLS frontend"
[ "$(curl -sk -m 5 -o /dev/null -w '%{http_code}' "https://127.0.0.1:${P_PASS}/" || true)" = "000" ] || fail "TCP passed through lets in a client that comes by address, without the service's name"
passed="$(ctl security fingerprints | awk '$1 ~ /^[0-9a-f]{32}$/ {print $1}' | grep -v "^$busy$" | while read -r fp; do
  grep -qx "$fp" <<<"$(awk '$1 ~ /^[0-9a-f]{32}$/ {print $1}' <<<"$fps")" || echo "$fp"; done)"
[ "$(wc -w <<<"$passed")" = 1 ] || fail "one more fingerprint expected for the TCP passed through, got: $passed"
ctl security fingerprint-block "$passed" >/dev/null || fail "fingerprint-block of the pass-through one"
[ "$(pass)" = "000" ] || fail "a refused fingerprint still gets through the TCP frontend"
[ "$(https)" = "200" ] || fail "refusing the pass-through fingerprint refused the TLS frontend's"
ctl security fingerprint-unblock "$passed" >/dev/null
[ "$(pass)" = "200" ] || fail "the pass-through fingerprint let in again is still refused"
echo "  ok: clients counted by TLS fingerprint - one refused whatever its address, another still in - on a frontend that ends TLS and on TCP passed through"

# What applications log: an application behind TCP passed through sees
# one client, the node. Its refused sign-ins, sent by syslog, are held
# against the client that had just connected to it - the node's own
# knowledge, not the line's.
{
  cat "$WORKDIR/haproxy.cfg"
  printf '\nlisten drive\n    mode tcp\n    bind :6691\n    # security\n'
  printf '    tcp-request connection track-sc2 src,ipmask(32,64) table janus_security\n'
  printf '    tcp-request connection reject if { sc2_get_gpt0 eq 1 }\n'
  printf '    server nas %s:%s\n' "$CLIENT" "$P_APP"
} > "$WORKDIR/haproxy-drive.cfg"
out="$(ctl haproxy apply-config "$WORKDIR/haproxy-drive.cfg" 2>&1)" || fail "apply-config with the application's listener: $out"
cat > "$WORKDIR/syslog.json" <<'JSON'
{"mode": "block", "detection": {"reports": {"over": 3}, "ban": ["10m", "1h"]},
 "syslog": {"sources": [
   {"name": "nas", "from": ["10.0.2.2"], "match": ["from \\[(?P<addr>[^\\]]+)\\] failed to (sign|log) in"], "within": "30s"}]}}
JSON
out="$(ctl security policy apply "$WORKDIR/syslog.json" 2>&1)" || fail "apply the policy that hears the application: $out"
unblocked=$SECONDS # about when the client was last unblocked by hand: forgiven for a minute and a half
listening() { ctl security status | grep -Eq "Syslog: +listening on :5514, UDP and TCP"; }
wait_for 20 "the node to listen for syslog" listening
wait_for 20 "HAProxy to answer with the application's listener" answers
# signin WORDS...: one connection to the application through the node.
signin() {
  local answer=""
  exec 3<>"/dev/tcp/127.0.0.1/${P_DRIVE}" || return 1
  echo "$*" >&3
  read -r -t 5 answer <&3 || true
  exec 3<&- 3>&-
  echo "$answer"
}
# heard: the source's lines read and matched, then those held against a
# client, against nobody for several clients, and with no client found.
heard() { ctl security status | awk '$1 == "nas" {print $2, $3, $4, $5, $6}'; }
heard_is() { [ "$(heard)" = "$1" ]; }
# expect_heard COUNTS WHAT: waits for the source's counts, and says what
# they were when they never came.
expect_heard() {
  local deadline=$((SECONDS + 15))
  until heard_is "$1"; do
    [ "$SECONDS" -lt "$deadline" ] || fail "$2 - not within 15s: heard \"$(heard)\", want \"$1\""
    sleep 1
  done
}
[ "$(signin good)" = "welcome" ] || fail "the application behind the node doesn't answer"
expect_heard "0 0 0 0 0" "nothing heard of a sign-in that went well"
# A line that names a client the node never saw isn't believed.
[ "$(signin named 203.0.113.50)" = "refused" ] || fail "the application didn't refuse"
expect_heard "1 1 0 0 1" "a line naming a stranger to be heard and held against nobody"
if ctl security decisions | grep -q "^203.0.113.50 "; then fail "a line made the node block an address it never saw"; fi
# Refused sign-ins, the application naming the node: each is held against
# the one client that had just connected. Past the threshold - once the
# client is no longer forgiven its last unblock - the node blocks it.
for _ in 1 2 3; do
  [ "$(signin bad)" = "refused" ] || fail "the application didn't refuse"
done
expect_heard "4 4 3 0 1" "three refused sign-ins held against the client"
answers || fail "blocked at three refused sign-ins: the threshold is more than three"
if [ $((SECONDS - unblocked)) -lt 95 ]; then sleep $((95 - (SECONDS - unblocked))); fi
[ "$(signin bad tcp)" = "refused" ] || fail "the application didn't refuse"
wait_for 20 "the node to block the client its application refused" refused
has "the decision made of the application's lines" "^$CLIENT +block +auth +syslog:nas .*a refused sign-in nas logged \\(the only client that connected to $CLIENT in the 30s before\\)" "$(ctl security decisions)"
expect_heard "5 5 4 0 1" "the line sent over TCP to be counted"
has "the event of a line held against a client" "security.heard" "$(timeout 5 "$CTL_BIN" -endpoint "127.0.0.1:${P_GRPC}" -ca "$WORKDIR/ca.crt" -cert "$WORKDIR/admin.crt" -key "$WORKDIR/admin.key" system events 2>&1 || true)"
ctl version >/dev/null || fail "the API doesn't answer a client blocked for refused sign-ins"
ctl security unblock "$CLIENT" >/dev/null
wait_for 10 "HAProxy's port to answer once unblocked" answers
# A sender the policy doesn't name is not read.
sed -e 's/"from": \["10.0.2.2"\]/"from": ["192.0.2.20"]/' "$WORKDIR/syslog.json" > "$WORKDIR/syslog-other.json"
grep -q '"from": \["192.0.2.20"\]' "$WORKDIR/syslog-other.json" || fail "the policy's sender wasn't replaced"
out="$(ctl security policy apply "$WORKDIR/syslog-other.json" 2>&1)" || fail "apply the policy that names another sender: $out"
[ "$(signin bad)" = "refused" ] || fail "the application didn't refuse"
strangers() { ctl security status | grep -Eq "Syslog: .*; [1-9][0-9]* line\\(s\\) of senders no source names"; }
wait_for 10 "a line from a sender no source names to be left unread" strangers
heard_is "5 5 4 0 1" || fail "a line from a sender the policy doesn't name was read: $(heard)"
echo "  ok: an application's refused sign-ins, sent by syslog, are held against the client that had just connected to it - blocked past the threshold; a line that names a stranger, or comes from one, changes nothing"

# Behind the PROXY protocol. Through the example's pair - a TCP frontend
# that hands its clients to an HTTP one with their address in a PROXY
# header - what the client does is counted by the frontend behind, whose
# lines are session rules. Then the test plays the proxy itself, on the
# bind it added to that frontend, and names clients that aren't its own
# address: the node counts and blocks the client the header names, and
# HAProxy refuses it - the kernel can't, it only ever sees the proxy,
# which still gets in with its other clients.
# shared PATH [NAME]: a request to the shared port, for a name.
shared() {
  local name="${2:-site.example.net}"
  curl -sk -m 5 -o /dev/null -w '%{http_code}' --resolve "$name:${P_SHARED}:127.0.0.1" "https://$name:${P_SHARED}$1" || true
}
[ "$(shared /)" = "200" ] || fail "the frontend behind the PROXY protocol doesn't answer through the one in front of it"
[ "$(shared / files.example.net)" = "200" ] || fail "the shared port doesn't pass the other name's TLS through"
# Nothing of the client's earlier probes is left in HAProxy's minute: the
# one sent now, through the pair only, is what shows.
probes_of() { ctl security explain "$1" | sed -n 's/^Counted: .*probe \([0-9][0-9]*\).*/\1/p'; }
no_probes() { [ -z "$(probes_of "$CLIENT")" ]; }
wait_for 70 "what HAProxy counted of the client's earlier probes to be over" no_probes
# A name the test's configuration leaves out of the count: what its
# clients do isn't held against them.
[ "$(shared /.env private.example.net)" = "200" ] || fail "the name left out of the count doesn't answer"
no_probes || fail "a probe for a name left out of the count was counted: $(ctl security explain "$CLIENT")"
shared /.env >/dev/null
[ -n "$(probes_of "$CLIENT")" ] || fail "a probe through the pair isn't counted against its client: $(ctl security explain "$CLIENT")"
# proxied CLIENT PATH: one request to the frontend behind, as the proxy in
# front of the node sends it - a PROXY header that names CLIENT, then the
# request. The answer's status; 000 when the node closed without one.
proxied() {
  python3 - "$P_PROXY" "$1" "$NODE" "$2" <<'PROXIED' || true
import socket, sys
port, client, node, path = int(sys.argv[1]), sys.argv[2], sys.argv[3], sys.argv[4]
code = "000"
try:
    with socket.create_connection(("127.0.0.1", port), timeout=5) as c:
        c.sendall(("PROXY TCP4 %s %s 40000 8444\r\nGET %s HTTP/1.1\r\nHost: site.example.net\r\nConnection: close\r\n\r\n" % (client, node, path)).encode())
        answer = c.recv(64)
        if answer.startswith(b"HTTP/1."):
            code = answer.split()[1].decode()
except OSError:
    pass
print(code)
PROXIED
}
named=192.0.2.77 # a client of the proxy, and another
other=192.0.2.78
[ "$(proxied "$named" /)" = "200" ] || fail "the frontend behind the PROXY protocol doesn't answer the proxy"
for _ in 1 2 3 4 5 6; do proxied "$named" /.env >/dev/null; done
has "the score of the client the PROXY header names" "Counted: .*probe [1-9]" "$(ctl security explain "$named")"
named_blocked() { ctl security decisions | grep -Eq "^$named +block +probe +detection "; }
wait_for 20 "the node to block the client the PROXY header names" named_blocked
if ctl security decisions | grep -q "^$CLIENT "; then fail "the proxy was judged for what its client did"; fi
named_gets() { [ "$(proxied "$named" /)" = "$1" ]; }
wait_for 10 "HAProxy to refuse the blocked client behind the proxy" named_gets 000
[ "$(proxied "$other" /)" = "200" ] || fail "another client of the same proxy is refused with the blocked one"
answers || fail "the proxy itself is refused: only its client was blocked"
ctl security unblock "$named" >/dev/null
wait_for 10 "the client behind the proxy to get in again once unblocked" named_gets 200
echo "  ok: behind the PROXY protocol the client the header names is the one counted and blocked - refused by HAProxy, while the proxy and its other clients still get in"

# An operator's firewall ruleset replaces every table but the module's,
# and may not use its name.
out="$(ctl security block -force -for 1h "$CLIENT" 2>&1)" || fail "block: $out"
ctl security block -for 2h -note kept 198.51.100.77 >/dev/null || fail "block a second address"
wait_for 10 "HAProxy's port to be refused" refused
printf 'table inet filter {\n\tchain input {\n\t\ttype filter hook input priority filter; policy accept;\n\t}\n}\n' > "$WORKDIR/ruleset.nft"
out="$(ctl network firewall apply -timeout 30s "$WORKDIR/ruleset.nft" 2>&1)" || fail "firewall apply: $out"
has "the firewall's confirmation" "confirmed over a new connection" "$out"
refused || fail "an operator's firewall ruleset removed the security rules"
printf 'table inet janus_security {\n}\n' > "$WORKDIR/taken.nft"
if out="$(ctl network firewall check "$WORKDIR/taken.nft" 2>&1)"; then fail "a ruleset may use the module's table name"; fi
has "the reserved name" "janus_security is janusd's own table name" "$out"
echo "  ok: a firewall ruleset leaves the module's table in place, and can't take its name"

# After a reboot: the mode, the decisions with what is left of them.
boots="$(grep -ac "J A N U S" "$LOG" || true)"
ctl system reboot >/dev/null || fail "reboot"
deadline=$((SECONDS + TIMEOUT + 30))
until [ "$(grep -ac "J A N U S" "$LOG" || true)" -gt "$boots" ] && ctl version >/dev/null 2>&1; do
  [ "$SECONDS" -lt "$deadline" ] || fail "the node didn't come back"
  sleep 2
done
grep -aq "security: rules loaded, mode block, 2 decision(s)" "$LOG" || fail "the rules weren't loaded at boot with the two decisions"
out="$(ctl security decisions)"
has "the kept decision" "^198.51.100.77 +block +manual .*kept" "$out"
has "the client's decision" "^$CLIENT +block " "$out"
refused || fail "HAProxy's port answers a blocked address after the reboot"
ctl security unblock "$CLIENT" >/dev/null
wait_for 20 "HAProxy's port to answer once unblocked" answers
echo "  ok: after a reboot, the mode and the decisions are back"

# A big list on a small node, the metrics scraped and the firewall read by
# many at once: each used to read every element of the module's sets, tens
# of megabytes a reading, and a node of 512 MiB went down (2027-01-02).
python3 -c 'for i in range(50000): print("%d.%d.%d.%d" % (11 + i % 89, i // 251 % 251, i % 251, 1 + i % 199))' > "$WORKDIR/lists/big.txt"
cat > "$WORKDIR/big.json" <<JSON
{"mode": "observe", "lists": [{"name": "big", "url": "http://$CLIENT:$P_LIST/big.txt", "allow_private": true}]}
JSON
out="$(ctl security policy apply "$WORKDIR/big.json" 2>&1)" || fail "apply the big list: $out"
big_loaded() { ctl security lists | awk '$1 == "big" && $3 > 40000 {found = 1} END {exit !found}'; }
wait_for 60 "the big list" big_loaded
scrape() { curl -s -m 20 "http://127.0.0.1:${P_METRICS}/metrics"; }
began=$SECONDS
pids=()
for i in $(seq 1 16); do
  scrape > "$WORKDIR/scrape.$i" &
  pids+=($!)
  ctl network firewall status > "$WORKDIR/live.$i" 2>&1 &
  pids+=($!)
done
for pid in "${pids[@]}"; do wait "$pid" || fail "a scrape or a reading of the firewall failed with the big list loaded"; done
echo "  16 scrapes and 16 readings of the firewall at once: $((SECONDS - began)) s"
m="$(scrape)"
has "no process killed for lack of memory" '^janus_kernel_oom_kills_total 0$' "$m"
if grep -q 'janus_firewall_set_elements{.*table="janus_security"' <<<"$m"; then fail "the metrics read the module's own sets"; fi
grep -q "table inet janus_security" "$WORKDIR/live.1" || fail "the live ruleset doesn't show the module's table: $(head -5 "$WORKDIR/live.1")"
[ "$(wc -c < "$WORKDIR/live.1")" -lt 100000 ] || fail "the live ruleset reads the module's own sets"
answers || fail "HAProxy doesn't answer with the big list loaded"
if grep -aq "Out of memory" "$LOG"; then fail "the kernel killed a process for lack of memory"; fi
echo "  ok: fifty thousand addresses in a list, the metrics and the firewall read by many at once - nothing killed for lack of memory"
out="$(ctl security policy apply "$WORKDIR/block.json" 2>&1)" || fail "apply the blocking policy again: $out"

# The policy removed: the module off, nothing refused.
ctl security block -force "$CLIENT" >/dev/null || fail "block"
wait_for 10 "HAProxy's port to be refused" refused
out="$(ctl security policy remove 2>&1)" || fail "policy remove: $out"
has "the removal confirmed" "confirmed over a new connection" "$out"
wait_for 10 "HAProxy's port to answer with the module off" answers
has "the module off" "Mode: +off" "$(ctl security status)"
has "the verdict with the module off" "the module is off" "$(ctl security explain "$CLIENT")"
echo "  ok: without a policy the module is off and refuses nothing"

if grep -aq "avc:.*denied" "$LOG"; then
  grep -a "avc:.*denied" "$LOG" | sort | uniq -c >&2
  fail "AVC denials under enforcing"
fi
echo "Security test OK: a policy on trial and confirmed, an address blocked in the kernel with the API left open, expiry, observe mode, lists fetched and refreshed with their credentials kept on the node, an unconfirmed policy reverted, probes detected and blocked by the node itself with a growing block, an AI crawler denied, a fake crawler blocked, TLS fingerprints counted and refused, an application's refused sign-ins held against its client, a client behind the PROXY protocol counted and refused by HAProxy, the firewall's ruleset beside it, everything back after a reboot, a list of fifty thousand addresses read around, zero AVC denials"
