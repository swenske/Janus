// Package secshare passes the blocks one node of a fleet decided on to
// the others (docs/guide/security-extension.md "Across a fleet"): an
// address that hammers one node is refused by all of them before it
// tries the next.
//
// A shared block is lent, not given: it lasts Lend on the nodes that
// receive it and is renewed while the node that decided it still holds
// it. Unblocked there, or over, it lapses everywhere within Lend - no
// node is ever told to unblock, so a Controller that goes away leaves
// nothing stuck. What a node received is marked as the fleet's and never
// passed on again; a node gives at most PerNodePerHour new blocks an
// hour, so one that goes wrong can't have the fleet refuse the world.
package secshare

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Scopes: who receives a node's blocks.
const (
	ScopeFleet   = "fleet"   // every node that has the security extension
	ScopeCluster = "cluster" // the other members of its cluster only
)

// Defaults.
const (
	DefaultLend    = 15 * time.Minute
	MinLend        = time.Minute
	MaxLend        = 24 * time.Hour
	DefaultPerHour = 100
	MaxPerHour     = 10_000
	// renewShare is the part of Lend after which a shared block is sent
	// again: twice before it would lapse.
	renewShare = 3
)

// Settings say whether and how blocks are shared.
type Settings struct {
	Enabled bool `json:"enabled"`
	// Scope: "fleet" (the default) or "cluster".
	Scope string `json:"scope,omitempty"`
	// Lend is how long a shared block lasts on the nodes that receive it
	// before it must be renewed ("15m").
	Lend string `json:"lend,omitempty"`
	// PerNodePerHour bounds the new blocks one node gives the others in
	// an hour (100).
	PerNodePerHour int `json:"per_node_per_hour,omitempty"`
	// Manual and Detected say which blocks are shared: those an operator
	// made, those the nodes' own detection made. Both, unless said
	// otherwise.
	Manual   *bool `json:"manual,omitempty"`
	Detected *bool `json:"detected,omitempty"`
}

// Check returns what is wrong with s.
func (s Settings) Check() []string {
	var errs []string
	switch s.Scope {
	case "", ScopeFleet, ScopeCluster:
	default:
		errs = append(errs, fmt.Sprintf("scope %q: fleet or cluster", s.Scope))
	}
	if s.Lend != "" {
		if d, err := time.ParseDuration(s.Lend); err != nil {
			errs = append(errs, fmt.Sprintf("lend %q isn't a duration (15m)", s.Lend))
		} else if d < MinLend || d > MaxLend {
			errs = append(errs, fmt.Sprintf("lend %s: between %s and %s", s.Lend, MinLend, MaxLend))
		}
	}
	if s.PerNodePerHour < 0 || s.PerNodePerHour > MaxPerHour {
		errs = append(errs, fmt.Sprintf("per_node_per_hour %d: %d at most", s.PerNodePerHour, MaxPerHour))
	}
	return errs
}

func (s Settings) lend() time.Duration {
	if d, err := time.ParseDuration(s.Lend); err == nil && d > 0 {
		return d
	}
	return DefaultLend
}

func (s Settings) perHour() int {
	if s.PerNodePerHour > 0 {
		return s.PerNodePerHour
	}
	return DefaultPerHour
}

func (s Settings) scope() string { return cmp.Or(s.Scope, ScopeFleet) }

func on(b *bool) bool { return b == nil || *b }

// Load reads the settings saved in dir; none: sharing off.
func Load(dir string) (Settings, error) {
	var s Settings
	data, err := os.ReadFile(filepath.Join(dir, file))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

// Save writes the settings in dir.
func Save(dir string, s Settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+file+".tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, file))
}

const file = "security-sharing.json"

// Node is a node of the fleet as the engine sees it.
type Node struct {
	ID, Name string
	// Clusters are the clusters it is a member of.
	Clusters []string
}

// Block is one block a node holds.
type Block struct {
	Target string
	Cause  string
	Note   string
	// Origin: "operator", "engine", "report" - or "fleet" for one it
	// received, which is never passed on.
	Origin string
	// Until: when it ends there; zero: until unblocked.
	Until time.Time
}

// readsAtOnce is how many nodes a round asks for their blocks at once.
const readsAtOnce = 16

// ErrNoExtension is a node whose image has no security extension, or
// whose release doesn't know it.
var ErrNoExtension = errors.New("the node has no security extension")

// Nodes is the fleet as the engine reaches it.
type Nodes interface {
	// List is the fleet's nodes.
	List() []Node
	// Blocks returns the blocks node holds, those it received included.
	Blocks(ctx context.Context, node Node) ([]Block, error)
	// Lend has node block target for d, as origin's decision.
	Lend(ctx context.Context, node Node, origin string, b Block, d time.Duration) error
}

// NodeStatus is what the last round saw of one node.
type NodeStatus struct {
	Name string `json:"name"`
	// Extension is false for a node without the security extension - and
	// for one that never answered: nothing is known of it.
	Extension bool `json:"extension"`
	// Gives are the blocks of its own the node passes on; Receives, those
	// of the others it holds now.
	Gives    int `json:"gives"`
	Receives int `json:"receives"`
	// HeldBack are blocks of its own not passed on: over its hour's
	// bound.
	HeldBack int       `json:"held_back,omitempty"`
	Error    string    `json:"error,omitempty"`
	Checked  time.Time `json:"checked,omitzero"`
}

// Engine shares blocks, one Round at a time.
type Engine struct {
	Nodes Nodes
	Now   func() time.Time
	// Log is told what was shared; nil: nothing.
	Log func(format string, args ...any)

	mu     sync.Mutex
	sent   map[string]time.Time   // "receiver\x00target\x00origin" -> when last lent
	given  map[string][]time.Time // origin node ID -> when each new block of its hour was first shared
	known  map[string]bool        // "origin\x00target": a block already counted against the hour's bound
	status map[string]NodeStatus
}

// New makes an engine over nodes.
func New(nodes Nodes) *Engine {
	return &Engine{Nodes: nodes, Now: time.Now, sent: map[string]time.Time{}, given: map[string][]time.Time{}, known: map[string]bool{}, status: map[string]NodeStatus{}}
}

// Status is what the last round saw, by node ID.
func (e *Engine) Status() map[string]NodeStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]NodeStatus, len(e.status))
	for k, v := range e.status {
		out[k] = v
	}
	return out
}

// Round reads every node's blocks and lends each node's own to the
// others in its scope - new ones at once, held ones again before they
// lapse.
func (e *Engine) Round(ctx context.Context, s Settings) {
	now := e.Now()
	nodes := e.Nodes.List()
	before := e.Status()
	status := map[string]NodeStatus{}
	blocks := map[string][]Block{}
	// Every node is asked at once: one that is off takes its whole
	// timeout to say nothing, and a block must not wait for it to reach
	// the others.
	type answer struct {
		blocks []Block
		err    error
	}
	answers := make([]answer, len(nodes))
	var wg sync.WaitGroup
	slots := make(chan struct{}, readsAtOnce)
	for i, n := range nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			bs, err := e.Nodes.Blocks(ctx, n)
			answers[i] = answer{bs, err}
		}()
	}
	wg.Wait()
	var with []Node // those that have the extension and answered
	for i, n := range nodes {
		st := NodeStatus{Name: n.Name, Checked: now}
		bs, err := answers[i].blocks, answers[i].err
		switch {
		case errors.Is(err, ErrNoExtension):
		case err != nil:
			// It didn't answer: it has the extension if it said so before,
			// and nothing is known of a node never heard.
			st.Extension, st.Error = before[n.ID].Extension, err.Error()
		default:
			st.Extension = true
			blocks[n.ID] = bs
			with = append(with, n)
			for _, b := range bs {
				if b.Origin == "fleet" {
					st.Receives++
				}
			}
		}
		status[n.ID] = st
	}
	if !s.Enabled {
		e.finish(status, now, s)
		return
	}
	lend := s.lend()
	for _, origin := range with {
		st := status[origin.ID]
		for _, b := range e.own(blocks[origin.ID], s) {
			left := lend
			if !b.Until.IsZero() {
				if left = min(lend, b.Until.Sub(now)); left < 5*time.Second {
					continue // about to end there: not worth lending
				}
			}
			if !e.admit(origin.ID, b.Target, now, s.perHour()) {
				st.HeldBack++
				continue
			}
			st.Gives++
			var to []string
			for _, n := range with {
				if n.ID == origin.ID || !inScope(s.scope(), origin, n) {
					continue
				}
				key := n.ID + "\x00" + b.Target + "\x00" + origin.ID
				e.mu.Lock()
				last, seen := e.sent[key]
				e.mu.Unlock()
				if seen && now.Sub(last) < lend/renewShare {
					continue
				}
				if err := e.Nodes.Lend(ctx, n, origin.Name, b, left); err != nil {
					rs := status[n.ID]
					rs.Error = fmt.Sprintf("%s from %s: %v", b.Target, origin.Name, err)
					status[n.ID] = rs
					continue
				}
				e.mu.Lock()
				e.sent[key] = now
				e.mu.Unlock()
				if !seen {
					to = append(to, n.Name)
				}
			}
			if len(to) > 0 && e.Log != nil {
				slices.Sort(to)
				e.Log("security: %s blocked by %s (%s) is now refused by %d other node(s): %v", b.Target, origin.Name, cmp.Or(b.Cause, "manual"), len(to), to)
			}
		}
		status[origin.ID] = st
	}
	e.finish(status, now, s)
}

// own are the blocks of a node that are its own to share.
func (e *Engine) own(bs []Block, s Settings) []Block {
	var out []Block
	for _, b := range bs {
		switch b.Origin {
		case "fleet":
		case "operator":
			if on(s.Manual) {
				out = append(out, b)
			}
		default:
			if on(s.Detected) {
				out = append(out, b)
			}
		}
	}
	return out
}

// admit reports whether origin may share target: one it shares already,
// or a new one within its hour's bound.
func (e *Engine) admit(origin, target string, now time.Time, perHour int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	key := origin + "\x00" + target
	if e.known[key] {
		return true
	}
	recent := e.given[origin][:0]
	for _, t := range e.given[origin] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	if len(recent) >= perHour {
		e.given[origin] = recent
		return false
	}
	e.given[origin] = append(recent, now)
	e.known[key] = true
	return true
}

// finish keeps the round's status and forgets what lapsed long ago.
func (e *Engine) finish(status map[string]NodeStatus, now time.Time, s Settings) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status = status
	horizon := 2 * s.lend()
	for k, t := range e.sent {
		if now.Sub(t) > horizon {
			delete(e.sent, k)
			// The block lapsed everywhere: if its origin makes it again
			// it is a new one.
			var receiver, target, origin string
			if parts := splitKey(k); len(parts) == 3 {
				receiver, target, origin = parts[0], parts[1], parts[2]
				_ = receiver
				delete(e.known, origin+"\x00"+target)
			}
		}
	}
}

func splitKey(k string) []string {
	var out []string
	start := 0
	for i := 0; i < len(k); i++ {
		if k[i] == 0 {
			out = append(out, k[start:i])
			start = i + 1
		}
	}
	return append(out, k[start:])
}

// inScope reports whether receiver gets origin's blocks.
func inScope(scope string, origin, receiver Node) bool {
	if scope != ScopeCluster {
		return true
	}
	for _, c := range origin.Clusters {
		if slices.Contains(receiver.Clusters, c) {
			return true
		}
	}
	return false
}
