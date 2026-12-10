# A test lab

How to build a lab like the one every pre-release goes through - two
Janus nodes with a VRRP address and a BGP anycast address in front of two
backends, a Controller, a router and load clients - and the scripts in
`lab/` that measure what the [pre-release reports](../pre-release-tests/README.md)
give: failovers, reloads, reboots, rollbacks, throughput, the
Controller's own update.

The [lab scenarios](../pre-release-tests/lab-scenarios.md) say what a
campaign runs and why; this page is how to run it on your own network.
The scripts read every address from one inventory file and keep no
secret: the API token they use is a file of yours, made for the
campaign.

## The lab

| Role | What it needs |
|---|---|
| Hypervisors | two libvirt hosts (one works, but then a node loss also stops the other node's host for nothing), with OVMF; one libvirt network per lab network, bridged to its VLAN |
| Router | VLANs and their gateways, BGP with BFD to the nodes, ECMP for the anycast address: `lab/setup/router.rsc` is RouterOS 7's side, any router doing BGP multipath does |
| Two Janus nodes | 2 vCPU, 1 GiB, an image with the keepalived and bird extensions (nftables too for the cluster scenarios), from the [image factory](../image-factory.md) or your own build |
| Two backends | Debian with nginx, 1 vCPU (`lab/setup/backend.yaml`) |
| The Controller | Debian with Docker Compose (`lab/setup/controller.yaml`, then [the Controller's setup](../../dashboard/README.md)) |
| Clients | machines **outside** the hypervisors, reaching the front network through the router as users would: `bash`, `curl`, and `wrk` on the one generating load. A client on the nodes' own host takes its CPU from them |

The networks, as `lab/setup/` and `lab/lab.env.example` lay them out
(documentation ranges: put your own):

| Network | Range | Who |
|---|---|---|
| Management | 192.0.2.0/24 | router .1, Controller .10, nodes .21 and .22 |
| Front | 203.0.113.0/24 | router .1, nodes .21 and .22, the VRRP address .100 |
| Backend | 198.51.100.0/25 | nodes .21 and .22, backends .31 and .32 |
| Anycast | 198.51.100.200/32 | announced by both nodes over BGP |
| Clients | any | routed to the front network |

The hosts' CPUs are the limit of such a lab: its throughput figures
compare releases with each other, they don't size a production machine.

## Building it

Copy `lab/lab.env.example` to `lab/lab.env` (git ignores it) and fill
it in as you go; every script reads it (`LAB_ENV` points elsewhere).
The lab's janusctl context lives in its own `JANUSCONFIG`, apart from
yours.
The scripts reach the hypervisors and clients over SSH with your agent
and run `sudo -n virsh` there.

1. **The router**: the VLANs and their gateways, then the BGP side of
   `lab/setup/router.rsc`.
2. **The Controller**, on the management network:

   ```sh
   lab/bin/new-debian kvm02.example.net lab-ctl 2 2048 20 lab/setup/controller.yaml \
     lab-mgmt=192.0.2.10/24@192.0.2.1
   ```

   then `examples/compose/compose.yaml` in `/opt/janus-controller`,
   `docker compose up -d`, its first account and its fleet. Make an API
   token with the role admin (Settings › API tokens) into the file
   `LAB_TOKEN_FILE` names, mode 0600; revoke it once the campaign is
   over.
3. **The backends**, on the backend network:

   ```sh
   lab/bin/new-debian kvm01.example.net back-01 1 1024 10 lab/setup/backend.yaml \
     lab-backend=198.51.100.31/25@198.51.100.1
   ```

4. **The nodes**: the image's `janus-kvm.qcow2` on each host, then one
   node per host. Each registers with the Controller at its first boot:
   approve it on the Nodes page.

   ```sh
   lab/bin/new-node kvm01.example.net node-01 /var/lib/libvirt/images/base/janus-kvm.qcow2 \
     lab-mgmt=192.0.2.21/24 lab-front=203.0.113.21/24@203.0.113.1 lab-backend=198.51.100.21/25
   ```

5. **Their configuration**, through the Controller:

   ```sh
   lab/bin/login
   source lab/lib.sh
   jx node-01 haproxy apply-config lab/setup/haproxy.cfg
   jx node-01 network vrrp apply lab/setup/keepalived-node-01.conf
   jx node-01 network bgp apply lab/setup/bird-node-01.conf
   ```

   and the anycast address on each node: `jx node-01 network get`, add a
   [dummy interface](../network-configuration.md#interfaces) holding
   `198.51.100.200/32`, `jx node-01 network apply` the file - see
   [BGP](../bgp.md). The same for node-02 with its own files.
6. **Check it**: `lab/bin/health` (enforcing, no denial, the CIS
   audit), `curl -si http://203.0.113.100/` (`X-Served-By: node-01`),
   the router's two BGP routes for the anycast address.

## The scripts

All in `lab/bin`, each with its usage at its top (run it without
arguments). Every file they write starts with the NAME given: one
directory per campaign keeps them together.

| Script | What it does | [Scenario](../pre-release-tests/lab-scenarios.md) |
|---|---|---|
| `login` | signs janusctl in to the lab Controller with the token, in a context of its own | - |
| `health [NODE...]` | version and slots, SELinux enforcing, AVC denials, oopses, OOM kills, the CIS audit, log forwarding, LOGS boots; fails on any fault | [The nodes' health](../pre-release-tests/lab-scenarios.md#the-nodes-health) |
| `snapshot DIR`, `compare A B NODE` | each node's configurations and state as its API gives them, before and after a change; the comparison fails on a difference | [Rollback](../pre-release-tests/lab-scenarios.md#rollback) |
| `measure LOG SECONDS URLS 'COMMAND'` | probes a request every 50 ms from the prober while a command runs; every outage, to 50 ms, and who served | [How it is measured](../pre-release-tests/lab-scenarios.md#how-it-is-measured) |
| `bench NAME [URL]` | wrk keep-alive and a new connection per request, 30 s × 3 | [HAProxy's throughput](../pre-release-tests/lab-scenarios.md#haproxys-throughput) |
| `failover NAME node-loss\|haproxy-stop` | the master's machine destroyed, or its HAProxy stopped, under probes of the VIP and the anycast address | [Failovers](../pre-release-tests/lab-scenarios.md#failovers) |
| `reloads NAME CFG [N] [INTERVAL]` | N seamless reloads under a load of new connections: every error counted, each reload's hand-over, one HAProxy left; CFG applied back after | [A server drained, HAProxy reloaded](../pre-release-tests/lab-scenarios.md#a-server-drained-haproxy-reloaded) |
| `reboot-time NAME NODE firmware\|kexec` | reboots timed from the call: when the API goes, when it is back; janusd's boot line, each boot's oopses and denials | [Reboots](../pre-release-tests/lab-scenarios.md#reboots) |
| `rollback NAME NODE BEFORE` | rollbacks there and back, timed, the node's configuration compared with a snapshot; fails on a difference | [Rollback](../pre-release-tests/lab-scenarios.md#rollback) |
| `controller-update NAME VERSION` | the Controller's own update, each absence measured to 0.1 s | [The Controller's update](../pre-release-tests/lab-scenarios.md#the-controllers-update) |
| `compose-up NAME` | `docker compose up -d` on the Controller's host, measured the same way | [The Controller's update](../pre-release-tests/lab-scenarios.md#the-controllers-update) |
| `new-node`, `new-debian` | the lab's machines on a libvirt host | - |

`lab/lib.sh` holds what they share - `jx NODE ARGS` runs janusctl on a
node through the lab's context, `rx CLIENT 'COMMAND'` a command on a
client - for the scenarios that have no script of their own.

## A campaign

The pre-release is compared with the newest release, both measured the
same day from the same clients: the clients' paths and the hosts move
more than Janus does between two weeks.

1. `lab/bin/health` and `lab/bin/snapshot before`, on the release.
2. The path's noise: `lab/bin/measure noise 120 "$LAB_VIP_URL" true` -
   a request lost now and then with nothing happening is the path's,
   and the report says how many.
3. The release's figures: `bench`, `failover` (both kinds), `reloads`,
   `reboot-time`.
4. The nodes updated to the pre-release, one at a time (the
   Controller's Update page, or `janusctl lifecycle upgrade`), and the
   Controller (`controller-update`).
5. The same figures again, then `rollback` against `before` and
   `health`.
6. The scenarios of what the pre-release brings, from its notes.
7. The report: `docs/pre-release-tests/<version>.md`, in English, with
   roles - node 01, the VIP, the router - and no address or host name of
   the lab.

## With Claude Code

The maintainer's campaigns are run by Claude Code, Anthropic's coding
agent, in a session on a build machine: it reads a written brief, runs
these scripts, compares the figures with the release's and writes the
report, then a person reads it and decides whether to promote. Nothing
in the kit depends on it - the same scripts run by hand. To do the same:

- give the session the [janusctl skill](../guide/claude-code.md) and
  this repository, with `lab/lab.env` filled in;
- a brief per campaign: the pre-release and the release to compare,
  the scenarios to run, where the raw output goes, the report's path,
  and what the session must not touch - production, the router beyond
  the lab, promotions;
- the clients, hypervisors and router reachable from that machine with
  your SSH agent, never a key copied there.
