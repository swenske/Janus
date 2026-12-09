package proposals

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
)

type seen struct {
	mu     sync.Mutex
	states []State
}

func (s *seen) add(p Proposal) {
	s.mu.Lock()
	s.states = append(s.states, p.State)
	s.mu.Unlock()
}

func (s *seen) list() []State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]State(nil), s.states...)
}

// Approved once, by its author only, applied as the user given then.
func TestApprovedOnceByItsAuthor(t *testing.T) {
	b := &Board{}
	var applied atomic.Int32
	var as atomic.Value
	s := &seen{}
	p := b.Open("olga", Proposal{Kind: "server_state", Node: "n1"}, func(_ context.Context, u nodeproxy.User) (string, error) {
		applied.Add(1)
		as.Store(u.Name)
		return "done", nil
	}, s.add)
	if p.State != Pending || p.ID == "" || !p.Expires.After(p.Created) {
		t.Fatalf("opened: %+v", p)
	}
	got := make(chan Proposal)
	go func() { got <- b.Await(context.Background(), p.ID) }()

	if _, err := b.Decide(context.Background(), "rita", p.ID, true, nodeproxy.User{Name: "rita"}); !errors.Is(err, ErrNone) {
		t.Fatalf("someone else decided it: %v", err)
	}
	if _, ok := b.Get("rita", p.ID); ok {
		t.Fatal("someone else saw it")
	}
	// Two tabs approve at once: one applies.
	var wg sync.WaitGroup
	var decided atomic.Int32
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.Decide(context.Background(), "olga", p.ID, true, nodeproxy.User{Name: "olga"}); err == nil {
				decided.Add(1)
			}
		}()
	}
	wg.Wait()
	if decided.Load() != 1 || applied.Load() != 1 || as.Load() != "olga" {
		t.Fatalf("decided %d, applied %d as %v", decided.Load(), applied.Load(), as.Load())
	}
	out := <-got
	if out.State != Applied || out.Result != "done" || out.Decided == nil {
		t.Fatalf("awaited: %+v", out)
	}
	if st := s.list(); len(st) != 2 || st[0] != Running || st[1] != Applied {
		t.Fatalf("states told: %v", st)
	}
	if _, ok := b.Get("olga", p.ID); ok {
		t.Fatal("still on the board after its turn got it")
	}
}

// Rejected: nothing applied. A failure: the node's reason.
func TestRejectedAndFailed(t *testing.T) {
	b := &Board{}
	never := func(context.Context, nodeproxy.User) (string, error) { t.Error("applied"); return "", nil }
	p := b.Open("olga", Proposal{}, never, func(Proposal) {})
	go func() { _, _ = b.Decide(context.Background(), "olga", p.ID, false, nodeproxy.User{}) }()
	if out := b.Await(context.Background(), p.ID); out.State != Rejected {
		t.Fatalf("rejected: %+v", out)
	}
	p = b.Open("olga", Proposal{}, func(context.Context, nodeproxy.User) (string, error) {
		return "", errors.New("the configuration changed since it was read")
	}, func(Proposal) {})
	go func() { _, _ = b.Decide(context.Background(), "olga", p.ID, true, nodeproxy.User{}) }()
	if out := b.Await(context.Background(), p.ID); out.State != Failed || !strings.Contains(out.Result, "changed") {
		t.Fatalf("failed: %+v", out)
	}
}

// No decision in time, or the turn stopped: expired, and too late to
// approve. An approval being applied is waited for.
func TestExpired(t *testing.T) {
	b := &Board{Wait: 50 * time.Millisecond}
	p := b.Open("olga", Proposal{}, func(context.Context, nodeproxy.User) (string, error) { return "", nil }, func(Proposal) {})
	if out := b.Await(context.Background(), p.ID); out.State != Expired {
		t.Fatalf("not decided: %+v", out)
	}
	if _, err := b.Decide(context.Background(), "olga", p.ID, true, nodeproxy.User{}); !errors.Is(err, ErrNone) {
		t.Fatalf("approved after it expired: %v", err)
	}

	b.Wait = time.Minute
	p = b.Open("olga", Proposal{}, nil, func(Proposal) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if out := b.Await(ctx, p.ID); out.State != Expired || !strings.Contains(out.Result, "turn ended") {
		t.Fatalf("stopped turn: %+v", out)
	}

	release := make(chan struct{})
	p = b.Open("olga", Proposal{}, func(context.Context, nodeproxy.User) (string, error) {
		<-release
		return "reloaded", nil
	}, func(Proposal) {})
	go func() { _, _ = b.Decide(context.Background(), "olga", p.ID, true, nodeproxy.User{}) }()
	for {
		if q, _ := b.Get("olga", p.ID); q.State == Running {
			break
		}
		time.Sleep(time.Millisecond)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	go func() { time.Sleep(20 * time.Millisecond); close(release) }()
	if out := b.Await(ctx, p.ID); out.State != Applied {
		t.Fatalf("an approval being applied wasn't waited for: %+v", out)
	}
}

// An MCP client's proposal: listed for its author only, decided once,
// readable Keep after its decision, then gone; one left alone lapses.
func TestDetached(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	b := &Board{Now: func() time.Time { return now }}
	ran := 0
	apply := func(context.Context, nodeproxy.User) (string, error) { ran++; return "done", nil }
	p1 := b.OpenDetached("olga", Proposal{Title: "one", Via: "laptop"}, apply)
	now = now.Add(time.Minute)
	p2 := b.OpenDetached("olga", Proposal{Title: "two"}, apply)
	b.Open("olga", Proposal{Title: "a turn's"}, apply, nil)
	if l := b.Pending("olga"); len(l) != 2 || l[0].ID != p2.ID || l[1].ID != p1.ID || l[1].Via != "laptop" {
		t.Fatalf("pending: %+v", l)
	}
	if l := b.Pending("rita"); len(l) != 0 {
		t.Fatalf("another account's: %+v", l)
	}
	if _, err := b.Decide(context.Background(), "rita", p1.ID, true, nodeproxy.User{}); !errors.Is(err, ErrNone) {
		t.Fatalf("decided by another: %v", err)
	}
	got, err := b.Decide(context.Background(), "olga", p1.ID, true, nodeproxy.User{})
	if err != nil || got.State != Applied || ran != 1 {
		t.Fatalf("approve: %+v %v (ran %d)", got, err, ran)
	}
	if _, err := b.Decide(context.Background(), "olga", p1.ID, true, nodeproxy.User{}); !errors.Is(err, ErrDecided) || ran != 1 {
		t.Fatalf("twice: %v (ran %d)", err, ran)
	}
	now = now.Add(DetachedWait)
	if g, ok := b.Get("olga", p2.ID); !ok || g.State != Expired {
		t.Fatalf("left alone: %+v %v", g, ok)
	}
	if _, err := b.Decide(context.Background(), "olga", p2.ID, true, nodeproxy.User{}); !errors.Is(err, ErrDecided) || ran != 1 {
		t.Fatalf("approved once lapsed: %v (ran %d)", err, ran)
	}
	if g, ok := b.Get("olga", p1.ID); !ok || g.State != Applied {
		t.Fatalf("readable after its decision: %+v %v", g, ok)
	}
	now = now.Add(Keep + time.Minute)
	if _, ok := b.Get("olga", p1.ID); ok {
		t.Fatal("kept past Keep")
	}
	if l := b.Pending("olga"); len(l) != 0 {
		t.Fatalf("still listed: %+v", l)
	}
}

// A change applied on trial stays on the board after its turn, for its
// author to confirm or undo once, before the node undoes it itself.
func TestTrial(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	b := &Board{Now: func() time.Time { return now }}
	var settled []bool
	fail := true
	apply := func(ctx context.Context, _ nodeproxy.User) (string, error) {
		OnTrial(ctx, now.Add(10*time.Minute), func(_ context.Context, _ nodeproxy.User, confirm bool) (string, error) {
			if fail {
				fail = false
				return "", errors.New("node unreachable")
			}
			settled = append(settled, confirm)
			return "saved", nil
		})
		return "on trial", nil
	}
	var seen []Proposal
	p := b.Open("olga", Proposal{Title: "somaxconn"}, apply, func(q Proposal) { seen = append(seen, q) })
	done := make(chan Proposal)
	go func() { done <- b.Await(context.Background(), p.ID) }()
	got, err := b.Decide(context.Background(), "olga", p.ID, true, nodeproxy.User{})
	if err != nil || got.State != Applied || got.Trial == nil || !got.Trial.RevertAt.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("approve: %+v %v", got, err)
	}
	if out := <-done; out.Trial == nil || out.Trial.Settled != "" {
		t.Fatalf("the turn's outcome: %+v", out)
	}
	if _, ok := b.Get("olga", p.ID); !ok {
		t.Fatal("gone with its turn while on trial")
	}
	if _, err := b.Settle(context.Background(), "rita", p.ID, true, nodeproxy.User{}); !errors.Is(err, ErrNone) {
		t.Fatalf("settled by another: %v", err)
	}
	if _, err := b.Settle(context.Background(), "olga", p.ID, true, nodeproxy.User{}); err == nil || err.Error() != "node unreachable" {
		t.Fatalf("a failure: %v", err)
	}
	got, err = b.Settle(context.Background(), "olga", p.ID, true, nodeproxy.User{})
	if err != nil || got.Trial.Settled != "confirmed" || got.Trial.Result != "saved" || len(settled) != 1 || !settled[0] {
		t.Fatalf("confirm after a failure: %+v %v %v", got, err, settled)
	}
	if last := seen[len(seen)-1]; last.Trial == nil || last.Trial.Settled != "confirmed" {
		t.Fatalf("not told: %+v", last)
	}
	if _, err := b.Settle(context.Background(), "olga", p.ID, false, nodeproxy.User{}); !errors.Is(err, ErrNoTrial) || len(settled) != 1 {
		t.Fatalf("settled twice: %v %v", err, settled)
	}

	// One left alone: over at its time, then let go.
	q := b.OpenDetached("olga", Proposal{Title: "file-max"}, apply)
	if _, err := b.Decide(context.Background(), "olga", q.ID, true, nodeproxy.User{}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Minute)
	if _, err := b.Settle(context.Background(), "olga", q.ID, true, nodeproxy.User{}); !errors.Is(err, ErrTrialOver) || len(settled) != 1 {
		t.Fatalf("past its time: %v %v", err, settled)
	}
	now = now.Add(Keep + time.Minute)
	if _, ok := b.Get("olga", q.ID); ok {
		t.Fatal("kept past Keep after its trial")
	}
	if _, ok := b.Get("olga", p.ID); ok {
		t.Fatal("the settled one kept past Keep")
	}
}
