# Terraform: Janus nodes as code

`terraform-provider-janus` lets Terraform - or OpenTofu, or Terragrunt
on top of either - tell a Janus Controller which nodes to have. The
Controller does the hypervisor's work ([hypervisors.md](hypervisors.md)):
- it creates each node's virtual machine and boots it with its network
  and a registration token;
- it admits the node;
- it changes nodes in place;
- it destroys them.

The provider only ever talks to the Controller's API, never to a
hypervisor or a node.

Every release attaches it, for Linux and macOS on amd64 and arm64. It
isn't published on the Terraform and OpenTofu registries yet: Terraform
is pointed at the binary with a development override (below).

## Setting it up

1. **An API token**: the Controller's **Tokens** tab, **New token**.
   It's shown once: keep it in your secret store.
   - It acts as you, with your role or the lower one you chose (an
     admin's, to create machines), except managing accounts and tokens.
   - Revoke it there.
   - It's sent as `Authorization: Bearer`.
2. **The Controller's certificate**: the Controller's self-signed
   identity's CA - from its **Provision** panel, or `GET
   /api/controller-info` (`ca_cert_pem`): the Controller renews its
   certificate by itself, that CA signs the next one -, unless its page has a
   certificate of its own (**HTTPS certificate**, dashboard README):
   then that certificate's CA, or nothing for a public one (the
   system's trust store). The provider checks the Controller against
   it, so the token never goes to whoever answers.
3. **The provider binary**, from the release that matches your
   Controller - `terraform-provider-janus_<version>_<os>_<arch>.tar.gz`,
   checked against `terraform-provider-janus_<version>_SHA256SUMS`:

   ```sh
   v=2026.10.04 platform=linux_amd64   # linux_arm64, darwin_amd64, darwin_arm64
   base=https://github.com/swenske/Janus/releases/download/v$v
   curl -fsSLO "$base/terraform-provider-janus_${v}_${platform}.tar.gz"
   curl -fsSLO "$base/terraform-provider-janus_${v}_SHA256SUMS"
   sha256sum --ignore-missing -c "terraform-provider-janus_${v}_SHA256SUMS"   # macOS: shasum -a 256 --ignore-missing -c
   mkdir -p ~/.terraform.d/janus
   tar -xzf "terraform-provider-janus_${v}_${platform}.tar.gz" -C ~/.terraform.d/janus terraform-provider-janus
   ```

   Or build it from this repository: `make terraform-provider-build`
   gives `bin/terraform-provider-janus`.

   Point Terraform at the binary's directory with a development override
   in `~/.terraformrc` (OpenTofu: `~/.tofurc`, or `TF_CLI_CONFIG_FILE`):

   ```hcl
   provider_installation {
     dev_overrides {
       "swenske/janus" = "/home/you/.terraform.d/janus"   # the directory, not the binary
     }
     direct {}
   }
   ```

   With an override, Terraform says so on every run, and `init` isn't
   needed for this provider. Updating it is replacing the binary.

```hcl
terraform {
  required_providers {
    janus = { source = "swenske/janus" }
  }
}

provider "janus" {
  endpoint = "https://controller.example.net"   # or JANUS_ENDPOINT
  ca_cert  = "controller-ca.crt"                # PEM or a file; or JANUS_CA_CERT
  # token: JANUS_TOKEN - keep it out of the configuration
}
```

## Resources

### `janus_hypervisor`

A libvirt host the Controller creates nodes on. Prepare the host first:
[hypervisors.md](hypervisors.md), steps 1 to 5.

```hcl
resource "janus_hypervisor" "kvm01" {
  name     = "kvm01"
  host     = "kvm01.example.net"
  user     = "janus-ctl"
  pool     = "janus"
  networks = ["lan", "dmz"]
  # Read on the host: ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub
  host_key_fingerprint = "SHA256:KASpY7hkwHVkvQBhNXcmojERkTMna6SV+uxg8rRr52E"
  # Its nodes inherit them (inherited_labels), under their own.
  labels = { dc = "lgs", room = "a", rack = "12" }
}

output "authorized_key" { value = janus_hypervisor.kvm01.authorized_key }
```

- **Trust.** The host is trusted only if it presents the key whose
  fingerprint is given: the Controller checks it. Without one, the
  hypervisor isn't trusted, and no node can be created on it.
- **`authorized_key`** is the line its account needs in
  `~/.ssh/authorized_keys`. Put it there with your configuration
  management, or by hand.

Optional:
- `name_prefix` (default `janus-`);
- `socket`;
- `controller_address`: where its nodes reach the Controller;
- `labels`: where it is (`dc`, `room`, `rack`...). Every node the
  Controller creates on it inherits them, under its own labels - a
  node's own wins on the same key - so the grants, scoped tokens and log
  forwarding profiles that pick nodes by label pick those nodes by them
  too ([hypervisors.md](hypervisors.md#labels-where-a-hypervisor-is)).
  Unset, Terraform leaves them alone; set, it owns them, and `{}`
  clears them.

### `janus_proxmox_hypervisor`

A Proxmox VE node the Controller creates nodes on, through its API with
a token scoped to a pool. Prepare the node first - its preparation
creates the token and shows its secret once: [hypervisors.md](hypervisors.md),
preparing a Proxmox VE node.

```hcl
variable "pve_token_secret" {
  type      = string
  sensitive = true
}

resource "janus_proxmox_hypervisor" "pve01" {
  name          = "pve01"
  url           = "https://pve01.example.net:8006"
  node          = "pve01"
  token_id      = "janus-ctl@pve!controller"
  token_secret  = var.pve_token_secret
  pool          = "janus"
  storage       = "local-lvm"
  image_storage = "janus-images"
  networks      = ["vmbr0.10", "vmbr0.100-199"] # also: vmbr0 (untagged), vmbr0.*
  # Read on the node: openssl x509 -noout -fingerprint -sha256 -in /etc/pve/local/pveproxy-ssl.pem
  certificate_fingerprint = "8D:B4:BF:D2:36:65:AD:25:78:93:D8:04:32:74:86:3F:FE:43:0A:09:B1:88:E2:46:30:47:6D:99:B4:CE:4F:DE"
}
```

- **Trust.** The API is trusted only if it presents the certificate
  whose fingerprint is given (any case), or one signed by `ca_cert` (a
  PEM CA certificate - a renewed certificate stays trusted). With
  neither, the hypervisor isn't trusted, and no node can be created on
  it.
- **`token_secret`** goes to the Controller and is never read back: the
  provider keeps it in the state, marked sensitive - protect the state.
  An imported hypervisor gets it written by its next apply.

Optional: `name_prefix` (default `janus-`), `vmids` (a range,
`9000-9099`; default: the cluster's next free ID), `controller_address`,
`ca_cert`, `labels` (inherited by its nodes, as `janus_hypervisor`'s),
and `cpu_model`:
- the CPU model its nodes' machines get, as Proxmox VE names it:
  `x86-64-v2-AES` (unset: the state then shows it), `x86-64-v3`,
  `x86-64-v4`, `host`, or a named QEMU model with AES-NI
  (`Haswell-noTSX`, `EPYC-Rome`...). A faster model limits the hosts a
  machine can move to:
  [hypervisors.md](hypervisors.md#the-cpu-model-of-proxmox-ve-machines);
- changing it restarts nothing, and no `janus_node` plans a change: new
  nodes get it, and each node already there shows the difference on
  its card, where **Apply settings** restarts it with the new model -
  a cluster member drained first, one at a time.

`janus_node` takes either kind's `id` as its `hypervisor_id`; its
interfaces' `network` is then a bridge (`vmbr0`) or a VLAN on one
(`vmbr0.150`), which one of the hypervisor's `networks` names or covers
(`vmbr0.100-199`, `vmbr0.*`).

A hypervisor that already exists on the Controller - either kind - can
be read instead: `data "janus_hypervisor" "kvm01" { name = "kvm01" }`.
It gives its `kind` (`libvirt` or `proxmox`), `host` (the SSH host, or
the API URL), `pool`, `networks`, `labels`, whether it's `trusted`, and
the `cpu_model` of a Proxmox VE hypervisor's machines.

### `janus_node`

```hcl
resource "janus_node" "lb1" {
  name          = "lb1"
  hypervisor_id = janus_hypervisor.kvm01.id
  vcpus         = 2
  memory_mib    = 2048
  version       = "v2026.10.02-4"           # unset: the newest
  extensions    = ["keepalived", "bird"]    # the image factory builds it
  haproxy       = "3.2"                     # unset: the newest LTS branch, followed
  kernel        = "longterm"                # unset: the release's default track

  cpu_mitigations = true # the default; false: off (see "CPU mitigations" in architecture.md)

  interfaces = [
    { network = "lan", name = "mgmt", mode = "static", addresses = ["10.0.0.21/24"] },
    { network = "dmz", name = "front", mode = "static", addresses = ["192.0.2.21/24"], gateway = "192.0.2.1" },
  ]
  dns = ["10.0.0.53"]
  ntp = ["10.0.0.1"]

  update_reboot_mode = "kexec" # unset: updates reboot through the firmware

  # Grows while it runs, back to 2 vCPU / 2048 MiB once the load is gone.
  autoscaling = {
    mode           = "observe" # then "on"
    max_vcpus      = 4
    max_memory_mib = 8192
    sysctl         = true # the kernel parameters follow
  }
}
```

Creating a node waits until it's admitted and answers the Controller,
so the same `apply` can configure it. Its creation:
1. the image;
2. the virtual machine;
3. the boot;
4. its registration on its token;
5. its first answer to the Controller.

A node whose creation fails is tainted: the next apply destroys it and
starts again. The machine's history on the Controller (**Hypervisors**
tab) and its console say why.

What changes **in place** - each change runs on the node, and the node
stays the same:

| Change | What happens |
|---|---|
| `interfaces` addresses, gateways, modes and names; `dns`; `ntp` | Put on trial on the node and confirmed from wherever it's reachable afterwards. Unconfirmed, the node goes back by itself. What only its page sets - VLANs, MTUs, search domains - stays. |
| `vcpus`, `memory_mib`; an interface added, removed or moved to another `network` | The node shuts down cleanly (HAProxy stops), the virtual machine is reconfigured and started again. A removed interface leaves the node's configuration before it's unplugged; an added one is configured once plugged in. |
| `version`, `extensions`, `haproxy`, `kernel`, `cpu_mitigations` | The node's own A/B update. The bundle is the release's, or the image factory's build of the new schematic: the node downloads it, or the Controller pushes it to a node that can't. The node checks its signature, and confirms itself healthy. A release that doesn't know a setting the node uses - a dummy interface on a release from before them - is refused by the apply, nothing touched ([updates.md](guide/updates.md#a-setting-the-release-doesnt-know)). Another HAProxy branch may refuse the node's configuration: check it against that branch first ([haproxy-config.md](haproxy-config.md#haproxy-branches)) - the update then reverts by itself. It reboots the way `update_reboot_mode` says. Adding or removing `qemu-guest-agent` on Proxmox VE also stops and starts the virtual machine first, for its guest agent option ([hypervisors.md](hypervisors.md#changing-a-node)). |
| `update_reboot_mode` | Nothing on the node: how its next updates reboot. Changed together with `version`, that update already reboots the new way. |
| `secure_boot` | The node shuts down cleanly, its firmware gets the Controller's keys - or forgets them - and it starts again; turned on, it must come back saying so, or Secure Boot is turned off again and the apply fails. Refused before anything stops when its A/B slots don't both hold signed images, or for a cluster member that isn't drained. |
| `autoscaling`'s `mode`, `sysctl` and thresholds | Nothing on the node: auto-scaling's policy on the Controller. |
| `autoscaling` set, removed, or its `max_vcpus` / `max_memory_mib` changed | A clean restart, like a size change: the virtual machine starts with room to grow to them, or without it. |

What makes **a new node** (Terraform plans a replacement): `name`,
`hypervisor_id`, `image`.

**Interfaces keep their MAC by their name.** Removing the first
interface doesn't hand its MAC to the second. Renamed in place (same
position, same network), an interface keeps its MAC too. An interface
with no MAC to keep is a new one, and the Controller chooses its MAC.
Constraints:
- The interface the Controller reaches the node through can't be
  removed or moved.
- An added interface is `static` or `none`: DHCP only works on the one
  the node booted with.

**`lock_ui`** (default `true`) locks the node against changes from the
Controller's pages: its hardware, network, version and extensions, and
destroying it. Those pages still show it, restart it and open its
console. Released on the Controller for a change by hand, that change
shows in the next plan; `apply` undoes it and locks the node again.

**`update_reboot_mode`** is how the node reboots into an update:
`"firmware"` (the default), or `"kexec"` - straight into the new
kernel, without the firmware, in seconds where a server's POST takes a
minute. A node that can't kexec (Secure Boot on and an image not signed
by Janus) reboots through the firmware, and the machine's history on the
Controller says which way each update went. What to know before
choosing kexec: [updating nodes](guide/updates.md#with-janusctl).

**`secure_boot`** (default `false`) starts the node's firmware with
UEFI Secure Boot on, trusting only Janus's release key and the
certificates the Controller adds: releases since v2026.10.31 only
([Secure Boot](guide/secure-boot.md#from-the-controller)). The state
is the setting; whether the node really runs with it is
`secure_boot` in the Controller's API.

**`labels`** (`labels = { team = "web" }`) are the node's own labels on
the Controller: the grants and scoped tokens of its accounts pick nodes by
them ([dashboard/README.md](../dashboard/README.md#accounts-and-roles)).
Unset, Terraform leaves them alone; set, it owns them - a change made on
the Controller shows in the next plan, and `{}` clears them. The node
also inherits its hypervisor's labels, read back as
**`inherited_labels`** (computed): grants and tokens match both, the
node's own winning on the same key. `labels` never holds them, so
setting `labels` doesn't fight the hypervisor's, and a change to the
hypervisor's shows on the node at the next refresh.

**`autoscaling`** grows the node while it runs - vCPUs and memory plugged
in without a restart - and brings it back to `vcpus` and `memory_mib`
once the load is gone ([auto-scaling](guide/auto-scaling.md)): `mode`
(`"observe"`, `"on"`, `"off"`), the maxima, `sysctl`, and the thresholds,
each optional, its default when unset. `vcpus` and `memory_mib` stay the
size it starts with and comes back to: what auto-scaling gives it is no
drift, it reads back as `current_vcpus` and `current_memory_mib`.

**Drift.** The provider reads the node as it is: the Controller reads it
from the node and the hypervisor before answering. A change made
anywhere else - the node's page, `janusctl`, the hypervisor - shows in
`terraform plan`, to adopt in your configuration or undo with `apply`.

**After a failed change**, the node keeps running: the steps that
succeeded stay applied. The next plan shows what's still to do, and the
error is on the machine.

**`version`**: unset, it reads back as whatever the node runs. A node
created with the newest release then keeps it until you set one. A
[pre-release](guide/updates.md#pre-releases) - a lab testing it before
it becomes the release - is set the same way, by its version; once
promoted, the same version is a release.

**Old images.** An image released before registration tokens - before
the release that introduced them - registers like any node. It waits in
the Controller's **Waiting for approval**, so its creation waits too
until it's approved; approving it links it to its machine.

`image = { url, sha256 }` uses another disk image: a mirror, or a
development build. Its version and extensions can't change in place.

**Computed:**
- `id`, the machine's ID on the Controller;
- `node_id`, `node_address`, `vm_name`, `schematic`;
- `inherited_labels`, its hypervisor's labels;
- `current_vcpus`, `current_memory_mib`: what it has now;
- each interface's `mac`, unless you set it.

**Import:** `terraform import janus_node.lb1 <machine-id>`, the machine's
ID from `GET /api/machines`.

**Timeouts:** create 30 min, update 30 min, delete 10 min, through a
`timeouts = { create = "45m" }` attribute. An extension the image
factory has to build first can take a while.

### `janus_haproxy_config`

A node's `haproxy.cfg`:

```hcl
resource "janus_haproxy_config" "web" {
  node   = "lb1"                      # its name or ID - janus_node.lb1.node_id
  config = file("${path.module}/haproxy.cfg")
}
```

Applying it has HAProxy check the configuration first: one it refuses
fails the apply - its message in the error - and changes nothing; an
accepted one is taken over by a new HAProxy process without dropping
connections. A change made elsewhere (the node's page, `janusctl haproxy
apply-config`) shows in the next plan. Destroying the resource leaves
the node's configuration as it is.

It needs only HAProxy on its node: an account (or just a token) narrowed
to the `haproxy` domain on the node's labels - the case of a team that
terraforms its load balancer's configuration while the infrastructure
stays the admins':

```sh
# An admin: the team's nodes labelled team=web (janus_node.labels), and
# an account that reaches them for HAProxy only.
curl ... -X POST /api/users -d '{"name":"web-dev","role":"none",
  "grants":[{"role":"operator","selector":{"team":"web"},"domains":["haproxy"]}]}'
# web-dev, on the Controller's API tokens page: a token for team=web,
# HAProxy alone - it reaches those nodes, resizes nothing, restarts
# nothing, sees no hypervisor.
```

**Computed:** `id` (the node's ID), `sha256` (the applied configuration's).

**Import:** `terraform import janus_haproxy_config.web lb1` - the node's
name or ID.

### `janus_cluster`

A [cluster](guide/clusters.md) the Controller makes of new machines on
its hypervisors, each on a physical host of its own by default:

```hcl
resource "janus_cluster" "edge" {
  name          = "edge"              # its machines: edge-1, edge-2...
  hypervisors   = [janus_hypervisor.kvm01.id, janus_hypervisor.kvm02.id]
  anti_affinity = "required"          # the default; "preferred", "off"
  members       = 2
  machine = {
    vcpus      = 2
    memory_mib = 2048
    version    = "v2026.10.24-6"
    extensions = ["bird"]
    interfaces = [{ network = "lab-mgmt", name = "eth0" }] # DHCP
  }
  autoscaling = {
    mode        = "observe"           # then "on"
    min_members = 2
    max_members = 4
  }
  balancer = {                        # a balancer in front, told which members serve
    url                 = "https://lb-api.example.net/janus"
    secret              = var.hook_secret
    drain_delay_seconds = 10
  }
}
```

- **`members`** changes in place: a member more is a new machine like
  the newest, placed with the anti-affinity; a member less is the
  newest, drained, taken out, its machine destroyed. With `autoscaling`
  `on`, it is the count the cluster starts with: the Controller decides
  afterwards, `current_members` says what it has, and a change of
  `members` does nothing.
- **`autoscaling`** changes in place - its mode, bounds and thresholds
  (`out_idle_percent`, `out_after_seconds`, `in_after_seconds`...,
  [scaling](guide/clusters.md#scaling)); removed, it is turned off.
  Not for a cluster managing VRRP.
- **`balancer`** changes in place: the hook that tells [a balancer in
  front](guide/clusters.md#a-balancer-in-front) which members take the
  traffic - `url`, `ca_cert`, `drain_delay_seconds`, `secret`
  (sensitive, never read back: a change of it in the configuration is
  sent, one made elsewhere shows as a change). Saved even when the hook
  doesn't answer then - a warning says so; removed, the hook goes.
  `fingerprint` pins its HTTPS certificate. `kind = "routeros"` makes it
  a [RouterOS router](guide/clusters.md#routeros) whose ECMP routes the
  Controller keeps: `url` the router's, `router_user` and its password
  as `secret`, `prefixes` (the service addresses the members carry),
  `distance`, `routing_table`, `check_gateway`, `allow_http` (a lab's);
  `read_only = true` when the members announce the prefixes over
  [BGP](bgp.md): the Controller reads the router's routes - each
  member's role, on its page - and writes none:

  ```hcl
  balancer = {
    kind          = "routeros"
    url           = "https://router.example.net"
    fingerprint   = "6e1bb523ccffec53a77d5a8a7f6b25d1624873aea90d39da0eebfd6caa42700b"
    router_user   = "janus-hook"
    secret        = var.router_password
    prefixes      = ["203.0.113.10/32"]
    check_gateway = true
  }
  ```

- **`name`, `hypervisors`, `anti_affinity` and `machine`** make a new
  cluster. To move one to a new release, [update it in
  place](guide/clusters.md#updating-a-cluster) from the Controller - its
  members one at a time -, or recycle its members.
- **Destroying** it ends the cluster - its members leave - and destroys
  its machines, those auto-scaling made too.
- The cluster's configuration - its versions, VRRP or BGP templates,
  certificates - is the Controller's or `janusctl cluster`'s, not this
  resource's.

**Computed:** `id`, `current_members`, `member_names`, `machine_ids`.

No import: the machine specification isn't read back from the
Controller.

## Terragrunt

Nothing specific: one Controller per environment through the provider
block (`endpoint`, `ca_cert`), the token in `JANUS_TOKEN`.

## Tests

`make terraform-provider-test` (`hack/terraform-provider-test.sh`, run
by `image-build.yml`) drives the provider with OpenTofu (pinned in
`versions.mk`) against a real Controller and libvirt host - the
container of [hypervisors.md](hypervisors.md)'s test. It checks:
- an API token, and that a token can't create another;
- `janus_hypervisor`, trusted on the host's own fingerprint;
- `janus_node`, created and admitted;
- memory, then a static address, changed in place;
- a new name planning a replacement;
- an imported node;
- labels on the hypervisor, inherited by the node (`inherited_labels`),
  and on the node; a user operator on `team=web` over HAProxy only
  terraforming its `haproxy.cfg` with a token narrowed the same way - a
  configuration HAProxy refuses failing, nothing changed - and refused
  a resize, a service restart, the hypervisors;
- `janus_cluster` made of two new machines, its balancer hook set - a
  receiver checking each call's signature -, scaled to three and back to
  two in place, the hook told of the third coming in, and of it going
  before it is drained; its auto-scaling set;
- destroy - the cluster's machines too.

After each step it checks that a plan has nothing left to change.

`janus_proxmox_hypervisor` needs a real Proxmox VE node, which CI hasn't
got. It was checked on one (Proxmox VE 9.2) with OpenTofu: the
hypervisor added and trusted on its fingerprint, a node created and
admitted, its memory changed in place, an empty plan after each step,
and destroy.

Unit tests run in `ci.yml`: the client, the schemas, what a change
sends, and the state read back.

`make terraform-provider-dist-test`, run by `image-build.yml` before a
release attaches them, checks the release archives: their checksums,
each one's contents and platform, the version the binary carries, and
that rebuilding them gives the same bytes.
