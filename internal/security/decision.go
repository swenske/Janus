package security

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Origins of a decision: who made it.
const (
	OriginOperator = "operator" // someone asked, through the API
	OriginEngine   = "engine"   // the node's own detection
	OriginReport   = "report"   // reports added up to it
	OriginFleet    = "fleet"    // another node of the fleet made it
)

// Decision is one address or prefix and what is done with it.
type Decision struct {
	Target netip.Prefix `json:"-"`
	// Key is Target as it is written (TargetString): the JSON form.
	Key string `json:"target"`
	// Action: block, allow, or observe - what the engine would block,
	// recorded while the module only observes.
	Action string `json:"action"`
	Cause  string `json:"cause"`
	Origin string `json:"origin"`
	By     string `json:"by,omitempty"`
	Note   string `json:"note,omitempty"`
	// Since is when it was made; Until when it ends - zero: when revoked.
	Since time.Time `json:"since"`
	Until time.Time `json:"until,omitzero"`
	// Strikes is how many times the engine has blocked the target,
	// this one included.
	Strikes int `json:"strikes,omitempty"`
}

// Left is how long d still holds at now; 0: until revoked.
func (d *Decision) Left(now time.Time) time.Duration {
	if d.Until.IsZero() {
		return 0
	}
	return max(d.Until.Sub(now), time.Second)
}

// strike is what the store remembers of a target the engine blocked.
type strike struct {
	Count int       `json:"count"`
	Last  time.Time `json:"last"`
}

// saved is the store's file.
type saved struct {
	Decisions    []*Decision            `json:"decisions"`
	Strikes      map[string]strike      `json:"strikes,omitempty"`
	Fingerprints []*FingerprintDecision `json:"fingerprints,omitempty"`
}

// Store holds the decisions in force and the engine's memory of who it
// blocked before, on STATE (config/security-decisions.json): a reboot
// keeps both.
type Store struct {
	mu        sync.Mutex
	path      string
	decisions map[netip.Prefix]*Decision
	strikes   map[netip.Prefix]strike
	// fingerprints are the TLS fingerprints refused (fingerprint.go).
	fingerprints map[string]*FingerprintDecision
	dirty        bool
}

// maxStrikes bounds the engine's memory.
const maxStrikes = 200_000

// OpenStore reads the store at path ("" keeps it in memory); a file that
// can't be read starts an empty one and says why.
func OpenStore(path string, now time.Time) (*Store, error) {
	s := &Store{path: path, decisions: map[netip.Prefix]*Decision{}, strikes: map[netip.Prefix]strike{}}
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	var f saved
	if err := json.Unmarshal(data, &f); err != nil {
		return s, fmt.Errorf("%s: %v - starting without the saved decisions", path, err)
	}
	for _, d := range f.Decisions {
		pfx, err := ParseTarget(d.Key)
		if err != nil || (d.Action != ActionBlock && d.Action != ActionAllow && d.Action != ActionObserve) {
			continue
		}
		if !d.Until.IsZero() && !d.Until.After(now) {
			continue
		}
		d.Target, d.Key = pfx, TargetString(pfx)
		s.decisions[pfx] = d
	}
	for k, st := range f.Strikes {
		if pfx, err := ParseTarget(k); err == nil {
			s.strikes[pfx] = st
		}
	}
	for _, d := range f.Fingerprints {
		if !fingerprintRE.MatchString(d.Fingerprint) || !d.Until.IsZero() && !d.Until.After(now) {
			continue
		}
		if s.fingerprints == nil {
			s.fingerprints = map[string]*FingerprintDecision{}
		}
		s.fingerprints[d.Fingerprint] = d
	}
	return s, nil
}

// Len is how many decisions are in force.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.decisions)
}

// Get is the decision on exactly target.
func (s *Store) Get(target netip.Prefix) (Decision, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.decisions[target]
	if !ok {
		return Decision{}, false
	}
	return *d, true
}

// Put records d, replacing the decision on the same target.
func (s *Store) Put(d Decision) {
	d.Key = TargetString(d.Target)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decisions[d.Target] = &d
	s.dirty = true
}

// Delete removes the decision on target; false: there was none.
func (s *Store) Delete(target netip.Prefix) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.decisions[target]; !ok {
		return false
	}
	delete(s.decisions, target)
	s.dirty = true
	return true
}

// Expire removes and returns the decisions whose time has come.
func (s *Store) Expire(now time.Time) []Decision {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Decision
	for k, d := range s.decisions {
		if !d.Until.IsZero() && !d.Until.After(now) {
			out = append(out, *d)
			delete(s.decisions, k)
			s.dirty = true
		}
	}
	return out
}

// List returns the decisions, the newest first.
func (s *Store) List() []Decision {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Decision, 0, len(s.decisions))
	for _, d := range s.decisions {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b Decision) int {
		if c := b.Since.Compare(a.Since); c != 0 {
			return c
		}
		return cmp.Compare(a.Key, b.Key)
	})
	return out
}

// Covering returns the decisions whose target holds addr, the most
// specific first.
func (s *Store) Covering(addr netip.Addr) []Decision {
	addr = addr.Unmap()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Decision
	// A decision on a prefix is rare next to those on single addresses:
	// the exact one by its key, the others by a walk of the prefixes.
	if d, ok := s.decisions[netip.PrefixFrom(addr, addr.BitLen())]; ok {
		out = append(out, *d)
	}
	for k, d := range s.decisions {
		if !k.IsSingleIP() && k.Contains(addr) {
			out = append(out, *d)
		}
	}
	slices.SortFunc(out, func(a, b Decision) int { return cmp.Compare(b.Target.Bits(), a.Target.Bits()) })
	return out
}

// Strike counts one more block of target by the engine and returns how
// many it has had within forget.
func (s *Store) Strike(target netip.Prefix, now time.Time, forget time.Duration) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.strikes[target]
	if now.Sub(st.Last) > forget {
		st.Count = 0
	}
	st.Count++
	st.Last = now
	if len(s.strikes) >= maxStrikes {
		// The oldest go: an address not seen for the longest is the one
		// whose past matters least.
		s.dropOldStrikes(maxStrikes / 10)
	}
	s.strikes[target] = st
	s.dirty = true
	return st.Count
}

// Strikes is how many blocks the engine remembers of target.
func (s *Store) Strikes(target netip.Prefix) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.strikes[target].Count
}

func (s *Store) dropOldStrikes(n int) {
	type kv struct {
		k netip.Prefix
		t time.Time
	}
	all := make([]kv, 0, len(s.strikes))
	for k, st := range s.strikes {
		all = append(all, kv{k, st.Last})
	}
	slices.SortFunc(all, func(a, b kv) int { return a.t.Compare(b.t) })
	for _, e := range all[:min(n, len(all))] {
		delete(s.strikes, e.k)
	}
}

// ForgetStrikes drops the memory of blocks older than forget.
func (s *Store) ForgetStrikes(now time.Time, forget time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, st := range s.strikes {
		if now.Sub(st.Last) > forget {
			delete(s.strikes, k)
			s.dirty = true
		}
	}
}

// Save writes the store if it changed since the last save: a temporary
// file, synced, renamed, and the directory synced - a power cut leaves
// the previous one or this one.
func (s *Store) Save() error {
	s.mu.Lock()
	if !s.dirty || s.path == "" {
		s.mu.Unlock()
		return nil
	}
	f := saved{Strikes: map[string]strike{}}
	for _, d := range s.decisions {
		c := *d
		f.Decisions = append(f.Decisions, &c)
	}
	for k, st := range s.strikes {
		f.Strikes[TargetString(k)] = st
	}
	for _, d := range s.fingerprints {
		c := *d
		f.Fingerprints = append(f.Fingerprints, &c)
	}
	slices.SortFunc(f.Fingerprints, func(a, b *FingerprintDecision) int { return cmp.Compare(a.Fingerprint, b.Fingerprint) })
	s.dirty = false
	s.mu.Unlock()
	slices.SortFunc(f.Decisions, func(a, b *Decision) int { return cmp.Compare(a.Key, b.Key) })
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := writeDurable(s.path, data); err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return err
	}
	return nil
}

// writeDurable replaces path with data so that a power cut leaves the
// file as it was or as it is now.
func writeDurable(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+filepath.Base(path)+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
