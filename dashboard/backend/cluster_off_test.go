package main

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/clusters"
)

// offNodes is clusterFake with members that are off: a call to one waits
// for its connection, as nodes.go's onceMore does, until the caller's
// deadline - for ever without one.
type offNodes struct {
	*clusterFake
	off map[string]bool
}

func (n offNodes) wait(ctx context.Context, m clusters.Member) error {
	if !n.off[m.Name] {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func (n offNodes) ClusterGet(ctx context.Context, m clusters.Member) (*janusv1beta1.ClusterInfo, error) {
	if err := n.wait(ctx, m); err != nil {
		return nil, err
	}
	return n.clusterFake.ClusterGet(ctx, m)
}

func (n offNodes) ClusterSet(ctx context.Context, m clusters.Member, req *janusv1beta1.ClusterSetRequest) (*janusv1beta1.ClusterInfo, error) {
	if err := n.wait(ctx, m); err != nil {
		return nil, err
	}
	return n.clusterFake.ClusterSet(ctx, m, req)
}

func (n offNodes) ClusterPull(ctx context.Context, m clusters.Member, from string, items []janusv1beta1.ClusterItem) ([]string, error) {
	if err := n.wait(ctx, m); err != nil {
		return nil, err
	}
	return n.clusterFake.ClusterPull(ctx, m, from, items)
}

func (n offNodes) ACMEStatus(ctx context.Context, m clusters.Member) (*janusv1beta1.ACMEStatusResponse, error) {
	if err := n.wait(ctx, m); err != nil {
		return nil, err
	}
	return n.clusterFake.ACMEStatus(ctx, m)
}

func (n offNodes) RotateTickets(ctx context.Context, m clusters.Member, renew bool) error {
	if err := n.wait(ctx, m); err != nil {
		return err
	}
	return n.clusterFake.RotateTickets(ctx, m, renew)
}

// A cluster whose members are off doesn't keep the loop from the others:
// each step of its check ends, and the next cluster's member certificates
// are renewed. A Controller had stopped at a demo cluster's Let's Encrypt,
// asked of a stopped VM without a deadline: the production cluster, next
// by name, was no longer checked for 11 days.
func TestClusterOffDoesNotStopTheLoop(t *testing.T) {
	ask, tell := clusters.AskTimeout, clusters.TellTimeout
	clusters.AskTimeout, clusters.TellTimeout = 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { clusters.AskTimeout, clusters.TellTimeout = ask, tell })

	for _, tc := range []struct {
		name  string
		off   []string
		renew bool // the ticket key ring waits to be renewed
	}{
		{"every member", []string{"lb-1", "lb-2"}, false},
		{"every member, the ticket keys to renew", []string{"lb-1", "lb-2"}, true},
		{"the member that orders", []string{"lb-1"}, true},
		{"a member that follows", []string{"lb-2"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, f, nodes := clusterApp(t, "lb-1", "lb-2", "lb-3", "lb-4")
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel) // a loop still stuck ends with the test
			create := func(name string, members ...string) *clusters.Cluster {
				t.Helper()
				c, err := a.clusters.Store.Create(name, 0, []string{"haproxy", "files"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := a.clusters.Store.Update(c.ID, func(c *clusters.Cluster) error {
					for _, m := range members {
						host, _, err := net.SplitHostPort(nodes[m].Address)
						if err != nil {
							return err
						}
						c.Members = append(c.Members, clusters.Member{NodeID: nodes[m].ID, Name: m, Address: host})
					}
					c.SecretsFrom = members[0]
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if err := a.clusters.Create(ctx, c.ID, members[0], "admin"); err != nil {
					t.Fatal(err)
				}
				c, _ = a.clusters.Store.Get(c.ID)
				return c
			}
			for _, m := range []string{"lb-1", "lb-2"} {
				f.nodes[m].acme = &janusv1beta1.ACMEStatusResponse{State: janusv1beta1.ModuleState_MODULE_STATE_RUNNING}
				f.nodes[m].acmeCfg = acmeTestConfig("tok-1", "pw-1")
			}
			demo, prod := create("demo", "lb-1", "lb-2"), create("prod", "lb-3", "lb-4")
			if tc.renew {
				if err := a.clusters.Store.UpdateState(demo.ID, func(s *clusters.State) { s.TicketsRenew = []string{"lb-9"} }); err != nil {
					t.Fatal(err)
				}
			}
			before := time.Now()
			f.notAfter = before.Add(clusters.MemberRenewBefore / 2)
			off := map[string]bool{}
			for _, m := range tc.off {
				off[m] = true
			}
			a.clusters.Nodes = offNodes{f, off}
			mark := f.mark()

			done := make(chan bool, 1)
			go func() { done <- a.clusters.reconcileAll(ctx) }()
			select {
			case again := <-done:
				if !again {
					t.Error("a member is off and the loop waits its 10 minutes")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the loop is stuck on the cluster whose members are off")
			}
			for _, m := range []string{"lb-3", "lb-4"} {
				if !slices.Contains(f.callsOf(m, mark), "ClusterSet lb-3,lb-4 +cert") {
					t.Errorf("%s's member certificate not renewed: %v", m, f.callsOf(m, mark))
				}
				if st := a.clusters.Store.State(prod.ID).Members[m]; st.Checked.Before(before) || st.Error != "" {
					t.Errorf("%s not checked: %+v", m, st)
				}
			}
			for _, m := range tc.off {
				if st := a.clusters.Store.State(demo.ID).Members[m]; st.Error == "" {
					t.Errorf("%s is off and no error says so", m)
				}
			}
			if tc.renew && len(a.clusters.Store.State(demo.ID).TicketsRenew) == 0 {
				t.Error("the ticket key ring counted as renewed with a member off")
			}
		})
	}
}
