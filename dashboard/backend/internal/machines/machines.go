// Package machines keeps the virtual machines the Controller creates on
// hypervisors (internal/hypervisor): what was asked for (Spec), how far
// creating it got (Phase, Events), how to find it again on the
// hypervisor (Ref), and the node it became once it registered (NodeID).
// Plain files under the data directory, like internal/store - one
// directory per machine holding meta.json, replaced atomically.
//
// A machine being created carries a one-time registration token (only
// its hash is kept): the node presents it when it announces itself, and
// ClaimToken lets the Controller admit it without the manual approval
// every other registration goes through - creating the machine was that
// approval.
package machines

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"

	"github.com/swenske/Janus/internal/schematic"
)

// Phase is where a machine stands.
type Phase string

const (
	PhasePending     Phase = "pending"
	PhaseImage       Phase = "preparing-image"
	PhaseCreating    Phase = "creating"
	PhaseRegistering Phase = "waiting-registration"
	PhaseReady       Phase = "ready"
	PhaseFailed      Phase = "failed"
	PhaseDestroying  Phase = "destroying"
	// PhaseUpdating: a ready machine being changed in place; back to
	// ready when done, with Error set if a step failed.
	PhaseUpdating Phase = "updating"
)

// Busy reports whether something is under way in this phase - work a
// restarted Controller didn't finish.
func (p Phase) Busy() bool {
	switch p {
	case PhasePending, PhaseImage, PhaseCreating, PhaseDestroying:
		return true
	}
	return false
}

// Spec is what the machine was created with.
type Spec struct {
	// Name is the node's hostname; the virtual machine is named after it
	// (with the hypervisor's prefix).
	Name         string `json:"name"`
	HypervisorID string `json:"hypervisor_id"`
	VCPUs        int    `json:"vcpus"`
	MemoryMiB    int    `json:"memory_mib"`
	// Version is the Janus release; empty means the newest one when the
	// machine is created (Machine.Version records which).
	Version    string   `json:"version,omitempty"`
	Extensions []string `json:"extensions,omitempty"`
	// HAProxy and Kernel: the HAProxy branch ("3.2") and kernel track
	// ("longterm") its image is built with; empty: each release's
	// default.
	HAProxy string `json:"haproxy,omitempty"`
	Kernel  string `json:"kernel,omitempty"`
	// CPUMitigations: "off" turns its kernel's CPU mitigations off
	// (docs/architecture.md "CPU mitigations"); empty or "on": the
	// release's default, on.
	CPUMitigations string `json:"cpu_mitigations,omitempty"`
	// Image, when set, is used instead of the release's (or image
	// factory's) image: a mirror, an air-gapped copy, a development
	// build.
	Image *ImageSource `json:"image,omitempty"`
	NICs  []NIC        `json:"nics"`
	// DNS servers; empty: those DHCP gives, if any.
	DNS []string `json:"dns,omitempty"`
	// NTP servers (at most two); empty: those DHCP gives, else
	// pool.ntp.org.
	NTP []string `json:"ntp,omitempty"`
	// ManagedBy names what manages the machine as code ("terraform"),
	// shown on its pages; Locked keeps the Controller's pages from
	// changing what that manages (its next run would undo it) - a
	// program's API token still can.
	ManagedBy string `json:"managed_by,omitempty"`
	Locked    bool   `json:"locked,omitempty"`
	// UpdateRebootMode is how the node reboots into an update of its
	// version or image: "kexec" straight into the new kernel, without the
	// firmware (a node that can't reboots through the firmware); empty,
	// through the firmware.
	UpdateRebootMode string `json:"update_reboot_mode,omitempty"`
	// Autoscale, when set, lets the Controller resize the running machine
	// between its nominal size - VCPUs, MemoryMiB - and the policy's
	// maxima (autoscale.go).
	Autoscale *Autoscale `json:"autoscale,omitempty"`
	// SecureBoot: its firmware has UEFI Secure Boot on, trusting only
	// the Controller's certificates - Janus's release key, and those
	// dashboardd -secure-boot-certs adds (machines_secureboot.go,
	// docs/guide/secure-boot.md). Machine.SecureBoot is what the node
	// says.
	SecureBoot bool `json:"secure_boot,omitempty"`
}

// Schematic is the image schematic the spec asks for: its extensions,
// HAProxy branch, kernel track and CPU mitigations.
func (s Spec) Schematic() *schematic.Schematic {
	return &schematic.Schematic{Customization: schematic.Customization{
		Extensions: append([]string(nil), s.Extensions...), HAProxy: s.HAProxy, Kernel: s.Kernel, CPUMitigations: s.CPUMitigations}}
}

// GuestAgent reports whether the spec's image runs the QEMU guest
// agent - what its hypervisor is told (hypervisor.Settings). A machine
// created from an image URL has no extensions in its spec until its node
// says which it runs (the sync).
func (s Spec) GuestAgent() bool {
	return slices.Contains(s.Extensions, hypervisor.GuestAgentExtension)
}

// Settings is what the spec asks of its hypervisor beyond its size and
// interfaces.
func (s Spec) Settings() hypervisor.Settings {
	return hypervisor.Settings{GuestAgent: s.GuestAgent()}
}

type ImageSource struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// NIC is one network interface: the hypervisor network it's attached to,
// and how the node configures it.
type NIC struct {
	Network string `json:"network"`
	// Name is the interface's name on the node ("mgmt", "eth0"...).
	Name string `json:"name"`
	// MAC is chosen by the Controller when not given.
	MAC string `json:"mac,omitempty"`
	// Mode is "dhcp", "static" or "none".
	Mode      string   `json:"mode"`
	Addresses []string `json:"addresses,omitempty"`
	Gateway   string   `json:"gateway,omitempty"`
}

// CPU is the faster paths of Janus's code (internal/cpufeatures) a
// machine's node lacks: what its CPU model - or its host's processor -
// leaves out. HAProxy's TLS hangs on one of them, AES-GCM in hardware.
type CPU struct {
	// Missing are the ones the node lacks, in the catalog's order; empty
	// when it has them all.
	Missing []CPUFeature `json:"missing"`
	// HostChecked: its host's processor was compared - a Proxmox VE
	// host, which says its flags, the machine on it. A libvirt machine
	// has the host's own processor (host-passthrough): what it lacks,
	// its host lacks.
	HostChecked bool `json:"host_checked,omitempty"`
}

// CPUFeature is one faster path a node lacks.
type CPUFeature struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Hidden: the host's processor has it - the machine's CPU model
	// doesn't pass it on.
	Hidden bool `json:"hidden,omitempty"`
}

// Event is one line of a machine's history, shown while it's created.
type Event struct {
	Time    time.Time `json:"time"`
	Message string    `json:"message"`
}

const maxEvents = 50

type Machine struct {
	ID    string `json:"id"`
	Spec  Spec   `json:"spec"`
	Phase Phase  `json:"phase"`
	// Error is why the machine is in PhaseFailed.
	Error string `json:"error,omitempty"`
	// Version and Schematic are what it was really created from.
	Version   string `json:"version,omitempty"`
	Schematic string `json:"schematic,omitempty"`
	// Ref is set once the virtual machine exists on the hypervisor.
	Ref *hypervisor.MachineRef `json:"ref,omitempty"`
	// NodeID is the node it registered as (internal/store).
	NodeID string  `json:"node_id,omitempty"`
	Events []Event `json:"events"`

	// The spec is kept as the node and the hypervisor really are
	// (machines_sync.go): when it was last read, why it couldn't be, and
	// the hostname the node reports (the name stays the machine's).
	SyncedAt     time.Time `json:"synced_at,omitempty"`
	SyncError    string    `json:"sync_error,omitempty"`
	NodeHostname string    `json:"node_hostname,omitempty"`
	// HostID and HostName: the physical host the machine runs on, as its
	// hypervisor last said (MachineStatus) - a cluster's anti-affinity.
	HostID   string `json:"host_id,omitempty"`
	HostName string `json:"host_name,omitempty"`
	// SecureBoot is what the node's firmware does with Secure Boot, as
	// the node last said: "on", "off", "none" (not a UEFI boot); empty
	// for a node too old to say (nodeproxy.SecureBootName).
	SecureBoot string `json:"secure_boot,omitempty"`
	// Warning is why its node can't register, read from the node's
	// console while the machine waits for it (dashboard/backend:
	// machines_watch.go).
	Warning string `json:"warning,omitempty"`

	// Size is what the virtual machine has now, read from its hypervisor
	// - its nominal size, or what auto-scaling resized it to.
	Size *Size `json:"size,omitempty"`
	// HardwareDrift: its hypervisor settings that aren't what the
	// Controller gives it today (an older Controller's machine, or one
	// changed on the hypervisor), as its sync last read them - reported,
	// never adopted, applied only when asked (a cold restart:
	// POST /api/machines/{id}/apply-settings).
	HardwareDrift []hypervisor.Drift `json:"hardware_drift,omitempty"`
	// CPU is what its node says its processor gives Janus's code, as its
	// sync last read it: nil from a node too old to say.
	CPU *CPU `json:"cpu,omitempty"`
	// AutoscaleState is auto-scaling's memory of the machine.
	AutoscaleState *AutoscaleState `json:"autoscale_state,omitempty"`

	TokenHash    string    `json:"token_hash,omitempty"`
	TokenExpires time.Time `json:"token_expires,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Log appends an event, keeping the newest maxEvents.
func (m *Machine) Log(format string, args ...any) {
	m.Events = append(m.Events, Event{Time: time.Now().UTC(), Message: fmt.Sprintf(format, args...)})
	if len(m.Events) > maxEvents {
		m.Events = m.Events[len(m.Events)-maxEvents:]
	}
}

func (m *Machine) clone() *Machine {
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err) // plain data: can't fail
	}
	var c Machine
	if err := json.Unmarshal(raw, &c); err != nil {
		panic(err)
	}
	return &c
}

type Store struct {
	dir string

	mu       sync.Mutex
	machines map[string]*Machine
}

func Open(dataDir string) (*Store, error) {
	dir := filepath.Join(dataDir, "machines")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, machines: map[string]*Machine{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name(), "meta.json"))
		if err != nil {
			return nil, fmt.Errorf("load machine %s: %w", e.Name(), err)
		}
		var m Machine
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("load machine %s: %w", e.Name(), err)
		}
		s.machines[m.ID] = &m
	}
	return s, nil
}

// List returns copies of every machine, oldest first.
func (s *Store) List() []*Machine {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Machine, 0, len(s.machines))
	for _, m := range s.machines {
		out = append(out, m.clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (s *Store) Get(id string) (*Machine, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.machines[id]
	if !ok {
		return nil, false
	}
	return m.clone(), true
}

// HypervisorOf is the hypervisor machine id is on - without copying the
// whole record, for what asks it of every node (their labels).
func (s *Store) HypervisorOf(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.machines[id]
	if !ok {
		return "", false
	}
	return m.Spec.HypervisorID, true
}

// Add saves a new machine, giving it an ID.
func (s *Store) Add(m *Machine) error {
	id, err := randomHex(8)
	if err != nil {
		return err
	}
	m.ID = id
	m.CreatedAt = time.Now().UTC()
	m.UpdatedAt = m.CreatedAt
	if m.Events == nil {
		m.Events = []Event{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.write(m); err != nil {
		return err
	}
	s.machines[id] = m.clone()
	return nil
}

// Update changes a machine under the store's lock and saves it: fn gets
// the current state, so concurrent updates never lose one another.
func (s *Store) Update(id string, fn func(m *Machine) error) (*Machine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.machines[id]
	if !ok {
		return nil, fmt.Errorf("no such machine %q", id)
	}
	next := cur.clone()
	if err := fn(next); err != nil {
		return nil, err
	}
	next.UpdatedAt = time.Now().UTC()
	if err := s.write(next); err != nil {
		return nil, err
	}
	s.machines[id] = next
	return next.clone(), nil
}

func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.machines[id]; !ok {
		return fmt.Errorf("no such machine %q", id)
	}
	delete(s.machines, id)
	return os.RemoveAll(filepath.Join(s.dir, id))
}

// NewToken gives a machine a fresh registration token valid for ttl,
// returning it - only its hash is stored.
func (s *Store) NewToken(id string, ttl time.Duration) (string, error) {
	token, err := randomHex(32)
	if err != nil {
		return "", err
	}
	_, err = s.Update(id, func(m *Machine) error {
		m.TokenHash = hashToken(token)
		m.TokenExpires = time.Now().UTC().Add(ttl)
		return nil
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// ClaimToken finds the machine a registration token belongs to and
// consumes the token, so it's only ever accepted once. An unknown or
// expired token claims nothing.
func (s *Store) ClaimToken(token string) (*Machine, bool) {
	if token == "" {
		return nil, false
	}
	h := []byte(hashToken(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.machines {
		if m.TokenHash == "" || subtle.ConstantTimeCompare(h, []byte(m.TokenHash)) != 1 {
			continue
		}
		next := m.clone()
		next.TokenHash, next.TokenExpires = "", time.Time{}
		if time.Now().After(m.TokenExpires) {
			next.Log("refused an expired registration token")
			_ = s.write(next)
			s.machines[m.ID] = next
			return nil, false
		}
		if err := s.write(next); err != nil {
			return nil, false
		}
		s.machines[m.ID] = next
		return next.clone(), true
	}
	return nil, false
}

func (s *Store) write(m *Machine) error {
	dir := filepath.Join(s.dir, m.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "meta.json")
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
