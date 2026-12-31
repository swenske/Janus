package secshare

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// fleet is three nodes with the extension and one without; each holds
// blocks, and remembers what it was lent.
type fleet struct {
	nodes  []Node
	blocks map[string][]Block
	lent   []string // "receiver <- origin target duration"
	refuse map[string]bool
	// fail are the nodes that don't answer, each after slow.
	fail map[string]bool
	slow time.Duration
	now  time.Time
}

func (f *fleet) List() []Node { return f.nodes }

func (f *fleet) Blocks(_ context.Context, n Node) ([]Block, error) {
	if n.ID == "plain" {
		return nil, ErrNoExtension
	}
	if n.ID == "down" || f.fail[n.ID] {
		time.Sleep(f.slow)
		return nil, errors.New("connection refused")
	}
	return f.blocks[n.ID], nil
}

func (f *fleet) Lend(_ context.Context, n Node, origin string, b Block, d time.Duration) error {
	if f.refuse[n.ID+" "+b.Target] {
		return errors.New(b.Target + " is allowed by the policy")
	}
	f.lent = append(f.lent, fmt.Sprintf("%s <- %s %s %s", n.Name, origin, b.Target, d))
	// The receiver holds it now, as the fleet's.
	held := f.blocks[n.ID]
	held = slices.DeleteFunc(held, func(x Block) bool { return x.Target == b.Target && x.Origin == "fleet" })
	f.blocks[n.ID] = append(held, Block{Target: b.Target, Cause: b.Cause, Origin: "fleet", Until: f.now.Add(d)})
	return nil
}

func newFleet() (*fleet, *Engine) {
	f := &fleet{
		nodes: []Node{
			{ID: "a", Name: "lb-a", Clusters: []string{"edge"}},
			{ID: "b", Name: "lb-b", Clusters: []string{"edge"}},
			{ID: "c", Name: "lb-c"},
			{ID: "plain", Name: "old"},
		},
		blocks: map[string][]Block{},
		refuse: map[string]bool{},
		now:    time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC),
	}
	e := New(f)
	e.Now = func() time.Time { return f.now }
	return f, e
}

func TestRound(t *testing.T) {
	f, e := newFleet()
	on := Settings{Enabled: true, Lend: "15m"}
	f.blocks["a"] = []Block{
		{Target: "198.51.100.7", Cause: "probe", Origin: "engine", Until: f.now.Add(time.Hour)},
		{Target: "198.51.100.8", Cause: "manual", Origin: "operator"},
		{Target: "198.51.100.9", Cause: "flood", Origin: "engine", Until: f.now.Add(2 * time.Minute)},
	}
	e.Round(context.Background(), on)
	want := []string{
		"lb-b <- lb-a 198.51.100.7 15m0s", "lb-c <- lb-a 198.51.100.7 15m0s",
		"lb-b <- lb-a 198.51.100.8 15m0s", "lb-c <- lb-a 198.51.100.8 15m0s",
		// One with two minutes left there is lent for two minutes.
		"lb-b <- lb-a 198.51.100.9 2m0s", "lb-c <- lb-a 198.51.100.9 2m0s",
	}
	if !slices.Equal(f.lent, want) {
		t.Fatalf("lent = %v\nwant %v", f.lent, want)
	}
	st := e.Status()
	if st["a"].Gives != 3 || st["b"].Receives != 0 || st["plain"].Extension || !st["c"].Extension {
		t.Errorf("status = %+v", st)
	}
	// The next rounds: what the others received is theirs to hold, not
	// to pass on - nothing goes back to lb-a, nothing is sent twice.
	f.lent = nil
	f.now = f.now.Add(time.Minute)
	e.Round(context.Background(), on)
	if len(f.lent) != 0 {
		t.Errorf("a minute later, sent again or passed on: %v", f.lent)
	}
	if st := e.Status(); st["b"].Receives != 3 || st["c"].Receives != 3 {
		t.Errorf("what the others hold: %+v", st)
	}
	// Before it would lapse - a third of the lend - it is renewed.
	f.now = f.now.Add(5 * time.Minute)
	f.blocks["a"] = f.blocks["a"][:2] // the two-minute one is over
	e.Round(context.Background(), on)
	if len(f.lent) != 4 {
		t.Errorf("renewal: %v", f.lent)
	}
	// Unblocked on lb-a: nothing is renewed any more, it lapses on the
	// others by itself.
	f.lent = nil
	f.blocks["a"] = nil
	f.now = f.now.Add(6 * time.Minute)
	e.Round(context.Background(), on)
	if len(f.lent) != 0 {
		t.Errorf("a block its origin no longer holds was renewed: %v", f.lent)
	}
}

func TestScopeAndKinds(t *testing.T) {
	f, e := newFleet()
	f.blocks["a"] = []Block{{Target: "198.51.100.7", Origin: "engine"}, {Target: "198.51.100.8", Origin: "operator"}}
	f.blocks["c"] = []Block{{Target: "198.51.100.9", Origin: "report"}}
	// Within a cluster only: lb-c is in none, and gives nothing.
	e.Round(context.Background(), Settings{Enabled: true, Scope: ScopeCluster})
	if want := []string{"lb-b <- lb-a 198.51.100.7 15m0s", "lb-b <- lb-a 198.51.100.8 15m0s"}; !slices.Equal(f.lent, want) {
		t.Errorf("cluster scope: %v", f.lent)
	}
	// The operators' blocks only.
	f, e = newFleet()
	f.blocks["a"] = []Block{{Target: "198.51.100.7", Origin: "engine"}, {Target: "198.51.100.8", Origin: "operator"}}
	no := false
	e.Round(context.Background(), Settings{Enabled: true, Detected: &no})
	if want := []string{"lb-b <- lb-a 198.51.100.8 15m0s", "lb-c <- lb-a 198.51.100.8 15m0s"}; !slices.Equal(f.lent, want) {
		t.Errorf("manual only: %v", f.lent)
	}
	// Off: nothing, and the status still says who has the extension.
	f, e = newFleet()
	f.blocks["a"] = []Block{{Target: "198.51.100.7", Origin: "engine"}}
	e.Round(context.Background(), Settings{})
	if len(f.lent) != 0 || !e.Status()["a"].Extension {
		t.Errorf("off: %v %+v", f.lent, e.Status())
	}
}

func TestBoundAndRefusals(t *testing.T) {
	f, e := newFleet()
	// A node that goes wrong: 150 blocks at once. A hundred are shared.
	for i := range 150 {
		f.blocks["a"] = append(f.blocks["a"], Block{Target: fmt.Sprintf("203.0.%d.%d", i/200, i%200+1), Origin: "engine"})
	}
	e.Round(context.Background(), Settings{Enabled: true})
	if st := e.Status()["a"]; st.Gives != 100 || st.HeldBack != 50 || len(f.lent) != 200 {
		t.Errorf("bound: %+v, %d lent", st, len(f.lent))
	}
	// The same hundred go on being renewed; the others wait for the hour.
	f.lent = nil
	f.now = f.now.Add(10 * time.Minute)
	e.Round(context.Background(), Settings{Enabled: true})
	if st := e.Status()["a"]; st.Gives != 100 || st.HeldBack != 50 || len(f.lent) != 200 {
		t.Errorf("ten minutes later: %+v, %d lent", st, len(f.lent))
	}
	f.now = f.now.Add(time.Hour)
	e.Round(context.Background(), Settings{Enabled: true})
	if st := e.Status()["a"]; st.Gives != 150 || st.HeldBack != 0 {
		t.Errorf("an hour later: %+v", st)
	}

	// A node that refuses a block - the address is allowed there - says
	// so, and the others still get it.
	f, e = newFleet()
	f.blocks["a"] = []Block{{Target: "198.51.100.7", Origin: "engine"}}
	f.refuse["b 198.51.100.7"] = true
	e.Round(context.Background(), Settings{Enabled: true})
	if want := []string{"lb-c <- lb-a 198.51.100.7 15m0s"}; !slices.Equal(f.lent, want) {
		t.Errorf("one refusal: %v", f.lent)
	}
	if st := e.Status()["b"]; st.Error == "" {
		t.Error("the refusal isn't in the node's status")
	}
	// And is tried again at the next round, not remembered as sent.
	f.refuse = map[string]bool{}
	f.lent = nil
	f.now = f.now.Add(time.Minute)
	e.Round(context.Background(), Settings{Enabled: true})
	if want := []string{"lb-b <- lb-a 198.51.100.7 15m0s"}; !slices.Equal(f.lent, want) {
		t.Errorf("after the refusal: %v", f.lent)
	}
}

func TestSettings(t *testing.T) {
	for _, bad := range []Settings{{Scope: "world"}, {Lend: "soon"}, {Lend: "10s"}, {Lend: "48h"}, {PerNodePerHour: -1}} {
		if len(bad.Check()) == 0 {
			t.Errorf("%+v accepted", bad)
		}
	}
	dir := t.TempDir()
	if s, err := Load(dir); err != nil || s.Enabled {
		t.Errorf("no file: %+v %v", s, err)
	}
	if err := Save(dir, Settings{Enabled: true, Scope: ScopeCluster, Lend: "30m"}); err != nil {
		t.Fatal(err)
	}
	if s, err := Load(dir); err != nil || !s.Enabled || s.lend() != 30*time.Minute || s.scope() != ScopeCluster || s.perHour() != DefaultPerHour {
		t.Errorf("reloaded: %+v %v", s, err)
	}
}

// A node that doesn't answer keeps what was last known of it - one never
// heard isn't said to have the extension - and a round asks the nodes at
// once: those that are off don't make a block wait their timeouts in
// turn.
func TestUnreachableNodes(t *testing.T) {
	f, e := newFleet()
	f.fail = map[string]bool{}
	for i := range 6 {
		f.nodes = append(f.nodes, Node{ID: fmt.Sprintf("off%d", i), Name: fmt.Sprintf("lb-off%d", i)})
		f.fail[fmt.Sprintf("off%d", i)] = true
	}
	f.blocks["a"] = []Block{{Target: "198.51.100.7", Cause: "probe", Origin: "detection"}}
	f.slow = 150 * time.Millisecond
	started := time.Now()
	e.Round(context.Background(), Settings{Enabled: true})
	if took := time.Since(started); took > 6*f.slow/2 {
		t.Errorf("a round with 6 nodes off took %s: they were asked one after the other", took)
	}
	st := e.Status()
	for i := range 6 {
		if s := st[fmt.Sprintf("off%d", i)]; s.Extension || s.Error == "" {
			t.Errorf("a node never heard: %+v", s)
		}
	}
	if st["plain"].Extension || !st["a"].Extension || !st["c"].Extension {
		t.Errorf("the others: %+v", st)
	}
	if !slices.ContainsFunc(f.lent, func(l string) bool { return len(l) > 4 && l[:4] == "lb-c" }) {
		t.Errorf("the block didn't reach lb-c past the nodes that are off: %v", f.lent)
	}
	// One that answered, then went off: still known to have the extension.
	f.slow = 0
	f.fail["c"] = true
	e.Round(context.Background(), Settings{Enabled: true})
	if s := e.Status()["c"]; !s.Extension || s.Error == "" {
		t.Errorf("a node that answered before: %+v", s)
	}
}
