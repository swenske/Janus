package libvirt

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
)

// metadataNS is the namespace of the ownership tag every virtual
// machine the Controller creates carries in its <metadata>.
const metadataNS = "https://janus.sw-servers.net/xmlns/libvirt/machine/1"

// ownerTag is that tag: the Controller's ID and the machine's.
type ownerTag struct {
	XMLName    xml.Name `xml:"machine"`
	Controller string   `xml:"controller,attr"`
	ID         string   `xml:"id,attr"`
}

// tagMatches reports whether a domain's ownership tag (its <metadata>
// element in metadataNS, as libvirt returns it) names this Controller
// and this machine. Both IDs must be non-empty.
func tagMatches(meta, controllerID, machineID string) bool {
	var t ownerTag
	if err := xml.Unmarshal([]byte(meta), &t); err != nil {
		return false
	}
	return controllerID != "" && machineID != "" && t.Controller == controllerID && t.ID == machineID
}

func esc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// diskVolumeName and ciDataVolumeName carry the machine's ID, so a
// volume is only ever recognized as a machine's when its name says so.
func diskVolumeName(spec hypervisor.MachineSpec) string {
	return fmt.Sprintf("%s-%s.qcow2", spec.Name, shortID(spec.MachineID))
}

func ciDataVolumeName(spec hypervisor.MachineSpec) string {
	return fmt.Sprintf("%s-%s-cidata.iso", spec.Name, shortID(spec.MachineID))
}

// nvramVolumeName is the volume holding a machine's UEFI variables
// while it has Secure Boot on.
func nvramVolumeName(name, machineID string) string {
	return fmt.Sprintf("%s-%s-nvram.fd", name, shortID(machineID))
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// ownsVolumeName reports whether a volume name is one CreateMachine
// made for machineID.
func ownsVolumeName(name, machineID string) bool {
	short := "-" + shortID(machineID)
	return strings.Contains(name, short+".") || strings.Contains(name, short+"-cidata.") || strings.Contains(name, short+"-nvram.")
}

func volumeXML(name string, capacity uint64, format string) string {
	return fmt.Sprintf(`<volume>
  <name>%s</name>
  <capacity unit='bytes'>%d</capacity>
  <target>
    <format type='%s'/>
  </target>
</volume>
`, esc(name), capacity, format)
}

// domainXML is a Janus node's virtual machine, its disks at diskPath and
// ciPath (the pool's volumes - as plain files: libvirt hands a file
// disk's ownership to QEMU at start, which it didn't do on Debian 13's
// libvirt 11.3 for a type='volume' disk): q35 with UEFI (Secure
// Boot off unless spec.SecureBootVars - docs/guide/secure-boot.md), the
// disk on virtio, the NoCloud volume as a
// SATA CD-ROM (the node scans sr*), virtio NICs, and a serial console
// on a pty only - deliberately never logged to a file on the host: a
// node shows its pairing code there (and one from before the code
// printed its root admin credential). The
// qemu-guest-agent channel is harmless without that extension. A
// scalable machine's size is in size.go.
//
// UEFI by libvirt's choice of firmware (firmware='efi'), with a variable
// store; Create then makes the machine run that firmware's code alone,
// without the store, before its first start (statelessXML) - or, with
// Secure Boot (spec.SecureBootVars), asks for a Secure Boot build and
// SMM, then gives it the machine's own store (secureBootXML).
func domainXML(spec hypervisor.MachineSpec, diskPath, ciPath, controllerID string) string {
	var nics strings.Builder
	for _, n := range spec.NICs {
		fmt.Fprintf(&nics, `    <interface type='network'>
      <source network='%s'/>
      <mac address='%s'/>
      <model type='virtio'/>
    </interface>
`, esc(n.Network), esc(n.MAC))
	}
	os := osRequest("    <type arch='x86_64' machine='q35'>hvm</type>\n", "    <boot dev='hd'/>\n", spec.SecureBootVars != nil)
	smm := ""
	if spec.SecureBootVars != nil {
		smm = "\n    <smm state='on'/>"
	}
	return fmt.Sprintf(`<domain type='kvm'>
  <name>%s</name>
  <metadata>
    <janus:machine xmlns:janus='%s' controller='%s' id='%s'/>
  </metadata>
%s%s
  <features>
    <acpi/>
    <apic/>%s
  </features>
%s  <clock offset='utc'/>
  <on_poweroff>destroy</on_poweroff>
  <on_reboot>restart</on_reboot>
  <on_crash>restart</on_crash>
  <devices>
    <disk type='file' device='disk'>
      <driver name='qemu' type='qcow2' discard='unmap'/>
      <source file='%s'/>
      <target dev='vda' bus='virtio'/>
    </disk>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <source file='%s'/>
      <target dev='sda' bus='sata'/>
      <readonly/>
    </disk>
%s    <serial type='pty'>
      <target port='0'/>
    </serial>
    <console type='pty'>
      <target type='serial' port='0'/>
    </console>
    <channel type='unix'>
      <target type='virtio' name='org.qemu.guest_agent.0'/>
    </channel>
    <video>
      <model type='vga'/>
    </video>
    <memballoon model='none'/>
%s  </devices>
</domain>
`, esc(spec.Name), metadataNS, esc(controllerID), esc(spec.MachineID),
		sizeXML(spec.Hardware), os, smm, cpuXML(spec.Hardware),
		esc(diskPath), esc(ciPath),
		nics.String(), virtioMemXML(spec.Hardware))
}

// domainDiskFiles lists the files a domain's disks use, and its
// variable store's - read back from the hypervisor, so destroying a
// machine only deletes volumes it really has.
func domainDiskFiles(domXML string) ([]string, error) {
	var d struct {
		Disks []struct {
			Source struct {
				File string `xml:"file,attr"`
			} `xml:"source"`
		} `xml:"devices>disk"`
		NVRAM string `xml:"os>nvram"`
	}
	if err := xml.Unmarshal([]byte(domXML), &d); err != nil {
		return nil, err
	}
	var out []string
	for _, disk := range d.Disks {
		if disk.Source.File != "" {
			out = append(out, disk.Source.File)
		}
	}
	if f := strings.TrimSpace(d.NVRAM); f != "" {
		out = append(out, f)
	}
	return out, nil
}

var (
	interfaceRe = regexp.MustCompile(`(?s)[ \t]*<interface type='network'>.*?</interface>\n?`)
	ifaceMACRe  = regexp.MustCompile(`<mac address='([^']+)'`)
	ifaceSrcRe  = regexp.MustCompile(`<source network='[^']*'`)
)

// reconfigureXML sets a domain definition's size, maxima and network
// interfaces, leaving the rest - the ownership tag, the devices' PCI
// addresses - as libvirt wrote it. An added interface gets its address
// when libvirt defines the domain.
func reconfigureXML(domXML string, hw hypervisor.Hardware, nics []hypervisor.NIC) (string, error) {
	out, err := hardwareXML(domXML, hw)
	if err != nil {
		return "", err
	}
	want := map[string]hypervisor.NIC{}
	for _, n := range nics {
		want[strings.ToLower(n.MAC)] = n
	}
	present := map[string]bool{}
	out = interfaceRe.ReplaceAllStringFunc(out, func(block string) string {
		m := ifaceMACRe.FindStringSubmatch(block)
		if m == nil {
			return block
		}
		mac := strings.ToLower(m[1])
		n, ok := want[mac]
		if !ok {
			return "" // removed
		}
		present[mac] = true
		return ifaceSrcRe.ReplaceAllString(block, "<source network='"+esc(n.Network)+"'")
	})
	var added strings.Builder
	for _, n := range nics {
		if present[strings.ToLower(n.MAC)] {
			continue
		}
		fmt.Fprintf(&added, "    <interface type='network'>\n      <mac address='%s'/>\n      <source network='%s'/>\n      <model type='virtio'/>\n    </interface>\n", esc(n.MAC), esc(n.Network))
	}
	if added.Len() > 0 {
		i := strings.LastIndex(out, "</devices>")
		if i < 0 {
			return "", fmt.Errorf("no <devices> in the domain's definition")
		}
		out = out[:i] + added.String() + "  " + out[i:]
	}
	return out, nil
}

// statelessXML is a defined machine's inactive definition, its firmware
// libvirt's choice (firmware='efi'), made to run that firmware's code
// alone, read-only and **without a variable store** - Janus never uses
// UEFI variables, and OVMF's store fills up with the console variables it
// writes at every boot, about 6 KB, then is compacted through QEMU's
// emulated flash: one firmware reboot in about 40 took 30-40 s more
// (docs/guide/updates.md). Read back rather than asked for: the host's
// domain capabilities, which list the firmware images, need the
// connect.write the polkit rules of docs/hypervisors.md don't grant - and
// must not, it also suspends the host (v2026.10.25-3's lab: its machines
// kept their store). false: libvirt chose no plain code (plainCode) -
// the definition stays as it is, with its store.
func statelessXML(domXML string) (string, bool) {
	m := loaderRe.FindStringSubmatch(domXML)
	if m == nil || !plainCode(m[1]) {
		return "", false
	}
	out := strings.Replace(domXML, "<os firmware='efi'>", "<os>", 1)
	out = osFirmwareRe.ReplaceAllString(out, "")
	out = nvramRe.ReplaceAllString(out, "")
	out = loaderRe.ReplaceAllString(out, "<loader readonly='yes' type='pflash' stateless='yes'>$1</loader>")
	return out, true
}

var (
	loaderRe     = regexp.MustCompile(`<loader[^>]*>([^<]+)</loader>`)
	osFirmwareRe = regexp.MustCompile(`(?s)\n\s*<firmware>.*?</firmware>`)
	nvramRe      = regexp.MustCompile(`(?s)\n\s*<nvram[^>]*(/>|>.*?</nvram>)`)
	osBlockRe    = regexp.MustCompile(`(?s)  <os[ >].*?</os>`)
	osLineRe     = regexp.MustCompile(`(?m)^[ \t]*<(type|boot|bootmenu|smbios|bios)[ >/].*\n`)
	smmRe        = regexp.MustCompile(`<smm[ /][^>]*>`)
	featuresRe   = regexp.MustCompile(`(?s)\n([ \t]*)</features>`)
)

// osRequest is an <os> asking libvirt to choose a UEFI firmware
// (firmware='efi'): a Secure Boot build without Microsoft's keys when
// secureBoot, the plain one otherwise - lines, its <type> and boot
// lines, kept as they are.
func osRequest(typeLine, lines string, secureBoot bool) string {
	sb := "no"
	if secureBoot {
		sb = "yes"
	}
	return "  <os firmware='efi'>\n" + typeLine + `    <firmware>
      <feature enabled='` + sb + `' name='secure-boot'/>
      <feature enabled='no' name='enrolled-keys'/>
    </firmware>
` + lines + "  </os>"
}

// firmwareRequestXML is a machine's definition asking libvirt to choose
// its firmware again (osRequest): its <os>'s loader and variable store
// left out for libvirt to fill, the rest - its type, its boot order -
// kept; with secureBoot, SMM on, which a Secure Boot build needs.
func firmwareRequestXML(domXML string, secureBoot bool) (string, error) {
	block := osBlockRe.FindString(domXML)
	if block == "" {
		return "", fmt.Errorf("no <os> in the domain's definition")
	}
	var typeLine, lines string
	for _, l := range osLineRe.FindAllString(block, -1) {
		if strings.Contains(l, "<type") {
			typeLine = l
		} else {
			lines += l
		}
	}
	if typeLine == "" {
		return "", fmt.Errorf("no <type> in the domain's <os>")
	}
	out := strings.Replace(domXML, block, osRequest(typeLine, lines, secureBoot), 1)
	if secureBoot && !smmRe.MatchString(out) {
		m := featuresRe.FindStringSubmatchIndex(out)
		if m == nil {
			return "", fmt.Errorf("no <features> in the domain's definition")
		}
		indent := out[m[2]:m[3]]
		out = out[:m[0]] + "\n" + indent + "  <smm state='on'/>" + out[m[0]:]
	}
	return out, nil
}

// secureBootXML is a machine's definition as libvirt filled it from a
// request for a Secure Boot firmware (firmware='efi', secure-boot), made
// to run that firmware's code - its 4 MiB build: the variable store
// (internal/ovmfvars) is that build's - with the machine's own store,
// nvram, a volume of the pool, and without the flash locked to SMM: on
// Debian 13's OVMF (2025.02) a kexec'd kernel crashes on a locked flash
// (docs/guide/updates.md); Secure Boot is the firmware's check either
// way, as on Proxmox VE, which never locks it. Read back rather than
// asked for, as statelessXML's. An error when libvirt chose no such
// firmware.
func secureBootXML(domXML, nvram string) (string, error) {
	m := loaderRe.FindStringSubmatch(domXML)
	if m == nil {
		return "", fmt.Errorf("the host has no UEFI firmware with Secure Boot (OVMF's secboot build, package ovmf)")
	}
	tag := domXML[strings.Index(domXML, m[0]):]
	tag = tag[:strings.Index(tag, ">")]
	code := strings.TrimSpace(m[1])
	name := strings.ToLower(code[strings.LastIndex(code, "/")+1:])
	switch {
	case !strings.Contains(tag, "secure='yes'") || plainCode(code):
		return "", fmt.Errorf("the host's UEFI firmware %s has no Secure Boot: install OVMF's secboot build (package ovmf)", code)
	case !strings.Contains(name, "4m"):
		return "", fmt.Errorf("the host's Secure Boot firmware %s isn't OVMF's 4 MiB build, whose variable store the Controller writes", code)
	case strings.HasSuffix(name, ".qcow2") || (strings.Contains(tag, "format='") && !strings.Contains(tag, "format='raw'")):
		return "", fmt.Errorf("the host's Secure Boot firmware %s isn't a raw image: the Controller writes a raw variable store", code)
	}
	out := strings.Replace(domXML, "<os firmware='efi'>", "<os>", 1)
	out = osFirmwareRe.ReplaceAllString(out, "")
	out = nvramRe.ReplaceAllString(out, "")
	out = loaderRe.ReplaceAllLiteralString(out, "<loader readonly='yes' secure='no' type='pflash'>"+esc(code)+"</loader>\n    <nvram>"+esc(nvram)+"</nvram>")
	if !smmRe.MatchString(out) {
		return "", fmt.Errorf("SMM isn't on in the domain's definition")
	}
	return out, nil
}

// plainCode is whether a UEFI firmware image is OVMF's plain code: no
// Secure Boot build (secboot, ms, snakeoil, enrolled), no
// confidential-computing one (amdsev, inteltdx), no combined
// code+variables image - its code alone runs without a store.
func plainCode(path string) bool {
	name := strings.ToLower(path[strings.LastIndex(path, "/")+1:])
	if !strings.Contains(name, "code") || !strings.HasSuffix(name, ".fd") {
		return false
	}
	for _, bad := range []string{"secboot", ".ms.", "_ms.", "snakeoil", "enrolled", "secure", "amdsev", "inteltdx", "csm"} {
		if strings.Contains(name, bad) {
			return false
		}
	}
	return true
}
