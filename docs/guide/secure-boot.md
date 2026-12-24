# Secure Boot

UEFI Secure Boot makes a node's firmware refuse anything not signed by a
certificate it trusts: with the Janus release certificate in its `db`,
a node boots only what a Janus release signed - its two slots' kernels,
command lines and, through the dm-verity root hash those command lines
pin, their whole root filesystems. It's off unless you turn it on: from
the Controller for the machines it makes on its hypervisors, by hand in
the firmware of any other virtual machine or server.

> [!NOTE]
> Every update a node installs is checked against the same certificate
> whether Secure Boot is on or not
> ([trusted boot](../architecture.md#trusted-boot)). Secure Boot adds the
> firmware's own check at each boot: a disk changed while the node was
> off - its ESP rewritten, an unsigned kernel put in place - doesn't
> boot.

## What Janus signs

- **The update bundles** - `uki-a.efi` and `uki-b.efi` of every release
  and of every image the factory builds: what an update writes to a
  node's ESP.
- **The images** - the Proxmox and KVM qcow2s, the VMDK and the
  installer ISO, from the releases published after v2026.10.30, the
  factory's images of those releases too: the UKIs on their ESP
  (`\EFI\BOOT\BOOTX64.EFI`, `\JANUS\UKI-A.EFI`, `\JANUS\UKI-B.EFI`).

The certificate is
[`image/secureboot/production-cert.pem`](../../image/secureboot/production-cert.pem):
`CN=Janus Secure Boot signing key`, RSA 4096, valid until 2046-09-25,
SHA-256 fingerprint
`D0:D8:91:EF:80:F1:D2:B8:84:F0:C3:2F:EE:30:AB:4D:7F:7D:EA:1F:A9:F9:38:32:C4:4D:63:E7:25:1D:FF:0F`.
Microsoft doesn't sign Janus, so a firmware with only its factory keys
refuses it: the certificate goes into the firmware's `db` - and, on a
machine that boots nothing else, as its `PK` and `KEK` too, so that
nothing else boots.

A signed image boots the same with Secure Boot off: the firmware
doesn't look at the signature then.

## Before turning it on

Both slots must hold signed UKIs: a revert or a rollback boots the other
one, and a firmware that refuses it leaves the node down. That's the
case of a node installed from an image published after v2026.10.30, and
of any node updated twice since it was installed - each update writes a
release's signed UKI into one slot (unless it was installed with
`insecure_skip_signature_check`, for development bundles). `janusctl version` shows what each
slot holds:

```console
$ janusctl -n edge-1 version
...
Active slot: A
Other slot: B - v2026.10.29-6, schematic a51811d8, HAProxy 3.4.7, kernel stable 7.2.13
```

To check the UKIs themselves, read the ESP from the hypervisor - the
disk's first 66 MiB, partition 1 at 1 MiB - and verify each one
(`mtools`, `sbverify` from `sbsigntool`):

```sh
dd if="$(pvesm path local-lvm:vm-101-disk-1)" of=esp.raw bs=1M count=66
for f in /EFI/BOOT/BOOTX64.EFI /JANUS/UKI-A.EFI /JANUS/UKI-B.EFI; do
  mcopy -n -i esp.raw@@1048576 "::$f" uki.efi
  sbverify --cert production-cert.pem uki.efi
done
```

## From the Controller

A machine the Controller makes on its hypervisors - Proxmox VE or
libvirt ([hypervisors](../hypervisors.md)) - gets Secure Boot with one
setting: **Secure Boot** when it's created, or later in its **Edit**
dialog (Hypervisors › Machines); `secure_boot` in the
[API](../hypervisors.md#the-api) and the
[Terraform provider](../terraform.md). Nothing changes on the node: the
Controller writes the firmware's variables itself - the Janus release
certificate as `PK`, `KEK` and in `db`, the `dbx` empty, the same bytes
`image/secureboot/enroll-vars.sh` writes - and gives them to the
hypervisor.

- **At creation** - the machine starts with them: a release since
  v2026.10.31 (or the newest, when no version is given), whose images
  are signed. One created from an image URL gets them too: that image
  must be signed by a certificate they trust, or it never boots - its
  console says `Access Denied`.
- **On a running machine** - the Controller checks first that both A/B
  slots hold signed images - releases since v2026.10.31, as `janusctl
  version` shows them ([before turning it on](#before-turning-it-on)) -
  and refuses a cluster member that isn't drained. Then the node shuts
  down cleanly, the firmware gets the variables, it starts again, and
  it must say Secure Boot is on within 5 minutes: otherwise the
  Controller puts a blank store back - Secure Boot off, as before - and
  the change fails with what happened. The Controller reads the
  machine's console while it waits: when the firmware refused the
  image, the failure quotes it (`BdsDxe: failed to load … : Access
  Denied`). The machine's history says each step.
- **Off** - the same restart with a blank store: no check of the slots,
  so it's also the way back for a node whose firmware refuses what it
  boots - the Controller stops it whether it answers or not.

The machine keeps the setting: a member a cluster recycles, replaces or
adds by scaling out is created with it. A machine whose node says
Secure Boot is off while its setting says on - turned off on the
hypervisor - shows it on its card; Edit turns it on again.

**Your own builds** - `dashboardd -secure-boot-certs FILE`
(`JANUS_CONTROLLER_SECURE_BOOT_CERTS`): a PEM file of certificates the
machines trust in `db` besides the release one - those signing your
own images ([building and signing Janus](../private-cloud/own-builds.md)). With
it, a version that isn't a release - your build's - passes the check of
the slots: the Controller can't tell who signed it.

How each hypervisor gets them:

- **Proxmox VE** - the variables are uploaded once to the image storage
  as `janus-secureboot-<hash>.raw` (528 KiB, shared by every machine
  that gets the same ones), and the machine's EFI disk is imported from
  it (`efidisk0: …,efitype=4m,pre-enrolled-keys=0,import-from=…`); the
  disk it replaces is removed. The Controller's token needs nothing more
  than [its preparation](../hypervisors.md) gives it.
- **libvirt** - the machine asks libvirt for a Secure Boot firmware
  (`<firmware><feature enabled='yes' name='secure-boot'/>`, with
  `<smm state='on'/>`), then runs that firmware's code - OVMF's 4 MiB
  raw build, package `ovmf` on Debian - with its own variables in a
  volume of the hypervisor's pool, `<name>-<id>-nvram.fd`, deleted with
  the machine. The flash isn't locked to SMM (`<loader secure='no'>`),
  as on Proxmox VE: with `secure='yes'` under OVMF 2025.02 (Debian 13's)
  a kexec'd kernel crashes ([updating nodes](updates.md#with-janusctl)).
  A host without a Secure Boot build is refused with what to install.

Neither locks the variables to SMM: they're protected from the network
and from a disk changed offline, not from code running in the node's
kernel - which only the signed system runs.

## On Proxmox VE

By hand, for a virtual machine the Controller didn't make. A Janus
virtual machine on Proxmox VE has an EFI disk (`efidisk0`,
`efitype=4m`) created with `pre-enrolled-keys=0`: no key, Secure Boot
off. Proxmox's firmware is Secure Boot-capable; turning it on means
writing the certificate into the virtual machine's own EFI variables,
on the host, while the machine is off. Proven on Proxmox VE 9.2 (edk2
2026.08) on four nodes; `virt-fw-vars` comes with
`python3-virt-firmware`, installed with Proxmox VE 9.

1. Stop the node cleanly - in a cluster, drain it first (Clusters ›
   member › Drain, or `POST /api/clusters/{id}/members/{name}/drain`):

   ```sh
   janusctl -n edge-1 system shutdown
   ```

2. On the host, once `qm status` says `stopped`: the variables are the
   EFI disk's first 540672 bytes. Keep a copy - going back is writing
   it again - and write the new ones over them:

   ```sh
   efi="$(pvesm path "$(qm config 101 | sed -n 's/^efidisk0: \([^,]*\),.*/\1/p')")"
   head -c 540672 "$efi" > vm-101-vars.orig.fd
   guid="$(cat /proc/sys/kernel/random/uuid)"
   virt-fw-vars -i vm-101-vars.orig.fd \
     --set-pk "$guid" production-cert.pem \
     --add-kek "$guid" production-cert.pem \
     --add-db "$guid" production-cert.pem \
     --sb -o vm-101-vars.sb.fd
   dd if=vm-101-vars.sb.fd of="$efi" conv=notrunc,fsync
   ```

3. Start it (`qm start 101`, or the Controller's Start), check that the
   kernel says so, and undrain it:

   ```console
   $ janusctl -n edge-1 system dmesg | grep -i "secure boot"
   [    0.003481] Secure boot enabled
   ```

In a cluster, one member at a time: the drain moves its virtual IPs or
withdraws its routes first and is kept across the reboot. A Controller
up to v2026.10.30 may fail an undrain sent right after the boot, on its
connection from before the reboot - run it again.

Proxmox VE doesn't lock the firmware's flash to SMM (QEMU's
`cfi.pflash01` `secure` property, which libvirt sets): the variables
are protected from the network and from a disk changed offline, not
from code running in the node's kernel.

## On libvirt

By hand, for a virtual machine the Controller didn't make: the same
certificate in the variable store libvirt keeps for the
machine (`image/secureboot/enroll-vars.sh OUT.fd production-cert.pem
TEMPLATE` writes it from an OVMF variables template), with the Secure
Boot firmware: `<loader readonly='yes' secure='yes' type='pflash'>`
with `OVMF_CODE_4M.secboot.fd`, `<nvram>` pointing at that file, and
`<smm state='on'/>` - the QEMU options `hack/qemu-secureboot-test.sh`
boots a signed image with on every image build. With `secure='yes'` under OVMF
2025.02 (Debian 13's `ovmf` package), a reboot with kexec fails and
the node boots through the firmware instead
([updating nodes](updates.md#with-janusctl)).

## Where it shows

- **`janusctl version`** - `Secure Boot: on`, `off`, or `none - not a
  UEFI boot`, from the node's own UEFI variables (a node of a release
  up to v2026.10.30 doesn't say).
- **The Controller** - Hypervisors › Machines: a **Secure Boot** badge
  with a shield on a machine whose firmware enforces it, a crossed-out
  shield when it's off; `secure_boot` in `GET /api/machines/{id}` - the
  node's word -, `spec.secure_boot` the setting
  ([the API](../hypervisors.md#the-api)).
- **The kernel's own line**, on every release:
  `janusctl system dmesg | grep -i "secure boot"`.

## What changes on the node

- **Updates** - nothing: a release is checked the same way before it's
  written. With kexec, only a UKI signed by Janus is jumped into; janusd
  says so (`kexec: ... (Secure Boot enforced, UKI signature verified)`).
- **Reverts and rollbacks** - the other slot boots through the firmware,
  which checks it like the first.
- **A machine made again** - a member the Controller recycles or
  replaces gets its setting: with Secure Boot when it had it from the
  Controller. One turned on by hand comes back without it - give it the
  setting first.
