#!/usr/bin/env bash
# Proves the waf extension (docs/guide/waf-extension.md) on a real node
# built with it, the security extension and nftables: UEFI, SELinux
# enforcing.
#
# Without a policy the engine doesn't run and nothing is inspected. A
# broken policy is refused with what is wrong - a rule of its own by the
# engine itself, in its words. With the documented lines in haproxy.cfg:
# in detect mode an attack goes through, the engine logs it and the node
# tells the request that would be refused (janusctl haproxy waf matches);
# in block
# mode it is refused (403) - an injection in the query, one in a POST's
# body, a scanner's User-Agent - on the paths the policy names, and only
# there; a rule of the policy's own refuses, a rule taken out no longer
# does; a policy that inspects POST only lets a GET through. The engine
# stopped, a request goes on at once - or is refused (503) when the policy
# says deny - and only on the paths inspected. What the engine holds
# against requests counts against their client, which the security
# extension then refuses in the kernel. The node counts what was matched
# and refused, in its status and its metrics, and says of a number in
# exclude that it names no rule. Off, nothing is sent and the
# engine stops. The policy survives a reboot. No AVC denial.
#
# Usage: hack/qemu-waf-test.sh <disk.img> <janusctl-bin>
set -euo pipefail
# shellcheck source=state-read.sh
. "$(dirname "$0")/state-read.sh"

export PATH="$PATH:/usr/sbin:/sbin"

SRC_DISK="${1:?usage: $0 <disk.img> <janusctl-bin>}"
CTL_BIN="${2:?usage: $0 <disk.img> <janusctl-bin>}"
TIMEOUT="${QEMU_WAF_TIMEOUT:-60}"
P_HTTP="${QEMU_WAF_HTTP_PORT:-$((18491 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_GRPC="${QEMU_WAF_GRPC_PORT:-$((18492 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_SCORED="${QEMU_WAF_SCORED_PORT:-$((18493 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
P_METRICS="${QEMU_WAF_METRICS_PORT:-$((18494 + ${JANUS_TEST_PORT_OFFSET:-0}))}"
CLIENT=10.0.2.2 # what the node sees every connection of this test come from

OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"

WORKDIR="$(mktemp -d)"
QEMU_PID=""
cleanup() {
  [ -n "$QEMU_PID" ] && kill "$QEMU_PID" 2>/dev/null || true
  if [ "${QEMU_WAF_KEEP:-}" = 1 ]; then echo "kept $WORKDIR" >&2; else rm -rf "$WORKDIR"; fi
}
trap cleanup EXIT
LOG="$WORKDIR/boot.log"
fail() {
  echo "WAF test FAILED: $*" >&2
  [ -f "$LOG" ] && { echo "--- console output (last lines) ---" >&2; tail -80 "$LOG" >&2; }
  exit 1
}

DISK="$WORKDIR/disk.img"
cp "$SRC_DISK" "$DISK"
cp "$OVMF_VARS_TEMPLATE" "$WORKDIR/OVMF_VARS.fd"
qemu-system-x86_64 -accel kvm -accel tcg \
  -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
  -drive if=pflash,format=raw,file="$WORKDIR/OVMF_VARS.fd" \
  -drive file="$DISK",format=raw,if=virtio \
  -nographic -display none -m 768M \
  -netdev "user,id=net0,hostfwd=tcp::${P_HTTP}-:8080,hostfwd=tcp::${P_GRPC}-:9505,hostfwd=tcp::${P_SCORED}-:8081,hostfwd=tcp::${P_METRICS}-:10056" \
  -device virtio-net-pci,netdev=net0 \
  -serial file:"$LOG" </dev/null &
QEMU_PID=$!

# code PATH [curl args...]: the status of one request to the web frontend;
# by a name, as a browser comes - the rule set scores a numeric Host.
code() { curl -s -m 5 -o /dev/null -w '%{http_code}' --resolve "shop.example.test:${P_HTTP}:127.0.0.1" "${@:2}" "http://shop.example.test:${P_HTTP}$1" || true; }
scored() { curl -s -m 5 -o /dev/null -w '%{http_code}' --resolve "shop.example.test:${P_SCORED}:127.0.0.1" "${@:2}" "http://shop.example.test:${P_SCORED}$1" || true; }
SQLI="id=1 UNION SELECT username,password FROM users"
XSS="comment=<script>alert(document.cookie)</script>"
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
is() { [ "$(code "${@:2}")" = "$1" ]; } # is STATUS PATH [curl args...]
wait_for "$TIMEOUT" "HAProxy to answer" is 200 /
wait_for "$TIMEOUT" "janusd to listen" grep -aq "listening on .* (mTLS required)" "$LOG"

state_pki "$DISK" "$WORKDIR" || fail "couldn't extract the node's pki/ from STATE"
ctl() { "$CTL_BIN" -endpoint "127.0.0.1:${P_GRPC}" -ca "$WORKDIR/ca.crt" -cert "$WORKDIR/admin.crt" -key "$WORKDIR/admin.key" "$@"; }
has() { # has DESCRIPTION PATTERN TEXT
  grep -Eq -- "$2" <<<"$3" || fail "$1 (no match for $2 in: $3)"
}
apply() { # apply DESCRIPTION JSON
  printf '%s\n' "$2" > "$WORKDIR/policy.json"
  out="$(ctl haproxy waf apply "$WORKDIR/policy.json" 2>&1)" || fail "$1: $out"
}
# The engine starts within two seconds of its first policy, and HAProxy
# checks it every second: running, then reached.
running() { ctl haproxy waf status | grep -Eq "State: +running"; }
reached() { running && ctl haproxy waf status | grep -Eq "Reached: +yes"; }

out="$(ctl haproxy waf status)"
has "the extension before any policy" "State: +stopped" "$out"
has "the extension before any policy" "Mode: +off" "$out"
has "the extension before any policy" "Saved: +no" "$out"
has "the engine's versions" "Engine: +coraza-spoa v[0-9.]+, OWASP Core Rule Set [0-9.]+" "$out"
has "the engine waits for a policy" "waf +waiting" "$(ctl system services)"
echo "  ok: the extension is there and off - its engine waits for a policy"

# A broken policy says what is wrong; a rule of its own, in the engine's
# words.
printf '{"mode": "blok", "paranoia": 9, "inspect": {"paths": ["login"]}}\n' > "$WORKDIR/bad.json"
if out="$(ctl haproxy waf check "$WORKDIR/bad.json" 2>&1)"; then fail "a broken policy passed the check"; fi
has "the mode's complaint" 'mode "blok": off, detect or block' "$out"
has "the paranoia's complaint" "paranoia 9: 1 to 4" "$out"
has "the path's complaint" 'path "login"' "$out"
printf '{"mode": "block", "directives": ["SecBogusDirective on"]}\n' > "$WORKDIR/bad.json"
if out="$(ctl haproxy waf apply "$WORKDIR/bad.json" 2>&1)"; then fail "a rule the engine can't read was applied"; fi
has "the engine's own complaint" "the engine refuses the rules: .*secbogusdirective" "$out"
printf '{"mode": "block", "directives": ["SecRuleEngine Off"]}\n' > "$WORKDIR/bad.json"
if out="$(ctl haproxy waf apply "$WORKDIR/bad.json" 2>&1)"; then fail "a policy that sets the engine's mode itself was applied"; fi
has "what the node sets itself" "the node sets that itself" "$out"
has "nothing saved" "Saved: +no" "$(ctl haproxy waf status)"
echo "  ok: a broken policy is refused with what is wrong - a rule of its own by the engine itself"

# The example the docs show, its backend replaced by an answer of
# HAProxy's own: this node has no server behind it.
sed -e 's|^    default_backend app$|    http-request return status 200 content-type text/plain string "ok\\n"|' \
  "$(dirname "$0")/../examples/waf/haproxy.cfg" > "$WORKDIR/haproxy.cfg"
[ "$(grep -c 'http-request return status 200' "$WORKDIR/haproxy.cfg")" = 2 ] || fail "the example's default_backend lines weren't found"
out="$(ctl haproxy apply-config "$WORKDIR/haproxy.cfg" 2>&1)" || fail "apply-config with the waf's lines: $out"
wait_for 20 "HAProxy to answer with the waf's lines" is 200 /
has "the lines the node gives" "filter spoe engine coraza config /etc/haproxy/janus-waf.spoe" "$(ctl haproxy waf lines)"
has "the frontends with the lines" "with the waf's lines: web, scored" "$(ctl haproxy waf status)"
is 200 /login -G --data-urlencode "$SQLI" || fail "something is inspected without a policy"
echo "  ok: with the documented lines and no policy, nothing is inspected"

# Detect: an attack goes through, and the engine says what it saw.
apply "the policy in detect mode" '{"mode": "detect", "inspect": {"paths": ["/login", "/admin"]}}'
has "the applied policy" "the policy is applied" "$out"
wait_for 30 "HAProxy to reach the engine" reached
out="$(ctl haproxy waf status)"
has "the mode" "Mode: +detect" "$out"
has "the state" "State: +running" "$out"
has "what is inspected" "Inspected: +requests under /admin, /login" "$out"
is 200 /login -G --data-urlencode "$SQLI" || fail "detect mode refuses"
logged() { ctl system logs waf 2>/dev/null | grep -q "Inbound Anomaly Score Exceeded"; }
wait_for 10 "the engine to log what it saw" logged
has "the engine's log names the rule set" "OWASP_CRS" "$(ctl system logs waf)"
# What the node makes of it: the request, the rules that matched it, and
# what block mode would have done.
matched() { ctl haproxy waf matches 2>/dev/null | grep -Eq "would be refused · score [0-9]+ +/login\?id=1"; }
wait_for 10 "the node to tell the request the engine matched" matched
has "the rule that matched it" "^ +942100 +SQL Injection" "$(ctl haproxy waf matches)"
has "the rules, ranked" "^942100 +[0-9]+ +[0-9]+ +[1-9]" "$(ctl haproxy waf matches -rules)"
has "what was matched, in the status" "Matched: +[1-9][0-9]* rule matches, 0 requests refused, [1-9]" "$(ctl haproxy waf status)"
echo "  ok: in detect mode an attack goes through, the engine logs it and the node tells the request that would be refused, with its rules"
# The engine's log counts in seconds: what is matched from here on is
# after the next change of policy, never in its second.
sleep 1

# Block: refused on the paths the policy names, and only there.
apply "the policy in block mode" '{"mode": "block", "inspect": {"paths": ["/login", "/admin"]}}'
wait_for 20 "an injection to be refused" is 403 /login -G --data-urlencode "$SQLI"
is 200 "/login?user=alice" || fail "a normal request is refused"
is 403 /admin/comment -d "name=alice" --data-urlencode "$XSS" || fail "an injection in a POST's body isn't refused"
is 200 /admin/comment -d "name=alice&comment=nice+shoes" || fail "a normal POST is refused"
is 403 /login -A "sqlmap/1.8.2#stable (https://sqlmap.org)" || fail "a scanner's User-Agent isn't refused"
is 200 /shop -G --data-urlencode "$SQLI" || fail "a path the policy doesn't name is inspected"
# The node tells them refused, marks where the policy changed, and counts
# them - in its status and in its metrics.
refused_seen() { ctl haproxy waf matches 2>/dev/null | grep -Eq " {2}refused · score [0-9]+ +/login"; }
wait_for 10 "the node to tell a refused request" refused_seen
out="$(ctl haproxy waf matches)"
has "the scanner's rule" "^ +913100 +Found User-Agent" "$out"
has "where the policy changed" "^--- the policy changed here .*judged by the one before" "$out"
has "only the requests one rule matched" "would be refused" "$(ctl haproxy waf matches -rule 942100)"
if grep -q "913100" <<<"$(ctl haproxy waf matches -rule 941100)"; then fail "matches -rule shows the requests of other rules"; fi
has "refusals counted" "Matched: +[0-9]+ rule matches, [1-9][0-9]* requests refused, [1-9]" "$(ctl haproxy waf status)"
METRICS="$(curl -fsS -m 5 "http://127.0.0.1:${P_METRICS}/metrics")" || fail "no metrics on :10056"
has "the mode's metric" '^janus_waf_mode 2$' "$METRICS"
has "the engine's metrics" '^janus_waf_engine_running 1$' "$METRICS"
has "the engine's metrics" '^janus_waf_engine_reached 1$' "$METRICS"
has "the refusals' metric" '^janus_waf_requests_total\{result="refused"\} [1-9]' "$METRICS"
has "the detections' metric" '^janus_waf_requests_total\{result="detected"\} [1-9]' "$METRICS"
has "the matches' metric" '^janus_waf_rule_matches_total [1-9]' "$METRICS"
echo "  ok: in block mode an injection in the query, one in a POST's body and a scanner are refused - on the paths the policy names, and only there -, told and counted by the node"

# A rule of the policy's own, a rule taken out, and methods.
apply "a rule of the policy's own" '{"mode": "block", "inspect": {"paths": ["/login"]}, "directives": ["SecRule REQUEST_URI \"@beginsWith /login/private\" \"id:1000001,phase:1,deny,status:403,msg:'"'"'ours'"'"'\""]}'
wait_for 20 "the policy's own rule to refuse" is 403 /login/private/x
is 200 /login/public || fail "the policy's own rule refuses what it doesn't name"
is 403 /login -A "sqlmap/1.8.2#stable (https://sqlmap.org)" || fail "the scanner isn't refused any more"
# 913100: the rule that knows scanners by their User-Agent.
# 913999 names no rule: said, and the policy applied all the same.
apply "a rule taken out" '{"mode": "block", "inspect": {"paths": ["/login"]}, "exclude": [913100, 913999]}'
has "a number that names no rule" "exclude: 913999 names no rule of the OWASP Core Rule Set [0-9.]+: nothing is taken out for it" "$out"
wait_for 20 "the rule taken out to let the scanner through" is 200 /login -A "sqlmap/1.8.2#stable (https://sqlmap.org)"
is 403 /login -G --data-urlencode "$SQLI" || fail "taking one rule out let an injection through"
apply "POST only" '{"mode": "block", "inspect": {"paths": ["/login"], "methods": ["POST"]}}'
wait_for 20 "a GET to go uninspected" is 200 /login -G --data-urlencode "$SQLI"
is 403 /login -d "name=alice" --data-urlencode "$XSS" || fail "a POST isn't inspected"
echo "  ok: a rule of the policy's own refuses, a rule taken out no longer does, and a policy that inspects POST only lets a GET through"

# The engine stopped: a request goes on at once, or is refused when the
# policy says deny - on the paths inspected only.
apply "block, pass on error" '{"mode": "block", "inspect": {"paths": ["/login"]}}'
wait_for 20 "an injection to be refused again" is 403 /login -G --data-urlencode "$SQLI"
ctl system service stop waf >/dev/null || fail "stopping the engine"
unreached() { ctl haproxy waf status | grep -Eq "Reached: +no"; }
wait_for 20 "HAProxy to see the engine gone" unreached
has "the state without its engine" "State: +error" "$(ctl haproxy waf status)"
start=$(date +%s%N)
is 200 /login -G --data-urlencode "$SQLI" || fail "with the engine stopped and on_error pass, a request is refused"
took=$(( ($(date +%s%N) - start) / 1000000 ))
[ "$took" -lt 400 ] || fail "a request waited ${took} ms for an engine HAProxy knows is gone"
# HAProxy counts what it let through without a verdict, and the node says
# so: the engine's own log can't.
unjudged() { ctl haproxy waf status | grep -Eq "Not judged: +[1-9]"; }
wait_for 10 "the node to count the request the engine didn't judge" unjudged
has "what became of it" "Not judged: +[1-9][0-9]* inspected requests .*they went on, uninspected \(on_error pass\)" "$(ctl haproxy waf status)"
apply "deny on error" '{"mode": "block", "inspect": {"paths": ["/login"]}, "on_error": "deny"}'
# The apply starts the engine again: stopped once more for the test.
wait_for 30 "HAProxy to reach the engine again" reached
ctl system service stop waf >/dev/null || fail "stopping the engine"
wait_for 20 "HAProxy to see the engine gone" unreached
is 503 "/login?user=alice" || fail "with the engine stopped and on_error deny, a request goes on: $(code "/login?user=alice")"
is 200 /shop || fail "a path that isn't inspected is refused when the engine is gone"
# Counted across the reload the change of on_error made, with the one
# that went on before it.
has "the count across HAProxy's reload" "Not judged: +([2-9]|[1-9][0-9]+) inspected requests .*they got a 503 \(on_error deny\)" "$(ctl haproxy waf status)"
has "the metric" '^janus_waf_unjudged_requests_total ([2-9]|[1-9][0-9]+)$' "$(curl -fsS -m 5 "http://127.0.0.1:${P_METRICS}/metrics")"
has "what matches says of it" "weren't judged in time" "$(ctl haproxy waf matches 2>&1)"
ctl system service start waf >/dev/null || fail "starting the engine"
wait_for 30 "HAProxy to reach the engine again" reached
is 200 "/login?user=alice" || fail "the engine back, a normal request is refused"
is 403 /login -G --data-urlencode "$SQLI" || fail "the engine back, an injection goes through"
echo "  ok: the engine stopped, a request goes on at once - or is refused (503) when the policy says deny -, on the inspected paths only, and the node counts what wasn't judged"

# With the security extension: what the engine holds against requests
# counts against their client, refused in the kernel past the threshold.
printf '{"mode": "block", "detection": {"probes": {"over": 30}, "ban": ["10m", "1h"]}}\n' > "$WORKDIR/security.json"
out="$(ctl security policy apply "$WORKDIR/security.json" 2>&1)" || fail "the security policy: $out"
apply "detect, every path" '{"mode": "detect", "inspect": {"paths": ["/"]}}'
wait_for 30 "HAProxy to reach the engine" reached
sleep 2
[ "$(scored /catalog -G --data-urlencode "$SQLI")" = 200 ] || fail "detect mode refuses on the scored frontend"
[ "$(scored /catalog -G --data-urlencode "$SQLI")" = 200 ] || fail "detect mode refuses on the scored frontend"
has "the client's score" "Counted: .*probe [1-9]" "$(ctl security explain "$CLIENT")"
blocked() { [ "$(scored /)" = "000" ]; }
wait_for 30 "the node to block the client the engine scored" blocked
has "the security extension's decision" "^$CLIENT +block +probe +detection " "$(ctl security decisions)"
ctl version >/dev/null || fail "the API doesn't answer a client blocked for what the engine scored"
ctl security unblock "$CLIENT" >/dev/null
wait_for 10 "HAProxy's port to answer once unblocked" is 200 /shop
out="$(ctl security policy remove 2>&1)" || fail "removing the security policy: $out"
echo "  ok: two attacks the engine scored - in detect mode, refusing nothing itself - and the security extension refuses their client in the kernel"

# Off: nothing is sent, the engine stops; the policy is kept.
apply "off" '{"mode": "off", "inspect": {"paths": ["/login"]}}'
wait_for 20 "an injection to go through with the policy off" is 200 /login -G --data-urlencode "$SQLI"
out="$(ctl haproxy waf status)"
has "off" "Mode: +off" "$out"
has "kept" "Saved: +yes" "$out"
stopped() { ctl system services | grep -Eq "^waf +(stopped|waiting)"; }
wait_for 10 "the engine to stop" stopped
has "the saved policy" '"mode": "off"' "$(ctl haproxy waf get)"
echo "  ok: off, nothing is sent and the engine stops - the policy is kept"

# After a reboot: the policy, the engine, the refusals.
apply "block before the reboot" '{"mode": "block", "inspect": {"paths": ["/login"]}}'
wait_for 30 "an injection to be refused" is 403 /login -G --data-urlencode "$SQLI"
boots="$(grep -ac "J A N U S" "$LOG" || true)"
ctl system reboot >/dev/null || fail "reboot"
deadline=$((SECONDS + TIMEOUT + 30))
until [ "$(grep -ac "J A N U S" "$LOG" || true)" -gt "$boots" ] && ctl version >/dev/null 2>&1; do
  [ "$SECONDS" -lt "$deadline" ] || fail "the node didn't come back"
  sleep 2
done
grep -aq "waf: policy loaded, mode block" "$LOG" || fail "the policy wasn't loaded at boot"
wait_for 40 "an injection to be refused after the reboot" is 403 /login -G --data-urlencode "$SQLI"
is 200 "/login?user=alice" || fail "a normal request is refused after the reboot"
echo "  ok: after a reboot the policy is back, and the engine with it"

# The policy removed: nothing inspected.
out="$(ctl haproxy waf remove 2>&1)" || fail "removing the policy: $out"
wait_for 20 "an injection to go through without a policy" is 200 /login -G --data-urlencode "$SQLI"
has "no policy" "Saved: +no" "$(ctl haproxy waf status)"
echo "  ok: without a policy nothing is inspected"

if grep -aq "avc:.*denied" "$LOG"; then
  grep -a "avc:.*denied" "$LOG" | sort | uniq -c >&2
  fail "AVC denials under enforcing"
fi
echo "WAF test OK: off until a policy says otherwise; a broken policy refused, its rules by the engine itself; detect logs and lets through, block refuses on the paths the policy names and only there; the policy's own rules, rules taken out, methods; the engine stopped, pass or deny as the policy says; the engine's score counted by the security extension; off; a reboot; zero AVC denials"
