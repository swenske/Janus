# Network configuration

A Janus node's hostname, interfaces (physical, 802.1Q VLANs and dummies), DNS
resolvers and NTP servers are one JSON document, managed through the API
(`NetworkService.NetworkConfig*`), `janusctl network`, and the
Controller's **System › Network** page. The same document can be given
when the node is created, so it boots straight into it.

With no configuration at all, a node takes DHCP: every Ethernet
interface asks, the first to get a lease keeps it, and NTP comes from
DHCP, else `pool.ntp.org`.

## The document

```json
{
  "hostname": "lb1",
  "interfaces": [
    {"name": "wan", "mac": "52:54:00:12:34:01", "mode": "ADDRESSING_MODE_DHCP"},
    {"name": "eth1", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.10/24", "2001:db8::10/64"],
     "gateway": "192.0.2.1", "gateway6": "2001:db8::1", "mtu": 9000},
    {"name": "eth2", "mode": "ADDRESSING_MODE_NONE"},
    {"name": "eth2.100", "vlan": {"parent": "eth2", "id": 100}, "mode": "ADDRESSING_MODE_STATIC",
     "addresses": ["10.100.0.5/24"]},
    {"name": "vip0", "dummy": true, "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.100/32"]}
  ],
  "dns": {"servers": ["192.0.2.53"], "search": ["example.net"]},
  "ntp": {"servers": ["ntp1.example.net", "ntp2.example.net:123"]}
}
```

Every field is optional. `janusctl network get` prints the one in effect,
in this exact format.

| Field | Meaning | When absent |
|---|---|---|
| `hostname` | RFC 1123 name, at most 64 characters | The DHCP hostname, else `janus-` and the last three bytes of the first Ethernet MAC |
| `interfaces` | What to configure, exactly | DHCP: the first interface to get a lease keeps it, the others go down |
| `dns.servers` | Up to 3 resolver IPs, written to `/etc/resolv.conf` | The resolvers from the DHCP lease |
| `dns.search` | Up to 6 search domains | The DHCP domain, if any |
| `ntp.servers` | Up to 2 servers, `host` or `host:port` | The NTP servers from the DHCP lease, else `pool.ntp.org` |

### Interfaces

- **`name`** - the kernel name (`eth0`), or the name a VLAN gets
  (`eth0.100`, any name up to 15 characters).
- **`mac`** - physical interfaces only: match the interface by MAC address
  and rename it to `name`. Names depend on probe order; MACs don't.
- **`vlan`** - `{"parent": "eth2", "id": 100}` creates an 802.1Q VLAN
  interface on `parent` (IDs 1-4094). A parent that isn't itself listed is
  brought up without an address.
- **`dummy`** - `true` creates a dummy interface: a place for addresses
  no link holds, typically the anycast address [BGP](bgp.md) announces,
  while the physical interface stays in DHCP mode. Static or `NONE`
  mode only, no `gateway`, no `mac`; as many as needed. Single addresses
  only (`/32`, `/128`): a wider prefix would give the dummy a route to
  that whole network, where nothing answers. amd64 nodes only for now:
  the Raspberry Pi's kernel has no dummy driver yet. Since v2026.12.02-2:
  a node running an older release is refused one (`this node runs Janus
  v2026.12.02, which doesn't know the network configuration:
  interfaces.dummy - update it first`), and a node using one doesn't go
  back to such a release ([going back](guide/updates.md#a-setting-the-release-doesnt-know)).
- **`mode`**:
  - `ADDRESSING_MODE_DHCP` (the default) - an address from a DHCP
    server, renewed for as long as the node runs ([DHCP](#dhcp-is-the-kernels-for-now)).
  - `ADDRESSING_MODE_STATIC` - `addresses` (CIDR, IPv4 and/or IPv6, at
    least one), optional `gateway` (IPv4, on one of the interface's
    subnets) and `gateway6` (link-local, or on one of its subnets).
  - `ADDRESSING_MODE_NONE` - up, no address: a VLAN trunk.
  - `ADDRESSING_MODE_DISABLED` - down.
- **`mtu`** - 0 or absent leaves it unchanged.
- **`route_metric`** - metric of this interface's default routes. Absent:
  1024 plus the interface's position, so the first listed interface with a
  gateway is preferred.

Once `interfaces` lists anything, it is the whole picture: physical
interfaces not listed are brought down (unless they carry a listed VLAN),
and VLANs and dummies not listed are deleted. IPv6 link-local addresses are left to
the kernel; IPv6 is otherwise static: a node accepts no router
advertisement (the CIS benchmark's 3.3.2.7 - see
[kernel tuning](guide/kernel-tuning.md#the-cis-benchmark)), so it gets no
SLAAC address and no route from a router - give its `addresses` and its
`gateway6`.

Applying a configuration adds and removes only the addresses Janus
itself put on the interfaces, its DHCP leases' included: another
daemon's addresses stay - the
[VRRP](vrrp.md) virtual IPs keepalived holds, on the node holding them.
A single IPv6 address - a `/128`, an anycast address several nodes
announce with [BGP](bgp.md) - is added without duplicate address
detection: every node of the segment keeps it, none marks it as a
duplicate and leaves it unused. It is also deprecated from the start:
the node answers on it, but never picks it as the source of its own
connections - they leave from the interface's other addresses, as an
IPv4 `/32` never is either.

### <a id="dhcp-is-the-kernels-for-now"></a>DHCP

DHCP is janusd's own client, on the interface in DHCP mode:

- **any one physical interface** can use it - one at most, and not a
  VLAN. Its lease gives the interface its address and default route
  (when the server names a router), and the node its resolvers, search
  domain, NTP servers and hostname, unless the configuration sets them,
  and the interface's MTU, unless its `mtu` does;
- with **no interface configured**, every physical interface asks: the
  first to get a lease keeps it, the others go down;
- the lease is **renewed** from half its time on, until it expires.
  Refused or expired, its address goes, and the node asks again, by
  itself, until a server answers;
- a node configured **statically** asks nothing: on a network without
  any DHCP server, it is up within seconds. (Until the kernel's own DHCP
  left the signed kernel command line, such a boot first waited about
  165 s for a server.)

At boot, a node with an interface in DHCP mode waits up to 30 s for
its lease before going on - its first certificates, its log servers and
the console's banner see its address - and keeps asking afterwards.
The client identifies itself by the interface's MAC address alone, as
the kernel's DHCP did before it: a reservation keeps giving the node the
same address, across the update that brought this client too. Its
messages go through a packet socket on the interface, which the
[firewall](firewall.md) doesn't filter: no ruleset can cut a node off
its own lease.

`janusctl network status` shows the lease and when it ends. A node on
an older version shows its kernel's lease, taken once at boot and
never renewed.

## Applying a change: trial, confirm or revert

A configuration that cuts the node off must not strand it - there is no
console to fix it from. So applying is a **trial**:

1. The node switches to the new configuration at once.
2. It keeps it only if a `NetworkConfigConfirm` arrives within the confirm
   window (30 s by default, at most 300 s) - over a connection that
   reaches the node on an address the new configuration keeps. That
   connection *is* the proof the node is still reachable.
3. Otherwise it reverts to the previous configuration by itself. Only a
   confirmed configuration is written to disk, so a reboot during the
   trial also comes back on the previous one.

`janusctl network apply` and the Controller confirm for you: they reach
the node again - on the address in use if it's kept, else on the new
addresses it reports - and confirm there.

```sh
janusctl network get > net.json
$EDITOR net.json
janusctl network apply net.json            # applies, then confirms (or fails and the node reverts)
janusctl network apply -timeout 2m net.json
janusctl network apply -no-confirm net.json   # confirm yourself, from where you need to reach it:
janusctl -endpoint 192.0.2.10:9505 network confirm
janusctl network status                     # interfaces (and their links), lease, routes, DNS, clock
```

In the Controller, **System › Network** shows the same status and edits
the document as a form or as JSON; the diff is shown before applying.
When the node answers on a new address after the change, the Controller
records it and keeps managing the node there.

The status marks the addresses the configuration didn't put there
`(not configured)`: keepalived's virtual IPs, the kernel's SLAAC
addresses. Each route says who installed it (`proto static` for the
configuration's, `boot` for a DHCP lease's, `ra`, `bird`...). The form's
**Start from what's running** leaves those addresses out and takes each
interface's gateways from the default routes the configuration
installed - a VIP copied as a static address would have every node
answer for it. A node on an older version tells neither: the form then
takes every address and any default route, and the diff shows them
before you apply.

Each interface's **link** is shown as its driver reports it - what
`ethtool` shows: its speed and duplex, and how they were settled:
**negotiated** with the other end (auto-negotiation on), **forced** on
this end (auto-negotiation off: the other end must be set the same), or
**fixed** - a device that doesn't negotiate, a virtual NIC, whose speed
is what its hypervisor states. A virtio NIC is given none unless the
hypervisor sets one (QEMU's `speed=` and `duplex=` on the device;
Proxmox and libvirt don't): its link shows nothing then. A VLAN shows
its parent's link. It is only reported - the speed is settled by the
device and what it's plugged into, not by the node's configuration.
A node on an older version doesn't report it.

Each address the node adds - a change, a revert, a DHCP lease - is
announced on its interface, three times a second apart: a gratuitous
ARP for an IPv4 address, an unsolicited Neighbour Advertisement for an
IPv6 one (once duplicate address detection is over). Neighbours that
already have an entry for it - the router, a cluster's other members -
take the node's MAC at once instead of the MAC of whatever held the
address before: an address taken over from a node gone answers straight
away. A single address (`/32`, `/128`) isn't announced: it's an anycast
or service address other nodes may hold too.

The node's TLS server certificate follows its addresses and hostname: it
is reissued (from the node's own CA) whenever they change, so clients
dialing the new address verify it. It is also renewed 30 days before it
expires.

## At creation time

The same document can be given when the node is created:

- **Install**: `janusctl lifecycle install -network-config net.json DISK BUNDLE_DIR`
  (`InstallRequest.network_config`).
- **An already-built raw image**, offline:
  `janusctl image seed-network -config net.json disk.raw` (like
  `seed-controller`, see [provisioning-a-node.md](provisioning-a-node.md);
  convert a qcow2 to raw and back around it).
- **NoCloud**: a `network` object in the `cidata` volume's `user-data`,
  next to or instead of `controller_address`/`controller_ca_cert`:

  ```json
  {"controller_address": "controller.example.net:8443", "controller_ca_cert": "-----BEGIN CERTIFICATE-----\n...",
   "network": {"interfaces": [{"name": "eth0", "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.10/24"], "gateway": "192.0.2.1"}]}}
  ```

The Controller's **Provision new nodes** panel builds all three for you.
A configuration given at creation is never overwritten by a later boot's
NoCloud volume: a node keeps what it has.

## The neighbours

With no shell there is no `ip neigh`: the node reads its neighbour table
for you. This is ARP for IPv4 and NDP for IPv6, the link-layer address
each neighbour on its links answered with:

```sh
janusctl network neighbors
janusctl network neighbors -interface eth0
```

The Controller shows the same table under the interfaces in System ›
Network. For each neighbour you get:
- its address and MAC;
- its state: `reachable`, `stale`, `delay`, `probe`, `failed`,
  `incomplete`, `permanent` or `noarp`, and whether an IPv6 neighbour is
  a router;
- how long ago it was last confirmed and last used.

What it tells you that a connectivity test can't:

- **A backend or a gateway that doesn't answer**: `failed` or
  `incomplete` means it never answered at layer 2 - wrong VLAN, host
  down, a firewall dropping ARP. A
  [connectivity test](guide/connectivity-probe.md) only sees a timeout.
- **Who holds a VRRP address**: from the backup node, the virtual IP's
  MAC names the node holding it. After a failover, it shows whether the
  new master's gratuitous ARP was taken.
- **A duplicate address**: one IP whose MAC changes from one reading to
  the next.

Readers may read it. It is the network domain's: a permission narrowed
to other domains doesn't reach it.

## Time

`janusd` is the NTP client - no extra daemon: it queries the servers
(SNTP), steps the clock when it's off by more than 128 ms and otherwise
lets the kernel slew it, then marks the clock synchronized, which also
lets the kernel write the time back to the hardware clock (x86). The
status shows the servers in use and where they came from
(`configured`, `dhcp` or `default`), the last offset and any error.

A node whose clock reads before 2026 at its first boot - a board with no
battery-backed clock, like a Raspberry Pi - waits up to two minutes for
NTP before generating its certificates, since they're dated by that
clock. SNTP isn't authenticated.
