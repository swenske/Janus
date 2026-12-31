package clusters

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/acme"
)

// Reconciling (docs/cluster.md "Locks and drift"): each member is asked
// what it knows of its cluster, how its peers are, and whether what it
// runs is what the cluster applied. A difference is drift: reported,
// never overwritten - the next apply does that. A member the cluster
// drained that came back in service - a reboot on a release that keeps no
// drain across one - is drained again (keepDrained). Member certificates are
// renewed past half their life, the TLS ticket key ring rotated
// every TicketsEvery - renewed while a member that left still knows it.
// The Controller does it in a loop; janusctl cluster check, when asked.
//
// Nothing here may wait for a member that is off without a limit: a call
// to one waits for its connection until the caller's deadline (onceMore),
// and the Controller looks at its clusters one after the other - the
// others were no longer checked, their member certificates left to
// expire, while one cluster was off.

// Vars: the tests change them.
var (
	// AskTimeout is how long a member has to answer what a check reads of
	// it.
	AskTimeout = 30 * time.Second
	// TellTimeout is how long a member has to take what it is told or
	// pull it, a reload included.
	TellTimeout = 90 * time.Second
	// StepTimeout, times its members, is how long a step of a cluster's
	// check may take: the calls it makes have their own limits, this one
	// ends what they'd miss. Past it, the next check goes on.
	StepTimeout = 3 * time.Minute
)

// step runs one step of cluster c's check, StepTimeout a member at most.
func step(ctx context.Context, c *Cluster, run func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(max(len(c.Members), 1))*StepTimeout)
	defer cancel()
	return run(ctx)
}

// Reconcile looks at cluster c's members and records what it sees; again:
// one is in error.
func (e *Engine) Reconcile(ctx context.Context, c *Cluster) (again bool) {
	st := e.Store.State(c.ID)
	// The member the secrets come from didn't answer: what goes through it
	// waits for the next check.
	sourceOff := false
	for _, m := range c.Members {
		prev := st.Members[m.Name]
		mctx, cancel := context.WithTimeout(ctx, AskTimeout)
		ms, info := e.observe(mctx, c, m, prev)
		cancel()
		if info == nil && m.Name == c.SecretsFrom {
			sourceOff = true
		}
		if info != nil && prev.Drained && !info.GetDrained() {
			ms = e.keepDrained(ctx, c, m, ms, info)
		}
		if ms.Error != "" {
			again = true
		}
		if d := newOnes(ms.Drift, prev.Drift); len(d) > 0 {
			e.Journal(c.ID, Actor, "drift", m.Name, ms.Applied, "%s no longer runs what version %d gave it: %s - the next apply puts it back", m.Name, ms.Applied, ListOrNone(d))
		}
		if r := newOnes(ms.Released, prev.Released); len(r) > 0 {
			e.Journal(c.ID, Actor, "released", m.Name, ms.Applied, "%s's users took back %s", m.Name, ListOrNone(r))
		}
		_ = e.Store.UpdateState(c.ID, func(s *State) { s.Members[m.Name] = ms })
	}
	if cur, ok := e.Store.Get(c.ID); ok && !sourceOff {
		if err := step(ctx, cur, func(ctx context.Context) error { return e.SyncACME(ctx, cur, Actor) }); err != nil {
			log.Printf("cluster %s: %v", c.Name, err)
			again = true
		}
	}
	if c.Balancer != nil {
		if cur, ok := e.Store.Get(c.ID); ok {
			if err := step(ctx, cur, func(ctx context.Context) error { return e.reconcileBalancer(ctx, cur) }); err != nil {
				again = true
			}
		}
	}
	every := e.TicketsEvery
	if every <= 0 {
		every = 24 * time.Hour
	}
	if len(e.Store.State(c.ID).TicketsRenew) > 0 {
		if sourceOff {
			return true
		}
		if err := step(ctx, c, func(ctx context.Context) error { return e.RenewTickets(ctx, c, Actor) }); err != nil {
			log.Printf("cluster %s: TLS ticket keys: %v", c.Name, err)
			again = true
		}
	} else if len(c.Members) > 1 && !again && time.Since(st.TicketsRotated) > every {
		if err := step(ctx, c, func(ctx context.Context) error { return e.RotateTickets(ctx, c) }); err != nil {
			log.Printf("cluster %s: TLS ticket keys: %v", c.Name, err)
			again = true
		} else {
			_ = e.Store.UpdateState(c.ID, func(s *State) { s.TicketsRotated = time.Now().UTC() })
		}
	}
	return again
}

// observe is member m as it is now, and what its node says of its
// cluster - nil when it didn't answer, or isn't a member any more; prev,
// as it was.
func (e *Engine) observe(ctx context.Context, c *Cluster, m Member, prev MemberState) (MemberState, *janusv1beta1.ClusterInfo) {
	ms := prev
	ms.Checked, ms.Error, ms.Drift = time.Now().UTC(), "", nil
	info, err := e.Nodes.ClusterGet(ctx, m)
	if err != nil {
		ms.Error = err.Error()
		return ms, nil
	}
	if !info.GetMember() || info.GetId() != c.ID {
		ms.Error = "the node is no longer a member of the cluster"
		return ms, nil
	}
	// Released: a domain the cluster manages and the member doesn't lock
	// - once the member runs a version from which the cluster manages
	// it. Before that it was never locked there: an apply that stopped
	// early released nothing.
	ms.Released = nil
	for _, d := range c.Managed {
		if !slices.Contains(info.GetManaged(), d) && ms.Applied >= c.ManagedFrom[d] {
			ms.Released = append(ms.Released, d)
		}
	}
	ms.Drained = info.GetDrained()
	if v, err := e.Nodes.Version(ctx, m); err == nil {
		ms.Release, ms.Schematic, ms.Slot = v.GetVersion(), v.GetSchematicId(), v.GetActiveSlot()
	}
	ms.CertNotAfter = time.Unix(info.GetMemberCertNotAfterUnix(), 0).UTC()
	if status, err := e.Nodes.ClusterStatus(ctx, m); err == nil {
		ms.PeersUp, ms.PeersTotal, ms.TablesSynced = 0, 0, true
		for _, p := range status.GetPeers() {
			if p.GetLocal() {
				continue
			}
			ms.PeersTotal++
			if p.GetUp() {
				ms.PeersUp++
			}
			for _, t := range p.GetTables() {
				if !t.GetSynced() {
					ms.TablesSynced = false
				}
			}
		}
	} else {
		ms.Error = "peers: " + err.Error()
	}
	if prev.Applied > 0 {
		drift, err := e.Drift(ctx, c, m, prev)
		if err != nil {
			ms.Error = err.Error()
		}
		ms.Drift = drift
	}
	if info.GetMemberCertNotAfterUnix() == 0 {
		return ms, info
	}
	if left := time.Until(ms.CertNotAfter); left < MemberRenewBefore {
		if err := e.Renew(ctx, c, m); err != nil {
			ms.Error = "renewing its member certificate: " + err.Error()
		} else {
			e.Journal(c.ID, Actor, "renew", m.Name, 0, "%s's member certificate renewed (%s left)", m.Name, left.Round(time.Hour))
		}
	}
	return ms, info
}

// keepDrained is member m, drained when the cluster last looked or
// acted, found in service (#356). Undrained on the node itself - it says
// when -: in service, the record follows. Otherwise the drain was lost
// - the node rebooted on a release that keeps no drain across a reboot
// (its STATE keeps it since) -: drained again, at once, the balancer
// never told otherwise. A drain that fails leaves the member in error,
// tried again by the next check.
func (e *Engine) keepDrained(ctx context.Context, c *Cluster, m Member, ms MemberState, info *janusv1beta1.ClusterInfo) MemberState {
	if at := info.GetUndrainedUnix(); at > 0 {
		e.Journal(c.ID, Actor, "undrain", m.Name, 0, "%s was undrained on the node itself (%s), not through the cluster: in service", m.Name, time.Unix(at, 0).UTC().Format(time.RFC3339))
		return ms
	}
	dctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	msg, err := e.Nodes.ClusterDrain(dctx, m, time.Minute)
	cancel()
	ms.Drained = true
	if err != nil {
		ms.Error = "drained by the cluster, but in service on its node since it came back - draining it again failed: " + err.Error()
		e.Journal(c.ID, Actor, "drain", m.Name, 0, "%s came back undrained, and draining it again failed: %v - the next check tries again", m.Name, err)
		return ms
	}
	e.Journal(c.ID, Actor, "drain", m.Name, 0, "%s came back undrained after a reboot - its release kept no drain across one: drained again (%s); undrain it through the cluster to put it back in service", m.Name, msg)
	return ms
}

// Drift is the managed domains whose content on member m isn't what was
// applied to it.
func (e *Engine) Drift(ctx context.Context, c *Cluster, m Member, ms MemberState) ([]string, error) {
	var out []string
	for _, d := range Domains {
		want, ok := ms.Hashes[d]
		if !ok || !c.Manages(d) {
			continue
		}
		var have string
		switch d {
		case "haproxy":
			cfg, err := e.Nodes.HAProxyConfig(ctx, m)
			if err != nil {
				return out, err
			}
			have = Sum(cfg)
		case "files":
			v, err := e.Store.Version(c.ID, ms.Applied)
			if err != nil {
				return out, err
			}
			list, err := e.Nodes.Files(ctx, m)
			if err != nil {
				return out, err
			}
			on := map[string]string{}
			for _, f := range list {
				on[f.GetName()] = f.GetSha256()
			}
			sums := map[string]string{}
			for p := range v.Content {
				if name, ok := strings.CutPrefix(p, "files/"); ok && name != "" {
					sums[name] = on[name]
				}
			}
			have = FilesHashOfSums(sums)
		case "acme":
			cfg, err := e.Nodes.ACMEConfig(ctx, m)
			if err != nil {
				return out, err
			}
			b, err := acme.Canonical(cfg)
			if err != nil {
				return out, err
			}
			have = Sum(b)
		default:
			cfg, err := e.Nodes.ModuleConfig(ctx, m, d)
			if err != nil {
				return out, err
			}
			have = Sum(cfg)
		}
		if have != want {
			out = append(out, d)
		}
	}
	return out, nil
}

// Renew gives member m a new member certificate, for a new key.
func (e *Engine) Renew(ctx context.Context, c *Cluster, m Member) error {
	ca, err := e.Store.CA(c.ID)
	if err != nil {
		return err
	}
	csr, err := e.Nodes.CertificateRequest(ctx, m)
	if err != nil {
		return err
	}
	cert, err := SignMember(ca, csr, c.ID, m.Name)
	if err != nil {
		return err
	}
	_, err = e.Nodes.ClusterSet(ctx, m, e.SetRequest(c, m, nil, cert))
	return err
}

// RotateTickets adds a key to the ring on the member the secrets come
// from, and has the others pull it.
func (e *Engine) RotateTickets(ctx context.Context, c *Cluster) error {
	m := c.Member(c.SecretsFrom)
	if m == nil {
		return fmt.Errorf("no member %s", c.SecretsFrom)
	}
	if err := e.Nodes.RotateTickets(ctx, *m, false); err != nil {
		return err
	}
	e.Journal(c.ID, Actor, "tickets", m.Name, 0, "TLS ticket key ring rotated on %s", m.Name)
	return e.Pull(ctx, c.ID, nil, []janusv1beta1.ClusterItem{janusv1beta1.ClusterItem_CLUSTER_ITEM_TLS_TICKET_KEYS}, Actor)
}

// RenewTickets replaces every key of the ring on the member the secrets
// come from and has the others pull it: the members State.TicketsRenew
// names left knowing the ring - they must neither read the tickets the
// cluster issues from now on nor forge one it accepts. Each client makes
// one full handshake. Done, the names go.
func (e *Engine) RenewTickets(ctx context.Context, c *Cluster, actor string) error {
	left := e.Store.State(c.ID).TicketsRenew
	m := c.Member(c.SecretsFrom)
	if m == nil {
		return fmt.Errorf("no member %s", c.SecretsFrom)
	}
	if err := e.Nodes.RotateTickets(ctx, *m, true); err != nil {
		return fmt.Errorf("renew the TLS ticket key ring on %s: %w", m.Name, err)
	}
	if err := e.Pull(ctx, c.ID, nil, []janusv1beta1.ClusterItem{janusv1beta1.ClusterItem_CLUSTER_ITEM_TLS_TICKET_KEYS}, actor); err != nil {
		return fmt.Errorf("the TLS ticket key ring renewed on %s, not pulled by every member: %w", m.Name, err)
	}
	if len(left) > 0 {
		e.Journal(c.ID, actor, "tickets", m.Name, 0, "TLS ticket key ring renewed on %s and pulled by the others: no key %s knew is used or accepted any more", m.Name, strings.Join(left, ", "))
	} else {
		e.Journal(c.ID, actor, "tickets", m.Name, 0, "TLS ticket key ring renewed on %s and pulled by the others: every key replaced", m.Name)
	}
	return e.Store.UpdateState(c.ID, func(s *State) {
		s.TicketsRenew = slices.DeleteFunc(s.TicketsRenew, func(n string) bool { return slices.Contains(left, n) })
		s.TicketsRotated = time.Now().UTC()
	})
}

// newOnes are what's in now and wasn't in before.
func newOnes(now, before []string) []string {
	var out []string
	for _, x := range now {
		if !slices.Contains(before, x) {
			out = append(out, x)
		}
	}
	return out
}
