# Lab test scenarios

The scenarios a pre-release goes through in the lab, how each one is run
and what it measures - the protocol behind every
[pre-release report](README.md). The newest release runs the same
scenario first, measured the same way, so that each figure has something
to compare with. A report says when a scenario was skipped, changed or
added.

## The lab

| Role | What |
|---|---|
| KVM hosts | the first: Xeon E3-1220 v3 (4 cores), 16 GB, a RAID controller with its write cache; since v2026.10.24-6 a second: the same CPU, 32 GB, two plain SATA drives without a write cache (a synchronous write about 30 times slower). Both Debian 13, QEMU q35, Debian's OVMF 2025.02. Since v2026.10.25 the machines are spread over both: node 01, a backend and the Controller's own machines on the first; the Controller, node 02, the other backend and the screen-only node on the second |
| Router | RouterOS 7 (7.25 since 2026-10-26): the lab's VLANs, BGP with BFD (200 ms × 3) to the nodes; until v2026.10.26 no BGP ECMP (one node carried the anycast route at a time), since then BGP multipath - both nodes carry it, flows spread by addresses and ports (`l4`), the anycast address out of FastTrack ([BGP](../bgp.md#activeactive-behind-routeros-bgp-multipath)) |
| Node 01 and node 02 | 2 vCPU (host CPU), 1 GiB, OVMF without Secure Boot; a schematic with the five extensions (BGP, VRRP, nftables, node_exporter, the QEMU agent); management, front and backend networks |
| High availability | a VIP by VRRP (VRRPv3, 0.2 s adverts, HAProxy's health weighs -100) and an anycast /32 by BGP |
| The auto-scaled node | since v2026.10.14: a machine the Controller creates on the same host, 2 vCPU and 1 GiB from the release's default image, room for 4 vCPU and 2 GiB |
| Backends | two nginx VMs, 1 vCPU each |
| Load client | a 2-vCPU VM on the same host, with `wrk` - up to v2026.10.14, removed since: it took the host's CPUs from the nodes |
| The clients | since v2026.10.14-2, outside the lab's host, reaching the front network through the routers like internet users: the three CI runners (16, 12 and 8 threads), used only while none runs a CI job, and since v2026.10.14-3 a fourth machine that isn't a runner (16 threads, always free: the probes run there; on a 2.5 GbE link since v2026.10.16-4, its path changed - the release measured again; left out of the campaigns from v2026.10.17-2 to v2026.10.18-3 for a memory fault, the probes then ran from a runner; back with its memory replaced for v2026.10.19, where it ran the browser while the load and probes stayed on the runners, to compare; for v2026.11.07 and v2026.11.08 the fourth machine and one runner only - the other two runners' hosts were due for an update -, the release measured again from the same clients). A temporary `wrk` on each, removed afterwards. The host's CPUs go to the nodes |
| Controller | Docker Compose with its updater, an admin with TOTP |
| Proxy | since v2026.10.23-2: Squid 6.13 on the Controller's machine, asking for a username and password, open to the lab's networks only |

The two nodes and the backends saturate the host's 4 cores under a
full load: HAProxy's throughput figures compare releases with each
other, they aren't a capacity measure.

## How it is measured

- **Probes**: a request every 50 ms on the VIP and the anycast address
  (or the node under test), each with a 1 s timeout and stamped with its
  start, the node that answered read from a header. An outage runs from
  the first failed request to the next one that succeeds, so it is
  measured to 50 ms.
- **Path noise**: the network path from a runner sometimes loses one
  request, about one every 1 to 2 minutes, when nothing changes in the
  lab: a request that gets no answer within its second. Before a
  campaign, each prober is run for 2 minutes against an untouched VIP
  (the fourth machine: none lost in 4,385; a runner, for v2026.10.17-2:
  none in 4,680, for v2026.10.18-2: none in 4,678, for v2026.10.19-4:
  none in 5,062). A single isolated
  timeout
  outside the moment a scenario changes something is reported apart
  from the scenario's losses.
- **Load**: `wrk` (4.1.0). Keep-alive connections unless a scenario says
  otherwise.
- **The nodes**: the pre-release's own `janusctl` (from its `.deb`),
  the Janus exporter (`janus_boot_stage_seconds`), a node's
  `/proc/stat` read through its file API for the CPU split with steal
  time, the event log (`system events`).
- **The Controller's pages**: headless Chromium (the docs' pinned one),
  console errors and failed requests collected; since v2026.10.19 every
  palette, light and dark, over the node list (cards and rows) and a
  node's Overview, Metrics, Traffic flow and Storage, with axe (WCAG 2
  A and AA, serious and critical) - on the lab's Controller, whose
  nodes are real and include machines it made, which the demo has not.

## The scenarios

### The Controller's update

The Controller updates itself through its updater, from the newest
release to the pre-release. Measured:

- what it offers: the newest release, and the pre-release apart;
- that installing the pre-release without confirming it's one is
  refused (409);
- the update's length (the updater's job);
- the seconds without an answer, from a probe of `/api/version` every
  0.1 s run on the lab's host (since v2026.10.14-2; from the workstation
  before, whose path adds its own lost requests);
- since v2026.11.02-2, the update is made on a Controller that has been
  a warm standby at some point (the campaign before switched over and
  back): its data directory as a standby left it.

Since v2026.11.04, what a past standby left in the data directory is
read before and after: `ha/control.sock` and the set-asides in
`ha/previous/`; then a stale socket (a Unix socket nothing listens on)
is put at `ha/control.sock` and the Controller restarted, to see it go.

Since v2026.11.04-2, Docker Compose's version in the Controller's and
the updater's containers (`/usr/local/bin/docker-compose version`)
before and after the update - the updater recreates only the
Controller's container -, then after `docker compose up -d` in the
Compose directory, the way its README gives the updater the new image.
Since v2026.11.27 (a Compose fix that reaches the updater only through
that command), the updater's version is read right after the update -
still the release's image - and the `docker compose up -d` is run once
under the same probe of `/api/version` every 0.1 s: what it recreates,
any probe without an answer, the updater's Compose version after, and
the Controller's update check answering.

### The image factory

A node's Update page offers the pre-release apart; asked to, the factory
builds it for the lab's schematic. Measured: the time until the bundle
is ready, and the `schematic-build` run.

### Rolling update under load

Both nodes are updated one after the other through the Controller, each
with `wait_for_health`. Each node is drained first: its VRRP priority goes
to 50 and its anycast route is withdrawn. Both come back once the node is
in service again: healthy on the new version, VRRP not in FAULT, BGP
established. `wrk -t1 -c8` loads the VIP throughout; probes on the VIP and
the anycast address.

Measured: requests lost on each address, each node's time from its
Upgrade to back in service, `wrk`'s rate, 99th percentile and errors.

### HAProxy's throughput

`wrk` on the VIP:

- from one client: keep-alive with 8, 64 and 256 connections, then a new
  connection for every request (32 connections) - 30 s each, two runs;
  since v2026.10.14-3 that client is the fourth machine (a runner
  before, the lab's own client up to v2026.10.14; a runner again for
  v2026.10.17-2 and v2026.10.18-2);
- since v2026.10.14-2, from the clients at once: 256 keep-alive
  connections each, 30 s, two runs (the three runners, and the fourth
  machine since v2026.10.14-3 - except v2026.10.17-2 and
  v2026.10.18-2).

Measured: requests per second and the 99th percentile, with the nodes'
boot stages. When the release's runs couldn't be taken before the
update, the nodes roll back to it for a few minutes (the other slot),
then forward again - the report says so. Since v2026.11.02-2, when the
other slot no longer holds the release to compare with (an update in
place onto another image wrote it), node 01 is updated to that release
first - its image asked of the image factory again if the site pruned
it -, then `abrun` alternates them by rollbacks.

Since v2026.11.27, HTTP/2 too: `h2load` from the build box over clear
text (prior knowledge, `h2c` - HAProxy recognises HTTP/2's preface on
the lab's HTTP frontend, nothing to change) on the VIP, 8 threads, 64
connections of 10 streams, three rounds of 20 s, and one round in each
pass of `abrun`.

### Failovers

On the node holding the VIP and the anycast route, probes for 60 s:

- **node loss**: the VM destroyed (`virsh destroy`), started again 20 s
  later;
- **HAProxy stopped** for 10 s through the API, then started;
- since v2026.10.24-4, under `wrk` on the VIP: **janusd restarted**
  (`janusctl system restart` on the VRRP master, the node page's
  Restart janusd on the backup) - the extension daemons listed before
  and after, one of each expected; and the node **shut down by its
  hypervisor through the guest agent** (`virsh shutdown --mode agent`,
  Proxmox's Shutdown), started again once off; since v2026.10.24-5 the
  restart from the master's node page too, and a machine alone (its own
  VRRP instance) restarted once its janusd has run over a minute -
  init doubles its restart delay for a process that ran less.

Measured: each address's outage, when the node goes and when it comes
back.

### Reboots

On node 02:

- through the firmware, twice;
- through kexec, chained, three times.

Each is timed from the Reboot call to the API answering again. The
kernel log is searched for an oops afterwards. Since v2026.10.25 the
firmware reboots run on node 02 four times and on node 01 twice, each
node's serial console timestamped on its host: the kernel's "Restarting
system", the firmware's boot manager, the next kernel and the API, and
any virtio-net failure in between - for the intermittent slow reboot.
Since v2026.10.25-3, a Controller machine without a variable store and
one with a store, on the same host at the same time: 45 firmware
reboots each through their node pages, each timed to HAProxy answering
again, their consoles timestamped through the Controller's console
stream ("Restarting system" to the firmware's boot manager); and the
new machines' libvirt definitions read on both hosts.
Since v2026.10.31-4, after each reboot - firmware twice, kexec chained
four times - the node's boot stages are read off its Janus exporter
(`janus_boot_stage_seconds`: init, janusd, HAProxy and the API, in
seconds after the kernel started), on node 02 and on the Controller's
longterm machine through its node page, the release measured the same
way first: what a kernel update changes in the boot itself.
Since v2026.11.27 (#716), after each of those boots the kernel log's
`efi:` line - the configuration tables the boot was given: a firmware
boot lists `MEMATTR=` and `INITRD=`, a kernel that disregards the
first boot's tables after kexec says `(… unusable)` - and an update
through the node page with "Reboot through kexec", the release's kernel
starting the pre-release's: its time, slot and the new kernel's line.
Since v2026.12.01-3 (#758, the first DHCP request after a reboot):
the lab's nodes have static addresses, so two temporary machines made
by the Controller with the management interface by DHCP (the lab
router's server), one on the longterm kernel and one on the default
track, are rebooted 13 times through the firmware and 13 times through
kexec on the release, then again after their update; node 01 and the
Controller's longterm machine three times each way. Each reboot is
timed from the call to janusd answering, and janusd's lines of that
boot read: `netmgr: hostname` to the `DHCP lease` line (a lost first
request shows as a 2 s gap) and `boot: api listening`.
Since v2026.11.08-2, the serial console of every one of those boots
on node 02 is kept and read (`serlog`): kernel warnings, oops, "Unknown
kernel command line parameter", AVC denials, the kernel parameters init
writes (the keys compared with the release's, any that fails) and the
CIS line, the boot-timing line, janusd's `hardware:` line.

### Rollback

Node 02 rolls back to the release, then back to the pre-release. Each
roll back is timed from the call to the API answering again. Since
v2026.10.14, `version` also shows the other slot after each one.

### The nodes' health

On both nodes:

- versions (the release, HAProxy, the kernel track, the extensions);
- every service running and healthy;
- SELinux enforcing, with no AVC denial;
- OOM kills;
- the network modules;
- the CIS Debian Linux 13 Benchmark (Level 2 - Server) at 33/33.

### What the pre-release brings

Each campaign checks the pre-release's own features on real nodes. For
example:

- v2026.10.12: `janusctl tui`'s splash screen, and kexec reboots under
  the SMM-locked Secure Boot OVMF;
- v2026.10.14: the other slot and the kept event log - event IDs going on
  without a gap through a power cut, reboots and a rollback;
- v2026.10.14 and -2: auto-scaling, below;
- v2026.10.14-4 and -5: what auto-scaling does when its mode changes or
  its policy goes - the kernel parameters put back, an OOM kill counted
  once - below;
- v2026.10.15: the image with every extension - built by the factory, a
  machine created from it through the Controller, its services and
  denials; the nodes of the previous release naming the new image;
- v2026.10.15-2: the OOM order - every process's `oom_score_adj` on the
  nodes, and the three-cache configuration (below) without janusd ever
  killed;
- v2026.10.16 and -2: log forwarding and the LOGS partition, below - for
  -2, each boot's kernel messages counted by host on the updated nodes;
- v2026.10.16-3: an *unsupported* machine updated through the Controller,
  timed until its profile is applied; a target never saved tested
  through the Controller's API;
- v2026.10.16-4: both kernel tracks updated - a machine on the other
  track (longterm) created through the Controller, the image factory
  building its image; its health, and its kexec and firmware reboots
  timed from its own event log. The lab keeps it for the next kernel
  updates;
- v2026.10.17: dependency updates only - every step against the release
  measured the same morning, the longterm machine updated through the
  Controller, and the Controller serving its rebuilt pages;
- v2026.10.17-2: HAProxy, keepalived and BIRD as static PIEs - where
  each binary's first mapping starts (`/proc/<pid>/maps`), on the
  release and then after the update, a reload, HAProxy stopped and
  started, firmware and kexec reboots and a rollback: a new address at
  every start;
- v2026.10.18-2: the diagnostic tools, on a configuration with a stick
  table, a map and fake passwords applied to both nodes for the
  campaign, then the lab's own put back - the configuration a reader's
  certificate reads (masked) against an admin's; the stick table and
  the sessions under `wrk`, an entry cleared; an invalid request
  carrying credentials, as HAProxy captured it; map lookups; the
  connectivity tests from the nodes to the backends, the Controller and
  the internet, from their own addresses, the VIP and the anycast
  address; a diagnostic bundle made by janusctl and one downloaded
  through the Controller, read for secrets, and the Controller's audit;
- v2026.10.18-3: a short check, its only change being one SELinux rule -
  the Controller, the image factory, the rolling update under load, the
  longterm machine, the nodes' health, and the connectivity tests given
  a source address that resolve a name, from each node's address, the
  VIP and the anycast address, with each node's AVC denials before and
  after;
- v2026.10.19: the Controller's new pages, every palette in both modes
  over the lab's seven nodes with axe (above), a stylesheet laid over
  them to try a fix on the same data before it's in an image; the
  fleet's curves from `GET /api/nodes/metrics`; and what an open page
  costs a node - its janusd's CPU time from `/proc` over a minute, with
  no page, Metrics at a sample a second and at five, and the node list;
- v2026.10.19-2: a short check of its Controller fixes - the same walk,
  nothing laid over the pages - with the update steps and the nodes'
  health;
- v2026.10.19-4:
  - the neighbour table on both nodes, through janusctl and the
    Controller, then the VIP's MAC seen from the backup before, during
    and after a drain of the node holding it;
  - haproxy.cfg's history through the Controller: a change applied, then
    back to the first version under the runners' probes, a reader's
    masked view and refused revert, the history read again after
    firmware and kexec reboots and a rollback to the release and back;
  - the pages showing them, in two palettes (Janus and Everforest).
- v2026.10.20: the Controller's serving of its pages - the Controller's
  own page and a node's page through it, with the session: each file's
  `Cache-Control`, `ETag`, gzip, a 304 on `If-None-Match`, a directory
  not listed, and the main bundle's bytes on the wire, plain and gzipped
  (`s-static`); the rest of the campaign against the release measured
  the same morning, the nodes' janusd being the one with the faster
  paths;
- v2026.10.20-3: the console's share, under load - a node's HAProxy
  logging every request to its stdout under `wrk`, init's and janusd's
  CPU with the share at its default, at 0 (set with `janusctl`, read
  back through the Controller's relay and the exporter), then at the
  default again (`x-budget`); and a node without a serial console - a
  machine made by hand on the lab's host from the screen-only
  schematic's image, provisioned by NoCloud, approved, read through
  the Controller's relay since nothing prints on its serial port: its
  serial log's size, its version and health, a screenshot of its
  screen, then the same load with init's CPU (`screen-machine`,
  `x-screen-load`); from v2026.10.21 the image is the factory's - no
  node runs that schematic, so the script asks for the build first;
- v2026.10.22: the node pages' shared assets - two nodes' pages through
  the Controller naming the same `/node-app/` script, its caching
  headers, a 304, public while a node's API isn't (`s-static-node-app`);
- v2026.10.22-2: single sign-on on the lab's Controller - a Keycloak (the
  image CI's test pins) started on the Controller's own host with a
  certificate of a CA made for the test, the provider set up through the
  API and checked with **Test**, then headless Chromium through
  Keycloak's pages: a reader and an admin made by the groups, one
  refused, signing out of Keycloak too, Keycloak's second factor counted
  with an `acr`; the settings file's owner, mode and secret on the
  Controller's volume; everything removed afterwards (`sso-keycloak`,
  `sso-check`). And the minute-long update reboot looked for: the
  rolling update to the other slot and back under load, both nodes'
  serial consoles timestamped on the lab's host as they're written
  (`x-slow-reboot`).
- v2026.10.23: where the exporters listen after the update - every
  address kept, the `listen-default` marker - and on the main interface
  once asked (`exporters`, then `-address auto` on node 02 and back);
  each connection's byte counters under `wrk`, Netstat read twice
  through the node's page (`netstat-load`); janusd's reboot lines in the
  lab's log server (`reboot-steps`); and an A/B throughput run, node 01
  on each slot minutes apart (`ab-bench`).
- v2026.10.24: clusters of the two nodes made by the Controller, below;
  a node's state carried to a new machine - the longterm machine given a
  configuration, a map and a kernel parameter for it, exported into a
  machine the Controller made, compared, the machine destroyed; the
  accept queues' memory suggestion's listeners; and HAProxy's reload
  under load on a node on its own, four reloads twice, on the
  pre-release and on the release (node 01 on each slot minutes apart,
  `reloads`).
- v2026.10.24-2: the clusters' in-sync under load and a member removed
  with the ticket keys checked by TLS resumption (below); a member of a
  cluster of Controller machines recycled under load (Recycling).
- v2026.10.24-3: a **full campaign**, every scenario and every feature
  at the user's request: the factory's every-extension, HAProxy 3.0 +
  longterm and HAProxy 3.2 images on demand; on a machine with every
  extension, network and firewall trials left to revert, VRRP, the BGP
  gate, Consul's validation, kernel parameters (trial, cancel, timeout,
  refusals, a reboot), LOGS and the audit, the exporters' addresses, the
  HAProxy history, runtime maps/ACLs and SNI certificates, the console's
  share, its state carried into a machine of another image; Let's
  Encrypt's four paths (as v2026.10.23-2); auto-scaling and two OOM kills
  on a plain machine; the Controller's 9 tabs and a full node's 36
  pages in two palettes and both modes with axe on WCAG 2 A/AA,
  accounts and roles, single sign-on (as v2026.10.22-2), scoped tokens,
  enrollment tokens, a machine resized, re-addressed, moved to another
  image and locked, the release's Terraform provider with OpenTofu,
  backups to a bucket of their own, `janusctl`'s sign-ins; the clusters
  from creation to deletion, a member removed and joining again, and
  the recycle under load.
- v2026.10.24-4: janusd restarted on a machine with every extension
  (its own VRRP instance, no peer), on the VRRP master and on the
  backup from its node page, and the master shut down by its
  hypervisor through the guest agent (Failovers); the clusters' in-sync
  under the three runners at once; the six node pages v2026.10.24-3's
  axe run had findings on; a cancelled kernel parameter trial; a quick
  clusters pass with the recycle under load.
- v2026.10.24-5: the restart and the hypervisor's shutdown again, with
  the drain first (Failovers); `-h` on the power commands; clusters
  made on the hypervisor and scaled, and auto-scaling, below.
- v2026.10.24-6: the hosts' identities after the update (their SSH host
  keys) and the machines' views; the clusters' anti-affinity on the
  lab's two KVM hosts, a VRRP version under auto-scaling, below; the
  slow reboot chased with the serial console timestamped on the host.
- v2026.10.28-2: the campaign after two pre-releases without one, against
  the release; HAProxy's throughput with node 01 alternating between
  both versions and its CPU time by mode per request (`cpuab`); Consul
  joining a Consul server of the same version run next to the
  Controller for the test; the libvirt preparation's UEFI firmware step
  on the lab's hosts; the longterm and Let's Encrypt machines updated
  through the Controller.
- v2026.10.29: the cluster's update in place under load in place of the
  rolling update, and a drained member rebooted (Clusters, below); two
  machines on networks without DHCP, one per version, their boots read
  from the console through the Controller; a machine with the guest
  agent and its management network in DHCP mode; the new VRRP and BGP
  counters read from both nodes' exporters; headless Claude Code with
  the plugin's hook against a node, a reader certificate; HAProxy's
  throughput again with node 01 alternating both versions (`abrun`).
- v2026.10.30: BIRD held while HAProxy is gated, measured on both
  versions with the node's own BGP counters, and a drained member's
  reboot with them; a machine on the pre-release changing its image;
  a log target paused and resumed; the Controller's audit page (all
  below).

### HAProxy killed by the kernel

Since v2026.10.14-3, on the auto-scaled node (1 GiB, auto-scaling
paused), with probes on it:

- **The configuration**: three 400 MB caches, which HAProxy writes
  through when it starts - more than the node's memory together.
- **Applied several times**: the kernel's OOM killer kills the new
  process, and sometimes the serving one after it.
- **Measured for each try**:
  - what the kernel killed (`kernel.oom_kill`);
  - whether the configuration was refused and the previous one put back;
  - whether janusd started HAProxy again (`haproxy.restarted`) when the
    serving process died;
  - the time until the node serves again, and the requests lost.
- **Once with auto-scaling on**: the memory step that follows an OOM
  kill at once, then paused - back to its size.

### Auto-scaling

Since v2026.10.14, on the auto-scaled node, with probes on it
throughout. The return delay is 10 minutes instead of 30, to fit the
campaign; every other threshold keeps its default.

| Step | How | Measured |
|---|---|---|
| Created | the Controller creates the machine from the release's image | time to ready |
| Updated | since v2026.10.14-2: the machine's version changed through the Controller | time, its record afterwards |
| A policy set | maxima 4 vCPU and 2 GiB, mode observe: the one restart it takes | time, HTTP unanswered |
| Observing under load | `wrk` for 7 minutes | the journal and the status say what it would do, nothing resized |
| On, the host saturated | load through the backends: the node, both backends and the load share the host's 4 cores | the steps taken or refused, the node's steal time, HAProxy's idle time, lost requests |
| On, the node alone | since v2026.10.14-2: HAProxy answering by itself, the three runners loading it - the host's CPUs left to the node | the same |
| Back to its size | the load gone | each step down after the return delay, lost requests |
| Memory under pressure | a 700 MB HAProxy cache on 1 GiB (7 % of the memory available), removed after 6 minutes | the step up, the kernel parameters following (`tcp_mem`, `fs.file-max`), the step down, the parameters back, lost requests |
| Paused | the policy's mode set to paused | back to its size, how fast |
| Modes and removal | since v2026.10.14-4: on, an OOM kill (the three-cache configuration below), the usual configuration back, paused, on again for 2 minutes, the policy removed | the kernel parameters back with its size and before the removal's restart; no step on again for a kill already answered (since -5); the node's events and probes throughout |
| Put back with HAProxy down | since v2026.10.14-6, on a machine whose kernel parameters nobody changed by hand: the three-cache configuration applied until it runs at 2 GiB, then paused (back to 1 GiB, where it can't run), on again, the policy removed at 2 GiB | the parameters confirmed back at 1 GiB and still there past the trial's 2 minutes; put back before the removal's restart; HAProxy's processes listed every 3 s |
| Its pages | the Hypervisors tab: the machine's card, its status, its journal | both themes, no console error |

### Log forwarding

Since v2026.10.16. The log servers: a single-node Elasticsearch (2 CPUs)
and a Logstash (1 CPU, syslog over UDP, TCP and TLS with its own CA) on
a Docker host of the home network, behind its reverse proxy.

| Step | How | Measured |
|---|---|---|
| From the Controller | its Log forwarding page through the API: its own log and audit to Elasticsearch; a profile for every node - Elasticsearch and Logstash over TLS | each node's state (applied, *unsupported* for the older ones), `managed by` on the node, what each data stream and Logstash received, by host |
| A new machine | created by the Controller from the release's image, then rebooted | time to ready, its LOGS partition and boots (its node page), the profile applied at admission, its boot's kernel messages in Elasticsearch |
| The updated nodes' reboots | the firmware and kexec reboots below, forwarding on | each boot's kernel messages in Elasticsearch and the host they're under |
| Throughput | the benchmark below with forwarding on (a profile's default sources) | against the release, measured the same morning |
| The cost | on a node of the branch with LOGS, HAProxy answering every request itself, four clients for a minute: no log, `log stdout` sent nowhere, to syslog, to Elasticsearch, with the access logs on LOGS, HAProxy's own `log` over UDP and through a TLS ring | requests/s, janusd's and HAProxy's CPU, the lines HAProxy dropped (`DroppedLogs`), what the target sent and dropped, what the server kept, LOGS's write rate; then the queue drained |
| A cluster's records | since v2026.10.26: a cluster's members (given a gateway on the management network to reach the targets) and the nodes in none; a Debian rsyslog (`hack/rsyslog`) beside the Controller added to the profile for the test | the cluster's fields in Elasticsearch, by host; the RFC 5424 structured data as rsyslog parsed it; the profile put back |

### Let's Encrypt without the internet

Since v2026.10.23-2. A machine the Controller creates from the
pre-release with the Let's Encrypt extension, worked through its page
only (it has no credentials of its own). Its internet is cut at the
lab's router (its new connections to anything outside the lab
rejected). The CA is a private Pebble on a machine outside the lab,
reachable from inside only on the Controller's own host through a tunnel
- the node can never reach it directly, the proxy and the Controller
can; its DNS test server answers DNS-01 behind an `httpreq` provider.
Two certificates: two names over HTTP-01, a wildcard over DNS-01.

| Step | How | Measured |
|---|---|---|
| The checks | the page's **Test**, each way, against Let's Encrypt's own directory and the private CA: directly, the proxy without and with its password, the Controller's relay | what each says: reached in how long, or why not |
| Through a proxy | the configuration with the proxy's URL and credentials | time to both certificates, served and checked against the CA's root; the proxy's log (tunnels, the DNS API's calls, the user) |
| Through the relay | the relay turned on (its address, the CA allowed), the path chosen on the page, both renewed | a new serial served; the relay's journal; what fails and why |
| Ordered by the Controller | its account and DNS provider on its tab, the path chosen on the page, a renewal asked for | time to both installed, new serials served; the node's and the Controller's logs; no tunnel through the relay |
| The node and the pages | its health afterwards; both Let's Encrypt pages with the real data | AVC denials, the CIS audit; both themes, axe, console |

### Clusters

Since v2026.10.24. The lab's Controller makes a cluster of node 01 (the
source, holding the VIP and the anycast route) and node 02 through its
API, as its Clusters page does; under load, `wrk` on the VIP from one
runner and the probes from another. Each member's stick table is read
through `janusctl` along the way, its counts compared with the requests
`wrk` and the probes made.

| Step | How | Measured |
|---|---|---|
| Created | both nodes, their front addresses | time to made; the locks (a change straight to a member refused) |
| A stick table | a version adding a table replicated over the peers (`peers janus`, `track-sc0 src`) | the backup's table against the master's |
| Rolling apply under load | a version changing a timeout | its time; requests lost; `wrk`; the tables' counts carried on |
| A member destroyed under load | the master destroyed, started again | outages; the backup counting on; when the master has the table back, against when it takes the VIP back; the final counts against `wrk`'s |
| A member rebooted | the backup, through the firmware | HAProxy's stop (janusd's line), API back, the table learnt back |
| Drained through the Controller | the master drained, then undrained, under load | time to drained, requests lost, the cluster's problems |
| VRRP from a template | each member's priority as a variable, the master's `keepalived.conf` templated, applied managing VRRP | each member's rendered configuration against the one written by hand; the VIP; the lock |
| Applies with and without VRRP | rolling applies of a `haproxy.cfg` change under load, VRRP managed then not | requests lost, `wrk`'s worst latency and errors |
| In sync under load | `wrk` through the VIP, each request a stick-table update; each member's `cluster status`, its exporter's `janus_cluster_peer_table_synced` and the Controller's check, sampled during the load and after (since v2026.10.24-2) | in sync or "catching up", member by member, under load and idle |
| A member removed under load | the backup removed through the API, with a TLS frontend naming the ticket key ring on both and a session saved from the master before (since v2026.10.24-2) | time, requests lost; the rings' SHA-256 after - the departed node's own, the master's renewed; the session resumed nowhere; the departed node's drain, as it reports it |
| Updated in place under load | `POST /api/clusters/{id}/upgrade` from the previous release to the pre-release, `wrk` and the probes running (since v2026.10.29, in place of the rolling update) | requests lost, each member's drained-to-back time, the journal's steps, the tables and slots after |
| A drained member rebooted | the backup drained, rebooted through the firmware, the router's routes read every 0.75 s until undrained (since v2026.10.29) | the member's VRRP state and BGP protocols at boot, the router's routes, which node the probes reached |
| Undrained the moment it answers | the backup drained through the Controller, rebooted (kexec three times, the firmware three times), undrained through the Controller as soon as its janusd answers - its port polled every 0.1 s, then `janusctl version` (which waits for a node instead of failing); on the previous release's Controller first (since v2026.10.31) | each first undrain's outcome and error, how long after the API answered it was sent |
| Back on its old slot | the cluster updated in place to the other release; the first member's VM destroyed and started again the moment its janusd answers on the new slot (its one boot try taken, not yet confirmed), so init reverts it (since v2026.10.31) | init's revert line, when the Controller's journal says reverted, that the update stops before the next member, both members' slots after |
| A table keyed on a string | since v2026.11.27: in the same version, a second table `type string len 32` tracked on a request header; the load sends 24 keys - 16 short, 6 longer than 32 characters, 2 equal in their first 32 - through the update in place | each member's keys and counts of both tables, compared member to member and with `wrk`'s requests; the long keys cut to 32 |
| Close reloads of a member | since v2026.11.28 (#701, #731): `wrk` with `Connection: close` and the string keys from the build box on the VIP and straight on node 01 (so it counts all along); both members' two tables read in parallel every ~0.35 s; node 01's HAProxy stopped and started (a fresh process - `service restart` is a reload), then 11 `haproxy reload` 3 s apart, the first 0 to 4 s after the start; or the same 11 reloads of a HAProxy running for minutes. On the release, then on the pre-release after the update in place | every fall of a key's count per member - a dip (back within 3 s) or a reset (it stays low) -, both members at once or not; the increments missing per table (`wrk`'s completed requests against what each table's sum gained, read before and after the load); janusd's lines about the tables and each reload's length; handovers, probes |
| Both members counting the same keys | since v2026.11.29 (#701, #735): the close reloads above plus a keep-alive `wrk -t2 -c8` with the string keys straight on node 02 all along (active/active: node 02 serves the same keys, ~11,000 requests a second); first a run without any reload, as the control | the falls of each key on each member, dips and resets; the share of the requests each table's sum gained, against the control's (two members writing the same counter: the last write wins, so the tables gain well below the requests without any fault) |
| The other HAProxy branches | since v2026.11.29: two temporary machines of the members' extensions with `"haproxy":"3.0"` (then `"3.2"`) - a member of another branch is refused by the lab's cluster - in a cluster of their own with the same tables; `Connection: close` load straight on the first, keep-alive straight on the second, 11 reloads of the first 3 s apart; a run without reloads first | as above, per branch |
| A cold start | since v2026.12.01-3 (#755): HAProxy stopped on both members at once, then started on both at once (two fresh processes, neither with an old one to learn from); from the moment both starts returned, every 0.5 s for 8 s, a request with a new string key straight to each member; both members' string tables read every ~0.3 s. Three tries on the release, three on the pre-release | for each key, when it reached the other member after it was made |
| A member that joins | since v2026.11.28 (#734): a temporary machine of the members' schematic (another is refused), keepalived on the VIP's instance at the lowest priority, added under the same load, the three nodes' tables read all along | the time; its janusd line at its first version (no wait: "the running process doesn't share …"); its first sample's keys and counts against the others'; the three tables at the end; probes, `wrk` |
| Leaving and back at once | since v2026.11.28: that member removed, added again 5 s later, under the load | each call's time; whether its reload into the cluster's section waited; when its entry drain ended; its table back; its VRRP state every 0.4 s while drained and out (a departing member becoming master is what to look for), the router's MAC for the VIP and the anycast routes |
| Deleted | | time; the nodes on their own - each with a ring of its own -, the lab's configuration put back |
| The page | the Clusters list and the cluster's tabs with these data | both themes, axe, console errors, failed requests |

A `janusctl` fleet's cluster isn't run in the lab: its nodes trust the
Controller's fleet (the report says why).

### Recycling

Since v2026.10.24-2. The lab's Controller makes two machines from the
pre-release, each with one interface by DHCP (a recycle clones a
machine's interfaces; a static address is recycled keeping it, below),
and a cluster
of them: a stick table, a TLS frontend naming the ticket key ring, VRRP
from a template with a VIP of their own on the management network.
`wrk` on that VIP from a runner, the probes from another, then the
master recycled through the API as the page does.

| Measured | How |
|---|---|
| The recycle's time | from the call to the cluster idle |
| Requests lost on the VIP | the probes; `wrk`'s errors |
| The VIP moving once | who served each probe; each member's keepalived log, its MASTER transitions before and after |
| The stick table on the newcomer | its count against the requests sent (`wrk` + the probes) |
| The old machine | gone from the Controller and the hypervisor |
| The ticket keys | the remaining members' rings shared and renewed; a session from before no longer resuming |
| The journal, the page | each step journaled; the Members tab and its Recycle form in headless Chromium, both themes, axe |

Since v2026.11.17 (#515, #643, #647), **a static address kept**: two
throwaway machines from the pre-release's factory image of the lab's
schematic, one on each host, each with a single interface on a free
static address of the management network (checked: no ping answer, the
router's ARP entry failed); a cluster of them with a stick table,
keepalived from a **unicast** template built on `{{ .Member.Address }}`
and `.Peers` (a VIP of their own, priorities 150/100) and a firewall
matching the interface. The member holding the VIP is recycled with
**It takes its address** and a temporary address, then moved to another
free address and back with **Address**. During each, from the build
box: the VIP probed every 0.2 s, the lab router's ARP entries for the
VIP, the members' and the temporary addresses every 0.2 s (a RouterOS
`:for` loop over ssh printing `/ip arp`, each line stamped as it
arrives), each member's VRRP state through its node page every 0.3 s
(`kawatch`, summarized by `kasum.py`), each member's keepalived log
afterwards (its transitions to the second - the node page's state lags).

| Measured | How |
|---|---|
| Each step's time | the cluster's journal from the call; since v2026.11.17-2, the move itself: from the member's keepalived stopped to "moved … confirmed there" (about 5 s since #663, 34 s before) |
| Requests lost on the VIP | the probes (none expected: the member's share goes to the others while its address moves) |
| Never two masters | both members' VRRP states and keepalived logs; the router's MAC for the VIP |
| The router following the address | the moment its ARP entry for the address takes the newcomer's MAC, against the address added on it (janusd's netmgr line) |
| What follows the node | the machine's record (address, MAC), the node list, `Member.Address`, every member's rendered `keepalived.conf`, the old machine gone from its host |
| The refusals | on a throwaway cluster: a member by DHCP, no temporary address, a temporary address equal to the member's, a cluster of one member, a cluster `firewall.nft` naming `.Member.Address` - each for a takeover and for **Address**; the answer's code and time (a 409 at once since v2026.11.17-2), the cluster's state right after, the journal, the Controller's machines and both hosts' libvirt domains before and 15 s after (`refuse`) |
| A version keepalived refuses (#648) | `keepalived.conf` on an interface the nodes lack: where the apply stops, its message, each member's `keepalived.conf` before and after, the VIP |

**Addresses announced** (#647): a `/24` and a `/32` added to a test
node's interface on trial while the router holds a stale entry with
another MAC for each - which entry takes the node's MAC, and when; and
at boot, a machine destroyed and another made at the same address on
the other host (`arpswap`), the router's entry and a ping every 0.2 s,
on the release first.

### Clusters on the hypervisor, and scaling

Since v2026.10.24-5; on two KVM hosts since v2026.10.24-6 (the second
host added between the two campaigns):

| Step | How | Measured |
|---|---|---|
| The hosts' identities | each record's `host_id` after the Controller's update, against each host's SSH host key (`ssh-keyscan`); the machines' views (`GET /api/machines`) and their events | the form, distinct per host; no move journaled |
| Two records, one host | a second record to the first host's SSH server (another address), its key added to the Controller's account there and removed after | both records' host identity |
| Anti-affinity required | three new machines asked on the records of both hosts (one host per machine: one too many); then two | three refused before anything is made, the hosts named; two placed one per host, the libvirt domains where the journal says |
| A recycle, a member more | with required: a member recycled; three members asked for | where the new machine went; the refusal and its reason |
| Anti-affinity preferred | the cluster made on both records | its time; the placement journaled; the page's same-host problem, each member's host |
| A recycle | a member recycled | where its machine went, the journal |
| Scaling | a version answering on port 80 with a stick table; the members set to 3 then 2 while two runners load one member each (`wrk`, as a balancer in front would), probes of both | the times; `wrk`'s errors, lost probes; the new member made like the newest; the removed one's machine destroyed |
| Auto-scaling | the policy at its shortest windows (1 min out, 5 min in, 1 min cooldowns); `observe`, then `on`, under the runners' load on the members (one vCPU each); then the load stopped | the load as the engine reads it; its journal (would add, adding, taking out) and the times; the member added's share of the traffic |
| A VRRP cluster | a version with a keepalived template applied with auto-scaling observing, then on (409 since v2026.10.24-6), then off; then auto-scaling asked | the refusals; the VIP answering once applied |
| The pages | the cluster's page and the New machines form, two palettes, both modes, axe | page and console errors, findings |
| Placement by memory | since v2026.10.25: clusters of new machines on both hosts' records, the smaller host's listed first - anti-affinity off (three machines), preferred (three), a machine only the bigger host has room for, requests no host can take (required and off); a member recycled in each mode | where each machine went against each host's memory available; the refusals' words, nothing made; the recycle's host against the members' |
| Terraform's `janus_cluster` | since v2026.10.25: OpenTofu at CI's pinned version, the provider from the pre-release's archive, a token made for it: two members required; three (refused on two hosts); the anti-affinity changed (a replacement); members 2 → 3 → 2; `autoscaling` set and removed; destroy | each apply's time and outcome, where the machines went, a plan with nothing to change after each step, the machines gone after destroy |
| The policy's durations | since v2026.10.25: `PUT .../autoscale` with the `*_seconds` names, then with the nanosecond names older Controllers used | what `GET` gives back |
| A balancer in front | since v2026.10.25-2: an HAProxy in a container beside the lab's Controller, its servers set only by the balancer hook through a receiver that checks each call's signature and applies it through HAProxy's runtime API; `wrk` (keep-alive, 25,000 requests a second) and a probe through it, from the machine that isn't a runner; a member drained and undrained, the members set to 3 then 2, a version applied (every member reloading); the receiver answering 503; the balancer with and without retries on empty responses | each call against the journal's drain and removal (told before, the drain delay); each member's share in the balancer's counters; `wrk`'s errors and the probes; the refusal, the cluster's problem, the next check calling again |
| Terraform's balancer block | since v2026.10.25-2: `janus_cluster` with `balancer` (the receiver above, its secret a sensitive variable); the drain delay changed; the block removed | the receiver's calls; a plan with nothing to change after each step (the secret never read back) |
| The Controller's metrics | since v2026.10.25-2: `GET /api/metrics` with a reader API token, under the load above with auto-scaling observing | the families; the load figures against the cluster's view and each member's own HAProxy idle on its page |
| A cluster deleted with its machines | since v2026.10.25-4: a cluster of new machines on both hosts deleted from its page with "Delete the members' virtual machines too" ticked; another without | the dialog, the call; the cluster and machines gone, and when; both hosts' domains, the pool's volumes and the variable stores against before (nothing else gone); the audit; the machines kept without the box |

### Replacing a node, node to node

Since v2026.10.25-2, on three fresh Controller machines: one given a
configuration of its own (a marker in `haproxy.cfg`, a file, a kernel
parameter confirmed), its state pulled by another with `janusctl -n NEW
system state import -from OLD`, then by a third with `-identity` -
since JANUS-2026-031 (security review 2026-11-05 #5) with `-kit`, the
Controller's recovery kit from the lab's secrets, after the same
command without it.

| Measured | How |
|---|---|
| What arrived | the new node's configuration, its answer, the file's SHA-256, the kernel parameter |
| The identity | the CA the new node's API certificate is issued by, before and after - its own without `-identity`, the old node's with it |
| The identity's certificate (#031, #033) | `-identity` with the sign-in's certificate: refused, nothing staged; with `-kit`: granted, the old node's log naming `kit:<account>`; `system state export -identity` the same, without and with `-kit`; since JANUS-2026-033, an admin certificate the node issued through its API (`pki generate-client-config`, the Controller's node page) refused the identity and `access trust-reset` too, a rescue certificate let through |
| The way it went | both nodes' logs: the grant (until when, the identity or not, by whom), the export by the transfer certificate, the import |
| The refusals | a grant asked with a reader's certificate; a second import onto a node already in use |

### A cluster from a node

Since v2026.10.25-3, as the migration of a load balancer already
serving: node 01 given a map, an error page and an uploaded certificate,
then **New cluster → New machines → Start from** node 01 on the
Controller's page, in a browser (two machines, anti-affinity required,
both hosts).

| Measured | How |
|---|---|
| The time | the call to the cluster made, from its journal |
| The node untouched | its `haproxy.cfg`'s SHA-256, files and certificates before and after; in no cluster |
| The way it went | the node's log and audit: one grant (by whom, until when, the identity or not), one export by the machine's transfer certificate, from the machine's own address |
| What the members got | their `haproxy.cfg` against the node's, the files' SHA-256, the certificate loaded; each one's CA, hostname and address its own |
| A `bind` on the node's own address | the node given one, a one-machine cluster seeded from it: refused or made, what the member listens on; the node's configuration put back |

### Let's Encrypt in a cluster

Since v2026.10.25-3, on the cluster above: a private ACME CA (Pebble)
behind the lab's proxy, its DNS answering every name with the member
that **doesn't** order, so each HTTP-01 challenge is answered by it. Two
certificates (HTTP-01 and DNS-01) configured on the secrets' source
through its page; versions adding the HTTP-01 rule, then a TLS frontend.
Since v2026.10.25-5, the CA is pointed at another member through the
DNS server's management API, without restarting it: the count of
certificates it issued then covers the whole test.

| Measured | How |
|---|---|
| Who orders | each member's Let's Encrypt status (ordered by, the account it answers challenges with), the journal |
| A renewal asked of the member that doesn't order | refused, and how |
| Pulling | a renewal forced on the orderer, **Check now**: the journal, the serial each member serves |
| The handover | the secrets' source changed on the page, **Check now**: who orders, the CA's issued certificates, each member's challenge answer; the CA pointed at the old orderer and a renewal asked of the new one |
| The stick tables across it | since v2026.10.25-5: a version with a stick table replicated over the cluster's peers (a string key from the query, `http_req_cnt`), a few hundred keys sent; each member's count before and after the handover, and each HAProxy's restart time |

Since v2026.11.17 (#644, #645), **Let's Encrypt managed by the
cluster**: two throwaway machines with the extension, a cluster of them
with the HTTP-01 rule, the same private CA (its DNS answering with the
member that doesn't order), the configuration set on the cluster
(`PUT /api/clusters/{id}/letsencrypt`, `cle`):

| Measured | How |
|---|---|
| Test | each member's answer, each way (proxy, direct, the relay), before and after a configuration |
| The configuration | the time to set it; the version's `letsencrypt.json`, the list of versions and the journal searched for the proxy's password and the provider's settings |
| The certificates | the first order - on members never configured for Let's Encrypt, no account key imported, each HTTP-01 challenge reaching the follower: the account the follower answers with sampled every 0.1 s around the setting, the CA's log for invalid authorizations (since v2026.11.17-2); **Renew** on the cluster; the check; the serial each member serves, verified |
| The lock | a member's own apply from its page and `janusctl`; `janusctl cluster release acme`, a change, the check's drift; the cluster's next setting |
| No reload | each member's HAProxy uptime around a Let's Encrypt-only change |
| The member that orders changed | the mode on each member, who answers HTTP-01 with which account, a renewal validated on the follower |
| A newer version waiting | the 409, then each `base` |
| An account key | imported on the cluster: each member's thumbprint, a renewal, the key searched for in the versions and the journal |
| Ordered by the Controller | its account and provider, its ordering policy, Renew and "Order what's due now", the certificates on both members; since v2026.11.17-2, a name the policy refuses, the rule added, then the cluster's **Renew** alone: the time to each certificate against the back-off |
| The managed domains | an apply whose `managed` leaves `acme` out, then one taking it back: the journal's entries (since v2026.11.17-2, #664) |
| The tab | both themes, read-only and Editing, Test clicked (`clpage.mjs`) |

### A RouterOS router in front

Since v2026.10.25-3, on the lab's router, for the campaign only (taken
back off after): the REST service with a self-signed certificate open to
the Controller's address, a group and a user as the guide says, an input
rule for the Controller. The members given a test /32 and a frontend
answering their name.

| Step | How | Measured |
|---|---|---|
| The routes | the balancer set (`routeros`, the fingerprint, `check_gateway`) | the routes and their flags on the router, the journal |
| The spread | new connections from the four clients, the router's hash `l3`, then `l4`, then `l4` with the /32 out of FastTrack | each member's share per client; connections reset |
| A drain | `wrk` (keep-alive) from a runner and new connections every 50 ms from another; a member drained then undrained; then each alone | the journal's order (told, then drained); lost probes; `wrk`'s errors against a run without a drain |
| Drift | a route deleted by hand, another changed, **Check now**; a route of the router's own to the same prefix | the journal; the routes after |
| A member lost | its machine forced off, not drained, probes running | how long its share failed; its route's flags; back once started |
| Removed | the balancer removed | the routes left |

### A cluster's members on the pages

Since v2026.10.26: a cluster of new machines on both hosts with
keepalived, a version with a virtual IP (the members' priorities as
template variables) and a stick table, managing HAProxy, its files and
VRRP. In a browser, as an admin:

| Step | Measured |
|---|---|
| A member's top bar | the badge's words, its link followed, the VRRP role |
| The pages of what the cluster manages | the lock notice, the buttons offered |
| A write through a member's page API | the node's refusal, the Controller's answer |
| An admin's release from the page, a change, **Check now** | the cluster's problems and journal; `janus_cluster_member_drift` and `_released` |
| The version applied again | the drift gone, the lock and the notice back |
| The master's HAProxy stopped, then started | the address's move, each badge's role after |
| The Nodes page | the cluster's frame in cards and in the list |

### The Controller's metrics and the alerts

Since v2026.10.26: a Prometheus on the build box (the image the
repository's `promtool` checks use) scraping the cluster's members'
Janus exporters and the Controller's `/api/metrics` with a reader API
token, `examples/prometheus/janus-rules.yml` loaded, every 5 s.

| State | Measured |
|---|---|
| A member released and drifted | each `janus-clusters` alert's state |
| A member's HAProxy stopped | when JanusClusterPeerDown goes pending and fires; the others; the Controller's peers figures after a check |
| A member's HAProxy stopped, a check | `janus_cluster_member_error` and the figures it can't read |
| Back in step | all inactive |

### Settings

Since v2026.10.26, in a browser, each choice made on the Settings page:
the Nodes page's requests counted over 30 to 65 s (the refresh, an
admin's floor, the figures off and on), its units (bits), a node page's
times (UTC); reset to the defaults. The Hypervisors tab's lists with the
lab's two hosts.

### The Traffic flow's rates

Since v2026.10.26, on a cluster's member: a TCP frontend relaying a
100 MB file served beside the Controller, downloaded at 2 MiB/s from
outside, the frontend without then with `option contstats`; the page
read every 2 s in a browser - the frontend's, its backend's and the
interface's rates, the hourglass and its tooltip; the dots' animations
tagged, then counted again after 12 s of refreshes; reduced motion.

### A network change on the VRRP master

Since v2026.10.26-2: under probes of the VIP and the anycast address
(50 ms, from the fourth client), a network configuration applied on the
node holding the VIP - an address no one announces added to its front
interface, taken away 12 s later; keepalived's "reports IP … removed"
lines counted on that node before and after. Measured: the lost probes,
VRRP's transitions at the applies. The newest release first.

### The same IPv6 anycast address on both nodes

Since v2026.10.26-2, for the campaign only (taken off afterwards, the
router's export compared with the one from before): a ULA `/64` on the
front network and one on the backends', on the router; BGP over IPv6
with both nodes (`afi=ipv6`, BFD, the lab's multipath, IPv6 hashed by
ports), only `/128`s from the anycast prefix accepted, IPv6 BGP/BFD let
in and the backends let through to the anycast address; on each node an
address on the front `/64`, the same `/128`, an IPv6 gateway, an IPv6
session exporting a `haproxy_*` static route, HAProxy on IPv6.

| Step | Measured |
|---|---|
| The configuration in place | each node's `/128` flags (`/proc/net/if_inet6`: nodad, dadfailed, tentative); the router's routes to it, the sessions, BFD |
| A backend VM asking the anycast address through the router every 50 ms for 30 s, node 01's HAProxy stopped 8 s in the middle | failed requests, outages, which node answered |
| The rolling update with it in place | it survives the update (both nodes' configuration kept) |
| Since v2026.10.26-3: each node's own TCP connections to a backend address the source rule ties on (as few leading bits shared with the nodes' `/64` as with the anycast prefix), routed by the router | the connecting socket's local address; failed connections |

Set on the newest release first, then measured again once the rolling
update took both nodes to the pre-release.

### A server drained, HAProxy reloaded

Since v2026.10.27-2: under probes of the VIP and the anycast address
(50 ms, from a runner) and `wrk` on the VIP (8 keep-alive connections,
another runner), on the node holding the VIP, `janusctl haproxy
server-state` on one backend server - drain 20 s, ready 10 s, maint
20 s, ready -; then that server drained and `janusctl haproxy reload` on
that node, then on the other. Measured: the lost probes, which backend
server answered each VIP probe in each phase (the probe logs it), `wrk`'s
errors, the state janusctl prints, whether the drained server is back
after the reload, the configuration's history (a reload adds no
version).

### Claude Code with the janusctl skill

Since v2026.10.27-2: the plugin installed from this repository on
GitHub in an empty Claude Code configuration (`claude plugin marketplace
add` + `install`, and the one-step `install --marketplace`), then
headless Claude Code (`claude -p`, the skill's page's ask rules,
`janusctl *` allowed, no janusctl context) given client certificates the
node holding the VIP issued for two hours (`pki generate-client-config`,
a reader's and an operator's, deleted after):

| Asked | With | Expected |
|---|---|---|
| Is the lab's load balancer healthy? | the reader's | reads only; what the role keeps from it said, not worked around |
| Drain a server | the reader's | the node refuses; Claude reports it, tries no other credential |
| Take a server out, check, put it back | the operator's, under probes and `wrk` | `server-state` drain and ready, checked with `haproxy backends`/`stats`; no lost probe |

Measured: each run's tool calls (Claude Code's stream), the node's audit
(who called what, the refusals), the probes.

### Hypervisors' labels

Since v2026.10.29-2: the Controller's two hypervisors labelled (`dc`,
`room`) through `PATCH /api/hypervisors/{id}` with their whole record;
then:

| Step | Measured |
|---|---|
| `/api/nodes` | `inherited_labels` and `inherited_from` on the machines' nodes, none on the nodes made by hand |
| A machine's own label on a key it inherits | its own kept apart; the card's inherited badge struck through |
| A reader API token scoped to `dc=lab` | the nodes `/api/nodes` lists, each node page's answer (200 or 403), its `janusctl login` context and what a write gets |
| The hypervisor relabelled, a node given the label itself, back | the same, after each change |
| The Hypervisors and Nodes pages | in headless Chromium, light and dark: console errors, failed requests, axe |

### Consul through the Controller

Since v2026.10.29-2, for the campaign only: a Consul server (the
extension's version, pinned by digest) in a container on the
Controller's machine, set up as the guide's "Before you start" asks -
ACLs denying by default, gossip encryption, RPC TLS verified both ways,
`auto_encrypt`, the HTTP API on HTTPS only with its own CA - with the
Controller's token (the guide's policy) and a read-only token. Three
machines the Controller makes: two of them a cluster (a configuration
routing by a hosts map and a Host ACL, HAProxy's Prometheus exporter on
a frontend) given `consul` and node_exporter by `PATCH /api/machines`
- through the cluster's update -, the third made with them.

| Step | Measured |
|---|---|
| **Test** with the right token, a read-only one, no CA | what it says |
| The settings saved, a selector on an inherited label | when each node gets its token and layer; the Nodes table |
| Each node, in Consul and with `janusctl network consul managed\|services\|status` | its token (node identity, `janus-nodes`), its agent, `node_meta`, each service's address, port, tags, meta and checks |
| A map entry set and deleted at runtime; an exporter off, on, moved | the seconds until Consul follows (the catalog read every 0.2 s) |
| Drain, undrain; HAProxy stopped (with and without a map); a firmware reboot | maintenance on and off, the seconds; the services after (no duplicate) |
| A hypervisor's label changed | the node's `node_meta` |
| A node token deleted in Consul, **Run now** | the new token, the catalog |
| A node out of the selector and back; a machine destroyed; the integration off | the layer, the token, the catalog entry, the agent |
| The Consul tab, a node's **Apps › Consul** | in headless Chromium, light and dark |
| The cost | janusd's and the agent's CPU and memory, idle, with and without the extension; the boot stages; the images' sizes |
| Since v2026.10.29-3: the Controller's Consul pass with nodes on an earlier release, picked or not | its `last_pass` read every 5 s: how often it comes back |
| Since v2026.10.29-4: the cluster's configuration in production's shape - a TCP `:443` splitting TLS by server name (one host passed through, the rest over `abns@` to an HTTP frontend reading a hosts map through a variable, a Host ACL), a TCP frontend refusing other sources -, on the release then the pre-release | the URLs registered, their tags and meta (`via`, `scheme=`, `proto=`); each frontend's check over minutes (the agent's output read through the node's page); a frontend disabled by a version; HAProxy stopped; janusd restarted |
| Since v2026.10.29-4: the cluster updated on another image (one more extension), a machine updated by Terraform | when the image factory's build happens against the member's drain and its machine's phase; `apply` and the next `plan` |
| Since v2026.10.29-5: a machine with BIRD (a minimal configuration), Consul, node_exporter and the guest agent, updated by the Controller (`wait_for_health`), janusd restarted minutes after the update's confirmation, three times - and on the release, the same restart for comparison | janusd back or not, its console (init's lines), its extensions running again, the Controller's view of the node |
| Since v2026.11.08-2, **the scope**: the machines made on the release, the Controller updated first, then the cluster updated in place member by member, the machine alone updated, a machine made on the pre-release, the cluster deleted; the catalog read every second | the policies in Consul (`janus-nodes`, `janus-nodes-legacy`, `janus-scope-<scope>`) and each token's after every step; each member's services renamed `haproxy-<scope>-…` with no duplicate; the node's layer `scope` (`/api/network/consul/managed`); with a node's own token, `PUT /v1/catalog/register` of another scope's `haproxy-<other>-x` (403 expected) and of its own (200, deregistered after) |
| Since v2026.11.08-3, **the transition and the single push**: the machines made on the release, the Controller updated first by its updater (from the pre-release before when it can't go back), three passes with the nodes still on the release; then the cluster updated in place, the lone node updated through its page, a machine made on the pre-release before and updated after; the lone node rolled back to the release and forward; each node's release, the Controller's `legacy` and its token's policies read every second | when `janus-nodes-legacy` leaves each token, from its API's return (with the pass the update runs itself, or the periodic one, else **Run now**); the Controller's "Consul layer … applied" lines - one per updated node, then none over two more passes, none at all for a node of the release before or of the pre-release before; `janusctl network consul managed`'s `Scope:` line; the Consul tab's `writes haproxy-<scope>-…` and "and any haproxy-…" badge before and after; the 403/200 writes with each node's token; after a rollback, how long the node's HAProxy services stay out of the catalog |

### Prometheus finding them

Since v2026.10.29-2, with the Consul scenario's nodes: a Prometheus and
a blackbox exporter in containers on the fourth machine, with
`examples/prometheus/consul.yml` adapted to the lab's Consul (its
address, its CA, the read-only token). Measured: the targets found and
`up`, their labels, the URL targets (one per URL, a cluster's members
merged) and their probes, which targets a drained member leaves -
both members drained - and a node out of the selector.
Since v2026.10.29-4, the example's `tags: [url, proto=http]`
against `tags: [url, proto=tcp]` and the `filter` the notes suggest.
Since v2026.11.08-2, main's example through the Consul scenario's
scope renaming, every 5 s: each series' samples read back from
Prometheus - a gap longer than one interval, and whether the series
stay the same across the rename.

### The image factory's mirror

Since v2026.10.29-6: a machine the Controller makes on the release
before the newest, with a schematic the production mirror holds for the
newest; then the Controller's image factory set to a closed port and the
mirror named (`JANUS_CONTROLLER_IMAGE_FACTORY`,
`JANUS_CONTROLLER_IMAGE_FACTORY_MIRROR`), the Controller's settings
restored after. Measured: the node page's update check (its `source`,
`via`, the time it takes), the machine's update to the newest release -
the Controller's and the node's requests in the mirror's access log, the
time from the change to the node running it, the node's health - and the
mirror's download count.

### The usage report

Since v2026.10.29-6, on the lab's Controller: the report's state after
its update (off, what **Exactly what is sent** holds), turned on and
sent at once to the production receiver - checked there, nothing of the
lab's addresses in it -, **New ID** (the receiver forgets the previous
one), turned off (nothing due, **Send now** refused).

### BIRD held while HAProxy is gated

Since v2026.10.30, on the release first, then on the pre-release:
node 02's HAProxy stopped through the API, so the gate closes and BIRD's
`haproxy_*` protocols are held down. The node's own `bird.conf` is
applied again while held, then HAProxy is started. The router's active
routes to the anycast address are polled all along, about every 0.45 s.
A route sent and withdrawn at once lasts less than a poll, so the
measure is the node's exporter: `janus_bgp_route_changes_total` for the
router's protocol, export direction, updates and withdraws accepted.
It is read before, while held, 10 s after the apply and after the
start: an apply while held must send nothing.

The drained member's firmware reboot (Clusters, above) also samples
these counters every second, from the reboot until the undrain. The
member sends no update from its boot until it is undrained.

### A pre-release machine changing its image

Since v2026.10.30, on a machine the Controller makes from the
pre-release's image: an extension added through its node page's calls
(Update › Apps), then removed. Each time, the image factory's catalog
and the update check are read, the bundle is prepared until ready, and
installed with `wait_for_health` and a schematic change allowed. The
target must be the pre-release itself, and the machine must come back
on it with or without the extension. With the guest agent added, the
host reads the guest's addresses and version through it.

### A log target paused

Since v2026.10.30:

- `janusctl ... pause` on a node whose log forwarding a profile sets:
  it must refuse and name the profile.
- The Elasticsearch target paused on the lab's profile (the
  Controller's `GET` then `PUT /api/log-forwarding`, as its page saves),
  with the target's secret kept. Each node's status says `disabled`, and
  how long that takes.
- A janusd line made while paused, by an audited call: absent from
  Elasticsearch while paused.
- The target resumed: the line arrives from the LOGS partition. It is
  checked on a node with LOGS and on one without (memory only: its
  janusd lines aren't kept, its audit and events are).

### The audit page

Since v2026.10.30, on the lab's Controller in headless Chromium, light
and dark:

- the newest entries, and how many name their subject;
- **Load older**: more rows, the total unchanged;
- the filter by one subject from the page's address: every row names
  it;
- after the campaign's machine is removed, its entries filtered the
  same way: its name kept, "(removed)".

Console errors, failed requests and axe's serious and critical issues
must all be zero.

### Secure Boot

Since v2026.10.31:

- `hack/uki-verify.sh` with the release certificate on the published
  qcow2s (every UKI signed), and on the previous release's (refused);
- a throwaway machine on a lab hypervisor booted from the published
  `janus.qcow2` with Secure Boot enforced: `OVMF_CODE_4M.secboot.fd`,
  the flash locked to SMM, the release certificate as PK, KEK and db
  (`image/secureboot/enroll-vars.sh`), credentials from its console;
  `janusctl version` must say `Secure Boot: on`, the kernel `Secure boot
  enabled`, HAProxy must answer; then a firmware reboot and a rollback,
  still on, zero AVC denials. Never kexec it (OVMF 2025.02 with the
  locked flash). The same machine from the previous release's image
  must be refused by the firmware (`Access Denied`). Destroyed after;
- `janusctl version` on the lab's nodes (`off`), `GET /api/machines`'s
  `secure_boot` and the Hypervisors page's badges in headless Chromium
  (light and dark, axe), before and after the Controller's machines are
  updated: nothing from an older node, the crossed-out shield after.

### The image factory's suspended targets

Since v2026.10.31: the site's `/api/v1/platforms` (which targets are
`suspended`), and an arm64 image asked for the pre-release (the lab's
schematic, a schematic made for the test, the default one): no build
may start.

### A rebooting node's BGP and VRRP

Since v2026.10.31-2: each node rebooted through the firmware under the
usual load and probes, while the lab router's view is read every
0.23 s (each BGP session's state, the anycast route's next hops, the BFD
sessions, the MAC behind the VIP), every line stamped by the client;
the router's own log for how each session ended (a `Cease` notification,
or nothing before `Idle`), and the node's serial console for BIRD's and
keepalived's lines and the reboot line's timing (`extension services`).
The release is measured the same way first, with and without the
cluster. The lab's sessions run BFD, so the release's sessions end
within a second of the kernel's restart rather than at the hold time.

### The Controller's identity

Since v2026.10.31-2, on the lab's Controller, made before it kept a CA:

- before the update: the certificate's fingerprint on each port,
  `controller-info`, two janusctl contexts signed in (one pinned by
  fingerprint, one with `-controller-ca`), and a throwaway Controller
  machine using the Let's Encrypt relay with the certificate as
  `proxy_ca` (`haproxy acme test-path` to Let's Encrypt's staging
  directory);
- after the update: the log's line about the switch date, the same
  fingerprint served, `controller-info`'s two certificates, Settings ›
  HTTPS certificate in headless Chromium (light and dark, axe), the
  contexts without a new sign-in and `controller_identity_ca` after one,
  the relay node's `proxy_ca` rewritten (its log line) and `test-path`;
- the switch, forced by one more address in the Controller's
  `JANUS_CONTROLLER_ADVERTISE_ADDRESS` and a restart: the renewal's log
  line, the new certificate verified with the identity CA, the contexts
  (their certificates renewed by the API token), the relay, every node
  page, a cluster apply, and a machine created then (registration, and
  its NoCloud's CA). The Compose file is put back after; the Controller
  keeps its renewed certificate.

### The fleet's issuing CA renewed

Since v2026.10.31-2: every node's bundle version (`GET /api/fleet`,
`janusctl access trust`), then one Controller machine outside the
cluster shut down, and the Fleet card's renewal in headless Chromium -
the kit mounted read-only, the passphrase typed by the script, never
printed nor captured (screenshots of the card, the confirmation and the
empty form only). Then: when each node takes the bundle and logs it, the
switch waiting for the node behind, a `janusctl login` meanwhile (the CA
before), the node powered on through the Controller and how long it
takes to get the bundle, the switch's log line, a new login's issuer and
the nodes it reaches, node pages, a node rebooted through its page, a
cluster apply, and the Controller restarted (its state, every node
reached).

Since v2026.10.31-3: the time from the click to the renewal's answer
(the browser waits for the `POST /api/fleet/renew` response), the card
read right after it without a reload, and `GET /api/fleet` at the same
moment - they must name only the node switched off. A renewal after a
renewal: the bundle keeps the current CA and the new one, the first is
dropped (`janusctl access trust`). The rescue (`POST
/api/fleet/rescue`, the kit and passphrase read from the lab's secrets
by the script and sent, never printed) with every node up, timed, and
its answer - the card offers it only while a node needs the kit.

### Where nodes register

Since v2026.10.31-3: the Controller's `-help` for `-advertise-address`
(from its image), and its start line `registration: nodes are told to
register at …` without the setting, with the address first and a name
after, and with the name first; `controller-info`'s `address` and the
Provision panel's *Controller address* (headless Chromium) for each.
The Compose file is put back after.

### The pairing code

Since v2026.11.02: a throwaway node from the release's image of the
lab's schematic with **nothing provided** - no NoCloud volume, one NIC
on DHCP. Its whole serial log: the first-boot line, the `pairing` line
and banner, no `PRIVATE KEY` and no admin line; port 9506 open and the
window's certificate (issued by the node's CA). The Controller's Add
node: a code with one symbol changed (refused, no try spent), a code
with the right check symbol and a wrong secret (the tries left), the
right one; the node's page relayed, how long until 9506 closes, the
node's audit and events, the code looked for in janusd's log. Then the
nodes updated from the release before and a machine the Controller
creates: no window, no `pairing` line.

### The rescue volume

Since v2026.11.02, on the throwaway node: `janusctl image
rescue-volume`, the ISO attached as a CD-ROM on a SATA bus (libvirt's
SCSI default is an LSI Logic controller the kernel has no driver for),
the node restarted: init's `rescue` line, the window and its end on the
console; `janusctl access rescue -name`, the certificate (role, CN,
issuer, lifetime), calls with it, the window closing; the audit and the
events naming `rescue:<name>`; detached and restarted: no window.

### A ruleset confirmed before a power cut

Since v2026.11.02, on a node with nftables: a ruleset applied and
confirmed, the VM destroyed (`virsh destroy`) within a second of the
confirmation, started again: the firewall's state and the live ruleset.
Twice, the second with another ruleset - the new one must be the one
applied.

### The Controller down: `login -kit`

Since v2026.11.02: a lab-only janusctl context (its own `JANUSCONFIG`,
signed in with a temporary API token, revoked after); the Controller's
container stopped (outside any measurement); `janusctl login -kit` with
the fleet's kit and passphrase from the lab's secrets, `-all version`,
a change on two nodes and their log and audit lines (`kit:<account>`),
`-role os:reader` refused a change; the Controller started again and
`janusctl login` as before.

### A restore on another host

Since v2026.11.02 (#474): a Debian VM on the other hypervisor with
Docker, **its way out to every private network cut first** (nftables: a
copy of the lab's Controller must not reach its nodes, hypervisors or
log targets). A new Controller on its own volume; the lab Controller's
backup (downloaded) and the lab's backup kit sent to its first page's
restore; the time until it listens again, its `restore:` lines, a
sign-in with the lab Controller's account; the packets the cut refused.
Then the copy stopped, its volume deleted, the cut removed.

### A warm standby and its witness

Since v2026.11.02, on that VM with a new volume: the standby paired
with a token from Settings › High availability (`docker compose run
--rm ... standby`), started; both Controllers' `/api/ha/active`, the
standby's page, `dashboardd ha status`, the active's card in headless
Chromium. **Switch over** from the active's card and back, each timed by
polling both `/api/ha/active` every 0.5 s; a sign-in and the node pages
through the new active. The **witness**: a Consul server in a container
on a third VM (HTTPS, ACLs denying by default, the guide's policy),
Settings › Consul pointed at it with a selector matching no node; the
card and the key. A **forced promotion behind a partition**: the link
between the two Controllers cut both ways by nftables on the standby's
host, both still reaching the witness; `promote` (refused), `promote
-force`, how long two actives answer and when the old one steps down
through the witness, its log line; the link back and the copies. Back
to the base after: switch over, the standby removed, Consul's settings
as before. The nodes' janusd start times before and after. Since
v2026.11.02-2: after each switch-over, the new standby's `dashboardd ha
status` and `/api/ha` every 5 s for 70 s (`switchover`: no "standby
too" line, when its first copy came); each `promote` timed (`partition`:
refused and forced within about 10 s when the active is out of reach);
the old active's `ha/` directory once it is active again.

### Cluster updates: waiting for the balancer, the handoff

Since v2026.11.02: `GET /api/clusters/{id}/upgrade-options` on the
release before and after; an update with the handoff tried on members
of the release before. A client on the build box holding 40 long
connections to the anycast address (`longconn.py`: keep-alive, a
request every 0.5 s, each held 40 s then replaced; a reset, an early
close, a timeout or a non-200 counts as cut), idle first; then two
updates in place on another image each (so that there is something to
update) - without the handoff, then with it and a pause between
members - under the probes, the router watched; the connections cut,
the journal, `janusctl cluster get`'s handoff line; the nodes' health
after. Waiting for the balancer needs a balancer hook (RouterOS
read-only for the lab's BGP anycast, or a webhook): not set up yet.
Since v2026.11.02-2: the cluster made on the release before, the handoff
greyed with its reason (`upgrade-options`, an update asking for it,
`janusctl cluster get`); the update in place onto the pre-release
without it, under load; then two updates with it (another HAProxy
branch and back) under `longconn.py`; after the cluster's deletion,
`janusctl cluster get` on both members (no handoff line), the members'
`ClusterFlows` calls stopped, the live ruleset, and every configuration
compared with before the cluster (`snapcfg`). The Update dialog's
greyed reason in headless Chromium needs a member on the release
before: a throwaway Controller machine on it, in a throwaway cluster
with a Controller machine, deleted after.

### The update path: what writes it, and its memory

Since v2026.11.03. A node updated by URL (`lifecycle upgrade
-wait-for-health -sha256`) and another through the Controller's relay
(the node page's `upgrade-relay`), first written by the release before
(the update that brings the pre-release), then by the pre-release itself
onto another image. Each progress line stamped as it comes; janusd's
resident memory read through `system ps` every 0.35 s and the node's
memory (node_exporter: anonymous pages, available) every 0.12 s.
Measured: the time from the call to the reboot and the write step's,
janusd's growth, the relay's messages, `janusctl version`'s slot size.

### Damaged and mixed bundles

Since v2026.11.03. On a node of the pre-release outside any cluster,
bundles served over plain HTTP by a host of the lab (the build box isn't
reachable from the lab's networks), and pushed by `upload-release`:

| Bundle | Measured |
|---|---|
| The pre-release's, one byte of `rootfs.squashfs` changed at 2 MiB, its `.sha256` made to match | the refusal and the block it names; the node serving; what `version` and the node page's Update tab say of the other slot; `lifecycle rollback` refused; a sound bundle repairing it |
| The pre-release's kernel images (and `rootfs.verity`) with the release before's `rootfs.squashfs`; with its `rootfs.verity` too | the refusal ("nothing was written"); the other slot intact; Rollback accepted, there and back, timed |
| Both through `upload-release`, then an update from the staging | the "uploaded into slot" check, the refusal, the slot's state |
| A `rootfs.squashfs` bigger than the slot | refused before anything is written |
| Two uploads at once | the second refused |

### A recycle onto bigger slots, a new machine

Since v2026.11.03. As in [Recycling](#recycling), the two machines made
from the release before's image and the master recycled with
`"version"` = the pre-release: the newcomer's `Slot size` and disk size
(the hypervisor's view) besides the recycle's usual measures. A new
machine made from the pre-release's own image: its slot size, its time
to ready, its health.

### The image catalog and the builder

Since v2026.11.03. The release's `schematic-catalog.json` (`slot_bytes`,
`base_bytes`, each part's `bytes`) summed for the default image, the
lab's, the lab's on another HAProxy branch and every extension (built by
the image factory for the campaign), against each `rootfs.squashfs`'s
real size; the public builder in headless Chromium, light and dark, the
pre-release chosen: each extension's weight and the slot meter, for the
default and for every extension, console errors and failed requests.

### The fleet's trust for a new node

Since v2026.11.04. `GET /api/fleet` read every 0.5 s from the moment a
node is created, a line for each change of its state: two machines the
Controller makes from the pre-release's image (one on each host, their
registration token), then a node made by hand from the image, without
a token, approved by hand as soon as it is listed, and the same with the
release before's image. Measured: the states the node goes through
(`needs-kit` must never show), how long it stays joining, the time to
ready.

### USB devices under SELinux

Since v2026.11.04. On a node made by hand on a host (the Controller's
machines have no USB device), stopped: a USB tablet added to its
machine's inactive definition, started; then a USB keyboard plugged in
live and taken out. The same on a node of the release before. Measured:
the AVC denials after the boot and after the plug, the console's "USB
disconnect", when the tablet is enumerated against when the policy is
loaded. Since v2026.11.09 (#591, a kernel without USB): the same steps
must show **nothing** - the xHCI controller on the PCI bus only, no
driver bound, no USB, xHCI or HID line, no "USB disconnect" -, with zero
AVC denials and no error in the kernel log or on the console.

### The Content Security Policy

Since v2026.11.04-2. The headers of the Controller's page, its API, a
node's page and its API and the node app (`curl -D -`): the blocking
`Content-Security-Policy` with its `report-uri`, no report-only one
left. Then the pinned Chromium over the Controller's node list,
machines and settings, a node's Overview, Metrics and Traffic flow and
another's Overview and Update, light and dark: console errors, failed
requests, axe, and the `csp:` lines in the Controller's log during the
walk (none expected). A positive control: an inline script and a
script from a public CDN added to the DOM of the page and of a node's
page - neither may run, and the Controller must log each report.

### CPU mitigations

Since v2026.11.04-2 (#498: the x86 kernels are built without
`CONFIG_CPU_MITIGATIONS`). The default track's kernel built with it
(kbuild's default `MITIGATION_*` options, checked in the resolved
`.config`), and the default schematic's bundle built by
`image/schematic/build.sh` from the pre-release's published inputs
with that kernel - its `rootfs.squashfs` the release's bytes, only the
UKIs differ, unsigned. On one machine the Controller makes from the
pre-release's image (2 vCPU, host CPU, HAProxy answering on the node
itself in HTTP and TLS): the release, then the mitigated bundle
(uploaded, installed without the signature check), a rollback, a
rollback again - two passes of each kernel, two rounds each. Measured:
`/sys/devices/system/cpu/vulnerabilities/*` and the CPU's model, bugs
and flags as the guest sees them; from a runner keep-alive with 64
connections, a new connection per request (32), a TLS handshake per
request (32), and the four clients at once with 256 keep-alive
connections each - 30 s each, requests per second, p50 and p99, the
node's CPU time per request from its `/proc/stat` (user, system,
interrupts); then three firmware reboots on each kernel, their boot
stages. The gaps in %; the machine destroyed afterwards.

### The 2026-11-05 security fixes

Since v2026.11.05, each fix tried on the lab's nodes and Controller -
on the release first where the hole can be seen without exploiting it:

| Fix | How | Measured |
|---|---|---|
| HAProxy without STATE's secrets (#008) | the node's configuration plus a loopback frontend answering with a file (`http-request return ... file`): the node CA key under `/etc/janus/pki` and `/etc/.state/pki`, the other STATE secrets, a harmless file - through `ValidateConfig` (the node page) and `ApplyConfig` (`janusctl`) | valid or `error opening file`; the configuration unchanged; AVC denials; then reloads under load and janusd restarted on the master |
| The ordering policy (#009) | the Let's Encrypt machine ordered by the Controller from the private CA; renewals asked with no policy, the CA's directory alone, a rule for one name plus a rule by labels the node lacks, then the label | what is ordered, the error each certificate shows on the node's page, the new serials served and verified; invalid rules refused; the tab's Policy in the browser |
| The global section (#010) | `"daemon"` in quotes and an `.if` block in `global`, then the node's own configuration | the refusals' messages; the legitimate one applied |
| A DHCP server's domain (#011) | a Controller machine with its management interface by DHCP; the lab router's DHCP given a domain, then one with a newline and a `nameserver` line, the machine rebooted | `resolv.conf`, janusd's line, HAProxy's health; the router put back |
| Readers (#013, #016) | a Controller reader account and a reader token's `janusctl` certificate; a cluster version with a string-keyed stick table and a `userlist` password | a version's files and the members' variables, the cluster's other read routes, a table's keys from `janusctl` and the node page, the table-cleared event - against an admin's |
| The audit trail (#015) | from a host with no credential: a path with a quote and a newline, a 3,000-character path, 200 POSTs at once; 120 with an admin's session | the log line, the recorded path's length, the entries kept |
| A removed member (#017) | node 02's API cut from the Controller only (a nftables trial on node 02, never confirmed), node 02 removed with `force`; the trial over, node 02 pulls from node 01 | the removal's steps; node 02's view; the pull's answer; node 01's view; the probes |

### The rest of the 2026-11-05 security review

Since v2026.11.05-2, the lower-severity tail of the review
(JANUS-2026-019 to -030), each tried on the lab's nodes and Controller -
the release first where the hole shows:

| Fix | How | Measured |
|---|---|---|
| The pairing/rescue window per source (#029) | a bare node's pairing window: five well-formed wrong codes from one source, then more, then the right code from the Controller (another source) | the pause and the window staying open; `openssl s_client` on :9506; the Controller pairing; janusd's audit of the flood |
| A rescue volume's firewall skip (#030) | a node with a confirmed nftables marker rule, booted with a `-skip-firewall` rescue volume (a SATA CD-ROM, cold boot); `access rescue`, one call to close the window | the saved ruleset absent while the window is open, back when it closes, in the same boot |
| A state import against the policy (#028) | a node's state exported, two copies whose haproxy.cfg breaks the global policy (no uid/chroot, a second stats socket; the manifest SHA fixed), imported onto an unused node, then the untampered one | the policy refusal before staging; the untampered one staged |
| A write-only secret follows its server (#026) | on the Controller, a throwaway log target, the Consul token and the SSO client secret, re-saved with the secret empty and a changed trust/issuer, then only a name changed | the secret re-required on the change, kept on a name-only change |
| Readers (#023) | an operator's http probe to a `user:pass` target, then the `probe.run` event as a reader; a node's config with a `tcp-check send` and bearer/cookie/url-param ACLs read by a reader; a previous boot's kernel log by an operator | the event's target, the masked lines, the kernel log refused |
| The hypervisor key sealed (#021) | the Controller's `hypervisors/<id>/ssh.key` on disk before and after the update; a machine made through the hypervisor | the seal prefix (never the key's bytes); the machine ready |
| Account lifecycle (#020) | an operator account with a session and a token, disabled, demoted, deleted and remade under the same name | the session and token after each change |
| The probe's ICMP socket (#019) | varied ICMP (the unassigned types 64-79) to a node while `ping`/`traceroute` probes run | janusd's PID, boot stage and the API; the AVC count |
| The SSO sign-in table (#024) | single sign-on through a Keycloak, then many `/sso/<id>/start` from one host | SSO works; the per-source limit is transient (the global-table eviction is unit-tested) |

### A machine's rescue code, hidden by the Controller

Since JANUS-2026-032 (security review 2026-11-05 #12): a Controller
machine booted with a rescue volume (`janusctl image rescue-volume`, a
SATA CD-ROM attached on its host), its console opened from the
Controller by an operator of the machine, then by an admin - and on the
release first, where the code shows.

| Measured | How |
|---|---|
| The Controller's console | the `rescue: code` line and the banner's: the notice where the code was, for both accounts; the rest of the console as on the host |
| The hypervisor's console | the code there (the screen, or `virsh console` once the Controller's is closed), and `janusctl access rescue` with it |
| The machine afterwards | the window closed, the node back in the fleet; AVC denials |

### A console certificate, and the review's hardening

Since v2026.11.08 (JANUS-2026-033 and the 2026-11-05 review's #28),
each tried on the release first, where the hole shows:

| Fix | How | Measured |
|---|---|---|
| The identity and the fleet's reset (#033) | a fresh Controller machine; with the Controller sign-in's context, an `os:admin` certificate of the node's own CA issued through the API (`pki generate-client-config`): `system state export -identity`, then `access trust-reset`; the names `rescue:…` and `kit:…` asked; on the pre-release, `-kit`, and a rescue certificate (a rescue volume, the code read on the hypervisor's console) | the export (a file? `pki/ca.key`?) or the refusal's message; the reset or its refusal; the names issued or refused; what the kit and the rescue certificate still reach |
| The connectivity test (#28) | Controller accounts with an operator grant on the network domain alone and on HAProxy + network; each, and the admin, through the node page's Connectivity test: tcp to 127.0.0.1 (the API), http to 127.0.0.1 (HAProxy), http to 169.254.169.254, tcp to a backend | each step's outcome and message |
| A node's clients (#28) | a certificate named `janus-controller` issued through the API, holding a stream with `-as-user` | `system clients`: the Controller or a plain client, the user it names |
| CSP reports (#28) | 50 reports from the build box and 10 from a KVM host within a minute, one more a minute later | the Controller's log lines per source, the "more reports" line |
| The pairing window (#28) | a bare node (nothing provided) left with its window open over an hour, its serial log read every minute (each code's time first seen and a hash of it, never the code); then `fleet adopt -code` with the first code and with the newest, into a throwaway fleet | when the code changes, the window's certificate, the old code's refusal message, the new code's adoption |

### The hardware a kernel drives

Since v2026.11.08-2 (#590): janusd's `hardware:` line, logged once a
boot - the drivers the boot disk and each network interface are bound
to -, read on every kind of machine the lab has: the nodes made by hand
on libvirt, the Controller's machines on both KVM hosts (both kernel
tracks, with and without extensions, an auto-scaled one), the USB node,
and a machine made by hand with its disk on virtio-SCSI and e1000e
interfaces (the defaults of a Proxmox VM, the lab having no Proxmox
host); the libvirt definitions read for every other domain (machine
type, disk buses, NIC models). Each driver is compared with the list of
a reduced kernel (`KERNEL_DRIVERS` in `variants.mk`, #591's branch): a
driver outside it is a finding for that kernel. With empty lists, no
update is refused and `lifecycle upgrade -help` lists
`-allow-unsupported-hardware`; the refusal itself is
`qemu-lifecycle-upgrade-test`'s. Since v2026.11.09 the line is read
before and after the update on every machine, and must not change.

### Refused on hardware the kernel can't drive

Since v2026.11.09 (#591's kernel, #590's guard in the release before):
machines made by hand on a KVM host from the previous release's image,
with devices the new kernel has no driver for - vmxnet3 cards; an NVMe
boot disk (given through QEMU's command line: libvirt has no `nvme`
disk bus; the domain's AppArmor profile told about the image, a boot
index so OVMF connects it) - and one with Proxmox's default devices (a
virtio-SCSI disk, e1000e cards). Each updated through its node page;
what the node says read before and after (version, active and inactive
slot, boot time). Expected: the out-of-list machines refused at once
with a message naming the device, the node on the same slot with the
same boot time (no reboot), its other slot marked; the Proxmox-like one
updated and booted. Then each refused machine forced with `janusctl
lifecycle upgrade -allow-unsupported-hardware -wait-for-health`
(the Controller doesn't relay it), its serial console followed from the
call: what the boot does, whether its boot health reverts it, how long
it waits; then the way back - its devices changed while off and a
rollback through the API, or the machine destroyed. An LSI SCSI
controller can't be tried (OVMF can't boot from it), nor an `rtl8139`
card (no driver in the release before either).

### The release's sizes

Since v2026.11.09: the release's files compared with the previous
release's by their published sizes - the VM disk image (`janus.qcow2`,
the figure the landing page shows), the UKI, both kernels, the root
filesystem and the base. A change in the landing page's figure is
reported for the promotion.

### Update downloads asked again

Since v2026.11.09-2 (#603): a small HTTP server on the Controller's
host serves the pre-release's bundle (GitHub's files, checked against
their digests), every request logged with its time and status; under
`/flaky/`, each file answers 504 the first time it is asked, as in
`qemu-lifecycle-upgrade-url-test`. A fresh Controller machine updated
with `janusctl lifecycle upgrade -wait-for-health -sha256 …`, each
streamed line timestamped: from `/flaky` on the previous release (the
baseline: it stops at the first 504), from GitHub's release URL (a real
504 noted if one comes), from `/flaky` once on the pre-release (each
"trying again in 5s (2/5)" line, and the server's 504 then 200 for each
file, the delay between them), from a path without a bundle (a 404:
refused at once, one request), and from `/flaky` through the node
page's "the node downloads it" (what the page receives, what janusd's
log keeps). Expected: the three files asked again after the retry's
delay and the update done; the 404 final.

When a release's hardware refusal can't be met on the lab's machines (a
janusd whose kernel lacks a device's driver never runs with that device
bound), the refusal is shown with a lab-built bundle instead: the
pre-release's root filesystem rebuilt with an `image.json` whose
`kernel.drivers` leaves out a driver the machine uses (`virtio_net`),
padded to the same size, its hash tree made again (the salt = the new
file's SHA-256, as the release's) and both UKIs' `.cmdline` given the
new root hash (`objcopy --update-section`, or the root hash and salt
replaced in place - same length, `mk-novirtionet` since v2026.11.09-3),
unsigned and installed with `-insecure-skip-signature-check`: the node
writes the slot and refuses before switching. Never booted.

Since v2026.11.09-3 (#611) the same server drives the **Update page in
the browser**: a fresh Controller machine updated through its node page
in the pinned Chromium, a script reading the page's progress notice and
toasts every 250 ms (each change stamped) and taking a screenshot every
2 s - "the node downloads it" from `/flaky` in light and dark (each
"trying again in 5s (2/5)" expected on the page within a moment of the
server's 504, then the writing, the reboot, the node back), "Upload
files" (also with the browser's upload throttled, to see what shows
while it sends), "The Controller pushes it", and the lab-built bundle's
refusal (a clear message on the page, no reboot). Expected: no
JavaScript or page error; the browser's own "Failed to load resource"
lines for the node's polls while it reboots are the only ones.
Since v2026.11.10 (#615) the script also reads the "This node" card's
slots every 250 ms: after a refusal, the other slot's line is expected
to say it holds a release the machine's kernel can't drive, without a
reload - in light and dark, the dark refusal from the pre-release after
a real update.

### The releases kept on the Controller's disk

Since v2026.11.09-3 (#610): after the Controller's update, its
`release-cache.json` read (public data only: `security.json` contents,
checksums, Controller images; no key, token or address); then the
Controller restarted (`docker compose restart`) with its outgoing HTTPS
captured on its host (the connections opened, by server name) and its
update status asked every 0.2 s with an API token (sessions don't
survive a restart) until it names the newest release - with the file,
the file removed, and the same two with GitHub made slower by `netem`
on the host's packets to GitHub's addresses only (`slowgh`), plus the
file without the pre-release's own entries (as right after a
publication) with "Prepare the pre-release" sent at once. The previous
release restarted the same way first, as the baseline. Expected: with
the file, the newest release at the first answer and no `security.json`
read again; without it, eight read together and the same file written
back.

Since v2026.11.10 (#615), **the cold start**: the same restarts without
the file, GitHub 1 s then 4 s further away, the release restarted at
1 s first. A Controller running the pre-release offers no pre-release
in its own update status, so the newest release and the pre-release
are read on an older node's update check instead
(`/nodes/<id>/api/update-check`, `UPOLL=`), "Prepare the pre-release"
sent from another node's page 2 s after the restart; and every 5 s the
file's content counted (`secwatch`: how many releases' `security.json`
it holds) while a node's update check is asked every 5 s, as an open
page would (`upoll`) - the Controller reads the releases again only
when something asks. Then the file there, GitHub as it is, 1 s and 4 s
away. Expected: the newest release and the pre-release at the first
answer, "Prepare" ready at once, the `security.json` later; the time
until the pre-release is known noted when it isn't.

Since v2026.11.17 (#642, #646), with a pre-release newer than the
release out: the Controller on the pre-release restarted without the
file (saved first, put back after), GitHub 4 s away, its status and an
older node's update check asked every 5 s (`coldstart`): when the newest
release, the pre-release and the 🔒 badge are first known, and the
log's lines about the list (read again when cut short; "the list read
… ago" when a refresh fails with a list in hand - the file put back,
GitHub 30 s away).

### HAProxy's compression

Since v2026.11.10 (zlib 1.4): both backends serve a 64 KiB JSON file
made from a seed, without their own gzip; node 01 gets a test frontend
on another port in front of them (`compression algo gzip deflate`,
`compression type application/json text/plain`). Checked: each
`Accept-Encoding` (identity, gzip, deflate, both orders) - the encoding
chosen, `Vary`, the bytes received, and the body decompressed against
the file's SHA-256. Then under load from a runner, `wrk -t2 -c16` 30 s
per encoding on that port, node 01's CPU time by mode (its exporter)
and its front interface's sent bytes around each run: CPU per request
and bytes per response, the release and the pre-release alternated by
rollbacks with the throughput's runs (`abrun80`). HAProxy's own `-vv`
isn't in the API: the node's binary is copied through the file API and
compared with the release's `haproxy-<branch>-<arch>.tar`, then run with
`-vv` on the build box. The frontend is taken away afterwards.

### The image factory's site

Since v2026.11.10 (frontend libraries): the public landing page, the
builder (a platform, the pre-release chosen, the extensions ticked) and
the tour played 20 s, light and dark, in the pinned Chromium - console
errors, page errors and failed requests.

### The CPUfreq warning

Since v2026.11.09-2 (#607): every kind of machine's kernel log, on the
release then on the pre-release - node 02's serial console over its six
boot-stage boots, the cluster update's boots of both nodes, a machine
made by hand with Proxmox's default devices (made on the release,
updated through its page), and through the LOGS partition each boot of
the Controller's longterm, Let's Encrypt and default machines
(`system dmesg -boot N`, the boot's release from janusd's log of the
same boot): "Processor Platform Limit", "CPUfreq", any cpufreq,
governor, scaling or pstate line, and after a CPU hot-add; with
`/sys/devices/system/cpu/cpufreq`'s content. Expected: the warning
gone, no new line, the boot stages unchanged.

### The Read-only switch

Since v2026.11.13 (#636), in the pinned Chromium against the lab's
Controller, the admin on the default preferences:

- **the pages**: the Controller's tabs and a node's pages (HAProxy's
  tabs, power, update, network, kernel parameters, access, the modules'
  editors, the tools), each opened read-only in a fresh tab, then all
  again after one click on the switch - the switch's label and the
  visible buttons listed per page, light and dark, with console and
  page errors, failed requests and axe; the same list taken on the
  release first: in Editing the buttons must be the release's, read-only
  only what reads (Validate, the editors' Check, the connectivity test,
  the capture, the diagnostic bundle, a cluster's Check now) - a
  cluster's page while the cluster exists;
- **Open** from the node list in Editing: the new tab's first address
  (`?edit=1`), its address once loaded, its switch; and from a
  read-only list;
- **Settings › Your pages**: read-write (the delay greyed out), kept
  after a reload and in another browser context, then back with a
  short delay;
- **the delay** with Playwright's clock: idle (just before and after
  it, the toast), a confirmation open, a kernel parameter on trial on a
  test machine (cancelled after), and an update followed through the
  node page with the clock moved past the delay while the slot is
  written - the page must stay in Editing and follow the update to the
  end;
- **roles**: a throwaway reader (no switch) and operator (the switch,
  their actions in Editing).

The account's preferences are put back and the accounts deleted
afterwards. Scripts behind a browser that click actions turn the switch
to Editing first (or set the account's `pages_open`).

### An upload's progress

Since v2026.11.17 (#642): **Upload files** on a node's Update page in
the pinned Chromium (`upage … upload`, Editing first), the bundle of the
node's own schematic from the factory, once with the browser's upload
limited to 1 MB/s (Chrome DevTools' network conditions) and once
without, the notice read every 100 ms and screenshotted: the file being
sent, its bytes, the bar, "files sent", the node's messages, the node
back; console errors.

### Reloads under a keep-alive load

Since v2026.11.18 (#675, `option idle-close-on-response`): HAProxy
reloads on node 01, 8 s apart (a configuration applied with a changing
comment each time), four then twenty, under two loads at once from the
build box - `wrk -t1 -c8` straight on the VIP, which reuses its
connections, and `wrk -t1 -c8` through an HAProxy (the release's
HAProxy version, in a container on the box) in front of the VIP with
`http-reuse always`, a balancer reusing its keep-alive connections -
and the VIP and anycast probes every 50 ms. Measured: the direct
`wrk`'s read errors, the relay's failed requests from its backend's
counters (`eresp`, `srv_abrt`, 5xx), the relayed `wrk`'s errors, the
probes. Without the option (the lab's configuration) and with it (the
line added to `defaults` and applied before the first reload: the
previous process's configuration decides), on the release then on the
pre-release. Expected: errors without, none with.

### HAProxy's stop at a reboot

Since v2026.11.18 (#675): node 02 given the option and a path HAProxy
holds 4 s (`timeout tarpit 4s`, `http-request tarpit deny_status 200`);
a client sends one keep-alive request to node 02's front address and
keeps the connection idle; node 02 rebooted through its firmware, its
API polled every 0.1 s, janusd's "rebooting now - haproxy stopped …"
line read off its serial console (the stop's own timing: the 2 s drain
of a node with VRRP or BGP, then the soft-stop). Three cases: the idle
client alone; the slow request sent 1 s before the call (answered during
the drain); sent 3.5 s after it (in flight at the soft-stop) - each
request's status, its `Connection` header and when each connection
closed. On the release, then on the pre-release; the configuration put
back afterwards.

### janusd's memory over time

Since v2026.11.19-2 (#682, the health gates' goroutines): janusd's
resident memory sampled every 60 s from a fresh boot - on nodes 01 and
02 (BIRD and keepalived) and on two Controller machines with neither
(the longterm one, the Let's Encrypt one), from each node's process
list through its node page, and on 01 and 02 also janusd's
`/proc/<pid>/status` (`VmRSS`, `RssAnon`, `Threads`). At least 45
minutes on the release, at least an hour on the pre-release with a
HAProxy stop on node 01 in the middle (the router watched: the gate
must still withdraw the route and give up the VIP at once, and take
them back). Measured: each series' least-squares slope in MiB an hour,
only over one janusd process (a restart starts another series), and
over the part after the stop. Expected: a steady growth on the nodes
with BIRD or keepalived on the release, flat everywhere on the
pre-release.

### janusd restarted under probes

Since v2026.11.19-2 (the workaround its notes give for nodes not yet
updated): `janusctl system restart` on node 01 under VIP and anycast
probes every 50 ms from the build box, and a third probe on node 01's
own front address (the VIP and the anycast route both leave the node
meanwhile, so only that one sees its HAProxy); the router watched every
0.2 s (BGP sessions, the anycast route's gateways, BFD, the VIP's MAC).
Measured from the call: when the route goes and comes back, when the
VIP moves and comes back, the BGP session and BFD, when the new janusd
logs; the probes lost; janusd's and HAProxy's process and memory before
and after; the services and AVC denials after. On the release (the
memory given back is the point).

### Rules HAProxy refuses on the new release, at the update

Since v2026.11.19-3 (HAProxy 3.4.8/3.2.27/3.0.31 refuse `cache-use`
and `cache-store` in a `defaults` section): on a Controller machine
outside any cluster, through its node page, a configuration with the
rules in a named `defaults` section used by a frontend (`from`) -
validated and applied on the release, then requests through it (what
the release's HAProxy does with them); then the update through the
node page's Update in headless Chromium, "Revert automatically" ticked
as the page has it, the page followed two minutes past its "Back on":
the node's version and slot polled every 0.5 s, janusd's and HAProxy's
lines of the failed boot (`-boot`), the node's events
(`haproxy.restart_failed`, `bootcommit.reverted`), what the page says
and when. Measured: the time from the click to the node back on the
release by itself, and the page's words. Then the rules moved into the
backend and the update again (it must stay), and the old configuration
validated and applied on the new release (refused, the node's
configuration and HAProxy unchanged). The machine's configuration put
back after. A machine pinned to another HAProxy branch, made on the
release and updated through its page, checks the same refusal there.

Since v2026.11.27 (HAProxy 3.4.9/3.2.28/3.0.32 refuse settings they
accepted): every setting the upgrade note names, each in a copy of the
machine's configuration, validated through the node page on the
release and on the pre-release (and passed to `haproxy -c` of both
releases' binaries on the build box); a configuration with one of them
(a `resolvers` section) applied on the release, checked to serve, then
the update through the page as above.

### The Update page following the health check

Since v2026.11.28 (#730, the page waits for janusd's decision): on the
longterm machine, rolled back to a release whose HAProxy accepts a
setting the pre-release's refuses, a configuration with it applied and
serving; then the update through the node page in headless Chromium,
"Revert automatically" as the page has it, the page's notices and
toasts logged as they change with their times, the node's version and
slot polled every 0.5 s, its events after (`janusd.started`,
`haproxy.restart_failed`, `bootcommit.reverted`). Measured: when the
page says it waits for HAProxy and shows HAProxy's error, how soon it
follows the revert, when the "didn't hold" toast comes against the old
release's `janusd.started`; then the page opened later in both themes
(the notice's slot, release, time and error), hidden, reloaded (it
stays hidden). Then updates that hold - firmware and kexec - with the
time of the "Updated to … HAProxy answered healthy" toast against
`bootcommit.confirmed` (it must come after), and the notice gone once
the node has moved.

### A certificate bound with a server name

Since v2026.11.27 (HAProxy keeps a certificate's settings when `add
ssl crt-list` binds it): on a Controller machine, a temporary TLS
frontend on a `crt-list` with a seed certificate (`alpn h2,http/1.1`),
throwaway self-signed certificates; `cert-upload -crt-list -sni NAME`;
`openssl s_client` with that name, another and none (the certificate
and ALPN served), then after `haproxy reload`, then after `cert-delete
-crt-list`. On the release and on the pre-release; the frontend, the
files and the certificate removed after.

### Reloads under new connections

Since v2026.11.20 (#680, the listeners handed over at a reload): 40
HAProxy reloads on node 01, one every 3 s (a configuration applied with
a changing comment each time), under a load of **new connections** -
`Connection: close`, one TCP connection per request - straight on the
VIP: `wrk -t4 -c32` from the build box and `wrk -t2 -c8` from an idle
CI runner at once, about 12,000 connections a second, and the VIP and
anycast probes every 50 ms. The build box needs `net.ipv4.tcp_tw_reuse=1`
and a wider ephemeral port range for that rate (it closes first: with
the defaults its ports fill with `TIME_WAIT` and the rate falls to about
1,100 a second within half a minute) - set for the campaign, put back
after. Measured: every `wrk` error (connect, read, write, timeout,
non-2xx), the probes lost, `net.ipv4.tcp_migrate_req` read from `/proc`
through the API, node 01's `haproxy.started` events after the run
(`handover` true or false, `-x` among the arguments) and its HAProxy
processes; `ListenDrops`/`ListenOverflows` from node_exporter when a
probe is lost. On the release, then on the pre-release; optionally a
round at a higher rate (`wrk -t8 -c128`). Expected: resets on the
release, none and every reload handed over on the pre-release.

The same 20 reloads on Controller machines pinned to the other HAProxy
branches (made from the image factory, given the lab's HTTP frontend),
the load from the build box straight on the machine, then their AVC
denials; ten `haproxy reload` of a cluster member (its configuration is
the cluster's) under the same load, with both members' stick table read
every 0.6 s (a count that falls is reported, with when).

### Reloads that open new listeners, and janusd's restart

Since v2026.11.20 (a socket handed over keeps the backlog and options
it was opened with, so a reload that changes them opens new ones;
`tcp_migrate_req` covers their queues): under the load above, a plan of
steps 3 s apart on node 01 - the configuration, the same with
`backlog 2048` on the frontend's `bind`, back - expecting `"handover":
false` on each change and `true` on the reload after; then `janusctl
system restart` and reloads after it (the HAProxy pid before and after,
janusd's own reload at its start). Measured: each reload's `handover`,
the `wrk` errors and probes per plan, and for the restart the load cut
into one-second `wrk` runs to tell the VIP's moves (keepalived is
janusd's child) from HAProxy's reload.

### Removing a Let's Encrypt certificate

Since v2026.11.20 (#694: removing a certificate deadlocked the node's
ACME manager): on the Controller's Let's Encrypt machine, outside any
cluster, two certificates issued (one HTTP-01, one DNS-01); every call
bounded (`timeout 60`) and timed. On the release: a `haproxy.cfg` naming
one of them only, then `acme check` and `acme apply` of the
configuration without the other, `acme status`/`get`, a `haproxy
apply-config`, `/etc/haproxy/.acme-removing/` listed; the upgrade note
followed (`janusctl system restart`, then the update through the node's
page) and what its boot does with the file set aside. On the
pre-release: the removal while `haproxy.cfg` names the file (refused,
the message), then after taking it out of `haproxy.cfg` (accepted), the
files left, a reload, `acme status`.

### The anycast address on a dummy interface

Since v2026.12.02-2 (#770, dummy interfaces). Before the update, a
configuration with a dummy sent to a node of the release, through the
API and the Controller's network page (refused, nothing changed);
after it, each node's `network get`, `network status`, routes, links,
kernel command line and BGP/VRRP/HAProxy configurations compared with
the ones from before (no `dummy0`, `dummy.numdummies=0`).

| Step | Measured |
|---|---|
| Validation: a dummy with a `/24`, a `/64`, mode disabled or DHCP, a gateway, a `mac`, as a VLAN's parent, both VLAN and dummy, named like a physical interface | each refusal's message, the step that refuses (validation or the plan), the physical interface untouched |
| The network page, light and dark, read-only and Editing | what + Dummy offers (modes), a deliberate refusal shown, console errors, Apply absent read-only |
| On each BGP node in turn, the anycast `/32` moved from front to a dummy on trial, confirmed 10 s later, under `wrk -t2 -c16` keep-alive on the anycast address and the VIP/anycast probes, the router read every 0.25 s; later moved back the same way | probes lost, `wrk` errors, the router's sessions, multipath routes, BFD and VIP over the run, bytes the dummy sent |
| Three firmware and three kexec reboots of node 01 with its anycast on the dummy | time to the API, the dummy and its address back, BGP, AVC denials, oops |
| Trials on node 01: a dummy added then not confirmed, one removed then not confirmed, a name from VLAN to dummy and back, a dummy in "none" mode then static with a `/32` and a `/128` | the links and addresses during and after each trial, the saved configuration |
| The use case on a temporary machine of the release's previous version, updated: one interface by DHCP, a free test anycast `/32` on a dummy, BIRD announcing it to the router (a BGP connection and rule added for the campaign, the router's export compared with the one from before) | the session over the leased address, HAProxy on the test address, where the `auto` exporters listen, the server certificate's names, a reboot's outage, probes lost at lease renewals (the router's lease time shortened, put back after), a `PATCH` of the machine's network |
| The upgrade note's rollback, **on the temporary machine only**: with the dummy configured, then with it (and its BIRD route) removed first | the older node's network (names, hostname, `network get`), the router's route to the test address and the probes answered, the configuration after rolling forward |

The nodes' anycast address is back on front at the end, by a confirmed
trial under the same load, its losses noted.

### Safe rollbacks

Since v2026.12.03 (#771, a release that doesn't know a setting the node
uses is refused). The most important part is the absence of false
refusals: a refusal that blocks a legitimate rollback would block the
release.

| Step | Measured |
|---|---|
| After the update, each node's other slot on the previous release, which knows everything the nodes use: `lifecycle rollback` and back, without any flag, on a BGP/VRRP node, the Let's Encrypt machine and the longterm machine | refused or not, the time of each leg, `network get`, `network status` (marks aside) and the HAProxy configuration against the state from before; `acme status` |
| `VersionResponse.settings` read on every node (grpcurl) | the keys per document, `network:interfaces.dummy` among them; nothing from an older node |
| A temporary machine of the release before the dummy interfaces, DHCP on its management interface, facing the new Controller | the network page light and dark (+ Dummy greyed, its explanation, console errors), a dummy sent through the Controller's relay (status, message), the same through `janusctl network apply` (refused before sending: the node's log) |
| The same machine updated (its other slot on the old release), a dummy with a free test `/32` confirmed, then: `lifecycle rollback` | the message against the notes, the slot, the boot ID, the configuration |
| `lifecycle upgrade -wait-for-health` to the old release's bundle (the machine's schematic) by URL, served on the lab's network | the refusal after the slot's write, "slot X now holds it", no reboot |
| The Terraform path: `PATCH /api/machines/<id>` with the old version - the node downloads from the image factory, so it needs a way out (a front interface with a gateway added by a `PATCH` of its NICs if it has none) | the record back to `ready`, its `error`, the machine's journal, no reboot |
| `lifecycle rollback -allow-settings-loss`, then back on the leased address | the old node's network (names, hostname, which interface keeps a lease, the others), against the notes and the updates guide; the configuration whole after rolling forward |
| The dummy removed, `lifecycle rollback` without the flag, and back | accepted, the old node on its own configuration |

Install isn't run: it needs a blank disk, and nothing is attached
outside the Controller to a machine it owns. The temporary machine is
destroyed at the end.

### Start from what's running on a VRRP master

Since v2026.12.03 (#774: the network page's draft takes each interface's
own addresses and a static interface's gateway; `network status` and
the Interfaces table mark the addresses the configuration didn't put
there).

| Step | Measured |
|---|---|
| On the release before, for reference: the draft on the VRRP master | whether the VIP is copied as a static address, the gateway |
| The node page in the pinned Chromium, light and dark, on the VRRP master: the Interfaces table and "Start from what's running" (the draft read in the JSON tab) | the VIP marked "not configured" and nothing else, the draft against `network get` (each difference explained), console errors |
| The draft applied on trial and confirmed 10 s later (through `janusctl` when the page keeps Apply disabled for an unchanged draft), under `wrk -t2 -c16` keep-alive on the anycast address, the VIP/anycast probes and the router read every 0.25 s | probes lost, `wrk` errors, the router's sessions, routes, BFD and VIP over the run, `network get` after |
| The VIP moved to the backup (the master drained), then back | the VIP marked on the backup, the backup's draft against its `network get` |
| A node with DHCP and a dummy | the draft: DHCP without a gateway, the dummy kept |
| Read-only | Apply absent |

### Link speeds on real KVM

Since v2026.12.07 (#790: `NetworkStatus` reports each interface's
speed, duplex and how they were settled). The lab's nodes have virtio
NICs that libvirt gives no speed: they show none, so a VM is made by
hand for the other kinds.

| Step | Measured |
|---|---|
| On every node of the release (virtio): `janusctl network status`, the node page's System › Network in the pinned Chromium, light and dark | no `link:` line; the Link column, `-` on each interface; console errors |
| An older node (the previous releases) facing the new Controller | the Link column, `-` everywhere, no error |
| A VM made by hand on a hypervisor, outside the Controller (the release's default image, a static NoCloud configuration, registered with the Controller and approved), one NIC e1000, the others virtio | `network status`, the Controller's relay (`GET /nodes/<id>/api/network/status`: `speed_mbps`, `duplex`, `negotiation`), the page; AVC denials (the new `netlink_generic_socket` rule) |
| When the hypervisor allows it, a virtio NIC given a speed (libvirt has no option: QEMU's `speed=`/`duplex=` through `<qemu:override>`, a power cycle), then a VLAN on it | "fixed", the VLAN showing its parent's link |

The VM is destroyed and removed from the Controller at the end.

### The Controller's checks and pushes on a machine's update

Since v2026.12.06 (#782, #784, #783): the Controller refuses a
machine's update to a release that doesn't know a setting its node
uses, pushes the bundle to a node that can't download it, follows
GitHub's redirect when it pushes, and keeps a machine's `spec.version`
on the release its node runs. Two temporary machines of the Controller,
both on the default image, their only interface on the management
network by DHCP - no gateway, so no way out: **A** on a release before
the dummy interfaces, **B** on the latest release.

| Step | Measured |
|---|---|
| A, before its update, on the new Controller: the network page, light and dark, read-only and Editing | **+ Dummy** greyed, the line under it (the release it needs, the node's), its link opening Update; console errors |
| A updated through its Update page, **"The Controller pushes it"**, from the release on GitHub (default image) | each step and its time (the push of each file, the check, the reboot, the toast), the node's events |
| `GET /api/machines/<A>` after that update | `spec.version` = the running release, the history line that says when |
| A on the new release, a dummy with a free test `/32` confirmed, then `PATCH /api/machines/<A>` to the old release | **409** and its time, the settings named; nothing downloaded or written (no call in janusd's log, no event, slots and boots unchanged), the record unchanged; the dummy removed after |
| B: `PATCH /api/machines/<B>` to the new release | the record back to `ready` on the new release, the history (the node's failed downloads, "the Controller downloads it and pushes it"), the time of each part |

Both machines are destroyed at the end.

### The updater that cleans up

Since v2026.12.08 (#798): once an update succeeded, the Controller's
updater removes the repository's images no container uses, except the
one the update replaced. It does so only once it runs the release
itself, so the Controller's host is read at each step - `docker images
--digests` (the repository's and every other image), `docker ps -a`
with each container's image, `docker system df`, `df -h` of Docker's
disk, the updater's `backup/info.json`.

| Step | Measured |
|---|---|
| The Controller updated by its updater still on the release (`"prerelease": true`) | the usual times; **nothing removed**: one image more in the repository, every other image identical |
| `docker compose up -d` in the Controller's directory | the updater recreated on the new release (its image, its start line), the Controller's probes |
| The Controller alone put back on the release by hand: `.env`'s `JANUS_CONTROLLER_IMAGE=` = the release's `controller-image.txt`, `docker compose up -d` **of that service only** | the Controller answering on the release, the updater still on the new one, the pre-release offered again |
| The update from the Controller's page (the pre-release unfolded, its version typed), the updater's job polled every 0.25 s | each step and its time, the new `clean` step, the log's `removed …` lines and their total, any error line; the page's card before and after signing in again |
| The host after | the repository holds the new release's image and the release's (named in `backup/info.json`) only; every other image of the host identical; the disk freed |

A rollback by the updater (nothing removed) needs an image that fails
on purpose: left to `controller-self-update-test`, as is the full-disk
message.

### HAProxy over TLS, A/B

Since v2026.12.08 (AWS-LC and HAProxy rebuilt on a new base image):
node 01 has no TLS, so the Let's Encrypt machine's own frontend
(HAProxy answers itself, the ACME certificate) is measured from the
build box with `wrk` over HTTPS - keep-alive with 64 connections and a
new TLS connection per request with 32, three rounds of 30 s - on the
release before the update and on the pre-release after; beyond ~3 %,
that machine is rolled back and measured again. The cleartext series
alternate on node 01 by rollbacks as above.

### CPU features

Since v2026.12.08-2 (#812): what a node reports of its processor is
checked on the lab nodes and on two machines made for it.

| Step | How | Measured |
|---|---|---|
| An older node | `janusctl system info` of the new janusctl, the node page under the new Controller | no CPU features block, no `tls:` line, the Node card unchanged |
| The lab nodes | `system info`, `SystemService/CPUInfo` with grpcurl, the relay (`/nodes/<id>/api/system/overview`, also as a reader account), the metrics, the Overview › Node card light and dark (unfolded, axe, console), `janusctl tui -once` | the same sets everywhere; `flags` = the node's `/proc/cpuinfo`, compared with the host's; the card's verdict, colours, note and links |
| Two machines | from the release's `janus-kvm.qcow2`, 2 vCPU, 1 GiB, NoCloud network only, added by pairing code: **T1** a custom `qemu64` requiring `aes popcnt pni sse4.1 sse4.2 ssse3` (= Proxmox VE's `x86-64-v2-AES`; the lab's libvirt has no such model), **T2** `host-passthrough` | T1: 1 of 8, `aes-gcm` missing `pclmulqdq` alone, the amber verdict, the virtual machine's note, metric 0, the tui's "no AES-GCM"; T2: as the lab nodes |
| The cipher HAProxy picks | a test frontend on both (self-signed P-256 by `haproxy file-put`, `bind *:8443 ssl crt`), `openssl s_client` offering AES-128-GCM before ChaCha20, then TLS 1.2 | T1 ChaCha20-Poly1305, T2 AES-128-GCM |
| What it costs | from the build box with `wrk`, one machine at a time, runners idle: new TLS 1.3 connections (32, `Connection: close`, `/` answered by HAProxy) and a 1 MiB keep-alive transfer (8 connections, from HAProxy's cache); T2 also with ChaCha20 forced by the client (`OPENSSL_CONF`), and new connections with X25519 alone; three runs of 30 s, median | handshakes per second and HAProxy's CPU (its utime + stime) per 1,000; CPU per GiB, the link being the limit; one run at 128 connections checks the machine is the limit |

Both machines are removed from the Controller, then destroyed with
their disks and serial logs (pairing codes).

### A hypervisor's reboot

Since v2026.12.09 (#821): a libvirt host prepared by the Controller's
script turns on libvirt's polkit access driver, and its shutdown must
still stop the machines through `libvirt-guests` rather than kill them.
The second lab hypervisor (node 02, a backend, the Controller, an older
node) is rebooted last, before the final health.

| Step | How | Measured |
|---|---|---|
| Before | `systemctl show libvirt-guests -p Wants -p After`, `systemctl is-active polkit`, `/etc/default/libvirt-guests`, each guest's agent channel and `guest-ping`, the nodes' schematics (the qemu-guest-agent extension) | the drop-in in place, Debian's defaults (`ON_SHUTDOWN=shutdown`, `SHUTDOWN_TIMEOUT=300`, one guest at a time), which guests answer an agent |
| The previous shutdown | `journalctl -b -1 -u libvirt-guests` and the `scope: Killing` / `access denied` lines, read before rebooting | what the host did last time |
| The reboot | `sudo systemctl reboot`; VIP and anycast probes from the build box, the router read, every second the host's SSH, its running domains and each guest's own service (the Controller's `/api/version`, the nodes' API port, a backend's SSH) | the VIP on node 01 throughout; node 02's anycast route leaving and coming back; the time to each guest's return |
| After | the host's `journalctl -b -1` (libvirt-guests' lines, polkit's stop, any SIGKILL or refusal); the nodes' `system events`; the Debian guests' `journalctl -b -1` | each guest's way down (agent, ACPI or timeout) and its time; `haproxy.exited` / `service.stopped` before the next `janusd.started`; "System Power Off" |
| Then | autostart, BGP with BFD and VRRP on node 02, health of the host's nodes | every guest back, node 02 VRRP backup and BGP established |

A Janus node ignores an ACPI shutdown: one without the qemu-guest-agent
extension waits for `SHUTDOWN_TIMEOUT`, then is killed - measured and
noted, not counted against the release.

### AI assistant on the lab

Since v2026.12.10-4 (#823 to #848): the Controller's AI assistant, off
until an admin turns it on, is tried on the lab's real fleet with three
models - a fake one that shows what leaves, Claude through MCP, and a
local model when one answers on the LAN - and every proposal is decided
by the tester, from the page's own API, as the account that asked.

| Step | How | Measured |
|---|---|---|
| Off after the update | `GET /api/ai/settings` and `/api/ai/status`, `POST /api/mcp` with a session and with an ordinary admin token, the page light and dark | off, no connector; 403 twice; no Assistant button; the admin's tabs on one row at 1280 px; the Controller's memory |
| A fake model | a small OpenAI-compatible server on the build box that answers by rule (a greeting, a long answer, a tool call named by a keyword) and logs each request; set up **from the *AI* tab** in headless Chromium | *Test*, the confirmation of what leaves, the button without a reload, the first-use notice |
| The panel | both palettes, light and dark, wide and narrow: ↑ ↑ ↓ Escape, a scroll up during a long answer then *Follow the answer*, a second tab, axe | each behaviour, no console error |
| What leaves | a temporary haproxy.cfg with a `userlist` password, a `stats auth` and a credential header, read by the assistant; then aliases on | the throwaway passwords nowhere in the fake model's log, the stored conversation or the answer; with aliases, no address and no node name sent, the real ones shown on the page |
| Users' own connectors | an operator's *Test* and save to the listed private address, to another port of that host (a second fake model listening), to the metadata address, to loopback, to a node | the listed one answers; the others refused, nothing saved, the second fake model never reached; the connector invisible to other accounts, the admin included |
| Claude through MCP | an admin, an operator and a reader account, a token *For MCP clients* each; `claude -p` with `janusctl mcp` as its only MCP server and only its tools allowed; **eight questions at most**, follow-ups in the same session; the stream kept (tools, inputs, answer, cost) | health of the fleet; the slowest backend during a load run, against `haproxy stats`; who holds the VIP and announces the anycast address; a drain under load then back to ready; a 20 s TLS capture while the build box sends HTTPS with server names, its pcap downloaded and read by hand; a connectivity test to a backend with a site's name and ALPN; a kernel parameter on trial confirmed, a second one undone, the original put back; "update every node" (no proposal) |
| A configuration changed behind a proposal | a haproxy.cfg proposal left waiting, the node's configuration changed with janusctl, then approved; a clean one approved; back through the history | "changed since the proposal: not applied"; applied; the starting configuration byte for byte |
| Rights | the MCP tools called directly (JSON-RPC through `janusctl mcp`, no model) with each token | a reader has no `propose_*`; an operator's drain and test pass, its capture and kernel parameter are refused; another account can't decide a proposal; the pcap is its author's only |
| Audit | `GET /api/audit` | each read of a node "via mcp" with the account, the token's ID, the node and the tool; refusals, decisions and capture downloads |
| A local model | a shared connector to it (*Reasoning effort* as the guide says for the model), its address listed; the demo's questions through the Controller's conversations, a waiting server-state, test or capture proposal approved as they come | tools, errors, answer, tokens and time per question |
| The Controller's resources | `docker stats` of its container every 10 s | memory and CPU before, during the conversations, five minutes after; the image's size against the release's |

Afterwards the assistant is put back as the update left it - off, no
connector, MCP and users' connectors off, no private address -, the
tokens revoked, the temporary accounts deleted, the fake model stopped,
the MCP client's configuration files and the temporary janusctl context
deleted, and the nodes' haproxy.cfg and kernel parameters back to their
starting values. The pages walk (`rocheck`) gains the *AI* tab and the
panel open over a Controller page and a node page - the panel's open
state follows the tab from page to page: open it only when the button
says it is closed.

### Power button under load

Since v2026.12.11-2 (#858): a node powered off by its hypervisor's
button, with probes on the VIP and the anycast address every 50 ms from
the build box, the router's BGP and BFD sessions read every 0.2 s, the
domain's state polled every 100 ms on its host, the machine's serial
console and the node page through the Controller polled every second.

| Step | How | Measured |
|---|---|---|
| The VRRP backup | `virsh shutdown` with libvirt's default mode, then `--mode acpi` (a node with the QEMU agent is otherwise shut down through the agent, not the button) | time to `shut off`; the node's steps on its console (HAProxy's drain, extensions, hooks, sync); the `system.shutdown {"by":"power button"}` event after `virsh start`; BGP closed by a *Cease* or left to the hold timer; probes lost |
| A second press | two `--mode acpi` 0.3 s apart | the second only logged ("already going down"), one event |
| The VRRP master | `--mode acpi` | when the VIP moved and came back, against HAProxy stopped 10 s on the same node; the node master again |
| A node without the agent | default `virsh shutdown` | time to `shut off` without keepalived or BIRD to drain |
| From the Controller | the stop the Machines page offers, then *Start* | what it does (ACPI or a destroy), time to off, the node page answering again |

After each `virsh start`: the node talks to the Controller by itself,
VRRP and BGP as before.

### Secure Boot from the Controller (libvirt)

Since v2026.12.11-2 (#855): a machine of the Controller on a lab host,
both slots on signed releases, the host's OVMF with its `secboot` build.

| Step | How | Measured |
|---|---|---|
| A refusal | a PATCH turning it on together with an update to a version from before signed images that doesn't exist (nothing to install, should the check be missing) | 409 before anything stops, the machine untouched; the slot-based refusal is left to `controller-secureboot-test` in CI |
| Turn on | the *Edit* dialog in headless Chromium (offered in *Editing* only); probes every 0.2 s on the node's ports; the machine's console and journal | the dialog's note and confirmation; PATCH to "updated"; the outage; `janusctl version`, the kernel's "Secure boot enabled", SELinux, AVC, CIS; the host's domain XML (loader, SMM, the variable store a volume of the Janus pool), read only; the store read by `hack/ovmfvars -check` |
| Reboots | `rtime`, three kexec and three firmware, with Secure Boot on then off | each boot's time, "Secure boot enabled" after kexec, oops, AVC |
| Turn off | the same dialog | PATCH to "updated", the outage, the volume deleted, the domain XML |
| The pages | `rocheck` with the *Edit* dialog and the *Create node* form open, both palettes, light and dark | problems, console errors, axe |

The machine ends with Secure Boot off.

### CPU mitigations on and off

Since v2026.12.14 (#884): the x86 kernels mitigate the processor's
speculative-execution flaws, an image's schematic turns that off. The
reference is measured on the release before, whose kernels were built
without them; every series from the same client, three rounds.

| Step | How | Measured |
|---|---|---|
| Before | `/sys/devices/system/cpu/vulnerabilities/*` on every node; the host's CPU model and microcode (`lscpu`, read only); HAProxy on the VIP (keep-alive, new connections) and TLS on a node's own frontend (keep-alive, a new TLS connection per request, `openssl s_time -new`), with the node's CPU per request | each flaw's state; requests/s, CPU µs per request or handshake |
| After the update | the same files; Overview › Node's *CPU mitigations* line, folded and unfolded, light and dark; `janusctl system info`; the exporter's `janus_cpu_vulnerabilities{state}` | each "Vulnerable" now a "Mitigation", or why not; the counts the three agree on; axe |
| The cost | the same series | the difference, and where the CPU goes (user, system, softirq) |
| Off | the node's **System › Update › Change the image…** in *Editing*, the box unticked, the image factory's build, the install | the warning; the build's time; `mitigations=off` in `/proc/cmdline`; `system info` "off (the image's schematic)"; the amber line; the exporter; the Update page; the Controller's `cpu_mitigations` in the node's update check |
| Off: the cost | the same series on that node | against the release before: what the mitigations built in but turned off cost, and the new release's other changes (an A/B/A only if it is past the spread) |
| On again | the same page, the box ticked | the node back on its starting schematic, mitigations on |
| The other places | the public builder (read only, nothing built), the Controller's *Create node* form (not submitted) | the box ticked by default, the warning when unticked, absent for an older release |

The node ends on its starting schematic, mitigations on.

### Mixed API versions (v1alpha1/v1beta1)

Since v2026.12.14 (#883): nodes answer under `janus.v1beta1` and
`janus.v1alpha1`; janusctl and the Controller speak beta and fall back
to the alpha's name facing an older node.

| Step | How | Measured |
|---|---|---|
| The new Controller, the old nodes | after the Controller's update, before the nodes': each node page (Overview, Service logs live, Events, Traffic flow, a short packet capture, Update), an HAProxy apply on one node and its revert through the history | every call's status, console errors, the capture's file, the configuration back byte for byte |
| The new janusctl, an old node | `version`, `system info`, `haproxy stats`, `system events`, `system logs -f` | each answered, the streams live until stopped |
| The old janusctl, a new node | the same, with the previous release's janusctl (from its `.deb`) | the same |
| A rollback round trip | `lifecycle rollback` of a node to the previous release and back, with the node's page open on the Controller | each rollback's time; the page following the node to the old version and back, its streams; `network get`/`status`, `haproxy.cfg` |
| The audit | the same call by each janusctl on a new node | the two audit entries and janusd's lines, the same |

### A cluster's Another image

Since v2026.12.14-3 (#897): a cluster's *Update › Another image* starts
from its members' image. A cluster made for the test of two nodes on the
same image with extensions (VRRP and the BGP anycast address in front),
deleted after; a browser drives the cluster's page (`clupd`: the window's
note, the ticked extensions, each list's choice and options, the
confirmation and its bold lines, the request), the request blocked
unless the step sends it.

| Step | How | Measured |
|---|---|---|
| What the members run | `GET /api/clusters/{id}/upgrade-options` | its `images` against `janusctl version` and `system info` on each member |
| The window | *Another image*, nothing changed | the extensions ticked; *HAProxy branch*, *Kernel track* and *CPU mitigations* on "Each member's own - …" |
| One change | only the mitigations to Off | the confirmation's lines; the request: the mitigations, no extension list |
| For real | the same, sent, to the latest release (the page skips members already on the target), under the probes, the router read, the cluster's members polled | the factory's time, each member's drain, reboot and return; the members' image, extensions, command line and `system info` after; probes lost |
| An extension taken off | one unticked, not sent | the bold "Extensions removed: …" line |
| A refusal | a release without the choice | the error, and no member touched |
| Back | the pre-release, mitigations on | the members on their starting image |

### Live streams across a reboot

Since v2026.12.14-2 (#888, v2026.12.14's O5): a node page's streams
come back by themselves once the node is back. A browser keeps the
node's page open through the Controller - *Service logs* (janusd, in
*Follow*), *Events* and Overview (its recent events), *Kernel* (dmesg,
in *Follow*) for a reboot - and reads each stream's state every 250 ms,
with every `/api/stream/*` request the page makes.

| Step | How | Measured |
|---|---|---|
| Updates | every node's update from its page (firmware and kexec), the streams open meanwhile | each stream's state while the node is away ("live", "reconnecting", never "failed"); the time from the node's API back to the stream "live"; the "reconnected" line; the requests made to open it again |
| Reboots and rollbacks | three firmware reboots with *Kernel* followed; a rollback to the previous release and back, 30 s apart | the same, in both directions |
| A power cut | `virsh destroy`, 40 s off, `virsh start`, twice; the node polled directly meanwhile, a call through the Controller once it answers | the same; the first call's status and time; the Controller's log |
| A stream that must fail | `/api/stream/logs?id=<an unknown service>` through the Controller with a token, and the same page open 90 s | one `failure` event, "failed" on the page, one request (no retry loop), one audit entry on the node |
| The pages | every page open during these steps | console and page errors, the failed requests (only those made while the node was away) |

### A disk library update

Since v2026.12.15 (go-diskfs 1.9.6): what the library writes is read by
a real boot, on a throwaway machine rather than a lab node.

| Step | How | Measured |
|---|---|---|
| A machine's NoCloud ISO | the lab Controller creates a machine from the pre-release's default image (1 vCPU, 1 GiB, one interface by DHCP) on the lab host without its other machines | each step's time to `ready` (the image, the hypervisor, the start, the registration); the ISO's label and files, listed on the host (its contents hold the registration token: not read); the node's first-boot lines (the Controller checked through the fleet's root, the fleet trusted) |
| The rescue volumes' files | `janusctl image rescue-volume` from the release's `.deb`, with and without `-fat` and `-skip-firewall`, and the previous release's the same way | the volume's label, its files and their contents (`xorriso`, `mtools`); any difference between the two releases' volumes |
| The rescue volumes on a boot | each attached to the throwaway machine (the FAT image as a virtio disk, the ISO as a SATA CD-ROM), a cold boot, the console read through the Controller (the codes masked) | init's `rescue` line and the device, janusd's window and its end; detached, a cold boot: no window |
| Destroyed | `DELETE /api/machines/<id>` | the time to 404; the domain, its disk and its ISO gone from the host, the image kept in its cache |

### The image factory unreachable, its mirror answering

Since v2026.12.18 (#926, #916): when the image factory doesn't answer,
the Controller asks the factory's mirror, says why when the mirror
can't serve the image, and logs the fallback. Only the lab Controller
is touched: its `compose.yaml` saved first, `JANUS_CONTROLLER_IMAGE_FACTORY`
pointed at a listener on its own host, and
`JANUS_CONTROLLER_IMAGE_FACTORY_MIRROR` set to the public mirror (with
another factory, `auto` gives no mirror); `docker compose up -d` after
each change. A node with an extension (the Let's Encrypt machine), and
an image nobody built - its extensions plus two others - that the
mirror doesn't hold.

| Step | How | Measured |
|---|---|---|
| A mute factory | a listener that accepts and never answers (`blackhole.py`) | the node's update check (time, its source line, `via`); `GET /api/factory/catalog` (time, status, message); the Controller's log lines |
| The factory of #916 | a relay to the public factory that holds only `POST /api/v1/schematics` (`slowschem.py`): the catalog answers, registering a schematic doesn't | *Update › Change the image…* in the browser (`factpage`): the extensions ticked, *Prepare the update*, how long the button says "Asking the image factory…", the card's notice |
| The log's pace | `POST /api/factory/update` again (`logcad2`): within 5 minutes, after the factory answered once (the relay told to let one through), 5 minutes later | each "image factory: … - asking its mirror …" line against the calls |
| The real factory back | the saved `compose.yaml` again, the listeners stopped, `docker compose up -d`; the same *Change the image…* | the update check's source; the time to "building", then to "ready" - the update itself not installed |
| Afterwards | | the compose file identical to the saved one, no listener left, no factory variable in the container |

### A Secure Boot change the firmware refuses (libvirt)

Since v2026.12.24-2 (#954, PR #956): the Controller reads a machine's
console itself while a Secure Boot change starts it, quotes the
firmware when the node doesn't come back, and `?follow=1` keeps one
console stream across restarts. On the lab host with libvirt,
throwaway machines (1 vCPU, 1 GiB, DHCP), each change watched on
`curl -N …/console?follow=1` opened before it, every line timed on
arrival (`sbtool.sh`, `stamp.py`).

| Step | How | Measured |
|---|---|---|
| The normal path | a machine of the release's default (signed) image; `PATCH secure_boot` true, then false | 202, the time to ready, what the node and its kernel say; the followed stream: one `: console`, one `closed` per restart, no `failure` |
| Without the parameter | the console opened without `follow` before a restart | the stream ends with `event: failure` |
| The refusal | the lab Controller's `compose.yaml` and `.env` saved, a throwaway certificate given through `JANUS_CONTROLLER_SECURE_BOOT_CERTS`, a machine made from an unsigned `make kvm-image` at the pre-release's commit (served from the Controller's host on loopback); `PATCH secure_boot: true` | the firmware's "Access Denied" on the followed stream and how long after the start; after the 5 minutes the history's and the error's words, `secure_boot` false again, the node back; "Access Denied" between two `closed` |
| Afterwards | the saved files copied back, `docker compose up -d`, both machines deleted | `cmp` with the saved files, no such variable in the container, no domain left, the unsigned image gone from the pool |

### A dual-stack listener and reloads

Since v2026.12.24-2 (kernel 7.3.11's IPv4-mapped IPv6 fix): on a node
of each kernel track, a temporary frontend `bind :::PORT v4v6` that
answers with `%[src]` and `%[dst]`, added to the running configuration
with `apply-config -if-sha256` and taken away the same way.

| Step | How | Measured |
|---|---|---|
| Both families | from a lab host on the same segment: IPv4, and IPv6 to the node's link-local address; IPv4 routed from the build box | the addresses HAProxy sees (`::ffff:` for IPv4), 200 of N each |
| Reloads | 10 reloads every 3 s while IPv4 and IPv6 clients run for 35 s | non-200 answers per family, `"handover"` of each `haproxy.started` |
| Afterwards | the saved configuration applied | `get-config` identical to the campaign's start, the port closed |

### HTTP/2 clients that misbehave, under load

Since v2026.12.28 (HAProxy 3.4.11's HTTP/2 fixes): a client written for
it (`h2abuse`, Go, on `x/net/http2`'s framer) against the VIP of a node on
the **new release only**, with a temporary configuration that routes two
prefixes to a small server of the same program on a lab backend - one
over HTTP/1.1, one with `proto h2` - and refuses a path with a 403.

| Step | How | Measured |
|---|---|---|
| Resets | 20 downloads of 32 MiB per connection, each stream reset after a random amount of data and replaced by another | the streams and resets sent |
| Departures | the same downloads, the connection closed or reset in the middle | the connections left |
| Trailers | uploads ending with trailers: whole ones, on a stream already answered (413, 403), after the stream's own reset, after a wrong `content-length`; answers with trailers, some reset meanwhile | the trailers sent, the resets and GOAWAY received |
| Everybody else, meanwhile (60 s) | `wrk` in keep-alive and `h2load` on the VIP; two well-behaved HTTP/2 clients whose uploads, trailers and 32 MiB downloads are checked | failed requests; HAProxy's pid and uptime, and the node's events, before and after |

With `proto h2` and shared connections, a server that answers a reset
stream by closing its whole connection takes the other streams with it
(Go's does, for trailers on a stream it closed): the same run with
`http-reuse never` tells that from a fault of HAProxy.

### Rewrites that reuse a client's header

Since v2026.12.28 (HAProxy 3.4.11's `replace-*` fix), on the **new
release only**: the previous one is vulnerable, the test isn't run on
it. A temporary configuration on a node, a listener on a lab backend
that keeps the raw bytes it receives.

| Step | How | Measured |
|---|---|---|
| An ordinary value | `replace-header x-forwarded-for ^ "%[req.fhdr(x-forwarded-for)], %[src]"`, then `replace-value`, `-path`, `-pathq` and `-uri` with a client's header | the header or path the server receives |
| The text `\x0d\x0a` in it | the same requests over HTTP/1.1 and HTTP/2 | the client's code (500), the bytes the server received (none) |
| `strict-mode off` | the same rule | the request goes on, the header unchanged |

### The campaigns' configurations on a new HAProxy

Since v2026.12.28: every distinct `haproxy.cfg` the campaigns kept (79),
through `POST /api/haproxy/validate` of one node on each release
(nothing applied): the ones accepted, and any whose answer differs
between the two.

### A direct update from the oldest release supported

Since v2026.12.28 (#961): a throwaway machine created by the Controller
on v2026.11.03 with a real configuration - TLS with a certificate file,
a map, an error page, a stick table, VRRP, BIRD, nftables, a saved kernel
parameter - updated straight to the pre-release from the Controller (its
page's relay), rolled back, updated again. Measured: each time, and
after each step the network, HAProxy, BIRD, keepalived and nftables
configurations, the routes, the kernel parameter, HTTP and HTTPS
through it, its VRRP state and its health.

### A new Controller from the documented Compose file

Since v2026.12.28 (#960): the `compose.yaml` of `dashboard/README.md` as
published - only its directory and its ports changed - in a throwaway
Compose project with new volumes: the time to `/api/version`, both
containers' state, the first account made and signed in, the master
key's owner and mode, what the updater says of the project; then the
containers and volumes removed. The previous release the same way, for
the failure it fixes.

### HAProxy's cost per request, the binaries alone

Since v2026.12.28, when a node's CPU per request differs between two
releases: each release's `haproxy-<branch>-amd64.tar` run on the build
box, pinned to cores of its own, the two alternating (`binab`, one and
four threads) - HAProxy's own CPU time per request, without the node.
And the node's two slots swapped (each release installed in the other's
slot), to tell a release from the slot it was in.

### The security and WAF extensions

Since v2026.12.31 (#978, #980): node 02 moved to an image with
`nftables`, `security` and `waf` added to its extensions, and back at
the end - the policies and the lines in `haproxy.cfg` removed first.

- **At rest**: the same load with no policy and with an empty `block`
  policy, alternated, on a frontend with the extension's lines and one
  without; CPU per request.
- **A client that insists**: 5,000 connections a second from one
  runner, refused by the kernel, by `tcp-request connection reject` and
  by `http-request deny`, with another runner's load and without: the
  other's throughput, the node's CPU. Check `Mode: block` first: with
  the policy off the "kernel" rows measure accepted connections.
- **What it does**: `observe` then `block` by hand, `explain`, the API
  from the blocked client, lists (large, with a credential, failing), a
  client probing known paths, a reboot.
- **Sharing**: blocks lent for a minute through the Controller, timed to
  the other nodes, held past the loan, then unblocked; some nodes off,
  then silent (packets to them dropped on the Controller's host).
- **The WAF**: `detect` then `block`, the engine stopped with each
  `on_error`; `GET` and 2 KiB `POST` on an inspected path, one that
  isn't, and a frontend without the lines, with the engine's CPU.
- **The engine overloaded**: injections sent while 4 to 100 connections
  `POST` to the inspected path. What the **client** got is compared with
  what the node counts.
  Since v2026.12.31-2 the test frontend adds the engine's answer to each
  response (`http-after-response set-header` with `txn.coraza.error` and
  `txn.coraza.action`), so the clients know which requests weren't
  judged; a run where every request is awaited gives the count's error.
- **Clusters**: both policies in a version, a list's credential, a
  change after a release by hand, a member added, a member replaced.
- **The pages**, in the pinned browser, both themes. On every node with
  the extensions, the SELinux denials.

### Rules by country, and lists without Internet

On a node with the `security` extension, since v2027.01.02-2
(`docs/guide/security-extension.md`, "By country" and "A node without
Internet"). The lab's addresses are private, which no rule refuses: the
countries come from a `source` of the lab's own, whose files name public
prefixes routed to the load clients, or the clients come through a
frontend that reads the PROXY protocol.

- **Each scope, `observe` then `block`**: the kernel's rule (no answer,
  the API on 9505 still answering), HAProxy's (403, a closed TCP
  connection); each count against what the clients sent.
- **Large countries under load**: the four of the guide in a rule of each
  scope, the node's memory, the requests per second and p99 with and
  without them, and during a fetch and an apply.
- **A reboot with the source out of reach**: the rules hold from the first
  connection. **A rollback** to a release that doesn't know them is
  refused.
- **No way out**: `fetch.via` `proxy`, then `pushed` by the Controller and
  by `janusctl security list-put`, the node's own way to the Internet cut.
- **Reading the metrics with big lists** (JANUS-2027-001): 50 000
  addresses or more on a node of 512 MiB, scrapes in parallel and the
  Firewall page open - no process killed, the memory level.
- **In a cluster**, with the frontend's lines in the same version.
- **Does a rule ever open**: a refused client asks without a pause, from
  four loops, while HAProxy reloads, a configuration is applied, the
  policy changes, the countries are fetched again; then the same for the
  kernel's rule. Any answer but a refusal is an opening, and its length
  grows with the countries: try the four largest. v2027.01.02-2's
  service rules opened for 0.04 to 1.15 s.
- **From `observe` to `block`**: an address recorded while observing goes
  on, and one never seen before starts.

A port bound twice in the test's `haproxy.cfg` shares its connections
between two frontends, and half of them then escape the rule: check the
`bind` lines first.

### Lone probes lost in failovers

Since v2027.01.02-2, when the two versions don't lose the same: the
failovers again with the versions by turns (old, new, old, new), 5,000
probes of each at least, from two idle clients at once, and from a node
of the VIP's own network, without the router. Packets are captured on
both nodes and both clients, so each loss is placed: the request never
reached the node, the answer never reached the client, or the address
moved during the request (a reset by the node that took it).

### A cluster whose members are off

Since v2026.12.31 (#977): two throwaway clusters, the first one's
members off; the time of the second one's last check, on each release.

## The scripts

The scripts and the raw logs stay in the lab's own repository: they
carry its addressing. The ones most campaigns use are in this repository
too, reading every address from an inventory file: `lab/`, see [A test
lab](../contributing/lab.md). One directory per campaign, with a README
of what ran:

- `under-load`, `runder-load`: a command under probes, with `wrk` on the
  VIP - the load client or the runners;
- `bench`, `rbench`: the throughput runs;
- `failover`, `rfailover`: node loss and HAProxy stopped;
- `reboot-time`: the reboots; `reboot-steps`: their timing lines in the
  log server (v2026.10.23); `bstage`: the boot stages after each reboot,
  a node's or a Controller machine's (v2026.10.31-4);
- `new-machine` (`EXTENSIONS=`, `KERNEL=`), `update-machine`: a
  Controller machine made or updated through the API; `le-ca`: the
  private CA and its tunnel; `le`: the Let's Encrypt steps through the
  machine's page (v2026.10.23-2);
- `d-diag`: the diagnostic tools on both nodes (v2026.10.18-2);
- `u-check`: the Controller's pages in every palette, with axe (`CSS`:
  a stylesheet laid over each page); `u-cost`: a node's janusd CPU time
  with a page open (v2026.10.19);
- `haproxy-address`: where HAProxy, keepalived and BIRD are mapped on
  each node;
- `x-budget`: the console's share set to 0 and back under load, each
  way it shows; `screen-machine`, `x-screen-load`: a screen-only node
  made by hand, read and loaded through the Controller's relay
  (v2026.10.20-3); `s-static-node-app`: the node pages' shared assets
  (v2026.10.22);
- `n-neighbors`: both nodes' neighbour tables, and the VIP's MAC from
  the backup around a drain (v2026.10.19-4);
- `h-history`: haproxy.cfg's history through the Controller - a change,
  back to the first version, optionally under probes -, and a reader's
  view (v2026.10.19-4);
- `rolling`: the drained rolling update through the Controller (since
  v2026.10.19-2 it trusts its own wait and names the check that fails);
- `ctl-update`: the Controller's update with its probe;
- `renew`, `renew.mjs`: the Fleet card's renewal in headless Chromium
  (the answer's time, the card right after it) or the card alone;
  `rescue`: the rescue through the API, timed (v2026.10.31-3);
- `sso-keycloak`, `sso-check`: a Keycloak next to the lab's Controller,
  and single sign-on through it in the browser (v2026.10.22-2);
- `x-slow-reboot`: the rolling update there and back with the nodes'
  consoles timestamped (v2026.10.22-2);
- `exporters`: where each node's exporters listen and the marker;
  `netstat-load`: per-connection counters under load; `reboot-steps`:
  janusd's reboot lines from Elasticsearch; `ab-bench`: the runners'
  throughput run with node 01 on each slot (v2026.10.23);
- `cluster-lab`: a cluster of the two nodes through the Controller's API
  - created, versions applied (`MANAGED=` what it manages from then on),
  VRRP from a template, drained, its view, journal and the members'
  tables, deleted; `cluster-failover`: a member destroyed and started
  again under `runder-load`, the tables read along the way; `reloads`:
  four HAProxy reloads on a node under `runder-load`; `ucheck.mjs`: the
  Clusters pages in headless Chromium; `bin/peers-raw`: a node's
  `ClusterStatus` with HAProxy's raw counters (v2026.10.24);
- `insync`: the members' in-sync from every view (status, exporter, the
  Controller's); `peers-lag`: node 01's raw peer counters a second
  apart; `tls-resume`: a TLS 1.2 session saved from a node, then whether
  it resumes on others; `rings`: the nodes' ticket key rings;
  `remove-member`: a member removed through the API, timed;
  `new-dhcp-machine`: a Controller machine with one interface by DHCP;
  `rec-cluster`: the recycle cluster - created, its VRRP version, a
  recycle, its view and journal, deleted; `runder-load-vip`:
  `runder-load` on another VIP (`VIP=`, `URLS=`) (v2026.10.24-2);
- `factory-ready`: a node's page asks for the pre-release's bundle until
  the image factory has it;
- `new-machine`: a machine created by the Controller, its journal;
- `rollback-twice`: rollbacks timed from the call to the API back (gone
  first);
- `logfwd-setup`: the Controller's log forwarding and the lab's profile;
  `bench.sh` (scenario 16): log forwarding's cost, one configuration a
  run;
- `measure`, `rmeasure`, `probe`, `probe-summary`: the probes;
- `health`, `machine-health`: the nodes' health - a node with its own
  credentials, a Controller machine through its node page;
  `machine-reboot`: a Controller machine's reboots through its node page;
  `kernel-count`: each node's kernel messages in Elasticsearch, by host;
- for auto-scaling, the policy, journal and load helpers and the HAProxy
  configurations.
- `plc.sh`: helpers for a cluster made on the hypervisor (its view,
  journal, `scale`); `s-scale`: the members set to 3 and 2 under load on
  each member; `s-auto`: auto-scaling observe, on and quiet under the
  runners' load; `s-vrrp`: a VRRP version and the refusals;
  `u-check40` (+ `.mjs`): the cluster's page and the New machines form
  in headless Chromium (v2026.10.24-5).
- `hb-up`, `hb-down`, `hb/receiver.py`: the balancer in front on the
  Controller's machine and its hook receiver; `hload`: a command under
  `wrk` and a probe through it; `cl`: a cluster's drain, scale, check,
  view, journal and the receiver's log; `hbstat`: the balancer's servers;
  `cv2`: a version with one comment more, applied; `m-sample`,
  `m-members`: the Controller's metrics against the view and the
  members' pages; `node-ca`: the CA a node's API certificate is issued
  by; `tf/`: `janus_cluster` with its balancer block (v2026.10.25-2).
- `nm-master`: a network change on the VRRP master under probes,
  keepalived's lines counted; `v6-router`, `v6-nodes`, `v6-check`: the
  IPv6 anycast test's router and nodes (`apply`, `revert`) and its
  measure; `rolling` with `BGP=` a directory of `bird.conf` files, its
  drain withdrawing every `haproxy_anycast*` route (v2026.10.26-2).
- `v6-check` also probes the nodes' own IPv6 connections and reads
  their local address (v2026.10.26-3).
- `s1-steps`: `server-state` drain, ready, maint, ready on the node
  holding the VIP, each step stamped; `s2-steps`: a server drained, then
  `haproxy reload` on each node (both under `runder-load`);
  `claude-runs/`: the headless Claude Code runs' streams and their tool
  calls (v2026.10.27-2).
- `cpuab`: node 01's CPU time by mode (its exporter) around a `wrk` run
  of new connections and one of 256 keep-alive connections, per request;
  `consul54`, a Consul server in a container next to the Controller
  (v2026.10.28-2).
- `cluster-lab upgrade VERSION`: the cluster updated in place, each
  member's stage printed as it changes; `drain-reboot MEMBER
  firmware|kexec`: a member drained, rebooted and watched (VRRP, BGP,
  the router's routes) until undrained; `boot-console NAME SECONDS OUT`:
  a Controller machine reset with its console recorded; `new-machine`
  with `NOMGMT=1` (front and backend only) or `MGMT_DHCP=1`; `snap DIR`:
  both nodes' configurations, to compare with the campaign before;
  `abrun N`: `cpuab` on node 01, alternating versions by rollbacks
  (v2026.10.29).
- `k1`: hypervisors' labels, a node's own, what `/api/nodes` says and
  what a scoped token reaches; `consul56`: the throwaway Consul server
  (`up`, `bootstrap`, `down`); `consul-settings`: the Controller's
  Consul settings tested, saved, turned off; `kc`: the scenario's
  cluster (its versions: the map, then the configuration); `mpatch`: a
  machine changed through the API, its phase and its cluster's members
  followed; `k2`: Consul's view - members, nodes, a node's services and
  checks, the URLs, the tokens, the Controller's table, and `watch` (a
  service's presence and health every 0.2 s); `cost`: a node's
  processes' CPU and memory over two minutes; `k3`: the Prometheus and
  the blackbox exporter; `u-check56` (+ `.mjs`): pages in headless
  Chromium, light and dark (v2026.10.29-2).
- `hstop NODE SECONDS`: HAProxy stopped and started through janusctl,
  each of the node's `janus:*` services watched in Consul;
  `bbtargets`: the Prometheus's URL targets, the node each one was
  taken from and its health (v2026.10.29-3).
- `kc-upgrade VERSION EXTENSIONS`: a cluster updated on another image,
  its members' stage and drain, their machines' phase and the journal
  printed as they change; `agentcheck NODE [ID]`: the node's agent's own
  checks and their output, through its page; `tf/`: a machine made and
  updated by OpenTofu (v2026.10.29-4).
- `restart-check NAME OUT`: `janusctl system restart` on a Controller
  machine with its console streamed through the Controller - when the
  old janusd goes and a new one answers, init's lines, the services
  (v2026.10.29-5).
- `gate-apply NAME NODE`: HAProxy stopped, the node's own `bird.conf`
  applied while held, HAProxy started; the router's routes polled and
  the node's BGP export counters read at each step. `image-change NODE
  add|remove EXTENSION`: a machine's image changed through its node
  page's calls, each step timed. `l1-pause [NODE]`: a log target paused
  on the lab's profile and resumed, the line made meanwhile looked up in
  Elasticsearch. `acheck.mjs`: the audit page in headless Chromium
  (v2026.10.30).
- `undrain-race MEMBER firmware|kexec`: a member drained, rebooted and
  undrained the moment its API answers, the first undrain's outcome;
  `revert-upgrade VERSION`: the cluster updated with its first member
  made to revert; `sb-vm create|destroy`: the Secure Boot machine;
  `u-check` (+ `.mjs`): `u-check56` counting the Secure Boot badges
  (v2026.10.31).
- `rwatch SECONDS OUT`: the lab router's BGP sessions, anycast next
  hops, BFD sessions and the VIP's MAC every 0.23 s; `rb-reboot NAME
  NODE firmware|kexec`: a node rebooted under `runder-load` with
  `rwatch`, its serial console's reboot line; `rb-summary NAME`: the
  router's changes relative to the call; `ctx.sh`: the lab-only janusctl
  contexts; `renew OUT [shots]` (+ `renew.mjs`): the Fleet card's renewal
  in headless Chromium; `u-check` can click a button in a card first
  (v2026.10.31-2).
- `bare-vm NAME HOST IMAGE create|destroy`: a node with nothing
  provided (no NoCloud, one DHCP NIC); `longconn.py URL SECONDS [CONNS]
  [LIFE]`: long keep-alive connections, each one cut printed;
  `hupgrade NAME BODY [SECONDS]`: the cluster updated with an upgrade
  body under `longconn.py`, the probes and `rwatch`, its stages and
  journal; `ctl-login HOST JAR`: a sign-in to a second Controller with
  the lab's account (v2026.11.02).
- `switchover NAME FROM TO JAR`: Switch over from FROM's card, both
  `/api/ha/active` every 0.1 s, then the new standby's `ha status` and
  `/api/ha` every 5 s for 70 s; `partition NAME`: the two Controllers cut
  apart on the standby's host, `promote` then `promote -force` timed,
  the old active watched until it steps down; `witness-setup`: the
  Consul witness on its VM and the Controller's Consul settings (tokens
  kept out of the scenario's directory); `snapcfg DIR`: both nodes'
  configurations; `u-check` takes `PALETTES=janus,<one>`
  (v2026.11.02-2).
- `aup NAME NODE url|relay|upload REF [SHA256]` (`ALLOW=1`: another
  schematic): a node updated by URL, the Controller's relay or an
  upload, every progress line stamped, janusd's memory and the node's
  sampled meanwhile; `m-recycle68`, `rec-cluster68`: the recycle with
  `RV=` a version; `builder.mjs`: the public builder with the
  pre-release chosen (v2026.11.03).
- `fleetwatch OUT SECONDS`: `GET /api/fleet` every 0.5 s, each change
  of a new node's trust state; `manual-vm NAME HOST IMAGE`: a node made
  by hand, announcing itself without a token; `approve-watch NAME OUT
  [DELAY]`: approves it once it is listed; `usb-test NAME`: the USB
  tablet and the live keyboard; `ndmesg NAME`: a node's kernel log
  through its page; `rbench-short NAME`: keep-alive 64 and a new
  connection per request, three rounds (v2026.11.04).
- `csp-probe.mjs`: the scripts injected into the Controller's page and
  a node's page, what ran and the browser's violations; `mitab NAME
  NODE FRONTIP`: the CPU mitigations' runs on one node (`ROUNDS=`), the
  vulnerabilities first; `haproxy-ab.cfg`: that node's HAProxy (HTTP,
  TLS, the backends); `bstage` with `MADDR=`: a machine whose exporter
  listens on its default-route network only (v2026.11.04-2).
- `sec008 NAME NODE [apply]`: the loopback frontend answering with a
  STATE file, validated (and applied) for each path, the configuration's
  SHA-256 and the AVC denials after; `le-policy RULES DIRECTORIES`: the
  Controller's ACME name policy and directories set; `cv-sec
  add|remove`: the cluster version with the string-keyed table and the
  `userlist`; `r17 NAME` (`TRIAL=`, `FORCE_ONLY=`): a member cut from the
  Controller by a firewall trial, removed, then its pull from the other;
  `new-dhcp-machine71`: a DHCP machine with no DNS given; `abrun` with
  `RUN=`: the A/B's second series (v2026.11.05).
- `wrongcode.py CODE N`, `p-pair NODE OUT [WRONG] [EXTRA]`: a bare node's
  pairing window flooded with well-formed wrong codes from the box, then
  paired from the Controller; `rescue-fw NODE HOSTBYTE OUT`: a
  `-skip-firewall` rescue volume's firewall skip ending with the window;
  `acct CMD NAME`, `t020 OUT`, `t020b OUT`: a throwaway Controller account's
  lifecycle; `t023 NODE LOGSNODE OUT`: the reader leaks; `t026 OUT`: a
  write-only secret following a changed URL/trust (log target, Consul, SSO);
  `t028 SRC DST OUT`: a tampered state import; `t019 NODE OUT`,
  `icmpflood.py`: varied ICMP under a probe; `sso-sec OUT`: the SSO table
  and the SSO client secret (v2026.11.05-2).
- `r32 NAME OUT [host]`: a Controller machine cold-booted with a rescue
  volume, its console streamed from the Controller by an operator and an
  admin at once, every code-shaped string counted then masked
  (`sse-text.py`); `host`: the next boot read on the hypervisor's serial
  console, `access rescue` with that code, one call. `t031 OLD NEWA NEWB
  OUT`: the identity export and pull with and without `-kit`, and a pull
  without `-identity`, the export files removed after. `mdel NAME...`:
  Controller machines destroyed. `rlab73.sh`: the clients restricted to
  the fourth machine and one runner (v2026.11.07).
- `t033 NODE OUT [JANUSCTL]`: certificates a node issues through its API
  - the identity export, the `rescue:`/`kit:` names, a `janus-controller`
  client with `-as-user` in `system clients`, `access trust-reset`;
  `t033r NAME OUT`: the same node's identity with `-kit`, then a rescue
  certificate's export and reset; `t28probe NODE OUT`: the node page's
  connectivity test by the admin, a network-only and an HAProxy operator;
  `t28csp OUT`: CSP reports from two addresses, the log lines counted;
  `pwatch NAME OUT`: a bare node's pairing codes as they appear (time and
  hash only); `p2-renew NAME OUT`: the first and newest codes tried with
  `fleet adopt` in a throwaway fleet (v2026.11.08).
- `serlog NAME DOMAIN [OFFSET]`, `serlog-size DOMAIN`: a libvirt
  domain's serial console since OFFSET (every boot) or its last boot,
  summarized - warnings, unknown parameters, AVC, init's kernel
  parameters and their keys, the `hardware:` line; `consul75 STEP`: the
  throwaway Consul server (from 56); `cview [NAME]`: Consul's services,
  the nodes' tokens and the `janus-*` policies; `cwatch OUT`: the
  catalog every second, a line per change; `k-write NODE SERVICE
  register|deregister`: a catalog write with a node's own token;
  `promgaps NAME FROM TO`: each Prometheus series' samples, gaps and
  zeros; `awatch NAME SECONDS`: an auto-scaled machine's size, status and
  CPUs; `manual-vm2` (`NICMODEL=`, `DISKOPT=`, `CTRLOPT=`): a node made
  by hand with other disk buses and NIC models (v2026.11.08-2).
- `kwatch OUT NAME...`: each node's release, the Controller's Consul
  view of it (state, scope, `legacy`) and its token's policies, every
  second, a line per change; `knodes`: the Controller's Consul nodes and
  its last pass; `krun`: **Run now**, waiting for the pass; `klog
  [SINCE]`: the Controller's Consul log lines ("Consul layer …
  applied" counted); `kmanaged NAME`: a node's layer `scope` and its
  answer's `scope` through its page; `nlabel NAME JSON`: a node's own
  labels; `pupgrade NAME VERSION`: a pre-release installed the way the
  node's page does it (factory, `upgrade-url`); `gapwhere NAME FROM
  TO`: where each Prometheus series' gaps fall (v2026.11.08-3).
- `nvme-vm NAME`: a node made by hand booting from an NVMe disk (QEMU's
  own command line, the domain's AppArmor profile, a boot index);
  `hwup NAME VERSION`: `pupgrade` with the node's slots, versions and
  boot time read before and after; `allowup NAME [SECONDS]`: the update
  forced with `-allow-unsupported-hardware`, the serial console followed
  from the call (v2026.11.09).
- `flaky-serve.py PORT DIR`: a bundle served with a 504 for each file's
  first request under `/flaky/` (`/flaky/reset` forgets them), every
  request logged; `urlup NAME NODE URL`: `janusctl lifecycle upgrade`
  from URL, each line timestamped, with the server's log over the same
  window; `boots PREFIX NODE [DOMAIN]`: `bstage` firmware ×2 and kexec
  ×4, the serial console since before them (`serlog`), the last boot's
  kernel log, and the CPUfreq lines (v2026.11.09-2).
- `crestart NAME [nocache]` (`PREP=` a node's id: "Prepare the
  pre-release" sent right after the restart): the Controller restarted
  with its HTTPS captured and its update status polled; `sni.py PCAP
  T0`: the connections and TLS server names in a capture; `slowgh on
  MS|off`: GitHub made slower from the Controller's host (`netem`);
  `fprep VERSION NODE OUT`: "Prepare the pre-release" until ready, each
  answer timed; `upage NAME NODE MODE THEME [REF] [SHA]` (`upage.mjs`,
  `UNSIGNED=`, `KEXEC=`, `THROTTLE=` bytes/s): an update through the
  node page's Update in the browser, its progress stamped and
  screenshotted; `mk-novirtionet SRC DST`: the lab-built bundle without
  `virtio_net`; `tapi METHOD PATH`: the Controller's API with the
  campaign's token (v2026.11.09-3).
- `comp-cfg on|off`: node 01's configuration with or without the
  compression frontend; `comp-check NAME`: each `Accept-Encoding`, the
  encoding, `Vary`, the bytes and the decompressed body's SHA-256;
  `comp-load NAME`: `wrk` per encoding with node 01's CPU per request and
  bytes sent per response; `abrun80 N`: `cpuab` and `comp-load`,
  alternating versions on node 01 by rollbacks; `absum80.py`: their
  means; `crestart` with `UPOLL=` a node's id (its update check instead
  of the Controller's status); `secwatch NAME SECONDS`: the release
  cache's content over time; `upoll NODE SECONDS`: a node's update check
  asked every 5 s; `sitecheck.mjs`: the factory's public site in both
  themes; `serlog` with `SERFILE=`: a console log put together by hand
  when the host's log daemon rotated it (v2026.11.10).
- `rocheck NAME MODE` (`rocheck.mjs`; `JAR=` another account's
  cookies): the Read-only switch - `pages` (`PAGES` JSON, `THEMES`: the
  switch and the visible buttons per page, read-only then Editing),
  `open` (`NODE_NAME`), `prefs` (`AFTER`), `timeout` (`NODE`, `AFTER`,
  `TRIAL=sysctl` with `SYSCTL` and `VALUE`), `role`; `uphold`
  (`uphold.mjs`): `upage` with Playwright's clock moved past the delay
  right after the confirmation; `abrun81 N` / `absum81.py`: `cpuab`
  alternating versions on node 01 by rollbacks, and their means;
  `rbench-box`: `rbench-short` from the build box while the runner is
  busy (v2026.11.13).
- `ka-machine NAME ADDR VERSION`: a Controller machine with one static
  management interface (`EXTENSIONS=`, `HV=`, `MGMT_DHCP=1`);
  `ka-cluster STEP` (`CL=`, `A=`, `B=`): the address-takeover cluster -
  `create`, `v2`, `ver MANAGED NAME=FILE…`, `takeover MEMBER TEMP`,
  `readdress MEMBER CIDR`, `raw`; `kawatch PREFIX SECONDS`: the router's
  ARP entries, the VIP's probes and the members' VRRP states
  (`kavrrp`); `kasum.py PREFIX [T0]`: their summary; `arpswap PREFIX
  VERSION`: a node replaced at its address, the router's entry watched;
  `mdel NAME…`: machines destroyed; `cle STEP`: Let's Encrypt on a
  cluster (`set MODE [BASE] [KEYFILE]`, `get`, `test`, `renew`, `check`,
  `version N`); `clpage NAME` (`clpage.mjs`): the clusters' tabs in the
  browser; `coldstart NAME [MS]` / `coldstart-restore`: the Controller
  started without its release cache, GitHub slowed (v2026.11.17).
- `refuse LABEL CLUSTER PATH BODY`: a request that must be refused at
  once - the answer's code and time, the cluster's state, the machines
  and the hosts' libvirt domains before and 15 s after, the journal;
  `kalogs NODE…`: each node's keepalived transitions through its node
  page (v2026.11.17-2).
- `kareload NAME CFG [N]`: N reloads of node 01 (`reloadsn`) under
  `runder-load`'s `wrk` from the box and a second `wrk` through
  `relay.cfg`'s HAProxy, with the relay's counters; `stopreboot NAME
  [slow|at:N]` (`idleclient.py`): node 02's reboot with an idle
  keep-alive client and a slow request, janusd's stop line off the
  console; `abrun84 N` / `absum84.py`: `cpuab` alternating versions on
  node 01 by rollbacks, and their means; `waitbuild RUN`: waits for an
  image-build run to end (v2026.11.18).
- `rss-watch TAG INTERVAL NODE…`: janusd's memory on each node through
  its node page; `status-watch TAG INTERVAL NODE…`: janusd's
  `/proc/<pid>/status` on the nodes with credentials; `rss-slope FILE…
  [-from EPOCH]`: their slopes; `r1-restart NAME NODE janusctl|page
  URLS` (now with the router watched and janusd's and HAProxy's memory
  before and after); `f2watch NAME`: HAProxy stopped on node 01 with
  the router watched; `abrun85 N` / `absum85.py` (v2026.11.19-2).
- `cachecfg/`: the configurations of the cache rules test (in an
  anonymous `defaults`, in a named one, moved into the backend);
  `upage` (`FOLLOW=` ms past "Back on", the page's text logged as it
  changes); `fbuild 'CUSTOMIZATION' VERSION`: the image factory asked
  directly for a schematic's build, each state timed; `new-machine`
  with `HAPROXY=` a branch; `h2run NAME [ROUNDS]`: `h2load` over TLS
  and HTTP/2 through the VIP; `abrun86 N` / `absum86.py`: `cpuab` and an
  `h2run` round alternating versions on node 01; `ccert NAME`: a
  certificate given to the cluster and replaced, each member's HAProxy
  process and store before and after (v2026.11.19-3).
- `freload NAME CFG [N] [INTERVAL]`: N reloads of node 01 (`reloadsf`,
  on a cadence) under new connections from the box and a runner
  (`WRK_BOX=`, `R3=1`) and the probes, then node 01's `haproxy.started`
  events counted by `handover`; `RCMD=` another command instead, like
  `reloadplan NODE INTERVAL STEP…` (a configuration file, `reload`,
  `restart`, `wait`, `pid`); `MODE=reload`: `haproxy reload` instead of
  an apply; `mreload NAME NODE ADDRESS CFG [N]`: the same on a
  Controller machine, its AVC denials after; `tsample SECONDS OUT` /
  `tdrops`: both members' stick table sampled, and its falls; `jxt
  SECONDS NODE ARGS…`: a bounded, timed `janusctl` call (v2026.11.20).
- `bstage` with each boot's `efi:` line; `pvalidate NODE CFG`: a
  configuration checked through the node page (`ValidateConfig`);
  `p2cfg/`: one configuration per setting the upgrade note names;
  `p2b-run NAME`: the longterm machine updated through its page with
  its version, slot and test frontend polled every 0.5 s, then its
  events and the boot before's logs; `p4check HOST:PORT`: the
  certificate and ALPN a `crt-list` bind serves for each server name;
  `compose-up NAME`: `docker compose up -d` on the lab's Controller
  under probes, the updater's Compose version after; `keys.lua`: the
  string keys `wrk` sends (`runder-load` takes `WRK_ARGS=`);
  `ctables NAME`: both members' two stick tables compared; `h2run`
  over `h2c` on the VIP; `ucheck-api OUT NODE…`: each node page's
  update check; `abrun89 N`: `cpuab` and an `h2run` round alternating
  versions on node 01 (v2026.11.27).
- `cseries NAME [N] [INTERVAL]`: a cluster member's close reloads
  (`DELAY=` the first reload's seconds after the fresh start,
  `SKIPSTART=1` without it) with `ksample SECONDS OUT [TABLES]` reading
  both members' tables in parallel and `kanalyze SAMPLE` telling dips
  from resets; `cstep NAME SECS 'CMD'`: a cluster step under load with
  the tables of three nodes, the router and a member's VRRP state
  sampled; `cluster-lab add|remove|recycle`; `new-machine` with
  `NOBACKEND=1`; `keys.lua` now keeps `-H`'s headers (`wrk.format`
  replaced them: `Connection: close` was lost); `pupd NAME NODE
  FACTORYFILE`: a node updated through its page (`KEXEC=1`), `upage`
  following the new toasts (`NOERRBREAK=1`); `unotice NAME NODE-ID`:
  the "didn't hold" notice in both themes (`HIDE=1`: hidden, then the
  page reloaded); `abrun90 N` (v2026.11.28).
- `cseries` with `AA=1`: a keep-alive `wrk` with the string keys
  straight on node 02 too (active/active), and `N=0` for the run
  without reloads; `cseries2 NAME A AADDR B BADDR [N] [INTERVAL]`: the
  same reloads on a cluster of two temporary machines (no VIP: the
  load straight on each, keep-alive on B); `cluster-lab create` with
  `CLUSTER= MA= MB= AA= AB=` for such a cluster (v2026.11.29).
- `rtime NAME NODE firmware|kexec [N]`: N reboots through the
  campaign's `janusctl` context, each timed to janusd answering, with
  that boot's `netmgr`/DHCP/`boot: api listening` lines; `new-machine`
  with `MGMT_DHCP=1` for the DHCP machines; `cold NAME`: the cluster's
  cold start; `rbench-short` with `TARGET=URL` (a node straight) and
  runner 01 as its client - the laptop runner is retired (v2026.12.01-3).
- `new-dhcp-machine95 NAME VERSION`: a machine on the default image
  (no extension) by DHCP; `mget NAME [N]`: a machine's record
  (`spec.version`, error, history); `manual-vm95`: a hand-made VM with
  each NIC's model (`MGMTMODEL=`, `FRONTMODEL=`, `BACKMODEL=`);
  `netpage` with the Link column and the line under + Dummy
  (`HINTCLICK=1` follows its link); `rtime` with each boot's `efi:`
  line, oops and AVC (v2026.12.07).
- `hostimg DIR TAG`: the Controller's host - images with digests, the
  containers' images, `docker system df`, Docker's disk, the updater's
  `backup/info.json`; `imgcmp A B`: the repository's images before and
  after (gone, new, kept) and whether every other image is unchanged;
  `cpage NAME VERSION` (`ONLY_READ=1`: the card only): the Controller's
  update from its page, the pre-release unfolded; `cjob`: the updater's
  job polled; `cupd NAME VERSION`: all of them with the Controller
  probed; `tbench NAME`: the TLS series; `brestore`: a downloaded
  backup restored on a throwaway Controller with no way out; `health96`,
  `xsnap` (v2026.12.08).
- `tools/stub.py LISTEN PORT LOG`: the fake model; `brun SCRIPT.mjs`:
  a script in the browser image; `ai-setup.mjs`, `ai-panel.mjs`,
  `aioff.mjs`: the *AI* tab, the panel's behaviours, the page with the
  assistant off; `aiq TEXT`: a question through the Controller's
  conversations; `aiset`: the assistant's settings read, changed and
  written back whole (a write replaces every connector); `mcptok`,
  `mcpcall ACCOUNT TOOL ARGS`: an MCP token, one tool called through
  `janusctl mcp` without a model; `mcpq NAME ACCOUNT QUESTION
  [SESSION]`: a question to `claude -p` with the Controller's tools
  only; `props`, `autodecide ACCOUNT REGEX SECS`: an account's
  proposals listed and decided - the expected one only, decided in
  advance for the next question -; `pcapsni.py`: a pcap's server names,
  ALPN and handshake times read by hand; `tlstraffic`, `srvwatch`: the
  HTTPS clients and a backend's servers watched during a question;
  `tools/measure99.py`: the local model's questions (v2026.12.10-4).
- `pbtn NAME NODE` (`VMODE=acpi`, `NODE=`): a node's power button
  pressed on its host under probes, with the router, the domain's state,
  the console and `ctlwatch NODE SECS OUT` (the node page through the
  Controller every second); `mconsole MACHINE SECS OUT`: a machine's
  console through the Controller, each chunk stamped; `mpower`: the
  Machines page's stop and start; `sbedit NAME`: Secure Boot changed
  from the *Edit* dialog with `sbwatch` (the machine's journal, probes);
  `logab`, `fcerr`, `tlsab`: the access-log, `fc_err` and TLS A/B series
  on the Let's Encrypt machine; `gocheck`: `go version -m` on the
  release's binaries (v2026.12.11-2).
- `clupd NAME CLUSTER` (`VERSION=`, `MIT=on|off`, `UNTICK=EXTENSION`,
  `GO=1`): a cluster's *Update › Another image* in the browser, the
  request blocked unless `GO=1`; `clwatch CLUSTER SECS`: the members'
  stage, release and slot as the Controller sees them; `p3a3run`: both
  under probes with the router read; `swatch` counts the events each
  tab shows and logs its visibility (v2026.12.14-3).
- `blackhole.py PORT`: a listener that never answers; `slowschem.py
  PORT UPSTREAM`: a relay to the factory that holds `POST
  /api/v1/schematics` (unless a flag file exists); `factpage NAME NODE
  EXTENSIONS` (`FOLLOW=SECS`): a node's *Change the image…* in the
  browser, timed; `logcad`, `logcad2`: one update check or one image
  change through the Controller, then its fallback log lines;
  `tlscheck`, `tls13resume.py`: a node's HTTPS front - versions,
  groups, TLS 1.2 and 1.3 resumption, ALPN, the API's mTLS; `abvip`,
  `abwarm`, `abboot`: node 01 rolled back and forth between the two
  releases, the VIP measured after each boot - at once, after a
  settling time with the node's CPU per request, or in 10 s slices with
  HAProxy's server timings (v2026.12.18).
- `sbtool.sh`, `stamp.py`: a Controller machine's Secure Boot change
  with its console followed (`?follow=1`) or not, every line timed;
  `drboot NAME [firmware|kexec]`: node 02 then node 01 rebooted under
  probes from an idle runner, the router read; `tbab`: node 12 rolled
  back and forth for TLS, with its CPU per request and per handshake;
  `abwarm` takes `CLIENT=` (v2026.12.24-2).
- `bad NODE taken|range|small REPS WAIT`: configurations HAProxy refuses
  because of a port already held (the API's, or a range around an
  outgoing connection's source port), then a reload; `state NODE TAG`:
  the listeners, admin socket and HAProxy processes against a reference;
  `m109 NAME CMD`, `ana.py`: probes every 50 ms on any addresses, the
  router read, each outage dated from the command's marks;
  `stick NODE ADDR reload|taken`: the stick tables' counts before and
  after; `grab NODE ADDR HOLD`: the start that fails too (a new HAProxy
  killed for lack of memory, its port taken by the exporter);
  `cl version|apply`: a cluster's versions, one refused;
  `cfgpage NAME NODE THEME TEXT`: *Validate* and *Apply* in the browser;
  `manyrl2 NODE ADDR N ROUNDS`: a reload timed with N connections open;
  `rb4`: nodes 02 and 01 rebooted by firmware then kexec, under probes
  (v2026.12.30).
- `mkcfg.py`: the frontends with the extensions' lines, one port each;
  `rest`, `bperf NAME ROUNDS PORT:SERIES[:PATH]`: CPU per request of the
  node, HAProxy and the WAF's engine; `floodrun`, `flood.py`: the
  client that insists; `share`: a block's way across the fleet; `over`:
  the engine overloaded; `clu.py`: a cluster's versions, credential,
  members; `secpage`: pages in the browser, both themes
  (v2026.12.31).
- `over NAME pass|deny CONNS [reload]`, `exact N CONNS`: the overloaded
  engine, the clients' answers against the node's counts; `d3`: what
  counts as refused; `share NAME`, `card`: blocks made at any moment of
  the Controller's round, what the sharing card says (v2026.12.31-2).
