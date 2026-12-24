package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/swenske/Janus/internal/calver"
	"github.com/swenske/Janus/internal/ovmfvars"
	"github.com/swenske/Janus/internal/releasetrust"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/dashboard/backend/internal/machines"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

// UEFI Secure Boot on the Controller's machines (docs/guide/secure-boot.md,
// "On a machine the Controller made"): the Controller writes its
// machines' firmware variables itself (internal/ovmfvars) - Janus's
// release certificate as the platform key, the key exchange key and in
// db, plus the certificates dashboardd -secure-boot-certs adds to db (an
// operator's own builds) - and hands them to the hypervisor
// (hypervisor.Driver.SetSecureBoot, MachineSpec.SecureBootVars): nothing
// changes on the node, any release since signed images boots with it. A
// machine gets it when created (machines.Spec.SecureBoot), or later
// (PATCH secure_boot): its node shuts down, the firmware gets the store,
// it starts again and must say Secure Boot is on - otherwise the store
// goes back to a blank one, Secure Boot off, and the change fails.

// firstSignedRelease is the first release whose VM images' UKIs are
// signed (#437): an image of an older release - the slot a machine was
// created with - doesn't boot with Secure Boot on.
const firstSignedRelease = "v2026.10.31"

// secureBootBootTimeout is how long a node has to come back with Secure
// Boot on before it's turned off again: a firmware that refuses its
// image never starts it.
var secureBootBootTimeout = 5 * time.Minute

// secureBootConfig is the variable store the Controller's machines get.
type secureBootConfig struct {
	vars []byte
	// own: the certificates -secure-boot-certs adds - a build that isn't
	// a release may be signed by one of them.
	own []*x509.Certificate
}

// newSecureBootConfig is the store trusting Janus's release
// certificates and those in ownFile (PEM), if given.
func newSecureBootConfig(ownFile string) (*secureBootConfig, error) {
	certs, err := releasetrust.Trusted()
	if err != nil {
		return nil, err
	}
	var own []*x509.Certificate
	if ownFile != "" {
		data, err := os.ReadFile(ownFile)
		if err != nil {
			return nil, err
		}
		for {
			var block *pem.Block
			if block, data = pem.Decode(data); block == nil {
				break
			}
			if block.Type != "CERTIFICATE" {
				continue
			}
			c, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", ownFile, err)
			}
			own = append(own, c)
		}
		if len(own) == 0 {
			return nil, fmt.Errorf("%s: no PEM certificate", ownFile)
		}
	}
	vars, err := ovmfvars.SecureBoot4M(append(certs, own...)...)
	if err != nil {
		return nil, err
	}
	return &secureBootConfig{vars: vars, own: own}, nil
}

// defaultSecureBoot is the store without -secure-boot-certs: an app
// tests make without one.
var defaultSecureBoot = sync.OnceValues(func() (*secureBootConfig, error) { return newSecureBootConfig("") })

func (a *app) secureBootConfig() (*secureBootConfig, error) {
	if a.secureBoot != nil {
		return a.secureBoot, nil
	}
	return defaultSecureBoot()
}

// unsigned says why an image of version may not be signed by a
// certificate the store trusts - it wouldn't boot with Secure Boot on -,
// or "". A build that isn't a release may be the operator's, signed by
// their own key, once they gave the Controller its certificate.
func (s *secureBootConfig) unsigned(version string) string {
	switch {
	case calver.IsRelease(version):
		if c, _ := calver.Compare(firstSignedRelease, version); c > 0 {
			return fmt.Sprintf("Janus %s is from before signed images (%s)", version, firstSignedRelease)
		}
		return ""
	case len(s.own) > 0:
		return ""
	case version == "":
		return "its version can't be told"
	}
	return fmt.Sprintf("%s isn't a Janus release, signed by its release key - a build of your own needs its certificate given to the Controller (dashboardd -secure-boot-certs)", version)
}

// refusal says why a node mustn't get Secure Boot now, info being what
// it says - its firmware, the images in both its A/B slots: a rollback
// boots the other one - and target the release an update in the same
// request brings ("" for none), or "".
func (s *secureBootConfig) refusal(info *nodeproxy.NodeInfo, target string) string {
	switch info.SecureBoot {
	case "none":
		return "the node doesn't boot through UEFI"
	case "":
		return fmt.Sprintf("the node runs Janus %s, which doesn't say what its firmware does with Secure Boot: update it first", info.Version)
	}
	if why := s.unsigned(info.Version); why != "" {
		return "the node runs an image that wouldn't boot with Secure Boot on: " + why
	}
	switch {
	case info.InactiveError != "":
		return fmt.Sprintf("what its other A/B slot - the one a rollback boots - holds can't be told (%s): update the node first", info.InactiveError)
	case info.InactiveVersion == "":
		return "the node doesn't say what its other A/B slot - the one a rollback boots - holds: update it first"
	}
	if why := s.unsigned(info.InactiveVersion); why != "" {
		return "its other A/B slot - the one a rollback boots - holds an image that wouldn't boot with Secure Boot on: " + why + "; update the node first - the update puts the release it runs now there"
	}
	if target != "" {
		if why := s.unsigned(target); why != "" {
			return "the update it's asked for wouldn't boot with Secure Boot on: " + why
		}
	}
	return ""
}

// secureBootRefusal says why m mustn't have Secure Boot turned on now,
// with an update to target in the same request ("" for none), or "":
// what its node says, asked now.
func (a *app) secureBootRefusal(ctx context.Context, node *store.Node, target string) string {
	s, err := a.secureBootConfig()
	if err != nil {
		return err.Error()
	}
	ictx, cancel := context.WithTimeout(ctx, 10*time.Second)
	info, err := nodes.Info(ictx, node)
	cancel()
	if err != nil {
		return fmt.Sprintf("the node doesn't answer (%v): Secure Boot is turned on only once it says what both its A/B slots hold", err)
	}
	return s.refusal(info, target)
}

// planSecureBoot is the update of a machine's Secure Boot to want: an
// action - a restart with the other variable store - when its node says
// otherwise (or, not saying, its spec does), else just its spec.
func planSecureBoot(p *updatePlan, m *machines.Machine, want bool) {
	p.next.SecureBoot = want
	have := m.Spec.SecureBoot
	if m.SecureBoot == "on" || m.SecureBoot == "off" {
		have = m.SecureBoot == "on"
	}
	switch {
	case want != have:
		p.secureBoot = true
	case want != m.Spec.SecureBoot:
		p.meta = true
	}
}

// secureBootStep turns Secure Boot on or off on a machine: its node shut
// down, the firmware given the Controller's variable store - or a blank
// one -, started again. On, the node must come back saying so within
// secureBootBootTimeout, else the blank store goes back - Secure Boot
// off, as it was - and the step fails.
func (r *machineRunner) secureBootStep(ctx context.Context, id string, drv hypervisor.Driver, node *store.Node, ref hypervisor.MachineRef, on bool) error {
	var vars []byte
	if on {
		s, err := r.a.secureBootConfig()
		if err != nil {
			return err
		}
		vars = s.vars
	}
	want := onOff(on)
	r.logEvent(id, "shutting the node down to turn Secure Boot %s", want)
	if err := stopMachine(ctx, drv, node, ref); err != nil {
		return err
	}
	// Whoever reads the machine's console reads the one of its next
	// start: the Controller itself, for what the firmware says of an
	// image it refuses (hearFirmware) - listening before the start, to
	// be there as soon as the console is.
	r.a.consoles.end(id)
	if err := drv.SetSecureBoot(ctx, ref, vars); err != nil {
		_ = drv.Power(ctx, ref, hypervisor.PowerStart)
		return fmt.Errorf("turning Secure Boot %s: %w", want, err)
	}
	firmware, deaf := r.hearFirmware(id)
	defer deaf()
	if err := drv.Power(ctx, ref, hypervisor.PowerStart); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	r.logEvent(id, "started with Secure Boot %s - waiting for the node", want)
	info, err := waitNode(ctx, node, secureBootBootTimeout, nil)
	if err == nil && info.SecureBoot != want {
		err = fmt.Errorf("the node is back, but says Secure Boot is %s", or(info.SecureBoot, "unknown"))
	}
	if err == nil {
		_, err := r.a.machines.Update(id, func(m *machines.Machine) error {
			m.Spec.SecureBoot, m.SecureBoot = on, info.SecureBoot
			m.Log("the node runs with Secure Boot %s", want)
			return nil
		})
		return err
	}
	// The machine is stopped again below: its console has said what it
	// had to.
	deaf()
	said := firmware.words(on)
	if !on || errors.Is(err, context.Canceled) {
		return fmt.Errorf("turning Secure Boot %s: %w%s", want, err, said)
	}
	r.logEvent(id, "%v%s; turning Secure Boot off again", err, said)
	if rerr := r.secureBootOff(ctx, id, drv, node, ref); rerr != nil {
		return fmt.Errorf("turning Secure Boot on: %v%s - and turning it off again failed: %w", err, said, rerr)
	}
	return fmt.Errorf("turning Secure Boot on: %v%s - turned off again, the node is back", err, said)
}

// secureBootOff puts a machine's blank variable store back and waits
// for its node.
func (r *machineRunner) secureBootOff(ctx context.Context, id string, drv hypervisor.Driver, node *store.Node, ref hypervisor.MachineRef) error {
	if err := stopMachine(ctx, drv, node, ref); err != nil {
		return err
	}
	r.a.consoles.end(id) // whoever follows its console reads the next start's
	if err := drv.SetSecureBoot(ctx, ref, nil); err != nil {
		_ = drv.Power(ctx, ref, hypervisor.PowerStart)
		return err
	}
	if err := drv.Power(ctx, ref, hypervisor.PowerStart); err != nil {
		return err
	}
	_, err := waitNode(ctx, node, nodeBackTimeout, nil)
	return err
}
