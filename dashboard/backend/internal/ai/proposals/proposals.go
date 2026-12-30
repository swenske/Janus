// Package proposals holds the changes the AI assistant proposes: each
// waits for the person who asked, who approves it - applied then, as
// that person, once - or rejects it. Nothing here runs on its own.
package proposals

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
)

// Wait is how long a proposal waits for its decision; DetachedWait an
// MCP client's (the user decides on another screen than the one they
// asked from), Keep how long it stays readable once decided.
const (
	Wait         = 10 * time.Minute
	DetachedWait = 30 * time.Minute
	Keep         = time.Hour
)

// State is where a proposal is.
type State string

const (
	Pending  State = "pending"
	Running  State = "running" // approved, being applied
	Applied  State = "applied"
	Failed   State = "failed"
	Rejected State = "rejected"
	Expired  State = "expired" // no decision in time, or the turn ended
)

// Final says whether nothing more happens to it.
func (s State) Final() bool { return s != Pending && s != Running }

// Proposal is one change, as its card shows it.
type Proposal struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // haproxy_config, server_state, sysctl, probe, capture
	Node     string `json:"node"` // the node's ID
	NodeName string `json:"node_name"`
	// Title says what, in a line; Change shows it (a diff of haproxy.cfg
	// with its secrets masked, a server's state); Notes say how it's
	// applied and undone - all three Controller-made.
	Title  string   `json:"title"`
	Change string   `json:"change"`
	Notes  []string `json:"notes,omitempty"`
	// Why is the assistant's reason, its aliases put back.
	Why string `json:"why"`
	// Via is where it comes from when no conversation waits for it: an
	// MCP client's token name.
	Via     string     `json:"via,omitempty"`
	State   State      `json:"state"`
	Result  string     `json:"result,omitempty"`
	Created time.Time  `json:"created"`
	Expires time.Time  `json:"expires"`
	Decided *time.Time `json:"decided,omitempty"`
	// Trial: applied on trial - undone by the node itself at RevertAt
	// unless the user confirms it first (Settle).
	Trial *Trial `json:"trial,omitempty"`
	// Download: a file the applied proposal left for its author (a
	// packet capture) - on the card, never sent to the model.
	Download *Download `json:"download,omitempty"`
}

// Download is a file an applied proposal left: the captures' store
// keeps it, for its author only (GET /api/ai/captures/{id}).
type Download struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Size    int       `json:"size"`
	Expires time.Time `json:"expires"`
}

// Attach tells the board, from an Apply, that it left d for the
// proposal's author.
func Attach(ctx context.Context, d Download) {
	if r, ok := ctx.Value(trialKey{}).(*trialRec); ok {
		r.download = &d
	}
}

// Trial is an applied change waiting for its confirmation.
type Trial struct {
	RevertAt time.Time `json:"revert_at"`
	// Settled: "confirmed" or "undone" through Settle; empty while it
	// waits - or once RevertAt is past, whatever happened elsewhere.
	Settled string `json:"settled,omitempty"`
	Result  string `json:"result,omitempty"`
}

// Settle confirms (or undoes) the trial an Apply started, as u.
type Settle func(ctx context.Context, u nodeproxy.User, confirm bool) (string, error)

type trialKey struct{}

type trialRec struct {
	at       time.Time
	settle   Settle
	download *Download
}

// OnTrial tells the board, from an Apply, that the change it made is on
// trial until revertAt: the proposal stays on the board until then, for
// its author to confirm or undo through Settle.
func OnTrial(ctx context.Context, revertAt time.Time, settle Settle) {
	if r, ok := ctx.Value(trialKey{}).(*trialRec); ok {
		r.at, r.settle = revertAt, settle
	}
}

// Apply makes the change as u: the node's answer, or why not.
type Apply func(ctx context.Context, u nodeproxy.User) (string, error)

// Errors of Decide.
var (
	ErrNone    = errors.New("no proposal waits with this ID")
	ErrDecided = errors.New("this proposal is already decided")
	// Settle's.
	ErrNoTrial   = errors.New("this proposal has no trial waiting: already confirmed or undone")
	ErrTrialOver = errors.New("the trial is over: unless it was confirmed elsewhere, the node put the previous values back")
)

type item struct {
	p       Proposal
	account string
	apply   Apply
	changed func(Proposal)
	done    chan struct{}
	// detached: no turn waits for it (MCP) - the board expires it and
	// lets it go Keep after its decision.
	detached bool
	// settle: its trial's, once applied on trial; settling while it runs.
	settle   Settle
	settling bool
}

// Board is the proposals waiting, in memory: a conversation's lives only
// as long as the turn that made it waits for it; an MCP client's until
// Keep after its decision.
type Board struct {
	// Wait is how long a proposal waits (default Wait); Now the clock.
	Wait time.Duration
	Now  func() time.Time

	mu    sync.Mutex
	items map[string]*item
}

func (b *Board) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// Open puts p on the board for account, the only one who may decide
// it. changed is told each state it takes (from whichever goroutine
// changed it).
func (b *Board) Open(account string, p Proposal, apply Apply, changed func(Proposal)) Proposal {
	wait := b.Wait
	if wait <= 0 {
		wait = Wait
	}
	return b.open(account, p, apply, changed, wait, false)
}

// OpenDetached puts p on the board for account with no turn waiting
// for it (an MCP client's): it waits DetachedWait, and Pending lists
// it.
func (b *Board) OpenDetached(account string, p Proposal, apply Apply) Proposal {
	return b.open(account, p, apply, nil, DetachedWait, true)
}

func (b *Board) open(account string, p Proposal, apply Apply, changed func(Proposal), wait time.Duration, detached bool) Proposal {
	if changed == nil {
		changed = func(Proposal) {}
	}
	var id [9]byte
	_, _ = rand.Read(id[:])
	p.ID = "p" + hex.EncodeToString(id[:])
	p.State, p.Result, p.Decided = Pending, "", nil
	p.Created = b.now().UTC()
	p.Expires = p.Created.Add(wait)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.items == nil {
		b.items = map[string]*item{}
	}
	b.items[p.ID] = &item{p: p, account: account, apply: apply, changed: changed, done: make(chan struct{}), detached: detached}
	b.sweepLocked()
	return p
}

// Get is a proposal account may decide.
func (b *Board) Get(account, id string) (Proposal, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sweepLocked()
	it, ok := b.items[id]
	if !ok || it.account != account {
		return Proposal{}, false
	}
	return it.p, true
}

// Pending are account's detached proposals still on the board - waiting,
// or decided less than Keep ago -, newest first.
func (b *Board) Pending(account string) []Proposal {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sweepLocked()
	out := []Proposal{}
	for _, it := range b.items {
		if it.detached && it.account == account {
			out = append(out, it.p)
		}
	}
	slices.SortFunc(out, func(x, y Proposal) int { return y.Created.Compare(x.Created) })
	return out
}

// sweepLocked expires the detached proposals past their time and lets
// those decided more than Keep ago go - a turn's are its own (Await).
func (b *Board) sweepLocked() {
	now := b.now()
	for id, it := range b.items {
		if it.settle != nil {
			// On trial: kept for its author until Keep past its end.
			if now.Sub(it.p.Trial.RevertAt) > Keep {
				delete(b.items, id)
			}
			continue
		}
		if !it.detached {
			continue
		}
		if it.p.State == Pending && !now.Before(it.p.Expires) {
			t := now.UTC()
			it.p.State, it.p.Result, it.p.Decided = Expired, "no decision", &t
			close(it.done)
		}
		if it.p.State.Final() && it.p.Decided != nil && now.Sub(*it.p.Decided) > Keep {
			delete(b.items, id)
		}
	}
}

// Decide is account's decision, once: approved, the change is applied
// as u (Running, then Applied or Failed); rejected, nothing is.
func (b *Board) Decide(ctx context.Context, account, id string, approve bool, u nodeproxy.User) (Proposal, error) {
	b.mu.Lock()
	b.sweepLocked()
	it, ok := b.items[id]
	if !ok || it.account != account {
		b.mu.Unlock()
		return Proposal{}, ErrNone
	}
	if it.p.State != Pending {
		p := it.p
		b.mu.Unlock()
		return p, ErrDecided
	}
	now := b.now().UTC()
	it.p.Decided = &now
	if !approve {
		it.p.State, it.p.Result = Rejected, "rejected by "+account
		p := it.finish()
		b.mu.Unlock()
		it.changed(p)
		return p, nil
	}
	it.p.State = Running
	running := it.p
	b.mu.Unlock()
	it.changed(running)

	rec := &trialRec{}
	out, err := it.apply(context.WithValue(ctx, trialKey{}, rec), u)
	b.mu.Lock()
	if err != nil {
		it.p.State, it.p.Result = Failed, err.Error()
	} else {
		it.p.State, it.p.Result = Applied, out
		it.p.Download = rec.download
		if rec.settle != nil {
			it.p.Trial, it.settle = &Trial{RevertAt: rec.at.UTC()}, rec.settle
		}
	}
	p := it.finish()
	b.mu.Unlock()
	it.changed(p)
	return p, nil
}

// finish closes it, under mu.
func (it *item) finish() Proposal {
	close(it.done)
	return it.p
}

// Await returns the proposal once it's decided - or expired at its
// time or when ctx ends while it's still pending; an approval being
// applied is waited for whatever ctx says. It's then off the board.
func (b *Board) Await(ctx context.Context, id string) Proposal {
	b.mu.Lock()
	it, ok := b.items[id]
	b.mu.Unlock()
	if !ok {
		return Proposal{ID: id, State: Expired}
	}
	defer func() {
		b.mu.Lock()
		if it.settle == nil { // a trial waits for its author
			delete(b.items, id)
		}
		b.mu.Unlock()
	}()
	timer := time.NewTimer(it.p.Expires.Sub(b.now()))
	defer timer.Stop()
	select {
	case <-it.done:
	case <-ctx.Done():
	case <-timer.C:
	}
	b.mu.Lock()
	if it.p.State == Pending {
		it.p.State, it.p.Result = Expired, "no decision"
		if ctx.Err() != nil {
			it.p.Result = "the turn ended before a decision"
		}
		p := it.finish()
		b.mu.Unlock()
		it.changed(p)
		return p
	}
	b.mu.Unlock()
	<-it.done
	b.mu.Lock()
	defer b.mu.Unlock()
	return it.p
}

// Settle confirms (or undoes) account's proposal applied on trial, as u,
// once - a failure leaves it waiting, to try again.
func (b *Board) Settle(ctx context.Context, account, id string, confirm bool, u nodeproxy.User) (Proposal, error) {
	b.mu.Lock()
	b.sweepLocked()
	it, ok := b.items[id]
	if !ok || it.account != account {
		b.mu.Unlock()
		return Proposal{}, ErrNone
	}
	p := it.p
	switch {
	case it.settle == nil || it.settling || p.Trial.Settled != "":
		b.mu.Unlock()
		return p, ErrNoTrial
	case !b.now().Before(p.Trial.RevertAt):
		b.mu.Unlock()
		return p, ErrTrialOver
	}
	it.settling = true
	b.mu.Unlock()

	out, err := it.settle(ctx, u, confirm)
	b.mu.Lock()
	it.settling = false
	if err != nil {
		p := it.p
		b.mu.Unlock()
		return p, err
	}
	t := *it.p.Trial // copies handed out share the old one
	t.Settled, t.Result = "undone", out
	if confirm {
		t.Settled = "confirmed"
	}
	it.p.Trial = &t
	p = it.p
	b.mu.Unlock()
	it.changed(p)
	return p, nil
}
