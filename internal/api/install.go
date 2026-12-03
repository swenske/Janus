package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	diskfs "github.com/diskfs/go-diskfs"
	diskpkg "github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/partition/gpt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/bootslot"
	"github.com/swenske/Janus/internal/diskimage"
	"github.com/swenske/Janus/internal/espswitch"
	"github.com/swenske/Janus/internal/events"
	"github.com/swenske/Janus/internal/logvol"
	"github.com/swenske/Janus/internal/netconfig"
	"github.com/swenske/Janus/internal/pki"
	"github.com/swenske/Janus/internal/settingscompat"
	"github.com/swenske/Janus/internal/verity"
)

// Install writes a full Janus image to a blank disk for the first
// time - partitioning it from scratch (internal/diskimage.Compute for
// the byte layout, github.com/diskfs/go-diskfs to actually write the
// GPT table and filesystems) rather than shelling out to sgdisk/mtools/
// mkfs.ext4, none of which exist on the target OS any more than they do
// at runtime for Rollback/Upgrade - and unlike those two, Install has
// no existing partition table to build on, so it can't get away with
// Rollback/Upgrade's own trick of only ever moving pre-built UKI bytes
// into place: here it has to lay out the *entire* disk itself, ESP
// filesystem included. It still never builds a UKI, though -
// req.Source.Reference is a local release bundle directory (the same
// shape Upgrade's is: rootfs.squashfs/rootfs.verity/uki-a.efi/
// uki-b.efi, see image/release/assemble.sh), and both slots' UKIs come
// from there pre-built, exactly like Upgrade's does for its one target
// slot.
//
// Both A/B slots get identical content - there's no "other slot" to
// leave untouched yet, the same starting point image/disk/assemble.sh
// itself produces at build time. Slot A is made active by default
// (written to \EFI\BOOT\<espswitch.BootFilename>); nothing here reboots anything -
// the disk Install just wrote isn't necessarily the one this node
// booted from (see req.Disk's own field comment - it's a caller-chosen
// target), so getting a machine to actually boot from it is the
// caller/operator's job.
//
// Refuses two disks: one that already looks like a Janus install
// (an existing GPT with a recognizable partition name - "use Upgrade/
// Rollback instead" per the proto's own doc comment), and the disk this
// node is itself currently booted from (repartitioning that out from
// under a running system would be catastrophic, and it's Upgrade's
// territory anyway).
func (l *Lifecycle) Install(req *janusv1alpha1.InstallRequest, stream janusv1alpha1.LifecycleService_InstallServer) error {
	diskPath := req.GetDisk()
	if diskPath == "" {
		return status.Errorf(codes.InvalidArgument, "disk is required")
	}
	bundleDir := req.GetSource().GetReference()
	if bundleDir == "" {
		return status.Errorf(codes.InvalidArgument, "source.reference is required - a local release bundle directory (see image/release/assemble.sh); real OCI/HTTPS distribution isn't implemented yet")
	}
	if req.GetRegistrationToken() != "" && req.GetControllerAddress() == "" {
		return status.Errorf(codes.InvalidArgument, "registration_token needs controller_address: it's presented to that Controller")
	}
	if req.GetControllerAddress() != "" && len(req.GetControllerCaCert()) == 0 {
		return status.Errorf(codes.InvalidArgument, "controller_ca_cert is required whenever controller_address is set - the node has to already know which CA to trust before it ever dials the Controller")
	}

	if nc := req.GetNetworkConfig(); nc != nil {
		if err := netconfig.Validate(nc); err != nil {
			return status.Errorf(codes.InvalidArgument, "network_config: %v", err)
		}
	}
	if len(req.GetFleetRootCert()) > 0 || len(req.GetFleetBundle()) > 0 {
		if _, err := pki.CheckFleet(req.GetFleetRootCert(), req.GetFleetBundle()); err != nil {
			return status.Errorf(codes.InvalidArgument, "fleet_root_cert, fleet_bundle: %v", err)
		}
	}

	send := func(stage string, progress float64, message string) error {
		return stream.Send(&janusv1alpha1.InstallResponse{Stage: stage, Progress: progress, Message: message})
	}

	if err := send("verifying", 0.05, fmt.Sprintf("checking %s and reading release bundle at %s", diskPath, bundleDir)); err != nil {
		return err
	}

	if err := refuseIfCurrentBootDisk(diskPath); err != nil {
		return err
	}

	verityPath := filepath.Join(bundleDir, "rootfs.verity")
	hashTree, err := fetchBundleFile(stream.Context(), bundleDir, "rootfs.verity", diskimage.HashMB<<20)
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "read %s: %v", verityPath, err)
	}
	ukiAPath := filepath.Join(bundleDir, "uki-a.efi")
	ukiA, err := fetchBundleFile(stream.Context(), bundleDir, "uki-a.efi", uploadMaxUKIBytes)
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "read %s: %v", ukiAPath, err)
	}
	ukiBPath := filepath.Join(bundleDir, "uki-b.efi")
	ukiB, err := fetchBundleFile(stream.Context(), bundleDir, "uki-b.efi", uploadMaxUKIBytes)
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "read %s: %v", ukiBPath, err)
	}
	// Both slots' UKIs get written, so both must be trusted - checked
	// before the disk is touched (see checkUKISignature).
	var signature string
	for _, u := range []struct {
		name string
		data []byte
	}{{"uki-a.efi", ukiA}, {"uki-b.efi", ukiB}} {
		if signature, err = checkUKISignature(req.GetSource(), u.name, u.data); err != nil {
			return err
		}
	}
	if err := send("verifying", 0.1, "uki-a.efi, uki-b.efi: "+signature); err != nil {
		return err
	}

	// Both slots get the same root filesystem: it must be the one each
	// UKI's table pins, or the installed disk wouldn't boot from that
	// slot (see checkHashTree) - checked from the bundle, streamed,
	// before the disk is touched.
	squashfsPath := filepath.Join(bundleDir, "rootfs.squashfs")
	var vt *verity.Table
	var tree *verity.Tree
	for _, u := range []struct {
		name string
		data []byte
	}{{"uki-a.efi", ukiA}, {"uki-b.efi", ukiB}} {
		t, err := ukiVerityTable(u.name, u.data)
		if err != nil {
			return err
		}
		if tree, err = checkHashTree(t, u.name, hashTree, nothingWritten); err != nil {
			return err
		}
		if vt != nil && (vt.DataBytes() != t.DataBytes() || !bytes.Equal(vt.RootDigest, t.RootDigest)) {
			return status.Errorf(codes.FailedPrecondition, "uki-a.efi and uki-b.efi boot different root filesystems: they aren't from the same build")
		}
		vt = t
	}
	if vt.DataBytes() > diskimage.DataMB<<20 {
		return status.Errorf(codes.FailedPrecondition, "%s is %s, bigger than the %d MiB slots Install makes", squashfsPath, mib(vt.DataBytes()), diskimage.DataMB)
	}
	data, err := openBundleData(stream.Context(), bundleDir, "", "")
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "read %s: %v", squashfsPath, err)
	}
	defer data.Close()
	sum := sha256.New()
	if _, err := vt.Copy(io.Discard, io.TeeReader(data, sum), tree); err != nil {
		return notTheUKIs("rootfs.squashfs", err, "uki-a.efi", nothingWritten)
	}
	if want := req.GetSource().GetSha256(); want != "" {
		if got := hex.EncodeToString(sum.Sum(nil)); got != want {
			return status.Errorf(codes.FailedPrecondition, "%s sha256 %s doesn't match requested %s", squashfsPath, got, want)
		}
	}
	if err := send("verifying", 0.12, fmt.Sprintf("rootfs.squashfs, rootfs.verity: the ones uki-a.efi and uki-b.efi pin (root hash %x…)", vt.RootDigest[:6])); err != nil {
		return err
	}
	// Its kernel must drive the machine the disk will boot.
	image, imageErr := readSlotImage(squashfsPath)
	hardware, err := l.checkHardware(req.GetSource(), image, diskPath)
	if err != nil {
		return err
	}
	if hardware != "" {
		if err := send("verifying", 0.13, "rootfs.squashfs: "+hardware); err != nil {
			return err
		}
	}
	// Its janusd must read the network configuration given, written
	// onto the new STATE.
	if nc := req.GetNetworkConfig(); nc != nil {
		u := settingsUse{used: map[string][]string{"network": settingscompat.ProtoUsed(nc.ProtoReflect())}, whose: "network_config sets", act: "install it", acting: "installing it"}
		note, err := checkSettings(u, image, imageErr, req.GetSource().GetAllowSettingsLoss())
		if err != nil {
			return status.Errorf(codes.FailedPrecondition, "rootfs.squashfs is %v", err)
		}
		if note != "" {
			if err := send("verifying", 0.14, "rootfs.squashfs is "+note); err != nil {
				return err
			}
		}
	}

	disk, err := diskfs.Open(diskPath, diskfs.WithOpenMode(diskfs.ReadWrite))
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "open disk %s: %v", diskPath, err)
	}

	if err := refuseIfAlreadyInstalled(disk, diskPath); err != nil {
		return err
	}

	logsMB := int64(req.GetLogsSizeMb())
	switch {
	case logsMB == 0:
		logsMB = diskimage.DefaultLogsMB(disk.Size)
	case logsMB < 0:
		logsMB = 0
	}
	layout, err := diskimage.ComputeWithLogs(disk.Size, logsMB)
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "%s: %v", diskPath, err)
	}

	if err := send("partitioning", 0.15, fmt.Sprintf("writing GPT partition table to %s", diskPath)); err != nil {
		return err
	}
	table := &gpt.Table{
		ProtectiveMBR: true,
		Partitions: []*gpt.Partition{
			{Index: 1, Start: layout.ESPStart, End: layout.ESPEnd, Type: gpt.EFISystemPartition, Name: "ESP"},
			{Index: 2, Start: layout.ADataStart, End: layout.ADataEnd, Type: gpt.LinuxFilesystem, Name: "BOOT-A-DATA"},
			{Index: 3, Start: layout.AHashStart, End: layout.AHashEnd, Type: gpt.LinuxFilesystem, Name: "BOOT-A-HASH"},
			{Index: 4, Start: layout.BDataStart, End: layout.BDataEnd, Type: gpt.LinuxFilesystem, Name: "BOOT-B-DATA"},
			{Index: 5, Start: layout.BHashStart, End: layout.BHashEnd, Type: gpt.LinuxFilesystem, Name: "BOOT-B-HASH"},
			{Index: 6, Start: layout.StateStart, End: layout.StateEnd, Type: gpt.LinuxFilesystem, Name: "STATE"},
		},
	}
	if layout.HasLogs() {
		table.Partitions = append(table.Partitions, &gpt.Partition{Index: 7, Start: layout.LogsStart, End: layout.LogsEnd, Type: gpt.LinuxFilesystem, Name: bootslot.LogsPartName})
	}
	if err := disk.Partition(table); err != nil {
		return status.Errorf(codes.Internal, "write partition table: %v", err)
	}

	if err := send("writing-data", 0.35, "writing rootfs to both A/B slots"); err != nil {
		return err
	}
	for _, start := range []uint64{layout.ADataStart, layout.BDataStart} {
		if err := writeDiskFrom(disk, start, squashfsPath); err != nil {
			return status.Errorf(codes.Internal, "write rootfs.squashfs at sector %d: %v", start, err)
		}
	}
	for _, start := range []uint64{layout.AHashStart, layout.BHashStart} {
		if err := writeDiskAt(disk, start, hashTree); err != nil {
			return status.Errorf(codes.Internal, "write rootfs.verity at sector %d: %v", start, err)
		}
	}

	if layout.HasLogs() {
		// A fresh volume: a reused disk's old logs never show.
		w, err := disk.Backend.Writable()
		if err == nil {
			err = logvol.Format(w, int64(layout.LogsStart)*diskimage.SectorSize, int64(layout.LogsEnd-layout.LogsStart+1)*diskimage.SectorSize)
		}
		if err != nil {
			return status.Errorf(codes.Internal, "format the LOGS partition: %v", err)
		}
	}

	if err := send("formatting-state", 0.6, "creating the persistent STATE filesystem"); err != nil {
		return err
	}
	stateFS, err := disk.CreateFilesystem(diskpkg.FilesystemSpec{Partition: 6, FSType: filesystem.TypeExt4, VolumeLabel: "janus-state"})
	if err != nil {
		return status.Errorf(codes.Internal, "create STATE filesystem: %v", err)
	}
	if err := writeControllerConfig(stateFS, req); err != nil {
		return err
	}
	if err := writeNetworkConfig(stateFS, req.GetNetworkConfig()); err != nil {
		return err
	}
	if err := writeFleet(stateFS, req.GetFleetRootCert(), req.GetFleetBundle()); err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	if err := send("writing-esp", 0.8, "building the ESP"); err != nil {
		return err
	}
	espFS, err := disk.CreateFilesystem(diskpkg.FilesystemSpec{Partition: 1, FSType: filesystem.TypeFat32, VolumeLabel: "ESP"})
	if err != nil {
		return status.Errorf(codes.Internal, "create ESP filesystem: %v", err)
	}
	if err := espFS.Mkdir("/EFI/BOOT"); err != nil {
		return status.Errorf(codes.Internal, "mkdir /EFI/BOOT: %v", err)
	}
	if err := espFS.Mkdir("/JANUS"); err != nil {
		return status.Errorf(codes.Internal, "mkdir /JANUS: %v", err)
	}
	if err := writeFSFile(espFS, "/JANUS/UKI-A.EFI", ukiA); err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}
	if err := writeFSFile(espFS, "/JANUS/UKI-B.EFI", ukiB); err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}
	// Slot A active by default - the same starting point image/disk/
	// assemble.sh's own default ACTIVE_SLOT produces. Uses
	// espswitch.BootFilename (BOOTX64.EFI/BOOTAA64.EFI, chosen by this
	// binary's own build architecture) rather than hardcoding the x86
	// name - the same fix Rollback's own espswitch.Activate already
	// needed for the identical reason.
	if err := writeFSFile(espFS, "/EFI/BOOT/"+espswitch.BootFilename, ukiA); err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}

	syscall.Sync()

	events.Publish("lifecycle.install", map[string]any{"disk": diskPath, "controller": req.GetControllerAddress(), "signature": signature})
	return send("done", 1.0, fmt.Sprintf("installed to %s (slot A active) - reboot the machine into it when ready", diskPath))
}

// refuseIfCurrentBootDisk rejects an Install targeting the disk this
// node is itself currently running from - Install is for provisioning
// a *different*, blank disk (see its own doc comment); the currently-
// active one is Upgrade/Rollback's territory. Never fails the RPC on
// its own account: if there's nothing to compare against (no /proc/
// cmdline, or a cmdline that doesn't parse as a recognized A/B boot -
// e.g. this node itself isn't running a real Janus install at all),
// there's simply nothing to refuse.
func refuseIfCurrentBootDisk(diskPath string) error {
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return nil
	}
	dataDev, ok := bootslot.DataDevice(string(cmdline))
	if !ok {
		return nil
	}
	currentDisk, ok := bootslot.WholeDisk(dataDev)
	if !ok {
		return nil
	}
	if currentDisk == filepath.Clean(diskPath) {
		return status.Errorf(codes.FailedPrecondition, "%s is the disk this node is currently booted from - Install is for provisioning a different, blank disk; use Upgrade to update this one", diskPath)
	}
	return nil
}

// refuseIfAlreadyInstalled rejects a disk that already has a partition
// carrying one of Janus's own conventional GPT names (see image/
// disk/assemble.sh) - the same signal a human running sgdisk -p would
// use to recognize one. A disk with no partition table at all (d.Table
// == nil, the common "genuinely blank" case) or some unrelated
// non-Janus layout passes through untouched: Install is a bare-
// metal provisioner and is expected to repartition whatever it's
// pointed at, same as any other OS installer - the one thing it must
// not do is destroy a disk that's already a working Janus node.
func refuseIfAlreadyInstalled(d *diskpkg.Disk, diskPath string) error {
	if d.Table == nil {
		return nil
	}
	for _, p := range d.Table.GetPartitions() {
		switch p.Label() {
		case "ESP", "BOOT-A-DATA", "BOOT-A-HASH", "BOOT-B-DATA", "BOOT-B-HASH", "STATE", bootslot.LogsPartName:
			return status.Errorf(codes.FailedPrecondition, "%s already has a %q partition - looks like an existing Janus install; use Upgrade/Rollback instead, or wipe the disk first if this is intentional", diskPath, p.Label())
		}
	}
	return nil
}

// writeDiskAt writes data starting at the given sector, straight to the
// disk's backing storage - the same raw-partition-write approach
// internal/api/lifecycle.go's Upgrade already uses (writePartitionFile)
// for an already-partitioned disk's device nodes; here there are no
// device nodes yet (the kernel hasn't re-read this partition table), so
// this writes by byte offset into the disk itself instead.
func writeDiskAt(d *diskpkg.Disk, startSector uint64, data []byte) error {
	w, err := d.Backend.Writable()
	if err != nil {
		return err
	}
	_, err = w.WriteAt(data, int64(startSector)*diskimage.SectorSize)
	return err
}

// writeDiskFrom is writeDiskAt for a file, streamed: a slot's worth of
// root filesystem is never held in memory.
func writeDiskFrom(d *diskpkg.Disk, startSector uint64, path string) error {
	w, err := d.Backend.Writable()
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.CopyBuffer(io.NewOffsetWriter(w, int64(startSector)*diskimage.SectorSize), f, make([]byte, 1<<20))
	return err
}

func writeFSFile(fs filesystem.FileSystem, path string, data []byte) error {
	f, err := fs.OpenFile(path, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// writeNetworkConfig writes the node's network configuration onto the
// new STATE filesystem, at network/config.json - where rootfs/init
// bind-mounts internal/netconfig.Dir from, so janusd applies it from the
// node's first boot. Nil writes nothing: the defaults (kernel boot DHCP).
func writeNetworkConfig(fs filesystem.FileSystem, cfg *janusv1alpha1.NetworkConfig) error {
	if cfg == nil {
		return nil
	}
	data, err := netconfig.Marshal(cfg)
	if err != nil {
		return status.Errorf(codes.Internal, "encode network_config: %v", err)
	}
	if err := fs.Mkdir("network"); err != nil { // no leading slash - see writeControllerConfig
		return status.Errorf(codes.Internal, "mkdir STATE network/: %v", err)
	}
	if err := writeFSFile(fs, "network/"+netconfig.FileName, data); err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}
	return nil
}

// writeFleet puts a fleet on the new STATE filesystem where janusd keeps
// the one it trusts (pki/fleet/, pki.FleetDir) - in effect from the first
// boot. Nothing without one.
func writeFleet(fs filesystem.FileSystem, rootPEM, signed []byte) error {
	if len(rootPEM) == 0 {
		return nil
	}
	signed, err := pki.CanonicalBundle(signed)
	if err != nil {
		return err
	}
	for _, dir := range []string{"pki", "pki/" + pki.FleetDir} { // no leading slash - see writeControllerConfig
		if err := fs.Mkdir(dir); err != nil {
			return fmt.Errorf("mkdir STATE %s/: %w", dir, err)
		}
	}
	if err := writeFSFile(fs, "pki/"+pki.FleetDir+"/"+pki.FleetRootFile, rootPEM); err != nil {
		return err
	}
	return writeFSFile(fs, "pki/"+pki.FleetDir+"/"+pki.FleetBundleFile, signed)
}

// writeControllerConfig writes the node self-registration config
// (controller_address/controller_ca_cert, see InstallRequest's own doc
// comment) onto the freshly-created STATE filesystem, under a
// controller/ directory - the same one-directory-per-concern convention
// STATE already uses on a running node (pki/, haproxy/, boot/, see
// rootfs/init/main.go's mountState), just written here directly through
// go-diskfs rather than a bind mount, since STATE doesn't exist as a
// mountable device node yet at Install time. A future janusd boot reads
// this back to decide whether to self-register - not built yet (Point 2
// suite tranche 5); this tranche is scoped to Install writing the files
// correctly, verified directly off the resulting STATE filesystem
// (hack/lifecycle-install-test.sh), not by booting and having anything
// consume them. A blank controller_address (the common case - most
// installs have no Controller at all) writes nothing, same as every
// install before this field existed.
func writeControllerConfig(fs filesystem.FileSystem, req *janusv1alpha1.InstallRequest) error {
	addr := req.GetControllerAddress()
	if addr == "" {
		return nil
	}
	// No leading slash, unlike the ESP (FAT32) paths elsewhere in this
	// file: go-diskfs's ext4 driver runs Mkdir's path through Go's
	// io/fs.ValidPath, which rejects a leading "/" outright
	// (io.fs.ErrInvalid, "invalid argument") - found by a real Install
	// call failing with exactly that error, not assumed from the
	// FAT32 convention already used above.
	if err := fs.Mkdir("controller"); err != nil {
		return status.Errorf(codes.Internal, "mkdir STATE controller/: %v", err)
	}
	if err := writeFSFile(fs, "controller/address", []byte(addr)); err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}
	if err := writeFSFile(fs, "controller/ca.crt", req.GetControllerCaCert()); err != nil {
		return status.Errorf(codes.Internal, "%v", err)
	}
	if root := req.GetControllerFleetRootCert(); len(root) > 0 {
		if err := writeFSFile(fs, "controller/fleet-root.crt", root); err != nil {
			return status.Errorf(codes.Internal, "%v", err)
		}
	}
	if tok := req.GetRegistrationToken(); tok != "" {
		if err := writeFSFile(fs, "controller/token", []byte(tok)); err != nil {
			return status.Errorf(codes.Internal, "%v", err)
		}
	}
	return nil
}
