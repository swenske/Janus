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
