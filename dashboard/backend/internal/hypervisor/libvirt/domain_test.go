package libvirt

import (
	"encoding/xml"
	"strings"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
)

func testSpec() hypervisor.MachineSpec {
	return hypervisor.MachineSpec{
		MachineID: "0123456789abcdef",
		Name:      "janus-lb<1>",
		Hardware:  hypervisor.Hardware{VCPUs: 2, MemoryMiB: 1024},
		Image:     hypervisor.Image{Name: "janus-base-a055fbb6-v2026.10.02-4.qcow2", VirtualSize: 330 << 20},
		NICs: []hypervisor.NIC{
			{Network: "lab-mgmt", MAC: "52:54:00:aa:bb:01"},
			{Network: "lab-front", MAC: "52:54:00:aa:bb:02"},
		},
	}
}

func TestDomainXML(t *testing.T) {
	x := domainXML(testSpec(), "/var/lib/libvirt/janus/disk.qcow2", "/var/lib/libvirt/janus/ci.iso", "ctl-1")

	// Well-formed, with the name escaped.
	var d struct {
		Name     string `xml:"name"`
		Metadata struct {
			Inner string `xml:",innerxml"`
		} `xml:"metadata"`
		Memory     int `xml:"memory"`
		VCPU       int `xml:"vcpu"`
		Interfaces []struct {
			Source struct {
				Network string `xml:"network,attr"`
			} `xml:"source"`
			MAC struct {
				Address string `xml:"address,attr"`
			} `xml:"mac"`
		} `xml:"devices>interface"`
		Serial struct {
			Type string    `xml:"type,attr"`
			Log  *struct{} `xml:"log"`
		} `xml:"devices>serial"`
		Channels []struct {
			Type   string `xml:"type,attr"`
			Target struct {
				Type string `xml:"type,attr"`
				Name string `xml:"name,attr"`
			} `xml:"target"`
		} `xml:"devices>channel"`
		CPU struct {
			Mode string `xml:"mode,attr"`
		} `xml:"cpu"`
	}
	if err := xml.Unmarshal([]byte(x), &d); err != nil {
		t.Fatalf("domain XML doesn't parse: %v\n%s", err, x)
	}
	if d.Name != "janus-lb<1>" || d.Memory != 1024 || d.VCPU != 2 {
		t.Errorf("name/memory/vcpu = %q/%d/%d", d.Name, d.Memory, d.VCPU)
	}
	if len(d.Interfaces) != 2 || d.Interfaces[1].Source.Network != "lab-front" || d.Interfaces[1].MAC.Address != "52:54:00:aa:bb:02" {
		t.Errorf("interfaces = %+v", d.Interfaces)
	}
	// The first boot prints the root admin credential on the console:
	// never a log file on the host.
	if d.Serial.Type != "pty" || d.Serial.Log != nil || strings.Contains(x, "<log ") {
		t.Errorf("serial console must be a pty without a log file:\n%s", x)
	}
	if !strings.Contains(x, "name='secure-boot'") || !strings.Contains(x, "machine='q35'") {
		t.Error("expected q35 with UEFI firmware features")
	}
	// The guest agent's channel, with or without the extension: the
	// qemu-guest-agent extension waits for its port
	// (/dev/virtio-ports/org.qemu.guest_agent.0) - unlike Proxmox's
	// option, harmless without an agent (#373).
	for _, agent := range []bool{false, true} {
		spec := testSpec()
		spec.GuestAgent = agent
		d.Channels = nil
		if err := xml.Unmarshal([]byte(domainXML(spec, "/d.qcow2", "/ci.iso", "ctl-1")), &d); err != nil {
			t.Fatal(err)
		}
		if len(d.Channels) != 1 || d.Channels[0].Type != "unix" || d.Channels[0].Target.Type != "virtio" || d.Channels[0].Target.Name != "org.qemu.guest_agent.0" {
			t.Errorf("guest agent %v: channels %+v", agent, d.Channels)
		}
		// The host's CPU, AES-NI and all (#372).
		if d.CPU.Mode != "host-passthrough" {
			t.Errorf("CPU mode %q", d.CPU.Mode)
		}
	}

	// The ownership tag, as DomainGetMetadata would return the element.
	if !tagMatches(d.Metadata.Inner, "ctl-1", "0123456789abcdef") {
		t.Errorf("ownership tag doesn't match: %s", d.Metadata.Inner)
	}

	files, err := domainDiskFiles(x)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0] != "/var/lib/libvirt/janus/disk.qcow2" || files[1] != "/var/lib/libvirt/janus/ci.iso" {
		t.Errorf("domainDiskFiles = %v", files)
	}
}

func TestTagMatches(t *testing.T) {
	tag := `<janus:machine xmlns:janus="` + metadataNS + `" controller="ctl-1" id="m-1"/>`
	for _, tc := range []struct {
		meta, ctl, id string
		want          bool
	}{
		{tag, "ctl-1", "m-1", true},
		{tag, "ctl-2", "m-1", false}, // another Controller's machine
		{tag, "ctl-1", "m-2", false}, // another machine of ours
		{`<machine controller="" id=""/>`, "", "", false},
		{`not xml`, "ctl-1", "m-1", false},
	} {
		if got := tagMatches(tc.meta, tc.ctl, tc.id); got != tc.want {
			t.Errorf("tagMatches(%q, %q, %q) = %v, want %v", tc.meta, tc.ctl, tc.id, got, tc.want)
		}
	}
}

func TestOwnsVolumeName(t *testing.T) {
	spec := testSpec()
	if !ownsVolumeName(diskVolumeName(spec), spec.MachineID) || !ownsVolumeName(ciDataVolumeName(spec), spec.MachineID) {
		t.Error("the machine's own volumes not recognized")
	}
	for _, v := range []string{"janus-lb.qcow2", "debian-13.qcow2", spec.Image.Name, "janus-lb-fedcba98.qcow2"} {
		if ownsVolumeName(v, spec.MachineID) {
			t.Errorf("%s recognized as the machine's", v)
		}
	}
}

func TestUUIDRoundTrip(t *testing.T) {
	const s = "6f1c7d2e-1b8a-4c3d-9e0f-a1b2c3d4e5f6"
	u, err := parseUUID(s)
	if err != nil {
		t.Fatal(err)
	}
	if got := formatUUID(u); got != s {
		t.Errorf("formatUUID(parseUUID(%s)) = %s", s, got)
	}
	if _, err := parseUUID("nope"); err == nil {
		t.Error("parseUUID accepted garbage")
	}
}

// What libvirt's dumpxml gives back for a defined domain.
const dumpedDomain = `<domain type='kvm'>
  <name>janus-lb1</name>
  <uuid>6f1c7d2e-1b8a-4c3d-9e0f-a1b2c3d4e5f6</uuid>
  <metadata>
    <janus:machine xmlns:janus="https://janus.sw-servers.net/xmlns/libvirt/machine/1" controller="ctl-1" id="0123456789abcdef"/>
  </metadata>
  <memory unit='KiB'>1048576</memory>
  <currentMemory unit='KiB'>1048576</currentMemory>
  <vcpu placement='static'>2</vcpu>
  <os firmware='efi'>
    <type arch='x86_64' machine='pc-q35-10.0'>hvm</type>
  </os>
  <devices>
    <interface type='network'>
      <mac address='52:54:00:aa:bb:01'/>
      <source network='lab-mgmt'/>
      <model type='virtio'/>
      <address type='pci' domain='0x0000' bus='0x01' slot='0x00' function='0x0'/>
    </interface>
    <interface type='network'>
      <mac address='52:54:00:aa:bb:02'/>
      <source network='lab-front'/>
      <model type='virtio'/>
      <address type='pci' domain='0x0000' bus='0x02' slot='0x00' function='0x0'/>
    </interface>
    <serial type='pty'>
      <target type='isa-serial' port='0'/>
    </serial>
  </devices>
</domain>`

func TestReconfigureXML(t *testing.T) {
	out, err := reconfigureXML(dumpedDomain, hypervisor.Hardware{VCPUs: 2, MemoryMiB: 1024}, []hypervisor.NIC{
		{Network: "lab-backend", MAC: "52:54:00:AA:BB:02"}, // moved, its MAC in another case
		{Network: "lab-mgmt", MAC: "52:54:00:aa:bb:03"},    // added
	})
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Interfaces []struct {
			MAC struct {
				Address string `xml:"address,attr"`
			} `xml:"mac"`
			Source struct {
				Network string `xml:"network,attr"`
			} `xml:"source"`
			Address *struct{} `xml:"address"`
		} `xml:"devices>interface"`
		Serial *struct{} `xml:"devices>serial"`
	}
	if err := xml.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(d.Interfaces) != 2 {
		t.Fatalf("%d interfaces:\n%s", len(d.Interfaces), out)
	}
	moved, added := d.Interfaces[0], d.Interfaces[1]
	if moved.MAC.Address != "52:54:00:aa:bb:02" || moved.Source.Network != "lab-backend" || moved.Address == nil {
		t.Errorf("moved interface: %+v (its PCI address must stay)", moved)
	}
	if added.MAC.Address != "52:54:00:aa:bb:03" || added.Source.Network != "lab-mgmt" || added.Address != nil {
		t.Errorf("added interface: %+v", added)
	}
	if d.Serial == nil || strings.Contains(out, "52:54:00:aa:bb:01") {
		t.Errorf("removed interface left, or another device lost:\n%s", out)
	}
}

func TestHardwareXMLFixed(t *testing.T) {
	out, err := hardwareXML(dumpedDomain, hypervisor.Hardware{VCPUs: 4, MemoryMiB: 2048})
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Memory        *int `xml:"memory"`
		CurrentMemory *int `xml:"currentMemory"`
		VCPU          struct {
			N         int    `xml:",chardata"`
			Placement string `xml:"placement,attr"`
		} `xml:"vcpu"`
		Metadata struct {
			Inner string `xml:",innerxml"`
		} `xml:"metadata"`
	}
	if err := xml.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// <currentMemory> goes: libvirt sets it to the memory again.
	if d.Memory == nil || *d.Memory != 2048 || d.CurrentMemory != nil || d.VCPU.N != 4 || d.VCPU.Placement != "static" {
		t.Errorf("resized to %+v:\n%s", d, out)
	}
	if !tagMatches(d.Metadata.Inner, "ctl-1", "0123456789abcdef") {
		t.Error("the ownership tag was lost")
	}
	if _, err := hardwareXML("<domain/>", hypervisor.Hardware{VCPUs: 1, MemoryMiB: 512}); err == nil {
		t.Error("a definition without memory/vcpu accepted")
	}
}

// A machine just defined runs the firmware libvirt chose alone, without
// its store - the plain OVMF code only, never a Secure Boot or
// confidential-computing build, nor a combined code+variables image.
func TestStatelessXML(t *testing.T) {
	// What Debian 13's libvirt 11.3 makes of domainXML's <os> (a lab host).
	defined := func(loader string) string {
		return `<domain type='kvm'>
  <name>janus-lb-1</name>
  <uuid>0e9227af-dcdc-44b6-b920-b2da5f47acfc</uuid>
  <os firmware='efi'>
    <type arch='x86_64' machine='pc-q35-10.0'>hvm</type>
    <firmware>
      <feature enabled='no' name='enrolled-keys'/>
      <feature enabled='no' name='secure-boot'/>
    </firmware>
    <loader readonly='yes' type='pflash' format='raw'>` + loader + `</loader>
    <nvram template='/usr/share/OVMF/OVMF_VARS_4M.fd' templateFormat='raw' format='raw'>/var/lib/libvirt/qemu/nvram/janus-lb-1_VARS.fd</nvram>
    <boot dev='hd'/>
  </os>
  <features>
    <acpi/>
  </features>
</domain>
`
	}
	got, ok := statelessXML(defined("/usr/share/OVMF/OVMF_CODE_4M.fd"))
	want := `<domain type='kvm'>
  <name>janus-lb-1</name>
  <uuid>0e9227af-dcdc-44b6-b920-b2da5f47acfc</uuid>
  <os>
    <type arch='x86_64' machine='pc-q35-10.0'>hvm</type>
    <loader readonly='yes' type='pflash' stateless='yes'>/usr/share/OVMF/OVMF_CODE_4M.fd</loader>
    <boot dev='hd'/>
  </os>
  <features>
    <acpi/>
  </features>
</domain>
`
	if !ok || got != want {
		t.Errorf("stateless (%v):\n%s", ok, got)
	}
	// An <nvram/> without a path, as some libvirt versions write it.
	if got, ok := statelessXML(strings.Replace(defined("/usr/share/OVMF/OVMF_CODE_4M.fd"), "<nvram template='/usr/share/OVMF/OVMF_VARS_4M.fd' templateFormat='raw' format='raw'>/var/lib/libvirt/qemu/nvram/janus-lb-1_VARS.fd</nvram>", "<nvram template='/usr/share/OVMF/OVMF_VARS_4M.fd'/>", 1)); !ok || got != want {
		t.Errorf("an empty <nvram/> (%v):\n%s", ok, got)
	}
	for _, loader := range []string{"/usr/share/OVMF/OVMF_CODE_4M.secboot.fd", "/usr/share/OVMF/OVMF_CODE_4M.ms.fd", "/usr/share/qemu/OVMF.fd", "/usr/share/edk2/ovmf/OVMF.amdsev.fd"} {
		if _, ok := statelessXML(defined(loader)); ok {
			t.Errorf("%s made stateless", loader)
		}
	}
	if _, ok := statelessXML("<domain><os firmware='efi'><type>hvm</type></os></domain>"); ok {
		t.Error("made stateless without a loader")
	}
	for path, want := range map[string]bool{
		"/usr/share/OVMF/OVMF_CODE_4M.fd":             true,
		"/usr/share/edk2/ovmf/OVMF_CODE.fd":           true,
		"/usr/share/edk2/x64/OVMF_CODE.4m.fd":         true,
		"/usr/share/edk2/x64/OVMF_CODE.secboot.4m.fd": false,
		"/usr/share/OVMF/OVMF_CODE_4M.snakeoil.fd":    false,
		"/usr/share/edk2/ovmf/OVMF.inteltdx.fd":       false,
		"/usr/share/qemu/OVMF.fd":                     false,
	} {
		if plainCode(path) != want {
			t.Errorf("plainCode(%s) = %v", path, !want)
		}
	}
	// domainXML leaves the firmware to libvirt: Create makes it stateless.
	if x := domainXML(testSpec(), "/disk.qcow2", "/ci.iso", "ctl-1"); !strings.Contains(x, "<os firmware='efi'>") || strings.Contains(x, "stateless") {
		t.Errorf("domainXML's firmware:\n%s", x)
	}
}

// Secure Boot: a new machine asks libvirt for a Secure Boot firmware
// with SMM; read back, it runs that firmware's 4 MiB code without the
// flash locked to SMM and with its own store - a firmware without
// Secure Boot, or not the 4 MiB build, is refused. Turned on or off
// later, the definition asks again, keeping its type and boot order.
func TestSecureBootXML(t *testing.T) {
	spec := testSpec()
	spec.SecureBootVars = []byte{1}
	x := domainXML(spec, "/d.qcow2", "/ci.iso", "ctl-1")
	if !strings.Contains(x, "<feature enabled='yes' name='secure-boot'/>") || !strings.Contains(x, "<feature enabled='no' name='enrolled-keys'/>") || !strings.Contains(x, "<smm state='on'/>") {
		t.Errorf("a Secure Boot machine's request:\n%s", x)
	}
	if x := domainXML(testSpec(), "/d.qcow2", "/ci.iso", "ctl-1"); strings.Contains(x, "smm") || !strings.Contains(x, "<feature enabled='no' name='secure-boot'/>") {
		t.Errorf("a plain machine's request:\n%s", x)
	}

	// What Debian 13's libvirt 11.3 makes of that request.
	defined := func(loader string) string {
		return `<domain type='kvm'>
  <name>janus-lb-1</name>
  <os firmware='efi'>
    <type arch='x86_64' machine='pc-q35-10.0'>hvm</type>
    <firmware>
      <feature enabled='no' name='enrolled-keys'/>
      <feature enabled='yes' name='secure-boot'/>
    </firmware>
    <loader readonly='yes' secure='yes' type='pflash' format='raw'>` + loader + `</loader>
    <nvram template='/usr/share/OVMF/OVMF_VARS_4M.fd' templateFormat='raw' format='raw'>/var/lib/libvirt/qemu/nvram/janus-lb-1_VARS.fd</nvram>
    <boot dev='hd'/>
  </os>
  <features>
    <acpi/>
    <apic/>
    <smm state='on'/>
  </features>
</domain>
`
	}
	got, err := secureBootXML(defined("/usr/share/OVMF/OVMF_CODE_4M.secboot.fd"), "/var/lib/libvirt/janus/janus-lb-1-01234567-nvram.fd")
	want := `<domain type='kvm'>
  <name>janus-lb-1</name>
  <os>
    <type arch='x86_64' machine='pc-q35-10.0'>hvm</type>
    <loader readonly='yes' secure='no' type='pflash'>/usr/share/OVMF/OVMF_CODE_4M.secboot.fd</loader>
    <nvram>/var/lib/libvirt/janus/janus-lb-1-01234567-nvram.fd</nvram>
    <boot dev='hd'/>
  </os>
  <features>
    <acpi/>
    <apic/>
    <smm state='on'/>
  </features>
</domain>
`
	if err != nil || got != want {
		t.Errorf("secureBootXML (%v):\n%s", err, got)
	}
	files, err := domainDiskFiles(got)
	if err != nil || len(files) != 1 || files[0] != "/var/lib/libvirt/janus/janus-lb-1-01234567-nvram.fd" {
		t.Errorf("its store among its files: %v %v", files, err)
	}
	for loader, why := range map[string]string{
		"/usr/share/OVMF/OVMF_CODE_4M.fd":                 "has no Secure Boot",
		"/usr/share/OVMF/OVMF_CODE.secboot.fd":            "4 MiB",
		"/usr/share/edk2/ovmf/OVMF_CODE.secboot.fd":       "4 MiB",
		"/usr/share/edk2/x64/OVMF_CODE.secboot.4m.fd":     "",
		"/usr/share/OVMF/OVMF_CODE_4M.ms.fd":              "",
		"/usr/share/edk2/ovmf/OVMF_CODE_4M.secboot.qcow2": "raw",
	} {
		_, err := secureBootXML(defined(loader), "/nv.fd")
		if (why == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), why)) {
			t.Errorf("%s: %v", loader, err)
		}
	}
	if _, err := secureBootXML(strings.Replace(defined("/usr/share/OVMF/OVMF_CODE_4M.secboot.fd"), " secure='yes'", "", 1), "/nv.fd"); err == nil {
		t.Error("a loader libvirt didn't mark secure accepted")
	}
	if _, err := secureBootXML(strings.Replace(defined("/usr/share/OVMF/OVMF_CODE_4M.secboot.fd"), "    <smm state='on'/>\n", "", 1), "/nv.fd"); err == nil {
		t.Error("accepted without SMM")
	}

	// A stateless machine turned on, then back off: libvirt chooses
	// again, its type and boot order kept, SMM added once.
	stateless := `<domain type='kvm'>
  <name>janus-lb-1</name>
  <os>
    <type arch='x86_64' machine='pc-q35-10.0'>hvm</type>
    <loader readonly='yes' type='pflash' stateless='yes'>/usr/share/OVMF/OVMF_CODE_4M.fd</loader>
    <boot dev='hd'/>
  </os>
  <features>
    <acpi/>
    <apic/>
  </features>
</domain>
`
	on, err := firmwareRequestXML(stateless, true)
	wantOn := `<domain type='kvm'>
  <name>janus-lb-1</name>
  <os firmware='efi'>
    <type arch='x86_64' machine='pc-q35-10.0'>hvm</type>
    <firmware>
      <feature enabled='yes' name='secure-boot'/>
      <feature enabled='no' name='enrolled-keys'/>
    </firmware>
    <boot dev='hd'/>
  </os>
  <features>
    <acpi/>
    <apic/>
    <smm state='on'/>
  </features>
</domain>
`
	if err != nil || on != wantOn {
		t.Errorf("firmwareRequestXML on (%v):\n%s", err, on)
	}
	if again, err := firmwareRequestXML(want, true); err != nil || strings.Count(again, "<smm") != 1 || strings.Contains(again, "nvram") || strings.Contains(again, "<loader") {
		t.Errorf("asked again (%v):\n%s", err, again)
	}
	off, err := firmwareRequestXML(want, false)
	if err != nil || !strings.Contains(off, "<feature enabled='no' name='secure-boot'/>") || strings.Contains(off, "nvram") || strings.Contains(off, "<loader") || !strings.Contains(off, "<boot dev='hd'/>") {
		t.Errorf("firmwareRequestXML off (%v):\n%s", err, off)
	}
	if _, err := firmwareRequestXML("<domain><features/></domain>", true); err == nil {
		t.Error("no <os> accepted")
	}
	if !ownsVolumeName(nvramVolumeName("janus-lb-1", "0123456789abcdef"), "0123456789abcdef") || ownsVolumeName(nvramVolumeName("janus-lb-1", "0123456789abcdef"), "fedcba9876543210") {
		t.Error("ownsVolumeName of the store")
	}
}
