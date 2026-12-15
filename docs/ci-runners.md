# CI runners

`ci.yml` runs on GitHub-hosted runners (it must accept fork pull
requests). Everything that builds or boots images - `image-build.yml`,
`schematic-build.yml`, `site-deploy.yml` - runs on this project's own
self-hosted runners, labeled `self-hosted, docker, janus`, and no pull
request ever runs on them (see "No pull request on these runners").

## How image-build runs

- **Nine test jobs at once** (`test-boot`, `test-lifecycle`, `test-api`,
  `test-logs`, `test-network`, `test-services`, `test-variants`,
  `test-hardware`, `test-controller`), balanced by duration -
  `test-logs` took the log, console, kernel-parameter and hot-plug tests
  out of `test-api` on 2026-10-20 (eleven of its twenty minutes, seven
  more than any other job), and `test-controller` took the Controller's
  self-update, libvirt and Terraform tests out of `test-hardware` on
  2026-10-21 (nine of its thirteen). Each builds what its tests need:
  the Docker build cache makes that a matter of seconds, and nothing
  has to pass between jobs.
- **`publish`** (images, workflow artifacts, the Docker Hub push, the
  release) needs all nine. A failing test still blocks everything that
  gets published.
- **Shared setup** is a composite action, `.github/actions/runner-setup`:
  Go (setup-go without its GitHub cache - the runners keep Go's caches on
  disk), and the QEMU and image tools. Tools are installed only when
  missing, under a lock, since several jobs share a machine.
- **KVM**: every x86 test asks for it and falls back to emulation
  (`-accel kvm -accel tcg`). A UEFI boot to HAProxy answering takes about
  4 s with KVM against 13 s emulated. arm64 guests are always emulated.
- **Tests that share host paths** (the native janusd and HAProxy ones)
  are all in `test-api`, so two of them never run at once.
- **`docs-screenshots`** takes the docs' screenshots of the Controller
  again (`make docs-screenshots-check`) and reports, never blocks:
  `publish` doesn't need it, a drift is a warning and an artifact. Its
  Docker network is a fixed `10.0.10.0/24`, so a host runs one at a
  time (a lock in `/tmp`).
- **No Node.js on the runners**: the tests build the Controller from its
  committed frontend (`make dashboard-bin`, Go only), and the docs site
  (`site/docs/Dockerfile`) and the browser image (`hack/browser`)
  install their npm packages in their own pinned images - never as the
  runner's user, which holds the publishing keys.
- **What gets published is built only on trusted runners**: `publish`,
  `schematic-build.yml` (images users download, signed) and
  `site-deploy.yml` also need the label `janus-publish`. A runner without
  it only ever runs test jobs: at worst a problem on it fails a test.

A full run takes about 26 minutes (run 39236900731, 2026-10-19), the
longest job 20; 70 and more when a machine's Docker cache lost the kernel
or a toolchain and a job rebuilds them (see "Disk" below).

## No pull request on these runners

A pull request runs the workflow files of its own head, not `main`'s:
anyone's fork could point `ci.yml`'s `runs-on` at `[self-hosted,
janus]` and run its own code on these machines, where the runner's user
has password-less sudo, the Docker socket, KVM, the lab's network and
the key that publishes on apt.sw-servers.net. Two locks, so that one
mistake isn't enough:

- **GitHub asks before running an outsider's workflows**: Settings →
  Actions → General → "Approval for running fork pull request workflows
  from contributors" is *Require approval for all external contributors*
  (since 2026-11-10 - first-time contributors only before). `gh api
  repos/swenske/Janus/actions/permissions/fork-pr-contributor-approval`
  shows it.
- **The runners refuse a pull request's job anyway**, before its first
  step: a job-started hook, `hack/runner-job-started.sh`, installed
  root-owned as `/opt/runner-hooks/job-started.sh` and named by each
  instance's `.env` (`ACTIONS_RUNNER_HOOK_JOB_STARTED`). It lets through
  this repository's `push` and `workflow_dispatch` jobs only - the
  triggers of every self-hosted workflow - and fails any other one in
  "Set up runner", saying why. A new trigger on a self-hosted workflow
  needs the hook changed first, on every machine. Proven on 2026-11-10
  with a throwaway workflow (#628): its job ran from a push and was
  refused from the pull request.

Installing or updating the hook on a machine:

```sh
scp hack/runner-job-started.sh janus-runnerNN:/tmp/
ssh janus-runnerNN 'sudo install -D -o root -g root -m 0755 \
  /tmp/runner-job-started.sh /opt/runner-hooks/job-started.sh'
```

The runner reads `.env` when it starts: after adding the line to an
instance, restart its service once it is idle (`pgrep -x Runner.Worker`
finds nothing).

## Runner machines

`janus-runner01` and `janus-runner02` are unprivileged LXC containers,
each on its own Proxmox host. Each machine runs several runner
instances - one job each - named `<machine>`, `<machine>-2`,
`<machine>-3`...

| Machine | Instances | Labels | Size |
|---|---|---|---|
| `janus-runner01` | 5 | `docker`, `janus`, `janus-publish` | 12 cores, 24 GB, 128 GB disk |
| `janus-runner02` | 2 | `docker`, `janus`, `janus-publish` | 8 cores, 12 GB, 128 GB disk |

Seven instances for the ten jobs image-build starts at once (nine
tests and `docs-screenshots`): three of them wait for a free instance,
so a full run takes longer than the 26 minutes measured above with
twelve.

**Instances on a machine never share a port.** Each instance's `.env`
(next to its `config.sh`) sets `JANUS_TEST_PORT_OFFSET` - 0, 2000, 4000,
6000, 8000 - and every test adds it to its default ports. Tests use
18080-19530 with no offset, so instances must stay 2000 apart; the
highest offset must keep ports below 32768 (Linux's ephemeral range).

### Disk

GitHub gives a job to the first free instance that answers, nothing
balances the machines: a run can land five of its eight jobs on one of
them. On the containers' disks (64-72 GB until 2026-12-15) that
mattered twice. BuildKit's garbage collector, with no policy of its
own, starts evicting the build cache
when the disk fills - the kernel's layers first, the biggest - and every
job then rebuilds the kernel and the musl toolchain, which fills the
disk further: run 39392456979 (2026-10-20) lost three jobs on
`janus-runner01` to "No space left on device" with 124 per-commit
`swenske/janus-controller:<sha>` tags (one per `publish`, never removed)
and 161 orphaned volumes on it.

So `publish` ends by tidying the machine it ran on (the "Tidy this
runner's Docker" step): the Controller's images it tagged - a commit's
`<sha>` and a release's `vYYYY.MM.DD[-N]` - once a week old, the
volumes no container uses, the dangling images, and the build cache down
to the machine's budget (below), least recently used first - never an
unused tagged image of another kind, which a job on a sibling instance
may be about to use.

And Docker gets an explicit cache budget, `/etc/docker/daemon.json`:

```json
{
  "builder": {
    "gc": {
      "enabled": true,
      "defaultReservedSpace": "10GB",
      "defaultMaxUsedSpace": "40GB",
      "defaultMinFreeSpace": "20GB"
    }
  }
}
```

At most 40 GiB on the 128 GB containers (20 GiB on the 64-72 GB ones
before 2026-12-15: the kernel tracks, the HAProxy branches, the
toolchains and the extensions fit, the room above them spares rebuilds
of the kernel and the musl toolchain), and the collector
also starts when less than 20 GiB of the disk is free - the guard that
matters: BuildKit counts the cap on the cache's own records, not what
they share, so `docker system df` can show a few GB more. **`defaultMaxUsedSpace`, not `defaultKeepStorage`**:
Docker 29 reads the older `defaultKeepStorage` as space it always
*keeps* (`docker buildx inspect` shows it as "Reserved Space"), never as
a cap - with only that, the cache grew past it until the disk was full:
v2026.10.22-2's publishing job died on `janus-runner01` with "No space
left on device", the cache at 27 GB, twenty release tags of the
Controller never removed (2026-10-22). `dockerd --validate
--config-file FILE` checks a new file before it goes in.
Applying it restarts Docker, which kills any job's containers: only
while the machine is idle (`pgrep -x Runner.Worker || sudo systemctl
restart docker`).

**What else fills a machine.** v2026.12.15's publishing job died on
`janus-runner01` (2026-12-15) with "No space left on device" in the
Controller image's Go build, the build cache within its budget: the
disk held what nothing bounds - Go's build cache (13 GB: Go keeps an
entry five days after its last use), the Go toolchains `setup-go` had
left in each instance's `_tool` since the machine was set up (seven
versions, 1.9 GB an instance), the runner's own update leftovers
(`_work/_update`, 683 MB an instance). So, besides the bigger disks:

- **Every hour, a tidy** (`hack/runner-tidy.sh`, installed root-owned
  as `/usr/local/sbin/janus-runner-tidy`, run by a timer) - only while
  no instance runs a job, and it holds a lock the job-started hook waits
  for, so a job never starts in the middle of it: stopped containers,
  unused volumes, unused images over a day old, the build cache down to
  the budget above, Go's build cache entries unused for two days, the
  two newest versions of each tool in each instance's `_tool`, the
  `_update` leftovers.
- **At the start of every job**, the job-started hook (see "No pull
  request on these runners") prints the machine's disk in the job's
  "Set up runner" step and, below 20 GB free, a warning in the run's
  summary, then tidies what no other job running on the machine can be
  using: dangling images, the build cache down to its budget (BuildKit
  keeps what a build is using), Go's build cache entries unused for a
  day, the older toolchains. It never fails the job.
- **Every week, the Proxmox host trims each container's disk** (`pct
  fstrim <id>`): an unprivileged container can't, and without it the
  blocks a job freed stay allocated in the host's thin pool -
  `janus-runner01`'s volume was 99.9 % allocated there with 48 of its
  71 GB in use.
- **An alert past 80 %**, from the hypervisors' own metrics (Prometheus'
  Proxmox exporter: `pve_disk_usage_bytes` / `pve_disk_size_bytes` of
  the two containers) - no exporter inside the containers.

The timer:

```ini
# /etc/systemd/system/janus-runner-tidy.service
[Unit]
Description=Tidy this Janus runner machine's disk (docs/ci-runners.md, Disk)
After=docker.service

[Service]
Type=oneshot
ExecStart=/usr/local/sbin/janus-runner-tidy idle
Nice=19
IOSchedulingClass=idle

# /etc/systemd/system/janus-runner-tidy.timer
[Unit]
Description=Tidy this Janus runner machine's disk every hour

[Timer]
OnCalendar=hourly
RandomizedDelaySec=10min
Persistent=true

[Install]
WantedBy=timers.target
```

`journalctl -u janus-runner-tidy` says what each run removed and the
free space before and after.

The first `janus-runner02`, a container on a host whose memory flipped
bits, ran test jobs only until 2026-10-06. The current one was set up
from scratch on 2026-10-11, in a new container on another host - nothing
copied from the old one - with its own publishing key.

`janus-runner03`, a laptop running Debian 13 itself (8 cores / 16
threads, 32 GB, five instances, `janus-publish`), ran jobs from
2026-10-06 until 2026-11-30, when it was needed for other work: its
runners were removed from GitHub, its key from the aptly server
(`check-key` from it now gets "Permission denied"), and the runner
user, its key and the Docker caches from the machine.

### Switching a runner machine off

GitHub only gives jobs to runners that are online, so the workflows need
nothing when a machine is off - as long as another one carries
`janus-publish`.

- **Before switching it off**, stop its services once it is idle -
  `pgrep -x Runner.Worker || sudo systemctl stop 'actions.runner.*'`
  (or "Idle" under Settings → Runners). Stopping them during a job
  cancels that job, and a machine that just disappears fails its jobs
  with "lost communication with the server" after a few minutes - "Re-run
  failed jobs" then.
- **After a long absence**, its Docker build cache is cold: the first
  jobs it takes rebuild the kernel, AWS-LC and HAProxy, and take much
  longer than usual.
- **After 14 days offline**, GitHub removes it. Configure each instance
  again: `sudo ./svc.sh uninstall`, delete `.runner`, `.credentials` and
  `.credentials_rsaparams`, then the `config.sh` and `svc.sh` steps
  below.
- **A test that fails only on one machine** blocks `publish` like any
  other, and a re-run may land on it again (GitHub doesn't let you pick
  the runner): stop its services, re-run, then look into it.

## Setting up a runner machine

On the Proxmox host - an unprivileged Debian 13 container, Docker able
to run inside (`nesting`, `keyctl`), and the host's `/dev/kvm`:

```sh
pct create <id> local:vztmpl/debian-13-standard_<version>_amd64.tar.zst \
  --hostname janus-runnerNN --cores 8 --memory 12288 --swap 2048 \
  --rootfs local-lvm:128 --net0 name=eth0,bridge=vmbr0,ip=dhcp \
  --unprivileged 1 --features nesting=1,keyctl=1 --onboot 1
```

Where the LAN reaches the bridge as a tagged VLAN, add `,tag=<vlan>` to
`--net0` (both containers have `tag=10`): without it the container gets
no DHCP lease.

`/dev/kvm` belongs to the host's `kvm` group, mode 0660 - gid 103 on
`janus-runner01`'s host, 994 on `janus-runner02`'s.
Rather than opening it to everyone on the host, map that one group into
the container, onto the container's own `kvm` group (gid 993 on Debian
13), and let root map it (`/etc/subgid`):

```sh
echo "root:103:1" >> /etc/subgid
cat >> /etc/pve/lxc/<id>.conf <<'EOF'
lxc.idmap: u 0 100000 65536
lxc.idmap: g 0 100000 993
lxc.idmap: g 993 103 1
lxc.idmap: g 994 100994 64542
lxc.cgroup2.devices.allow: c 10:232 rwm
lxc.mount.entry: /dev/kvm dev/kvm none bind,optional,create=file
lxc.cgroup2.devices.allow: c 10:200 rwm
lxc.mount.entry: /dev/net/tun dev/net/tun none bind,optional,create=file
EOF
```

`/dev/net/tun` is for `make controller-libvirt-test` and `make
controller-secureboot-test`: the virtual machines their libvirt host
creates are plugged into a network through it. Without it the first
still runs, without booting a machine, the second is skipped, and each
says so in a CI warning.

Check both gids first (`getent group kvm` on the host and in the
container) and adjust the four `idmap` lines to match.

Inside the container:

- Docker CE from Docker's Debian repository;
- a user `actions-runner` with password-less sudo (the workflows install
  packages and run some tests as root), in the `docker` and `kvm` groups
  (`root` in `kvm` too);
- check: `su - actions-runner -c 'python3 -c "import os; os.open(\"/dev/kvm\", os.O_RDWR)"'`.

A physical machine (`janus-runner03`, a laptop, until 2026-11-30)
needs no container:
Debian 13 installed on it - a desktop doesn't hurt - with the CPU's
virtualization (SVM / VT-x) on in the firmware, so `/dev/kvm` and
`/dev/net/tun` are simply there. Then:

- apt from `apt.sw-servers.net` (its `debian` mirror for `trixie`,
  `trixie-updates` and `trixie-security`, its `docker-trixie` mirror for
  Docker CE), the same user and groups as above;
- never asleep: the sleep targets masked (`systemctl mask sleep.target
  suspend.target hibernate.target hybrid-sleep.target
  suspend-then-hibernate.target` - a desktop's login screen suspends an
  idle machine otherwise) and a `logind.conf.d` drop-in setting
  `HandleLidSwitch`, `HandleLidSwitchExternalPower` and
  `HandleLidSwitchDocked` to `ignore`;
- its battery always on mains, so charging stops at 60 %
  (`battery-charge-limit.service` writes
  `/sys/class/power_supply/BAT0/charge_control_end_threshold` at boot);
- its NVIDIA GPU unused: no test or build uses a GPU, and the docs'
  screenshots must render in software to stay identical between
  runners. With the default `nouveau` driver it stays powered off
  (`runtime_status` `suspended`);
- its runner services started only once the clock is synchronized: a
  drop-in in each `actions.runner.*.service.d/` with
  `Wants=time-sync.target`, `After=time-sync.target` and
  `Restart=on-failure`, and `systemd-time-wait-sync.service` enabled.
  After a power-off it once booted with its clock hours behind (the RTC
  had lost the time): GitHub refused the runners' sessions - "The runner
  registration has been deleted from the server" although it wasn't -
  and they stopped without retrying. A container takes its host's
  clock and needs none of this.

Then each instance, from the official runner tarball (check its sha256
against the release) into `/opt/actions-runner`, `/opt/actions-runner-2`...:

```sh
sudo -u actions-runner ./config.sh --unattended --url https://github.com/swenske/Janus \
  --token <registration token> --name janus-runnerNN[-i] --labels docker,janus --work _work
printf 'LANG=C\nJANUS_TEST_PORT_OFFSET=%d\nACTIONS_RUNNER_ACTION_ARCHIVE_CACHE=/opt/actionarchivecache\n' <offset> > .env
echo ACTIONS_RUNNER_HOOK_JOB_STARTED=/opt/runner-hooks/job-started.sh >> .env
sudo ./svc.sh install actions-runner && sudo ./svc.sh start
```

Install the job-started hook before starting the services (see "No pull
request on these runners"), then the tidy and its timer (see "Disk"):

```sh
scp hack/runner-tidy.sh janus-runnerNN:/tmp/
ssh janus-runnerNN 'sudo install -o root -g root -m 0755 \
  /tmp/runner-tidy.sh /usr/local/sbin/janus-runner-tidy'
# the two units above into /etc/systemd/system, then
ssh janus-runnerNN 'sudo systemctl daemon-reload &&
  sudo systemctl enable --now janus-runner-tidy.timer'
```

A registration token comes from `gh api -X POST
repos/swenske/Janus/actions/runners/registration-token -q .token`.

### Action archive cache

A runner downloads every action a job uses, at the start of the job,
from GitHub's archive of the pinned commit. That archive can fail while
the commit is fine: on 2026-10-15, codeload answered 404 for
`actions/setup-go` v7.0.0's commit for hours, and every image-build job
failed within seconds of starting.

So each machine keeps the archives in `/opt/actionarchivecache`, and
each instance's `.env` points there
(`ACTIONS_RUNNER_ACTION_ARCHIVE_CACHE`, a runner setting - GitHub's own
runners use it). An action found there isn't downloaded.
`hack/runner-action-cache.sh` makes the archives:

- every action the workflows and composite actions pin by commit;
- as `<owner>_<repo>/<sha>.tar.gz`, the layout the runner expects;
- built with git from the commit itself, so nothing comes from codeload.

**Refresh it when a pin changes** (a Dependabot update): a pin missing
from the cache is still downloaded, so a stale cache costs nothing
until GitHub fails again. From a checkout of `main`:

```sh
hack/runner-action-cache.sh /tmp/actionarchivecache
rsync -a --delete /tmp/actionarchivecache/ janus-runnerNN:/tmp/actionarchivecache/
ssh janus-runnerNN 'sudo rsync -a --delete --chown=root:root --chmod=D755,F644 \
  /tmp/actionarchivecache/ /opt/actionarchivecache/'
```

The runner reads `.env` when it starts: after adding the line to an
instance, restart its service, once it is idle (`pgrep -x
Runner.Worker` finds nothing).

## Publishing janusctl on apt.sw-servers.net

A release run ends by publishing janusctl's Debian packages on
`https://apt.sw-servers.net/janus` (README.md): a release on the
`stable` and `testing` suites, a pre-release on `testing` only, and its
promotion (`release-promote.yml`, also on a `janus-publish` runner) the
same packages again on `stable`. Each `janus-publish`
machine holds its own key for it, as the `actions-runner` user - never a
GitHub secret, never copied to another machine:

```sh
su - actions-runner -c 'ssh-keygen -t ed25519 -N "" \
  -C "janus-runnerNN janus-publish@apt.int.sw-servers.net" -f ~/.ssh/id_janus_aptly'
```

On the aptly server (`apt.int.sw-servers.net`), with every
`janus-publish` machine's public key - it creates the `janus` and
`janus-testing` aptly repos (testing starts with everything stable has)
and a `janus-publish` account whose keys can only upload a
`janusctl_<version>_<arch>.deb` and publish them - `make
apt-publish-test` runs it all in a container:

```sh
scp -r packaging/apt apt.int.sw-servers.net:
ssh -t apt.int.sw-servers.net sudo ./apt/setup-server.sh \
  "$(cat janus-runner01.pub)" "$(cat janus-runner02.pub)"
```

The keys it is given replace every key accepted before: a new
`janus-publish` machine, a new key or a machine taken out means running
it again with all the keys that remain. Pin the server's host key in the
new machine's `~actions-runner/.ssh/known_hosts` (read from
`/etc/ssh/ssh_host_ed25519_key.pub` on the server), and check its key
reaches the forced command - `ssh -i ~/.ssh/id_janus_aptly
janus-publish@apt.int.sw-servers.net check-key` answers `rejected:
unrecognized command`.
