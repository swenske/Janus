#!/usr/bin/env bash
# Proves a Controller of a published release updates directly to this
# tree's, as its operator would: that release's image from Docker Hub, the
# compose.yaml its documentation gave, its own updater doing the work -
# and with something to lose in its data directory:
#
#   1. on the release: an administrator, an operator, an API token, a fleet
#      (its issuing key sealed with the master key, kept in its own
#      volume), an enrollment token, and a real node of the same release -
#      its published image under QEMU - added by its pairing code;
#   2. where that compose.yaml's updater lacks the capabilities its backup
#      needs (#818: the documentation from v2026.10.07-3 until v2026.12.09),
#      they are added, as docs/guide/updates.md says to do first;
#   3. the update, asked from the Controller's own API: this tree's image
#      runs, pinned in .env to its digest;
#   4. every account signs in, the token still opens the API, the fleet is
#      the same, the enrollment token is there, the identity CA is the one
#      nodes check the Controller with - and the node, still on its
#      release, answers through the updated Controller.
#
# The nodes' side is hack/qemu-lifecycle-upgrade-from-release-test.sh.
#
# Usage: hack/controller-update-from-release-test.sh <release>
# Needs Docker, python3, QEMU and OVMF; downloads the release's image and
# its janus-kvm.qcow2.
set -euo pipefail

RELEASE="${1:?usage: $0 <release>}"
GITHUB="https://github.com/${GITHUB_REPOSITORY:-swenske/Janus}/releases/download/$RELEASE"
ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
PROJECT=janus-update-from-$$
NEW=v2099.01.01 # newer than any release
PASSWORD=update-from-release-pw
OPERATOR_PASSWORD=update-from-operator-pw
OVMF_CODE="${OVMF_CODE:-/usr/share/OVMF/OVMF_CODE_4M.fd}"
OVMF_VARS_TEMPLATE="${OVMF_VARS_TEMPLATE:-/usr/share/OVMF/OVMF_VARS_4M.fd}"
[ -f "$OVMF_CODE" ] || { echo "OVMF firmware not found at $OVMF_CODE (package: ovmf)" >&2; exit 1; }

# Free ports below the kernel's ephemeral range (controller-self-update-
# test.sh says why), all different.
read -r REG_PORT GH_PORT MAIN_PORT REGISTER_PORT NODE_API NODE_PAIR < <(python3 -c '
import random, socket
held = []
while len(held) < 6:
    s = socket.socket()
    try:
        s.bind(("127.0.0.1", random.randint(20000, 32000)))
        held.append(s)
    except OSError:
        s.close()
print(*(s.getsockname()[1] for s in held))')
REPO=localhost:$REG_PORT/janus-controller

QEMU_PID="" GH_PID=""
compose() { docker compose -p "$PROJECT" --project-directory "$WORK" -f "$WORK/compose.yaml" "$@"; }
cleanup() {
	set +e
	[ -n "$QEMU_PID" ] && kill "$QEMU_PID" 2>/dev/null
	[ -n "$GH_PID" ] && kill "$GH_PID" 2>/dev/null
	[ -f "$WORK/compose.yaml" ] && compose down -v --remove-orphans >/dev/null 2>&1
	docker rm -f -v "$PROJECT-registry" >/dev/null 2>&1
	docker images --digests --format '{{.Repository}} {{.Tag}} {{.Digest}}' |
		awk -v r="$REPO" '$1 == r { if ($2 != "<none>") print $1 ":" $2; if ($3 != "<none>") print $1 "@" $3 }' |
		xargs -r docker rmi >/dev/null 2>&1
	rm -rf "$WORK"
}
trap cleanup EXIT
trap 'echo "controller-update-from-release-test: line $LINENO: $BASH_COMMAND failed" >&2' ERR
fail() {
	echo "Controller update-from-release test FAILED ($RELEASE): $*" >&2
	[ -f "$WORK/compose.yaml" ] && compose logs --no-color --tail 40 >&2
	[ -f "$WORK/console.log" ] && { echo "--- node ---" >&2; tail -15 "$WORK/console.log" >&2; }
	exit 1
}
wait_for() { # wait_for WHAT SECONDS COMMAND...
	local what=$1 deadline=$((SECONDS + $2))
	shift 2
	until "$@" >/dev/null 2>&1; do
		[ "$SECONDS" -lt "$deadline" ] || fail "timed out waiting for $what"
		sleep 1
	done
}
json() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }

echo "== this tree's image, $RELEASE's image and node"
docker run -d --name "$PROJECT-registry" -p "127.0.0.1:$REG_PORT:5000" registry:2 >/dev/null
make -s -C "$ROOT" dashboard-image VERSION="$NEW" DASHBOARD_IMAGE="$REPO:$NEW" >"$WORK/build.log" 2>&1 || { tail -30 "$WORK/build.log" >&2; fail "building this tree's image"; }
docker push -q "$REPO:$NEW" >/dev/null
NEW_IMAGE="$REPO:$NEW@$(docker inspect --format '{{index .RepoDigests 0}}' "$REPO:$NEW" | sed 's/.*@//')"
docker rmi "$REPO:$NEW" >/dev/null # the updater pulls it itself
curl -fsSL --retry 6 --retry-delay 20 -o "$WORK/controller-image.txt" "$GITHUB/controller-image.txt"
OLD_IMAGE="$(tr -d '[:space:]' <"$WORK/controller-image.txt")"
case "$OLD_IMAGE" in swenske/janus-controller:"$RELEASE"@sha256:*) ;; *) fail "$RELEASE's controller-image.txt: $OLD_IMAGE" ;; esac
docker pull -q "$OLD_IMAGE" >/dev/null
curl -fsSL --retry 6 --retry-delay 20 -o "$WORK/node.qcow2" "$GITHUB/janus-kvm.qcow2"
cp "$OVMF_VARS_TEMPLATE" "$WORK/vars.fd"
qemu-system-x86_64 -accel kvm -accel tcg \
	-drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
	-drive if=pflash,format=raw,file="$WORK/vars.fd" \
	-drive file="$WORK/node.qcow2",format=qcow2,if=virtio \
	-nographic -display none -m 768M \
	-netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$NODE_API-:9505,hostfwd=tcp:127.0.0.1:$NODE_PAIR-:9506" \
	-device virtio-net-pci,netdev=net0 \
	-serial file:"$WORK/console.log" </dev/null >/dev/null 2>&1 &
QEMU_PID=$!

# What says this tree's Controller is the newest release.
mkdir "$WORK/gh"
echo "$NEW_IMAGE" >"$WORK/gh/controller-image.txt"
cat >"$WORK/gh/releases" <<JSON
[{"tag_name": "$NEW", "html_url": "https://github.com/swenske/Janus/releases/tag/$NEW", "published_at": "2099-01-01T08:00:00Z",
  "assets": [{"name": "controller-image.txt", "browser_download_url": "http://127.0.0.1:$GH_PORT/controller-image.txt"}]}]
JSON
python3 -m http.server --bind 127.0.0.1 --directory "$WORK/gh" "$GH_PORT" >"$WORK/gh.log" 2>&1 &
GH_PID=$!

echo "== $RELEASE's Controller, set up with its documentation's compose.yaml"
git -C "$ROOT" show "$RELEASE:examples/compose/compose.yaml" >"$WORK/documented.yaml" || fail "no examples/compose/compose.yaml at $RELEASE"
# The documented file, with this test's directory, names, ports, releases
# API and registry - nothing else changed.
python3 - "$WORK" "$PROJECT" "$MAIN_PORT" "$REGISTER_PORT" "$GH_PORT" "$REPO" <<'PY'
import sys
work, project, main, register, gh, repo = sys.argv[1:]
text = open(work + "/documented.yaml").read()
def swap(old, new):
    global text
    if old not in text:
        sys.exit("the documented compose.yaml has no %r" % old)
    text = text.replace(old, new)
swap("- /opt/janus-controller:/opt/janus-controller\n", "- %s:%s\n" % (work, work))
swap("container_name: janus-controller-updater\n", "container_name: %s-updater\n    environment:\n      JANUS_UPDATER_REPOSITORY: %s\n" % (project, repo))
swap("container_name: janus-controller\n", "container_name: %s-controller\n    command: [\"-register-addr\", \"127.0.0.1:%s\"]\n" % (project, register))
swap("      JANUS_CONTROLLER_MASTER_KEY_FILE:", "      JANUS_CONTROLLER_ADDR: 127.0.0.1:%s\n      JANUS_CONTROLLER_RELEASES_URL: http://127.0.0.1:%s/releases\n      JANUS_CONTROLLER_MASTER_KEY_FILE:" % (main, gh))
open(work + "/compose.yaml", "w").write(text)
PY
printf 'JANUS_CONTROLLER_IMAGE=%s\n' "$OLD_IMAGE" >"$WORK/.env"
compose create --quiet-pull 2>/dev/null
# These releases' image has no /secrets of its user's: a new volume there is
# root's, and the Controller stops at "open /secrets/master.key: permission
# denied" until its operator gives it.
docker run --rm -v "$PROJECT"_janus-controller-secrets:/secrets busybox chown 65532:65532 /secrets
compose up -d 2>/dev/null

URL=https://127.0.0.1:$MAIN_PORT
JAR=$WORK/cookies
api() { # api METHOD PATH [BODY]
	local body=()
	[ -n "${3:-}" ] && body=(-H 'Content-Type: application/json' --data-binary "$3")
	curl -sk -m 30 -b "$JAR" -c "$JAR" -X "$1" "$URL$2" "${body[@]}"
}
up() { curl -sk -m 3 -o /dev/null "$URL/api/auth/status"; }
signs_in() { # signs_in NAME PASSWORD JAR
	[ "$(curl -sk -c "$3" -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' -d "{\"name\":\"$1\",\"password\":\"$2\"}" "$URL/api/auth/login")" = 204 ]
}
wait_for "$RELEASE's Controller" 60 up
api POST /api/auth/setup "{\"password\":\"$PASSWORD\",\"mfa_required\":\"nobody\"}" >/dev/null
signs_in admin "$PASSWORD" "$JAR" || fail "the administrator can't sign in on $RELEASE"
version() { api GET /api/controller/update | json 'd["version"]'; }
[ "$(version)" = "$RELEASE" ] || fail "the Controller runs $(version), not $RELEASE"

api POST /api/users "{\"name\":\"olga\",\"role\":\"operator\",\"password\":\"$OPERATOR_PASSWORD\"}" | grep -q olga || fail "making an operator"
TOKEN="$(api POST /api/tokens '{"name":"automation","role":"reader"}' | json 'd["token"]')"
PASSPHRASE="$(api POST /api/fleet/setup | json 'd["passphrase"]')"
api GET /api/fleet/recovery-kit >"$WORK/kit.age"
api POST /api/fleet/confirm "$(python3 -c 'import json,sys; print(json.dumps({"kit": open(sys.argv[1]).read(), "passphrase": sys.argv[2]}))' "$WORK/kit.age" "$PASSPHRASE")" | grep -q '"state"' || fail "confirming the fleet"
api POST /api/enroll-tokens '{"name":"rack-9","max_uses":1,"expires_in_days":1,"labels":{"rack":"r9"}}' | grep -q '"token"' || fail "making an enrollment token"

code_of() { { grep -ao 'pairing: code [0-9A-Z-]*' "$WORK/console.log" || true; } | tail -1 | awk '{print $3}'; }
has_code() { [ -n "$(code_of)" ]; }
wait_for "the node's pairing code" 120 has_code
out="$(api POST /api/nodes "{\"name\":\"n1\",\"address\":\"127.0.0.1:$NODE_API\",\"pairing_address\":\"127.0.0.1:$NODE_PAIR\",\"code\":\"$(code_of)\"}")"
NODE="$(json 'd["id"]' <<<"$out")" || fail "adding the node by its code: $out"
node_answers() { [ "$(curl -sk -m 5 -b "$JAR" -o "$WORK/info" -w '%{http_code}' "$URL/nodes/$NODE/api/info")" = 200 ]; }
wait_for "the node's page on $RELEASE" 60 node_answers

fleet() { api GET /api/fleet | json '" ".join([d["state"], d.get("root_fingerprint") or ""])'; }
identity_ca() { api GET /api/controller-info | json 'd["ca_cert_pem"]'; }
FLEET="$(fleet)"
IDENTITY="$(identity_ca)"
case "$FLEET" in "ready "?*) ;; *) fail "the fleet on $RELEASE: $(api GET /api/fleet)" ;; esac
echo "ok: $RELEASE runs - two accounts, an API token, a fleet, an enrollment token, a node of $RELEASE that answers"

# The documentation's updater dropped every capability until v2026.12.09
# (#818): it can't read the data to back it up. What updates.md says to add.
if ! grep -q 'cap_add:' "$WORK/compose.yaml" && grep -q 'user: "0:0"' "$WORK/compose.yaml"; then
	sed -i 's/^\( *\)user: "0:0"$/&\n\1cap_add: [CHOWN, DAC_OVERRIDE, FOWNER]/' "$WORK/compose.yaml"
	compose up -d --quiet-pull janus-controller-updater 2>/dev/null
	echo "ok: the updater given the capabilities $RELEASE's compose.yaml lacks"
fi

echo "== $RELEASE -> this tree, by $RELEASE's own updater"
ready() { api GET /api/controller/update | json 'd["updater"].get("ready") and d["update_available"]' | grep -qx True; }
wait_for "the updater to be ready and the update offered" 60 ready
code="$(curl -sk -b "$JAR" -o "$WORK/post" -w '%{http_code}' -H 'Content-Type: application/json' -d "{\"version\":\"$NEW\"}" "$URL/api/controller/update")"
[ "$code" = 202 ] || fail "the update was refused ($code): $(cat "$WORK/post")"
settled() { # the job ended, however it did (sessions end with the restart)
	signs_in admin "$PASSWORD" "$JAR" || return 1
	JOB="$(api GET /api/controller/update | json 'd["version"] + " " + d["updater"]["job"]["state"]')" || return 1
	case "$JOB" in *" done" | *" failed" | *" rolled-back") ;; *) return 1 ;; esac
}
wait_for "the update to end" 300 settled
[ "$JOB" = "$NEW done" ] || fail "the update ended with: $JOB - $(api GET /api/controller/update)"
grep -qx "JANUS_CONTROLLER_IMAGE=$NEW_IMAGE" "$WORK/.env" || fail ".env: $(cat "$WORK/.env")"

signs_in olga "$OPERATOR_PASSWORD" "$WORK/olga.jar" || fail "the operator can't sign in any more"
[ "$(curl -sk -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $TOKEN" "$URL/api/nodes")" = 200 ] || fail "the API token doesn't open the API any more"
[ "$(fleet)" = "$FLEET" ] || fail "the fleet was '$FLEET', is '$(fleet)'"
[ "$(identity_ca)" = "$IDENTITY" ] || fail "the identity CA changed"
api GET /api/enroll-tokens | grep -q rack-9 || fail "the enrollment token is gone: $(api GET /api/enroll-tokens)"
[ "$(api GET /api/nodes | json 'len(d)')" = 1 ] || fail "the nodes: $(api GET /api/nodes)"
wait_for "the node of $RELEASE to answer the updated Controller" 60 node_answers
echo "Controller update-from-release test OK: $RELEASE -> this tree directly - accounts, API token, fleet, enrollment token and identity kept, its node of $RELEASE answers"
