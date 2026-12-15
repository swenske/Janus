package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"

	pb "github.com/swenske/Janus/gen/janus/v1beta1"
)

// Fleet-wide reads: what a health report needs, in one call. A small
// model asked for "the state of my fleet" called a tool per node, lost
// one to a mistyped name and filled its line with another node's
// figures; one answer per node, read now, leaves it nothing to guess.

// MaxFleetStatus nodes in one fleet_status call: past it, a filter.
const MaxFleetStatus = 60

func init() {
	register(&Tool{
		Name: "fleet_status",
		Description: "The state of many nodes at once, read now from each: its Janus version and slot, HAProxy version, cluster, " +
			"its backends' servers that are DOWN, in maintenance or draining, backends without a server, and the nodes that don't answer. " +
			"Start here for a health report or an overview; then the node's own tools for the details. All the nodes you see unless " +
			"nodes or label narrow it.",
		Effect: Read,
		RPCs:   []string{pb.SystemService_Version_FullMethodName, pb.HAProxyService_BackendList_FullMethodName},
		Schema: schema(`"nodes":{"type":"array","items":{"type":"string"},"description":"Names of the nodes to read (all when empty)."},` +
			`"label":{"type":"string","description":"Only the nodes with this label, as key=value."}`),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Nodes []string
				Label string
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			var names []string
			for _, n := range env.Nodes() {
				if a.Label != "" && !hasLabel(n.Labels, a.Label) {
					continue
				}
				if len(a.Nodes) > 0 && !wanted(a.Nodes, n) {
					continue
				}
				names = append(names, n.Name)
			}
			for _, w := range a.Nodes {
				if !contains(names, w) && !idIn(env.Nodes(), w) {
					// A name it doesn't know: the lookup's own message
					// ("did you mean...").
					if _, _, err := env.Node(w); err != nil {
						return "", err
					}
				}
			}
			sort.Strings(names)
			if len(names) == 0 {
				return "No node matches.", nil
			}
			if len(names) > MaxFleetStatus {
				return "", fmt.Errorf("%w: %d nodes - %d at most at once: give nodes or a label", ErrInput, len(names), MaxFleetStatus)
			}
			clusterOf := map[string]string{}
			for _, n := range env.Nodes() {
				clusterOf[n.Name] = n.Cluster
			}
			lines := make([]string, len(names))
			var wg sync.WaitGroup
			sem := make(chan struct{}, 8)
			for i, name := range names {
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					lines[i] = nodeStatus(ctx, env, name, clusterOf[name])
				}()
			}
			wg.Wait()
			down := 0
			for _, l := range lines {
				if strings.Contains(l, "didn't answer") {
					down++
				}
			}
			var b strings.Builder
			fmt.Fprintf(&b, "%d node(s), each read now (%s UTC). One line per node: what that node itself answered - never carry a line to another node.\n",
				len(names), time.Now().UTC().Format("2006-01-02 15:04"))
			for _, l := range lines {
				b.WriteString("- " + l + "\n")
			}
			if down == 0 {
				b.WriteString("Every node answered.")
			} else {
				fmt.Fprintf(&b, "%d node(s) didn't answer: nothing is known of them now.", down)
			}
			return b.String(), nil
		},
	})

	register(&Tool{
		Name: "fleet_clusters",
		Description: "The Controller's clusters: their members, the configuration version each member applied against the one it should have, " +
			"versions saved but not applied yet - their note and what they change in haproxy.cfg -, drift, errors.",
		Effect: Read,
		Schema: schema(`"cluster":{"type":"string","description":"One cluster's name; all when empty."}`),
		run: func(_ context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct{ Cluster string }
			if err := decode(in, &a); err != nil {
				return "", err
			}
			var out []string
			var names []string
			for _, c := range env.Clusters() {
				names = append(names, c.Name)
				if a.Cluster != "" && !strings.EqualFold(c.Name, a.Cluster) {
					continue
				}
				out = append(out, clusterText(c))
			}
			if len(out) == 0 {
				if a.Cluster != "" {
					if len(names) == 0 {
						return "", fmt.Errorf("no cluster %q: there is no cluster with a node you see", a.Cluster)
					}
					return "", fmt.Errorf("no cluster %q among %s", a.Cluster, strings.Join(names, ", "))
				}
				return "No cluster has a node you see.", nil
			}
			return strings.Join(out, "\n\n"), nil
		},
	})
}

func hasLabel(l map[string]string, sel string) bool {
	k, v, ok := strings.Cut(sel, "=")
	if !ok {
		_, has := l[strings.TrimSpace(sel)]
		return has
	}
	return l[strings.TrimSpace(k)] == strings.TrimSpace(v)
}

func wanted(want []string, n NodeInfo) bool {
	for _, w := range want {
		if strings.EqualFold(NormalizeName(w), n.Name) || w == n.ID {
			return true
		}
	}
	return false
}

func idIn(nodes []NodeInfo, w string) bool {
	for _, n := range nodes {
		if n.ID == w || strings.EqualFold(NormalizeName(w), n.Name) {
			return true
		}
	}
	return false
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if strings.EqualFold(x, NormalizeName(s)) {
			return true
		}
	}
	return false
}

// nodeStatus is one node's line.
func nodeStatus(ctx context.Context, env Env, name, cluster string) string {
	n, u, err := env.Node(name)
	if err != nil {
		return fmt.Sprintf("%s: not read: %v", name, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var v *pb.VersionResponse
	err = doNode(ctx, n, u, pb.SystemService_Version_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
		var err error
		v, err = sys(cc).Version(ctx, empty)
		return err
	})
	if err != nil {
		return fmt.Sprintf("%s: didn't answer (%v)", name, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: Janus %s", name, or(v.GetVersion(), "(not reported)"))
	if s := v.GetActiveSlot(); s != "" {
		fmt.Fprintf(&b, " on slot %s", s)
		if o := v.GetInactiveSlot(); o.GetVersion() != "" {
			fmt.Fprintf(&b, " (other slot %s, not running: %s)", o.GetSlot(), o.GetVersion())
		}
	} else {
		b.WriteString(" (no A/B slot)")
	}
	if h := v.GetHaproxy(); h.GetVersion() != "" {
		fmt.Fprintf(&b, "; HAProxy %s", h.GetVersion())
	}
	if cluster != "" {
		fmt.Fprintf(&b, "; member of the cluster %s", cluster)
	}
	var bl *pb.BackendListResponse
	err = doNode(ctx, n, u, pb.HAProxyService_BackendList_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
		var err error
		bl, err = hap(cc).BackendList(ctx, empty)
		return err
	})
	if err != nil {
		fmt.Fprintf(&b, "; backends not read (%v).", err)
		return b.String()
	}
	b.WriteString(". " + backendsText(bl))
	return b.String()
}

// backendsText counts a node's servers by state and names those not up.
func backendsText(bl *pb.BackendListResponse) string {
	count := map[string]int{}
	byState := map[string][]string{}
	var empty []string
	servers := 0
	for _, be := range bl.GetBackends() {
		if len(be.GetServers()) == 0 {
			empty = append(empty, be.GetName())
		}
		for _, s := range be.GetServers() {
			servers++
			st := strings.ToUpper(or(s.GetState(), "unknown"))
			count[st]++
			if st != "UP" {
				byState[st] = append(byState[st], fmt.Sprintf("%s/%s (%s)", be.GetName(), s.GetName(), s.GetAddress()))
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d backends, %d servers", len(bl.GetBackends()), servers)
	var states []string
	for st := range count {
		states = append(states, st)
	}
	sort.Strings(states)
	var parts []string
	for _, st := range states {
		parts = append(parts, fmt.Sprintf("%d %s", count[st], st))
	}
	if len(parts) > 0 {
		b.WriteString(": " + strings.Join(parts, ", "))
	}
	b.WriteString(".")
	for _, st := range states {
		if l := byState[st]; len(l) > 0 {
			fmt.Fprintf(&b, " %s: %s.", st, strings.Join(l, ", "))
		}
	}
	if len(byState) == 0 && servers > 0 {
		b.WriteString(" Every server is UP.")
	}
	if len(empty) > 0 {
		fmt.Fprintf(&b, " Backends without a server: %s.", strings.Join(empty, ", "))
	}
	return b.String()
}

func clusterText(c ClusterInfo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Cluster %s - the Controller manages its members' %s.", c.Name, strings.Join(c.Managed, ", "))
	if c.Busy {
		fmt.Fprintf(&b, " Busy now: %s.", or(c.Phase, "a change is being applied"))
	}
	if c.Error != "" {
		fmt.Fprintf(&b, " Last error: %s.", c.Error)
	}
	b.WriteString("\nMembers:")
	if len(c.Members) == 0 {
		b.WriteString(" none you see.")
	}
	for _, m := range c.Members {
		fmt.Fprintf(&b, "\n- %s: applied version %d", m.Name, m.Applied)
		if m.Applied != c.Desired {
			fmt.Fprintf(&b, " (not the desired %d)", c.Desired)
		}
		if m.Peers > 0 {
			fmt.Fprintf(&b, "; peers connected %d/%d", m.PeersUp, m.Peers)
		}
		if len(m.Drift) > 0 {
			fmt.Fprintf(&b, "; changed outside the cluster (drift): %s", strings.Join(m.Drift, ", "))
		}
		if len(m.Released) > 0 {
			fmt.Fprintf(&b, "; released from the cluster: %s", strings.Join(m.Released, ", "))
		}
		if m.Drained {
			b.WriteString("; drained")
		}
		if m.Release != "" {
			fmt.Fprintf(&b, "; runs Janus %s", m.Release)
			if m.Slot != "" {
				fmt.Fprintf(&b, " (slot %s)", m.Slot)
			}
		}
	}
	fmt.Fprintf(&b, "\nDesired configuration version: %d (the one the members should have).", c.Desired)
	if c.Latest > c.Desired {
		fmt.Fprintf(&b, " Newest saved version: %d - not applied yet.", c.Latest)
	} else {
		b.WriteString(" No newer version waits.")
	}
	if len(c.Versions) > 0 {
		b.WriteString("\nVersions, newest first:")
		for _, v := range c.Versions {
			fmt.Fprintf(&b, "\n- %d", v.Number)
			if v.Note != "" {
				fmt.Fprintf(&b, " %q", v.Note)
			}
			fmt.Fprintf(&b, " by %s, %s", or(v.Author, "?"), v.Created.UTC().Format("2006-01-02 15:04 UTC"))
			switch {
			case v.Number == c.Desired:
				b.WriteString(" (desired)")
			case v.Number > c.Desired:
				b.WriteString(" (not applied)")
			}
		}
	}
	if c.Pending != "" {
		fmt.Fprintf(&b, "\nWhat version %d changes in haproxy.cfg against version %d:\n%s", c.Latest, c.Desired, c.Pending)
	}
	return b.String()
}
