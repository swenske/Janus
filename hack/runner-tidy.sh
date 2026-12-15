#!/bin/sh
# runner-tidy.sh - keeps a self-hosted runner machine's disk from filling
# (docs/ci-runners.md "Disk"). Installed root-owned as
# /usr/local/sbin/janus-runner-tidy, run two ways:
#
#   janus-runner-tidy idle   hourly, by janus-runner-tidy.timer, as root:
#                            does nothing while any instance runs a job
#   janus-runner-tidy busy   by the job-started hook, as the runner's user,
#                            when a job starts with little free space: only
#                            what other jobs running on the machine can't
#                            be using
#
# What fills these machines and nothing else bounds: Go's build cache
# (Go keeps an entry five days after its last use - 13 GB on
# janus-runner01, 2026-12-15), the Go toolchains setup-go leaves in each
# instance's _tool (every version since the machine was set up, 1.9 GB
# an instance), the runner's own update leftovers (_update, 683 MB an
# instance), the images and containers of old jobs. BuildKit's cache has
# its budget (/etc/docker/daemon.json), applied here too: its collector
# only runs when it builds.
#
# The idle run holds an exclusive lock on $lock while it works; the
# job-started hook waits for it before a job's first step, so a job
# never starts in the middle of a prune.
set -u

mode=${1:-}
runner_user=${JANUS_RUNNER_USER:-actions-runner}
runner_dirs=${JANUS_RUNNER_DIRS:-/opt/actions-runner*}
lock=/run/janus-runner-tidy.lock

# The job's or the caller's working directory may be one the runner's
# user can't read (find needs to come back to it).
cd / || exit 1

say() { echo "janus-runner-tidy: $*"; }

# The instances' directories: $runner_dirs is a pattern, expanded here on
# purpose.
instances() {
	# shellcheck disable=SC2086
	for dir in $runner_dirs; do
		[ -d "$dir" ] && echo "$dir"
	done
}
free_gb() { df --output=avail -B1G / | tail -1 | tr -d ' '; }

# The user's Go build cache: the default place (the jobs don't set GOCACHE).
home=$(getent passwd "$runner_user" | cut -d: -f6)
gocache=${home:+$home/.cache/go-build}

# Go build cache entries unused for $1 minutes. Go refreshes an entry's
# mtime when it uses one more than an hour old, so anything older is an
# entry no build has wanted since. Only the entries (in the 00..ff
# subdirectories): the README and trim.txt at the top stay.
trim_gocache() {
	[ -n "$gocache" ] && [ -d "$gocache" ] || return 0
	n=$(find "$gocache" -mindepth 2 -type f -mmin +"$1" -print -delete 2>/dev/null | wc -l)
	say "removed $n entries of Go's build cache unused for $(($1 / 60)) hours"
}

# The two newest versions of each tool in each instance's tool cache
# (setup-go's toolchains: every job asks for go.mod's, which is the
# newest - an older one asked again is downloaded again).
trim_toolcache() {
	for dir in $(instances); do
		for tool in "$dir"/_work/_tool/*/; do
			[ -d "$tool" ] || continue
			find "$tool" -mindepth 1 -maxdepth 1 -type d -printf '%f\n' | sort -V | head -n -2 |
				while read -r version; do
					rm -rf "$tool$version" "$tool$version.complete"
					say "removed $tool$version"
				done
		done
	done
}

# BuildKit's cache down to this machine's budget, least recently used
# first: daemon.json's builder.gc.defaultMaxUsedSpace and
# defaultMinFreeSpace (else 20GB and 10GB). BuildKit leaves alone what a
# running build uses.
prune_build_cache() {
	read -r max minfree <<EOF
$(python3 -c 'import json; g = json.load(open("/etc/docker/daemon.json")).get("builder", {}).get("gc", {}); print(g.get("defaultMaxUsedSpace") or "20GB", g.get("defaultMinFreeSpace") or "10GB")' 2>/dev/null || echo 20GB 10GB)
EOF
	docker builder prune -f --max-used-space "$max" --min-free-space "$minfree" | tail -1
}

busy() { pgrep -x Runner.Worker >/dev/null; }

before=$(free_gb)
case "$mode" in
idle)
	[ "$(id -u)" = 0 ] || { say "idle runs as root"; exit 2; }
	: >>"$lock"
	chmod 0644 "$lock"
	exec 9<"$lock"
	flock -n 9 || { say "another run holds $lock"; exit 0; }
	if busy; then
		say "a job is running - nothing done (${before} GB free)"
		exit 0
	fi
	# No job on the machine: nothing in Docker is in use.
	docker container prune -f | tail -1
	docker volume prune -af | tail -1
	docker image prune -af --filter until=24h | tail -1
	prune_build_cache
	trim_gocache $((2 * 24 * 60))
	trim_toolcache
	for dir in $(instances); do
		[ -d "$dir/_work/_update" ] && rm -rf "$dir/_work/_update" && say "removed $dir/_work/_update"
	done
	;;
busy)
	# Other jobs may be running: their containers, volumes and tagged
	# images stay, and so do the runners' update leftovers (an instance
	# updating between two jobs).
	docker image prune -f | tail -1
	prune_build_cache
	trim_gocache $((24 * 60))
	trim_toolcache
	;;
*)
	echo "usage: $0 idle|busy" >&2
	exit 2
	;;
esac
say "$mode: ${before} GB free before, $(free_gb) GB after"
