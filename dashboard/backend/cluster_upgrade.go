package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/clusters"
	"github.com/swenske/Janus/internal/schematic"
	"github.com/swenske/Janus/internal/settingscompat"

	"github.com/swenske/Janus/dashboard/backend/internal/machines"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

// Updating a cluster in place (docs/guide/clusters.md "Updating a
// cluster", the engine's Upgrade): each member gets its own A/B update,
// one at a time, drained before and undrained once back with its stick
// tables. A member that is one of this Controller's machines goes through
// the machine's update path - its record says updating, its spec's
// version and image follow once it is back -, any other node gets the
// release's bundle (or the image factory's for its schematic) itself.
// PATCH /api/machines/{id} changing a member's version or image goes
// through the same, for that member alone.

// clusterUpgradeRequest is POST /api/clusters/{id}/upgrade.
type clusterUpgradeRequest struct {
	// Members are updated in this order; none: every one, a VRRP
	// cluster's MASTERs last.
	Members []string `json:"members,omitempty"`
	// Version: the release they go to.
	Version string `json:"version"`
	// Extensions, HAProxy, Kernel, CPUMitigations: another image (with
	// NewImage); unset: each member's own.
	Extensions     *[]string `json:"extensions,omitempty"`
	HAProxy        *string   `json:"haproxy,omitempty"`
	Kernel         *string   `json:"kernel,omitempty"`
	CPUMitigations *string   `json:"cpu_mitigations,omitempty"`
	// NewImage: the members may come back on another image than the one
	// they run.
	NewImage bool `json:"new_image,omitempty"`
	// RebootMode: "kexec" or "firmware"; empty: a machine's own update
	// reboot mode, the firmware for any other node.
	RebootMode string `json:"reboot_mode,omitempty"`
	// WaitBalancer: the balancer in front is asked too - a member goes
	// once it has the others in service and only after it has the one
	// before back (GET .../upgrade-options says whether it can say).
	WaitBalancer bool `json:"wait_balancer,omitempty"`
	// SettleSeconds: a pause once a member is back, before the next one
	// goes.
	SettleSeconds int `json:"settle_seconds,omitempty"`
	// Handoff: the members hand their connections over - an anycast
	// cluster whose every member can (GET .../upgrade-options).
	Handoff *clusterHandoffRequest `json:"handoff,omitempty"`
}

// clusterHandoffRequest is an update's handoff: GraceSeconds (0: 120)
// a drained member serves its connections at most before its update,
// KeepSeconds (0: an hour) a member back copies the others' to them.
type clusterHandoffRequest struct {
	GraceSeconds int `json:"grace_seconds,omitempty"`
	KeepSeconds  int `json:"keep_seconds,omitempty"`
}

// upgradeOptions is GET /api/clusters/{id}/upgrade-options: what an
// update of the cluster may ask for, or why not.
type upgradeOptions struct {
	WaitBalancer upgradeOption `json:"wait_balancer"`
	Handoff      handoffOption `json:"handoff"`
	MaxSettle    int           `json:"max_settle_seconds"`
	// Images: each member's own image, what an update keeps unless it
	// asks for another - the page starts its choice of another from it.
	Images []memberImage `json:"images"`
}

// memberImage is a member's own image (ownSchematic): its machine's
// spec, or what its node says it runs.
type memberImage struct {
	Member         string   `json:"member"`
	Schematic      string   `json:"schematic,omitempty"`
	Extensions     []string `json:"extensions"`
	HAProxy        string   `json:"haproxy,omitempty"`
	Kernel         string   `json:"kernel,omitempty"`
	CPUMitigations string   `json:"cpu_mitigations,omitempty"`
	// Error: why it isn't known.
	Error string `json:"error,omitempty"`
}

type upgradeOption struct {
	Available bool `json:"available"`
	// How: what is asked; Why: why it can't be.
	How string `json:"how,omitempty"`
	Why string `json:"why,omitempty"`
}

type handoffOption struct {
	upgradeOption
	Addresses    []string `json:"addresses,omitempty"`
	GraceSeconds int      `json:"grace_seconds"`
	KeepSeconds  int      `json:"keep_seconds"`
	MaxGrace     int      `json:"max_grace_seconds"`
	MaxKeep      int      `json:"max_keep_seconds"`
}

func (a *app) handleClusterUpgradeOptions(w http.ResponseWriter, r *http.Request) {
	c, ok := a.clusterOr404(w, r)
	if !ok {
		return
	}
	var out upgradeOptions
	out.MaxSettle = int(clusters.MaxSettle.Seconds())
	if how, ok := c.CanConfirm(); ok {
		out.WaitBalancer = upgradeOption{Available: true, How: how}
	} else {
		out.WaitBalancer = upgradeOption{Why: how}
	}
	ctx, cancel := context.WithTimeout(nodeproxy.ForCluster(r.Context(), c.ID), 30*time.Second)
	defer cancel()
	addrs, why := a.clusters.HandoffReady(ctx, c)
	h := handoffOption{upgradeOption: upgradeOption{Available: why == "", Why: why},
		GraceSeconds: int(clusters.DefaultHandoffGrace.Seconds()), KeepSeconds: int(clusters.DefaultHandoffKeep.Seconds()),
		MaxGrace: int(clusters.MaxHandoffGrace.Seconds()), MaxKeep: int(clusters.MaxHandoffKeep.Seconds())}
	for _, ad := range addrs {
		h.Addresses = append(h.Addresses, ad.String())
	}
	if h.Available {
		h.How = "The others copy a member's connections on " + strings.Join(h.Addresses, ", ") + " to it while it is out, and it copies theirs once back"
	}
	out.Handoff = h
	out.Images = []memberImage{}
	for _, m := range c.Members {
		mi := memberImage{Member: m.Name, Extensions: []string{}}
		if sc, err := a.ownSchematic(ctx, m); err != nil {
			mi.Error = err.Error()
		} else {
			mi.Schematic = sc.ID()
			mi.Extensions = append(mi.Extensions, sc.Customization.Extensions...)
			mi.HAProxy, mi.Kernel, mi.CPUMitigations = sc.Customization.HAProxy, sc.Customization.Kernel, sc.Customization.CPUMitigations
		}
		out.Images = append(out.Images, mi)
	}
	writeJSON(w, http.StatusOK, out)
}

// ownSchematic is member m's image as an update keeps it unless asked
// for another: its machine's spec, or what its node says it runs.
func (a *app) ownSchematic(ctx context.Context, m clusters.Member) (*schematic.Schematic, error) {
	var own *schematic.Schematic
	if mach := a.machineOf(m.NodeID); mach != nil {
		if mach.Spec.Image != nil {
			return nil, errors.New("its machine was created from an image URL")
		}
		own = mach.Spec.Schematic()
	} else {
		v, err := a.clusters.Nodes.Version(ctx, m)
		if err != nil {
			return nil, fmt.Errorf("it doesn't answer: %w", err)
		}
		own = nodeproxy.NodeSchematic(v)
	}
	if err := own.Normalize(); err != nil {
		return nil, err
	}
	return own, nil
}

// The engine's waits (vars: the tests shorten them).
var (
	clusterUpgradePoll = 2 * time.Second
	clusterUpgradeBack = clusters.UpgradeTimeout
)

// memberUpgrade is a member's part of an update.
type memberUpgrade struct {
	node *store.Node
	// machineID: the Controller's machine its node runs on; "" for none.
	machineID string
	target    *schematic.Schematic
	// change: its image changes.
	change bool
	mode   janusv1beta1.RebootMode
	// bundle: its update, found before it is drained (Prepare).
	bundle *nodeproxy.Bundle
}

// upgradePlan is an update checked against its cluster.
type upgradePlan struct {
	version string
	members map[string]*memberUpgrade
	opts    clusters.UpgradeOptions
}

// requestError is a refusal and its HTTP status.
type requestError struct {
	code int
	msg  string
}

func (e *requestError) Error() string { return e.msg }

func badRequest(format string, args ...any) *requestError {
	return &requestError{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

// planClusterUpgrade checks req against cluster c - whatever can be
// checked before anything is touched: the members, the release, each
// member's image and its bundle, the cluster's health.
func (a *app) planClusterUpgrade(ctx context.Context, c *clusters.Cluster, req clusterUpgradeRequest) (*upgradePlan, *requestError) {
	if !versionRe.MatchString(req.Version) {
		return nil, badRequest("version %q isn't a Janus release (vYYYY.MM.DD[-N])", req.Version)
	}
	switch req.RebootMode {
	case "", "firmware", "kexec":
	default:
		return nil, badRequest("reboot_mode %q: firmware or kexec", req.RebootMode)
	}
	if req.WaitBalancer {
		if why, ok := c.CanConfirm(); !ok {
			return nil, badRequest("wait_balancer: %s", why)
		}
	}
	if settle := time.Duration(req.SettleSeconds) * time.Second; settle < 0 || settle > clusters.MaxSettle {
		return nil, badRequest("settle_seconds: 0 to %d", int(clusters.MaxSettle.Seconds()))
	}
	var handoff *clusters.HandoffOptions
	if h := req.Handoff; h != nil {
		handoff = &clusters.HandoffOptions{Grace: time.Duration(h.GraceSeconds) * time.Second, Keep: time.Duration(h.KeepSeconds) * time.Second}
		if handoff.Grace == 0 {
			handoff.Grace = clusters.DefaultHandoffGrace
		}
		if handoff.Grace < 0 || handoff.Grace > clusters.MaxHandoffGrace {
			return nil, badRequest("handoff.grace_seconds: 1 to %d", int(clusters.MaxHandoffGrace.Seconds()))
		}
		if handoff.Keep < 0 || handoff.Keep > clusters.MaxHandoffKeep {
			return nil, badRequest("handoff.keep_seconds: 0 to %d", int(clusters.MaxHandoffKeep.Seconds()))
		}
		if _, why := a.clusters.HandoffReady(ctx, c); why != "" {
			return nil, badRequest("handoff: %s", why)
		}
	}
	order, err := a.clusters.UpgradeOrder(ctx, c, req.Members)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	p := &upgradePlan{version: req.Version, members: map[string]*memberUpgrade{}}
	shared := ""
	for _, m := range order {
		node, ok := a.store.Get(m.NodeID)
		if !ok {
			return nil, badRequest("%s: its node is no longer one of the Controller's", m.Name)
		}
		mu := &memberUpgrade{node: node, mode: janusv1beta1.RebootMode_REBOOT_MODE_DEFAULT}
		var own *schematic.Schematic
		if mach := a.machineOf(m.NodeID); mach != nil {
			if mach.Spec.Image != nil {
				return nil, badRequest("%s's machine was created from an image URL: it can't be updated in place - recycle it", m.Name)
			}
			if mach.Phase != machines.PhaseReady || a.runner.busy(mach.ID) {
				return nil, &requestError{http.StatusConflict, fmt.Sprintf("%s's machine is %s: wait for it to be ready", m.Name, mach.Phase)}
			}
			mu.machineID, own = mach.ID, mach.Spec.Schematic()
			if mach.Spec.UpdateRebootMode == "kexec" {
				mu.mode = janusv1beta1.RebootMode_REBOOT_MODE_KEXEC
			}
		} else {
			v, err := a.clusters.Nodes.Version(ctx, m)
			if err != nil {
				return nil, badRequest("%s doesn't answer: %v", m.Name, err)
			}
			own = nodeproxy.NodeSchematic(v)
		}
		switch req.RebootMode {
		case "kexec":
			mu.mode = janusv1beta1.RebootMode_REBOOT_MODE_KEXEC
		case "firmware":
			mu.mode = janusv1beta1.RebootMode_REBOOT_MODE_DEFAULT
		}
		if err := own.Normalize(); err != nil {
			return nil, badRequest("%s's image: %v", m.Name, err)
		}
		target := &schematic.Schematic{Customization: own.Customization}
		target.Customization.Extensions = slices.Clone(own.Customization.Extensions)
		if req.Extensions != nil {
			target.Customization.Extensions = slices.Clone(*req.Extensions)
		}
		if req.HAProxy != nil {
			target.Customization.HAProxy = *req.HAProxy
		}
		if req.Kernel != nil {
			target.Customization.Kernel = *req.Kernel
		}
		if req.CPUMitigations != nil {
			target.Customization.CPUMitigations = *req.CPUMitigations
		}
		if err := target.Normalize(); err != nil {
			return nil, badRequest("%v", err)
		}
		mu.target, mu.change = target, target.ID() != own.ID()
		if mu.change && !req.NewImage {
			return nil, badRequest("%s's image would change (extensions, HAProxy branch, kernel track or CPU mitigations): set new_image to update it onto another image", m.Name)
		}
		if req.NewImage {
			if shared != "" && target.ID() != shared {
				return nil, badRequest("the members would end up on different images (%s's is %s): update them separately", m.Name, clusters.ShortID(target.ID()))
			}
			shared = target.ID()
		}
		// The bundle: one the image factory still builds is waited for.
		if _, state, err := nodes.ResolveBundle(ctx, req.Version, target); err != nil && state != "building" {
			return nil, badRequest("%s: no update to Janus %s for its image (schematic %s): %v", m.Name, req.Version, clusters.ShortID(target.ID()), err)
		}
		p.members[m.Name] = mu
	}
	// A release that would lose settings a member uses is refused before
	// any member is touched (#782): the node itself would refuse it only
	// once its other slot - the one a rollback boots - holds it. A member
	// that doesn't answer now is checked by itself.
	for _, m := range order {
		v, err := a.clusters.Nodes.Version(ctx, m)
		if err != nil {
			continue
		}
		if why := settingsRefusal(settingscompat.Unflatten(v.GetSettingsUsed()), v.GetVersion(), req.Version); why != "" {
			return nil, &requestError{http.StatusConflict, m.Name + ": " + why}
		}
	}
	// Healthy first: checked for the first member the update touches.
	for _, m := range order {
		v, err := a.clusters.Nodes.Version(ctx, m)
		if err != nil {
			return nil, badRequest("%s doesn't answer: %v", m.Name, err)
		}
		if v.GetVersion() == req.Version && (shared == "" || v.GetSchematicId() == shared) {
			continue
		}
		if err := a.clusters.UpgradeCheck(ctx, c, m); err != nil {
			return nil, badRequest("the cluster isn't healthy: %v", err)
		}
		break
	}
	for _, m := range order {
		p.opts.Members = append(p.opts.Members, m.Name)
	}
	p.opts.Release, p.opts.Schematic = req.Version, shared
	p.opts.Poll, p.opts.BackTimeout = clusterUpgradePoll, clusterUpgradeBack
	p.opts.WaitBalancer, p.opts.Settle = req.WaitBalancer, time.Duration(req.SettleSeconds)*time.Second
	p.opts.Handoff = handoff
	return p, nil
}

// upgradeJob is the update p of cluster id, as the cluster's operation.
func (a *app) upgradeJob(id string, p *upgradePlan, actor string) func(ctx context.Context) error {
	started := map[string]bool{}
	p.opts.Prepare = func(ctx context.Context, m clusters.Member) error {
		mu := p.members[m.Name]
		b, err := a.memberBundle(ctx, id, m, mu, p.version, actor)
		mu.bundle = b
		return err
	}
	p.opts.Update = func(ctx context.Context, m clusters.Member) (string, error) {
		mu := p.members[m.Name]
		if mu.machineID != "" {
			started[m.Name] = true
		}
		return a.upgradeMemberNode(ctx, id, m, mu, p.version, actor)
	}
	p.opts.Done = func(m clusters.Member, err error) {
		if mu := p.members[m.Name]; mu != nil && started[m.Name] {
			a.upgradedMachine(mu, p.version, err)
		}
	}
	return func(ctx context.Context) error {
		return a.clusters.Upgrade(ctx, id, p.opts, actor)
	}
}

// upgradeMemberNode starts member m's node's own update, returning once
// it reboots: through its machine's update path when it is one, so the
// machine's record says so.
func (a *app) upgradeMemberNode(ctx context.Context, id string, m clusters.Member, mu *memberUpgrade, version, actor string) (string, error) {
	if mu.machineID != "" {
		c, _ := a.clusters.Store.Get(id)
		name := id
		if c != nil {
			name = c.Name
		}
		if err := a.runner.phase(mu.machineID, machines.PhaseUpdating, "updating: cluster %s's update to Janus %s", name, version); err != nil {
			return "", err
		}
	}
	b := mu.bundle
	if b == nil {
		var err error
		if b, err = a.memberBundle(ctx, id, m, mu, version, actor); err != nil {
			return "", err
		}
	}
	if mu.machineID != "" {
		a.runner.logEvent(mu.machineID, "updating the node to Janus %s, schematic %.8s", b.Version, b.Schematic)
	}
	uctx, cancel := context.WithTimeout(ctx, upgradeTimeout)
	defer cancel()
	src := &janusv1beta1.ImageSource{Reference: b.BaseURL, Sha256: b.SHA256, AllowSchematicChange: mu.change}
	how, err := upgradeNode(uctx, mu.node, src, mu.mode, func(format string, args ...any) {
		if mu.machineID != "" {
			a.runner.logEvent(mu.machineID, format, args...)
		} else {
			a.clusters.Journal(id, actor, "upgrade", m.Name, 0, format, args...)
		}
	})
	if err != nil {
		return "", err
	}
	if how == "" {
		how = "rebooting"
	}
	if mu.machineID != "" {
		a.runner.logEvent(mu.machineID, "the node is rebooting into Janus %s - %s", b.Version, how)
	}
	return how, nil
}

// memberBundle finds member m's update bundle, waiting while the image
// factory builds it: its machine's events say so when it is one.
func (a *app) memberBundle(ctx context.Context, id string, m clusters.Member, mu *memberUpgrade, version, actor string) (*nodeproxy.Bundle, error) {
	if mu.machineID != "" {
		return a.runner.resolveBundle(ctx, mu.machineID, version, mu.target)
	}
	return a.clusterBundle(ctx, id, m.Name, version, mu.target, actor)
}

// clusterBundle finds the update bundle for a member that isn't a
// machine, waiting while the image factory builds it.
func (a *app) clusterBundle(ctx context.Context, id, name, version string, sc *schematic.Schematic, actor string) (*nodeproxy.Bundle, error) {
	deadline := time.Now().Add(factoryBuildTimeout)
	reported := false
	for {
		b, state, err := nodes.ResolveBundle(ctx, version, sc)
		if err == nil {
			return b, nil
		}
		if state != "building" {
			return nil, fmt.Errorf("find the update: %w", err)
		}
		if !reported {
			a.clusters.Journal(id, actor, "upgrade", name, 0, "the image factory is building Janus %s for %s", version, name)
			reported = true
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the image factory hasn't built the update within %s", factoryBuildTimeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(30 * time.Second):
		}
	}
}

// upgradedMachine records how a member machine's update ended - its spec
// follows once it serves the target - and reads it back from its node.
func (a *app) upgradedMachine(mu *memberUpgrade, version string, err error) {
	_, _ = a.machines.Update(mu.machineID, func(m *machines.Machine) error {
		m.Phase = machines.PhaseReady
		if err != nil {
			m.Error = "update failed: " + err.Error()
			m.Log("%s", m.Error)
			return nil
		}
		m.Error = ""
		// What it runs too, seen on the node: ready says so at once (a
		// Terraform apply reads it then), before the read-back below.
		m.Spec.Version, m.Version, m.Schematic = version, version, mu.target.ID()
		m.Spec.Extensions, m.Spec.HAProxy, m.Spec.Kernel = mu.target.Customization.Extensions, mu.target.Customization.HAProxy, mu.target.Customization.Kernel
		m.Spec.CPUMitigations = mu.target.Customization.CPUMitigations
		m.Log("the node runs Janus %s - updated", version)
		return nil
	})
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = a.runner.syncAs(sctx, mu.machineID, "read back from the node after the update")
}

func (a *app) handleClusterUpgrade(w http.ResponseWriter, r *http.Request) {
	c, ok := a.clusterOr404(w, r)
	if !ok {
		return
	}
	var req clusterUpgradeRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if a.clusters.isBusy(c.ID) {
		writeError(w, http.StatusConflict, "an operation already runs on cluster "+c.Name+": wait for it to end")
		return
	}
	ctx, cancel := context.WithTimeout(nodeproxy.ForCluster(r.Context(), c.ID), 2*time.Minute)
	p, rerr := a.planClusterUpgrade(ctx, c, req)
	cancel()
	if rerr != nil {
		writeError(w, rerr.code, rerr.msg)
		return
	}
	actor := requestPrincipal(r).User
	a.runCluster(w, c, "upgrading", actor, a.upgradeJob(c.ID, p, actor))
}

// memberMachineUpgrade takes a machine's update p - a version or image
// change - through its cluster's update when its node is a member,
// answering for it (true); false: it is no member.
func (a *app) memberMachineUpgrade(w http.ResponseWriter, r *http.Request, m *machines.Machine, p *updatePlan) bool {
	if a.clusters == nil || m.NodeID == "" {
		return false
	}
	id := a.clusters.Store.ClusterOf(m.NodeID)
	c, ok := a.clusters.Store.Get(id)
	if id == "" || !ok {
		return false
	}
	member := c.MemberOf(m.NodeID)
	if p.hardware || p.network || p.secureBoot {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%s is member %s of cluster %s: change its version alone - it goes through the cluster's update, which drains it first - and its hardware, network or Secure Boot apart", m.Spec.Name, member.Name, c.Name))
		return true
	}
	if a.clusters.isBusy(c.ID) {
		writeError(w, http.StatusConflict, "an operation already runs on cluster "+c.Name+": wait for it to end")
		return true
	}
	// What only the record holds goes first: how its updates reboot is
	// this one's.
	if p.meta || p.autoscale {
		if _, err := a.machines.Update(m.ID, func(mm *machines.Machine) error {
			mm.Spec.ManagedBy, mm.Spec.Locked = p.next.ManagedBy, p.next.Locked
			mm.Spec.SecureBoot = p.next.SecureBoot
			if p.autoscale {
				logAutoscaleChange(mm, p.next.Autoscale)
			}
			if p.next.UpdateRebootMode != mm.Spec.UpdateRebootMode {
				mm.Spec.UpdateRebootMode = p.next.UpdateRebootMode
				mm.Log("its updates reboot %s", rebootWay(mm.Spec.UpdateRebootMode))
			}
			return nil
		}); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return true
		}
	}
	ext, hap, kern, mit := slices.Clone(p.next.Extensions), p.next.HAProxy, p.next.Kernel, p.next.CPUMitigations
	req := clusterUpgradeRequest{Members: []string{member.Name}, Version: p.version, Extensions: &ext, HAProxy: &hap, Kernel: &kern, CPUMitigations: &mit,
		NewImage: p.image.ID() != m.Schematic, RebootMode: map[string]string{"kexec": "kexec"}[p.next.UpdateRebootMode]}
	ctx, cancel := context.WithTimeout(nodeproxy.ForCluster(r.Context(), c.ID), 2*time.Minute)
	plan, rerr := a.planClusterUpgrade(ctx, c, req)
	cancel()
	if rerr != nil {
		writeError(w, rerr.code, rerr.msg)
		return true
	}
	actor := requestPrincipal(r).User
	if !a.clusters.start(c.ID, "upgrading "+member.Name, actor, a.upgradeJob(c.ID, plan, actor)) {
		writeError(w, http.StatusConflict, "an operation already runs on cluster "+c.Name+": wait for it to end")
		return true
	}
	a.clusters.Journal(c.ID, actor, "upgrade", member.Name, 0, "%s's machine %s changed to Janus %s: through the cluster's update", member.Name, m.Spec.Name, p.version)
	m, _ = a.machines.Get(m.ID)
	writeJSON(w, http.StatusAccepted, a.machineView(m))
	return true
}
