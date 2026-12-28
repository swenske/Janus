#!/usr/bin/env bash
# The Controller updating itself, with real Docker Compose, set up the way
# dashboard/README.md ("Updating the Controller") says:
#
#   - three Controller images in a local registry: A (running), B (the next
#     release) and C (a pre-release that never starts);
#   - a fake GitHub releases API saying which one is newest, with its
#     controller-image.txt (tag@digest), as image-build.yml publishes it;
#   - the documented compose.yaml (janus-controller + janus-controller-
#     updater) with its hardening - users, read-only, capabilities, no new
#     privileges, checked against examples/compose/compose.yaml - first
#     without the Compose directory mounted in the updater nor the
#     capabilities it adds back (#818) - which it must say - then
#     complete.
#
# Then, through the Controller's own API, as its page does: A -> B must
# succeed (.env pinned to B's digest, data and TLS identity kept, the same
# password signs in); C, a pre-release, is offered apart - never as the
# update - and installed only when confirmed as one; B -> C must roll back
# by itself (C never says it started): B again, its .env and data back.
# An older release's image (O) waits on the host, as every update left
# the previous one behind (#798): A -> B must remove it - and nothing
# else: A (the image it replaced), B, another repository's image - and
# the rollback to B must remove nothing.
#
# Needs Docker and python3; pulls registry:2. KEEP=1
# leaves everything running (to look at the page), its variables in
# $WORK/test-env.sh.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
PROJECT=janus-self-update-$$
PASSWORD=self-update-test-password
fail() { echo "FAIL: $*" >&2; FAILED=1; exit 1; }

# A free port below the kernel's ephemeral range (32768-60999 on Linux):
# a port bound to 0 and released is one the kernel hands the next
# outgoing connection of any process on the runner - five instances run
# tests side by side - and the Controller found its port taken
# ("bind: address already in use", v2026.10.21's build).
free_port() { python3 -c '
import random, socket
for _ in range(100):
    p = random.randint(20000, 32000)
    with socket.socket() as s:
        try:
            s.bind(("127.0.0.1", p))
        except OSError:
            continue
    print(p); break
'; }
REG_PORT=$(free_port)
GH_PORT=$(free_port)
MAIN_PORT=$(free_port)
REGISTER_PORT=$(free_port)
REPO=localhost:$REG_PORT/janus-controller
A=v2026.10.01-50
B=v2026.10.01-51
C=v2026.10.01-52
O=v2026.10.01-49

# Driven with the Compose binary the image ships (the updater's own), not
# whatever the host has.
compose() { "$WORK/docker-compose" -p "$PROJECT" --project-directory "$WORK" -f "$WORK/compose.yaml" "$@"; }
cleanup() {
	set +e
	if [ -n "${KEEP:-}" ]; then
		declare -p WORK PROJECT REPO REG_PORT GH_PORT GH_PID MAIN_PORT REGISTER_PORT PASSWORD A B C > "$WORK/test-env.sh"
		echo "kept: $WORK (variables in $WORK/test-env.sh), Compose project $PROJECT"
		return
	fi
	compose logs --no-color > "$WORK/compose.log" 2>&1
	[ -n "${FAILED:-}" ] && tail -60 "$WORK/compose.log"
	compose down -v --remove-orphans >/dev/null 2>&1
	docker rm -f "$PROJECT-registry" >/dev/null 2>&1
	kill "$GH_PID" 2>/dev/null
	# Every reference into the test's registry, tag or digest (never by
	# image ID: that would untag janus-controller too if it's the same).
	docker images --digests --format '{{.Repository}} {{.Tag}} {{.Digest}}' |
		awk -v r="$REPO" '$1 == r { if ($2 != "<none>") print $1 ":" $2; if ($3 != "<none>") print $1 "@" $3 }' |
		xargs -r docker rmi >/dev/null 2>&1
	rm -rf "$WORK"
}
trap 'FAILED=1; cleanup' ERR
trap cleanup EXIT

echo "== registry, three Controller images"
docker run -d --name "$PROJECT-registry" -p "127.0.0.1:$REG_PORT:5000" registry:2 >/dev/null
# Tagged straight into the test's registry: never janus-controller, the
# image image-build.yml goes on to publish.
for v in "$A" "$B" "$C"; do
	make -s -C "$ROOT" dashboard-image VERSION="$v" DASHBOARD_IMAGE="$REPO:$v" > "$WORK/build-$v.log" 2>&1 || { tail -30 "$WORK/build-$v.log"; fail "building $v"; }
done
id=$(docker create "$REPO:$A")
docker cp "$id:/usr/local/bin/docker-compose" "$WORK/docker-compose"
docker rm "$id" >/dev/null
# C is a release whose Controller never comes up: it can't listen.
mkdir -p "$WORK/broken"
printf 'FROM %s\nENTRYPOINT ["/dashboardd", "-addr", "256.0.0.1:443"]\n' "$REPO:$C" > "$WORK/broken/Dockerfile"
docker build -q -t "$REPO:$C" "$WORK/broken" >/dev/null
# O, an older release still on the host: an image of its own (A's
# layers, another ID), named by its tag and, once pushed, its digest.
mkdir -p "$WORK/older"
printf 'FROM %s\nLABEL janus.test=older-release\n' "$REPO:$A" > "$WORK/older/Dockerfile"
docker build -q -t "$REPO:$O" "$WORK/older" >/dev/null
for v in "$A" "$B" "$C" "$O"; do docker push -q "$REPO:$v" >/dev/null; done
docker pull -q busybox >/dev/null
digest_of() { docker inspect --format '{{index .RepoDigests 0}}' "$REPO:$1" | sed 's/.*@//'; }
B_IMAGE="$REPO:$B@$(digest_of "$B")"
C_IMAGE="$REPO:$C@$(digest_of "$C")"
# The updater has to pull B and C itself.
docker rmi "$REPO:$B" "$REPO:$C" >/dev/null

echo "== fake releases API"
mkdir -p "$WORK/gh"
publish() { # publish VERSION IMAGE: VERSION is the newest release
	echo "$2" > "$WORK/gh/controller-image-$1.txt"
	cat > "$WORK/gh/releases" <<EOF
[{"tag_name": "$1", "html_url": "https://github.com/swenske/Janus/releases/tag/$1", "published_at": "2026-10-02T08:00:00Z",
  "assets": [{"name": "controller-image.txt", "browser_download_url": "http://127.0.0.1:$GH_PORT/controller-image-$1.txt"}]}]
EOF
}
# publish_pre VERSION IMAGE: VERSION is a pre-release, newer than B, the
# release.
publish_pre() {
	echo "$2" > "$WORK/gh/controller-image-$1.txt"
	cat > "$WORK/gh/releases" <<EOF
[{"tag_name": "$1", "html_url": "https://github.com/swenske/Janus/releases/tag/$1", "published_at": "2026-10-03T08:00:00Z", "prerelease": true,
  "assets": [{"name": "controller-image.txt", "browser_download_url": "http://127.0.0.1:$GH_PORT/controller-image-$1.txt"}]},
 {"tag_name": "$B", "html_url": "https://github.com/swenske/Janus/releases/tag/$B", "published_at": "2026-10-02T08:00:00Z",
  "assets": [{"name": "controller-image.txt", "browser_download_url": "http://127.0.0.1:$GH_PORT/controller-image-$B.txt"}]}]
EOF
}
# free_port found GH_PORT free a moment ago: another job on the same runner
# may have taken it since - then the Controller asked that one, an HTTPS
# server answering its plain request 400 (v2026.12.09-2's first build).
# The server must answer with this test's own file, else another port.
start_fake_api() {
	local token try
	token=$(od -An -tx8 -N8 /dev/urandom | tr -d ' ')
	echo "$token" > "$WORK/gh/whoami"
	for try in 1 2 3 4 5; do
		python3 -m http.server --bind 127.0.0.1 --directory "$WORK/gh" "$GH_PORT" >"$WORK/gh.log" 2>&1 &
		GH_PID=$!
		for _ in $(seq 50); do
			kill -0 "$GH_PID" 2>/dev/null || break
			if [ "$(curl -fsS "http://127.0.0.1:$GH_PORT/whoami" 2>/dev/null)" = "$token" ]; then return 0; fi
			sleep 0.1
		done
		kill "$GH_PID" 2>/dev/null || true
		wait "$GH_PID" 2>/dev/null || true
		echo "the fake releases API didn't get port $GH_PORT (try $try): $(tail -1 "$WORK/gh.log")"
		GH_PORT=$(free_port)
	done
	fail "the fake releases API got no port"
}
start_fake_api
publish "$B" "$B_IMAGE"

echo "== compose project (the updater without the Compose directory and its capabilities first)"
write_compose() { # write_compose MOUNT_LINE CAP_ADD_LINE
	cat > "$WORK/compose.yaml" <<EOF
services:
  janus-controller:
    image: \${JANUS_CONTROLLER_IMAGE:-$REPO:$A}
    container_name: $PROJECT-controller
    network_mode: host
    restart: unless-stopped
    read_only: true
    cap_drop: [ALL]
    security_opt: [no-new-privileges:true]
    command: ["-register-addr", "127.0.0.1:$REGISTER_PORT"]
    environment:
      JANUS_CONTROLLER_ADDR: "127.0.0.1:$MAIN_PORT"
      JANUS_CONTROLLER_RELEASES_URL: "http://127.0.0.1:$GH_PORT/releases"
      JANUS_CONTROLLER_MASTER_KEY_FILE: /secrets/master.key
    volumes:
      - janus-controller-data:/data
      - janus-controller-secrets:/secrets
      - janus-controller-updater:/run/janus-updater

  janus-controller-updater:
    image: \${JANUS_CONTROLLER_IMAGE:-$REPO:$A}
    container_name: $PROJECT-updater
    entrypoint: ["/janus-controller-updater"]
    network_mode: none
    restart: unless-stopped
    user: "0:0"
    cap_drop: [ALL]
$2
    security_opt: [no-new-privileges:true]
    environment:
      JANUS_UPDATER_REPOSITORY: "$REPO"
      JANUS_UPDATER_START_TIMEOUT: "45s"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
$1
      - janus-controller-data:/data
      - janus-controller-updater:/run/janus-updater
      - janus-controller-updater-state:/var/lib/janus-updater

volumes:
  janus-controller-data:
  janus-controller-secrets:
  janus-controller-updater:
  janus-controller-updater-state:
EOF
}
write_compose "" ""
# An operator's .env, with a comment and another setting to keep.
printf '# Janus Controller\nTZ=Europe/Paris\n' > "$WORK/.env"
compose up -d --quiet-pull

JAR=$WORK/cookies
api() { curl -sk -b "$JAR" -c "$JAR" "$@"; }
login() { api -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' -d "{\"password\":\"$PASSWORD\"}" "https://127.0.0.1:$MAIN_PORT/api/auth/login"; }
wait_for() { # wait_for SECONDS DESCRIPTION FUNCTION
	local deadline=$((SECONDS + $1))
	until "$3"; do
		[ "$SECONDS" -lt "$deadline" ] || fail "timed out waiting for $2"
		sleep 2
	done
}
controller_up() { curl -sk -o /dev/null "https://127.0.0.1:$MAIN_PORT/api/auth/status"; }
wait_for 60 "the Controller" controller_up
api -o /dev/null -H 'Content-Type: application/json' -d "{\"password\":\"$PASSWORD\",\"mfa_required\":\"nobody\"}" "https://127.0.0.1:$MAIN_PORT/api/auth/setup"
[ "$(login)" = 204 ] || fail "can't sign in"
# The Controller's identity is the CA it serves after its certificate, not
# that certificate: it renews it by itself when the host gets an address it
# doesn't name - another job on the runner making a Docker network is
# enough (v2026.12.23's build). So the CA of the first start must verify
# what's served later, as it does for a node.
served() { echo | openssl s_client -connect "127.0.0.1:$MAIN_PORT" -showcerts "$@" 2>&1; }
served | awk '/BEGIN CERTIFICATE/ { n++ } n == 2 { print } /END CERTIFICATE/ && n == 2 { exit }' > "$WORK/identity-ca.crt"
openssl x509 -in "$WORK/identity-ca.crt" -noout 2>/dev/null || fail "the Controller doesn't serve its identity CA: $(served)"
same_identity() { # same_identity WHAT-IF-NOT
	local out
	out=$(served -CAfile "$WORK/identity-ca.crt" -verify_return_error) || fail "$1 - the CA before:
$(openssl x509 -in "$WORK/identity-ca.crt" -noout -subject -dates -fingerprint -sha256)
served now:
$out"
}
same_identity "the Controller's certificate isn't its identity CA's"

status() { api "https://127.0.0.1:$MAIN_PORT/api/controller/update"; }
field() { python3 -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }

echo "== the updater says what's missing"
reachable() { status | field 'd["updater"]["reachable"]' | grep -qx True; }
wait_for 60 "the updater to answer" reachable
S=$(status)
[ "$(field 'd["version"]' <<<"$S")" = "$A" ] || fail "version: $S"
[ "$(field 'd["update_available"] and d["latest"]["version"] == "'"$B"'" and d["latest"]["image"] == "'"$B_IMAGE"'"' <<<"$S")" = True ] || fail "no update offered: $S"
[ "$(field 'd["updater"]["ready"]' <<<"$S")" = False ] || fail "ready without the Compose directory: $S"
grep -q "mount the Compose directory at the same path: $WORK:$WORK" <<<"$S" || fail "the problem isn't explained: $S"
# cap_drop: [ALL] alone, as the docs had it until #818: root can't read
# the data (65532's) - the first update stopped at its backup.
grep -q "the updater runs as root without CHOWN, DAC_OVERRIDE, FOWNER" <<<"$S" || fail "the missing capabilities aren't explained: $S"
code=$(api -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' -d "{\"version\":\"$B\"}" "https://127.0.0.1:$MAIN_PORT/api/controller/update")
[ "$code" = 412 ] || fail "an update was accepted with the setup incomplete ($code)"
echo "ok: not ready, and why - the Compose directory and the capabilities"

write_compose "      - $WORK:$WORK" "    cap_add: [CHOWN, DAC_OVERRIDE, FOWNER]"
# The hardening the docs show, exactly: what each service runs as and
# may do, compared with the example's own (compose's resolved form).
hardening() { # hardening COMPOSE-FILE
	"$WORK/docker-compose" -p hardening -f "$1" config --format json | python3 -c '
import json, sys
d = json.load(sys.stdin)["services"]
for name in ("janus-controller", "janus-controller-updater"):
    s = d[name]
    print(name, {k: s.get(k) for k in ("user", "read_only", "cap_drop", "cap_add", "security_opt", "network_mode")})
'
}
docs=$(hardening "$ROOT/examples/compose/compose.yaml")
mine=$(hardening "$WORK/compose.yaml")
[ "$mine" = "$docs" ] || fail "the test's compose.yaml isn't hardened as the docs' - the test's:
$mine
examples/compose/compose.yaml's:
$docs"
compose up -d --quiet-pull janus-controller-updater
ready() { status | field 'd["updater"].get("ready")' | grep -qx True; }
wait_for 60 "the updater to be ready" ready
echo "ok: ready once the Compose directory is mounted and the capabilities added back"

# The data of an installation from before v2026.10.08 is root's (the
# Controller ran as root): the updater gives it to the new image's user
# as a step of the update - proven here by making it root's first, with
# the Controller stopped (it would refuse to start on it).
echo "== $A -> $B, from data that is root's"
compose stop janus-controller >/dev/null 2>&1
docker run --rm -v "$PROJECT"_janus-controller-data:/data busybox chown -R 0:0 /data
compose up -d janus-controller >/dev/null 2>&1
sleep 3
# The logs through a here-string: grep -q leaving early would SIGPIPE
# compose under pipefail, and a log that says it would still fail.
logs=$(compose logs --no-color janus-controller 2>/dev/null)
grep -q "isn't writable by this process (uid 65532)" <<<"$logs" || fail "the Controller didn't refuse root's data with the chown command"
docker run --rm -v "$PROJECT"_janus-controller-data:/data busybox chown -R 65532:65532 /data
compose up -d janus-controller >/dev/null 2>&1
wait_for 60 "the Controller back on its data" controller_up
[ "$(login)" = 204 ] || fail "can't sign in again"
docker run --rm -v "$PROJECT"_janus-controller-data:/data busybox chown -R 0:0 /data/nodes
code=$(api -o "$WORK/post" -w '%{http_code}' -H 'Content-Type: application/json' -d "{\"version\":\"$B\"}" "https://127.0.0.1:$MAIN_PORT/api/controller/update")
[ "$code" = 202 ] || fail "update refused ($code): $(cat "$WORK/post")"
# The Controller restarts (sessions are in memory: sign in again), then
# reports the job's end.
job_ended() { # job_ended STATE VERSION
	[ "$(login 2>/dev/null)" = 204 ] || return 1
	local s
	s=$(status) || return 1
	[ "$(field 'd["version"]' <<<"$s" 2>/dev/null)" = "$2" ] && [ "$(field 'd["updater"]["job"]["state"]' <<<"$s" 2>/dev/null)" = "$1" ]
}
updated() { job_ended done "$B"; }
wait_for 300 "the update to $B" updated
S=$(status)
grep -qx "JANUS_CONTROLLER_IMAGE=$B_IMAGE" "$WORK/.env" || fail ".env: $(cat "$WORK/.env")"
grep -qx 'TZ=Europe/Paris' "$WORK/.env" && grep -qx '# Janus Controller' "$WORK/.env" || fail ".env lost its other lines: $(cat "$WORK/.env")"
[ "$(stat -c %U "$WORK/.env")" = "$(id -un)" ] || fail ".env changed owner"
[ "$(compose ps --format '{{.Image}}' janus-controller)" = "$B_IMAGE" ] || fail "running $(compose ps --format '{{.Image}}' janus-controller)"
same_identity "the TLS identity changed - /data wasn't kept"
[ "$(docker run --rm -v "$PROJECT"_janus-controller-data:/data busybox stat -c %u /data/nodes)" = 65532 ] || fail "the updater didn't give root's files to the Controller's user"
logs=$(compose logs --no-color janus-controller-updater 2>/dev/null)
grep -q "given to user 65532:65532" <<<"$logs" || fail "the updater's log doesn't say it gave the data away"
[ "$(field 'd["update_available"]' <<<"$S")" = False ] || fail "still offered an update: $S"
echo "ok: $B runs, pinned to its digest; .env, data, identity and password kept"
if docker image inspect "$REPO:$O" >/dev/null 2>&1; then fail "the older release's image ($O) is still on the host"; fi
docker image inspect "$REPO:$A" >/dev/null 2>&1 || fail "the image the update replaced ($A) was removed"
docker image inspect "$B_IMAGE" >/dev/null 2>&1 || fail "the new image was removed"
docker image inspect busybox >/dev/null 2>&1 || fail "another repository's image was removed"
grep -q "removed [0-9]* older image(s)" <<<"$logs" || fail "the updater's log doesn't say it removed the older image"
echo "ok: the older release's image removed - not the replaced one, the new one or another repository's"

echo "== $B -> $C (a pre-release, never starts)"
publish_pre "$C" "$C_IMAGE"
compose restart janus-controller >/dev/null # forget the cached release
wait_for 60 "the Controller" controller_up
signed_in() { [ "$(login)" = 204 ]; }
wait_for 30 "signing in" signed_in
offered() { status | field 'd.get("prerelease", {}).get("version")' | grep -qx "$C"; }
wait_for 30 "$C to be offered as a pre-release" offered
S=$(status)
[ "$(field 'd["latest"]["version"] == "'"$B"'" and not d["update_available"] and d["prerelease"]["image"] == "'"$C_IMAGE"'"' <<<"$S")" = True ] \
	|| fail "the pre-release must be offered apart, never as the update: $S"
code=$(api -o "$WORK/post" -w '%{http_code}' -H 'Content-Type: application/json' -d "{\"version\":\"$C\"}" "https://127.0.0.1:$MAIN_PORT/api/controller/update")
[ "$code" = 409 ] || fail "the pre-release was installed without being confirmed as one ($code): $(cat "$WORK/post")"
code=$(api -o "$WORK/post" -w '%{http_code}' -H 'Content-Type: application/json' -d "{\"version\":\"$C\",\"prerelease\":true}" "https://127.0.0.1:$MAIN_PORT/api/controller/update")
[ "$code" = 202 ] || fail "update refused ($code): $(cat "$WORK/post")"
echo "ok: $C offered apart, installed once confirmed as a pre-release"
rolled_back() { job_ended rolled-back "$B"; }
wait_for 300 "the rollback to $B" rolled_back
S=$(status)
grep -q "$C didn't start within 45s" <<<"$S" || fail "rollback reason: $S"
grep -qx "JANUS_CONTROLLER_IMAGE=$B_IMAGE" "$WORK/.env" || fail ".env not restored: $(cat "$WORK/.env")"
[ "$(compose ps --format '{{.Image}}' janus-controller)" = "$B_IMAGE" ] || fail "running $(compose ps --format '{{.Image}}' janus-controller) after the rollback"
same_identity "the TLS identity changed across the rollback"
[ "$(field 'not d["update_available"] and d["prerelease"]["version"] == "'"$C"'"' <<<"$S")" = True ] || fail "after the rollback: $S"
docker image inspect "$C_IMAGE" >/dev/null 2>&1 || fail "the rollback removed an image"
echo "ok: $C rolled back by itself - $B, its .env and data are back"

echo "PASS: the Controller updates itself, and rolls back"
