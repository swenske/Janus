# External hypervisors: your own platform makes the nodes

The Controller creates nodes on libvirt and Proxmox VE itself. When the
virtual machines belong to a platform of yours - a cloud, an orchestrator,
a script around another hypervisor - that platform can serve the small
HTTPS API below instead: the Controller then creates, powers, changes and
destroys its nodes through it, as on the other two
([Hypervisors](../hypervisors.md)).

The platform keeps the say on its machines: where they run, what they may
use, who may ask. The Controller knows a URL, a token, and the names of
the networks it may attach its nodes to.

```mermaid
flowchart LR
    accTitle: The Controller, an external hypervisor and its machines
    accDescr: The Controller calls the platform's API with a token. The platform makes the virtual machine. The node in it registers at the Controller, which then reaches the node's own API.
    c[Controller] -- "this API, HTTPS and a token" --> p[Your platform]
    p -- makes --> v[Virtual machine]
    v -- "registers, :8443" --> c
    c -- "node API, mTLS :9505" --> v
```

## Adding one

**Hypervisors**, **Add hypervisor**, kind **External**: the API's URL, the
token the platform gives, and the networks its nodes may use. Then the
API's certificate is trusted like a Proxmox VE node's: by its fingerprint,
which you compare with the platform's own, or by the CA that signs it,
given in the form - the better choice for a certificate that is renewed.

There is no host preparation: what the platform needs is its own affair.
On the network side, as for the others, its machines reach the
Controller's registration port (`:8443`), and the Controller reaches them
on `:9505`.

## The API

Everything is under the URL you gave, `https://platform.example.net/janus/v1`
in the examples. Requests and answers are JSON, unless said otherwise;
`cidata`, `secure_boot_vars` and `vars` are base64. An unknown field is to be
ignored: later versions of the Controller may send more.

Every request has two headers:

| Header | |
|---|---|
| `Authorization: Bearer TOKEN` | the token given when the hypervisor was added |
| `Janus-Controller: ID` | the Controller's ID, the same for as long as it lives |

**Ownership.** The platform records the `Janus-Controller` a machine was
created with. It answers `403` with the code `not_owned` to another one,
whatever the token, and does nothing. A machine it didn't create through
this API doesn't exist here: `404`.

An error is a status other than 2xx, with `{"error": "...", "code": "..."}`.
The Controller shows `error` to its operators as it is. It acts on two
codes, `not_found` and `not_owned`, and only shows the others.

| Status | `code` | When |
|---|---|---|
| `400` | `invalid` | the request can't be |
| `401` | `unauthorized` | the token |
| `403` | `not_owned` | the machine is another Controller's |
| `404` | `not_found` | no such image or machine |
| `409` | `conflict` | not in this state: no such image yet, or a machine that must be off |
| `501` | `unsupported` | the platform can't do it |

A redirect isn't followed: the token goes to the address you trusted only.

### The host

`GET /host` says where a machine made now would run:

```json
{
  "hostname": "rack-12", "host_id": "3f0c...", "hypervisor_version": "QEMU 10.0", "library_version": "Platform 4.2",
  "cpu_model": "Intel Xeon", "cpus": 16, "cpu_mhz": 3100, "cpu_usage": 0.12,
  "memory_total": 68719476736, "memory_free": 34359738368, "running_machines": 4,
  "storage": {"name": "disks", "active": true, "capacity": 1099511627776, "allocated": 549755813888, "available": 549755813888},
  "networks": [{"name": "front", "active": true}, {"name": "backend", "active": true}]
}
```

`host_id` tells two physical hosts apart, for a cluster's anti-affinity:
leave it out when one answer stands for several. `cpu_usage` is between 0
and 1. `networks` has those the token may use.

### Images

A machine's disk is a copy of an image, a qcow2 file of a few dozen
megabytes, sent once per release and extensions.

| | |
|---|---|
| `GET /images/{name}` | `200` once the image is whole, `404` before |
| `PUT /images/{name}` | the file as the body (`application/octet-stream`), its size in `Content-Length`. Keep nothing of one that is cut. `204` |

The platform may drop an image no machine is being made from: the
Controller sends it again.

### Machines

`{id}` is the Controller's own ID for the machine.

`PUT /machines/{id}` makes it, and starts it:

```json
{
  "name": "janus-lb1",
  "vcpus": 2, "memory_mib": 1024, "max_vcpus": 4, "max_memory_mib": 4096,
  "image": "janus-base-a055fbb6-v2026.12.31-3.qcow2",
  "cidata": "base64",
  "nics": [{"network": "front", "mac": "52:54:00:12:34:56"}],
  "guest_agent": true,
  "secure_boot_vars": "base64"
}
```

- The machine boots with UEFI, from a disk with the image's content, writable,
  on virtio. Its disk needs no more room than the image says.
- `cidata` is a small ISO 9660 volume, attached read-only as a CD-ROM:
  the node's first settings. **It holds a one-time registration token**:
  whoever reads it could register in the node's place.
- `nics`, in this order, on virtio, with these MAC addresses.
- `max_vcpus` and `max_memory_mib`, when they're there, are what
  [auto-scaling](auto-scaling.md) may grow it to while it runs. Without them,
  its size is fixed.
- `guest_agent`: the image runs the QEMU guest agent.
- `secure_boot_vars`, when it's there, is the UEFI variable store its
  firmware starts with: an OVMF one of 4 MiB, with Secure Boot on and the
  Controller's certificates only ([Secure Boot](secure-boot.md)).
- It has a serial console, and a hardware watchdog if you can: the i6300esb
  or the iTCO one, whose action is a reset.

Answer `202` at once, or `200` when it's made already: asked again, with the same ID,
the platform goes on with what it has. The Controller then reads it until
`phase` is `ready`:

`GET /machines/{id}`

```json
{
  "uuid": "0e3a3f3e-6d0c-4b0a-9a0e-3b7f6a0f6a11", "name": "janus-lb1",
  "phase": "ready", "error": "",
  "power": "running", "vcpus": 2, "memory_mib": 1024, "max_vcpus": 4, "max_memory_mib": 4096, "memory_step_mib": 128,
  "host_id": "3f0c...", "host_name": "rack-12"
}
```

- `phase`: `creating`, `ready`, `deleting`, or `failed` - to make it, or to remove it -
  with why in `error`.
- `uuid` never changes: an answer with another one is refused as another
  machine.
- `power`: `running`, `off`, `paused`, `crashed`, `starting` or `stopping`.
- `memory_step_mib` is what its memory changes by while it runs, left out when it
  can't.

| | |
|---|---|
| `POST /machines/{id}/power` | `{"action": "start"}`, `shutdown` (asked, not waited for), `force-off` or `reset`. `204` |
| `PUT /machines/{id}/hardware` | `{"vcpus", "memory_mib", "max_vcpus", "max_memory_mib", "nics", "guest_agent"}`, the whole of it, for a machine that is off: a card whose MAC address isn't in `nics` goes, one that is new comes, one whose network changed moves. `204`, or `409` while it runs |
| `PUT /machines/{id}/secure-boot` | `{"vars": "base64"}`: another variable store, for a machine that is off; `null`, a blank one, Secure Boot off. `204`, or `501` |
| `POST /machines/{id}/resize` | `{"vcpus", "memory_mib"}`, within its maxima, while it runs. `204`, or `501` |
| `GET /machines/{id}/console` | what its serial console writes from now on, as `text/plain`, until the machine stops. Nothing is ever sent to it |
| `DELETE /machines/{id}` | stops it, and removes it with its disks. `202`, then `phase` is `deleting`, then `404` once it's gone. Asked again after a failure, it tries again |

A platform without Secure Boot, resizing or a console answers `501` there: the
rest works. It answers `501` too to a machine asked for with `secure_boot_vars`,
or with maxima above its size, that it can't honour: never make one without
what was asked.

## Checking yours

The Controller's own tests run against a platform in memory,
`dashboard/backend/internal/hypervisor/external/externaltest`: a few hundred
lines of Go that serve this API and make no machine. It's the shortest
answer to what a request or an answer looks like.

`TestLive` runs a node's life on your platform, with the Controller's driver:
it uploads an image, makes a node and waits for its API, shuts it down,
changes its size, resets it and destroys it. From a checkout of the Janus
release you run:

```bash
JANUS_EXTERNAL_URL=https://cloud.example.net/janus/v1 \
JANUS_EXTERNAL_TOKEN=... \
JANUS_EXTERNAL_CA=ca.pem \
JANUS_EXTERNAL_NETWORK=front \
JANUS_EXTERNAL_ADDRESS=192.0.2.9/24 JANUS_EXTERNAL_GATEWAY=192.0.2.1 \
JANUS_EXTERNAL_IMAGE=$PWD/janus-kvm.qcow2 \
  go test ./dashboard/backend/internal/hypervisor/external -run TestLive -v
```

Add `JANUS_EXTERNAL_SECURE_BOOT_CERT=$PWD/image/secureboot/production-cert.pem`,
the certificate the image is signed by, once yours has Secure Boot and
changes a machine's size while it runs: the node must then start with both,
and say on its console that it got the processors and the memory.

The address must be free, and reached from where the test runs. Your token
may then belong to the test's Controller: give the real one another.

Then, on the Controller: the hypervisor's card shows the host once its
certificate is trusted. Create a node, read its console, shut it down,
start it, change its memory, destroy it - and check that nothing of it is
left.
