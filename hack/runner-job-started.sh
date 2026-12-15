#!/bin/sh
# runner-job-started.sh - the self-hosted runners' job-started hook
# (docs/ci-runners.md "No pull request on these runners"): each
# instance's .env sets ACTIONS_RUNNER_HOOK_JOB_STARTED to a root-owned
# copy of this file, /opt/runner-hooks/job-started.sh, and the runner
# runs it before a job's first step - a non-zero exit fails the job
# there.
#
# A pull request runs the workflow files of its own head: anyone's fork
# could point ci.yml's runs-on at these machines, where the runner's
# user has sudo, the Docker socket, KVM, the lab's network and a key
# that publishes on apt.sw-servers.net. GitHub's approval of outsiders'
# runs is one click away from that. The workflows meant for these
# runners start only from a push to this repository or a dispatch by
# someone with write access, so the runner takes those two events and
# refuses every other job. A new trigger on a self-hosted workflow
# needs a line here first, and a new copy on every machine.
#
# Then, for the jobs it lets through, the machine's disk (docs/ci-runners.md
# "Disk"): it waits for the hourly tidy if one is running, prints the free
# space in the job's log and, below $min_free_gb GB, warns and tidies what
# no other job can be using (hack/runner-tidy.sh, as janus-runner-tidy).
# That part never fails the job.
set -eu

repository=swenske/Janus
allowed="push workflow_dispatch"
tidy=/usr/local/sbin/janus-runner-tidy
tidy_lock=/run/janus-runner-tidy.lock
min_free_gb=20

refuse() {
	echo "Refused by this runner's job-started hook ($0): $1."
	echo "Jobs from pull requests never run on Janus's self-hosted runners - see docs/ci-runners.md."
	exit 1
}

[ "${GITHUB_REPOSITORY:-}" = "$repository" ] ||
	refuse "repository '${GITHUB_REPOSITORY:-}' isn't $repository"

disk_line() {
	df -h --output=used,size,avail,pcent / | tail -1 |
		awk '{ print $1 " used of " $2 ", " $3 " free (" $4 " used)" }'
}

disk() {
	# The hourly tidy (janus-runner-tidy.timer) holds the lock while it
	# prunes: a job waits for it rather than start in the middle.
	if [ -e "$tidy_lock" ]; then
		flock -s -w 900 "$tidy_lock" true ||
			echo "This machine's tidy still runs after 15 minutes: going on."
	fi
	echo "Disk of $(hostname -s): $(disk_line)"
	free=$(df --output=avail -B1G / | tail -1 | tr -d ' ')
	[ "$free" -lt "$min_free_gb" ] || return 0
	echo "::warning title=Runner disk::$(hostname -s) had $free GB free when this job started (under $min_free_gb GB): tidied what no other job can be using - see docs/ci-runners.md, Disk."
	[ -x "$tidy" ] || return 0
	"$tidy" busy
	echo "Disk of $(hostname -s) after: $(disk_line)"
}

allowed_event=
for event in $allowed; do
	[ "${GITHUB_EVENT_NAME:-}" = "$event" ] && allowed_event=$event
done
[ -n "$allowed_event" ] ||
	refuse "event '${GITHUB_EVENT_NAME:-}' isn't one of: $allowed"

disk || true
exit 0
