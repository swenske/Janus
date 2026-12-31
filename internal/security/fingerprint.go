package security

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/swenske/Janus/internal/events"
	"github.com/swenske/Janus/internal/haproxy"
)

// TLS fingerprints (docs/guide/security-extension.md "Fingerprints"): how
// a client's software greets a server - the ciphers it offers, in its
// order, its extensions - is the same whatever address it comes from. A
// frontend with the lines for it counts its clients by that fingerprint
// in a second stick table, janus_security_fp, and refuses the ones an
// operator refused: a scanner that changes address at every request keeps
// its fingerprint.
//
// On a frontend that ends TLS the fingerprint is JA3's - the MD5 of the
// ClientHello's version, ciphers, extensions, curves and point formats,
// as HAProxy's own fetches give them. On TCP passed through, HAProxy 3.2
// and later read the ClientHello without ending TLS: the digest is the
// node's own (ciphers, groups, signature algorithms, key shares, ALPN) -
// stable for a tool, not comparable with JA3.

// FPTableName is the fingerprints' stick table, and its backend.
const FPTableName = "janus_security_fp"

// fpTableSize bounds the fingerprints HAProxy holds: there are far fewer
// client stacks than addresses.
const fpTableSize = 20_000

// maxFingerprintDecisions bounds the fingerprints refused.
const maxFingerprintDecisions = 10_000

var fingerprintRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// FingerprintDecision is one fingerprint an operator refused.
type FingerprintDecision struct {
	Fingerprint string    `json:"fingerprint"`
	Note        string    `json:"note,omitempty"`
	By          string    `json:"by,omitempty"`
	Since       time.Time `json:"since"`
	Until       time.Time `json:"until,omitzero"`
}

// PutFingerprint records d, replacing the decision on the same
// fingerprint.
func (s *Store) PutFingerprint(d FingerprintDecision) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fingerprints == nil {
		s.fingerprints = map[string]*FingerprintDecision{}
	}
	s.fingerprints[d.Fingerprint] = &d
	s.dirty = true
}

// DeleteFingerprint removes the decision on fp; false: there was none.
func (s *Store) DeleteFingerprint(fp string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.fingerprints[fp]; !ok {
		return false
	}
	delete(s.fingerprints, fp)
	s.dirty = true
	return true
}

// Fingerprints returns the fingerprints refused, by fingerprint.
func (s *Store) Fingerprints() map[string]FingerprintDecision {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]FingerprintDecision, len(s.fingerprints))
	for k, d := range s.fingerprints {
		out[k] = *d
	}
	return out
}

// ExpireFingerprints removes and returns the fingerprint decisions whose
// time has come.
func (s *Store) ExpireFingerprints(now time.Time) []FingerprintDecision {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []FingerprintDecision
	for k, d := range s.fingerprints {
		if !d.Until.IsZero() && !d.Until.After(now) {
			out = append(out, *d)
			delete(s.fingerprints, k)
			s.dirty = true
		}
	}
	return out
}

// Fingerprint is one fingerprint as HAProxy counts it and as the node
// judges it.
type Fingerprint struct {
	Key string
	// Seen is how many requests or connections HAProxy counted since it
	// holds the fingerprint; Rate, those of the last minute.
	Seen    uint64
	Rate    uint32
	Refused bool
	// Decision is the operator's, when there is one.
	Decision *FingerprintDecision
}

// Fingerprints lists the fingerprints HAProxy counted, the busiest
// first, then the refused ones it hasn't seen - limit at most. tracked is
// false when no frontend of haproxy.cfg uses the fingerprint table.
func (m *Manager) Fingerprints(limit int) (out []Fingerprint, tracked bool, err error) {
	if !Available() {
		return nil, false, ErrNotAvailable
	}
	if limit <= 0 {
		limit = 100
	}
	m.mu.Lock()
	var decided map[string]FingerprintDecision
	if m.store != nil {
		decided = m.store.Fingerprints()
	}
	m.mu.Unlock()
	if m.HAProxyConfig != nil {
		tracked = strings.Contains(m.HAProxyConfig(), FPTableName)
	}
	seen := map[string]bool{}
	if m.HAProxy != nil && m.HAProxy.Running() {
		_, entries, _, err := m.HAProxy.TableShow(FPTableName, "", nil, fpTableSize)
		if err != nil && !errors.Is(err, haproxy.ErrNotFound) {
			return nil, tracked, err
		}
		for _, e := range entries {
			if !fingerprintRE.MatchString(e.Key) {
				continue
			}
			f := Fingerprint{Key: e.Key}
			for _, d := range e.Data {
				name, _, _ := strings.Cut(d.Name, "(")
				v, _ := strconv.ParseUint(d.Value, 10, 64)
				switch name {
				case "gpc0":
					f.Seen = v
				case "gpc0_rate":
					f.Rate = uint32(min(v, 1<<32-1))
				}
			}
			if d, ok := decided[e.Key]; ok {
				f.Refused, f.Decision = true, &d
			}
			seen[e.Key] = true
			out = append(out, f)
		}
	}
	for k, d := range decided {
		if !seen[k] {
			out = append(out, Fingerprint{Key: k, Refused: true, Decision: &d})
		}
	}
	slices.SortFunc(out, func(a, b Fingerprint) int {
		if c := cmp.Compare(b.Rate, a.Rate); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Seen, a.Seen); c != 0 {
			return c
		}
		return cmp.Compare(a.Key, b.Key)
	})
	return out[:min(limit, len(out))], tracked, nil
}

// DecideFingerprint refuses fingerprint fp for duration (0: until let in
// again), or lets it in again.
func (m *Manager) DecideFingerprint(fp string, refuse bool, duration time.Duration, note, by string) error {
	if !Available() {
		return ErrNotAvailable
	}
	fp = strings.ToLower(strings.TrimSpace(fp))
	if !fingerprintRE.MatchString(fp) {
		return fmt.Errorf("%w: a fingerprint is 32 hexadecimal digits, as `security fingerprints` shows them", ErrInvalid)
	}
	if len(note) > 500 {
		return fmt.Errorf("%w: a note of 500 characters at most", ErrInvalid)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return errors.New("the security module didn't start: see the node's log")
	}
	if !refuse {
		if m.store.DeleteFingerprint(fp) {
			events.Publish("security.fingerprint_allowed", map[string]any{"fingerprint": fp, "by": by})
		}
		m.markFingerprint(fp, false)
		return nil
	}
	if len(m.store.Fingerprints()) >= maxFingerprintDecisions {
		return fmt.Errorf("%w: %d fingerprints are refused already, the most the node keeps", ErrInvalid, maxFingerprintDecisions)
	}
	now := m.now()
	d := FingerprintDecision{Fingerprint: fp, Note: note, By: by, Since: now}
	if duration > 0 {
		d.Until = now.Add(duration)
	}
	m.store.PutFingerprint(d)
	events.Publish("security.fingerprint_refused", map[string]any{"fingerprint": fp, "by": by, "until": unixOrZero(d.Until)})
	m.markFingerprint(fp, true)
	return nil
}

// markFingerprint writes a fingerprint's verdict in its table.
func (m *Manager) markFingerprint(fp string, on bool) {
	if m.HAProxy == nil || !m.HAProxy.Running() {
		return
	}
	verdict := int64(0)
	if on {
		verdict = m.verdictOf(true)
	}
	err := m.HAProxy.TableSet(FPTableName, fp, []haproxy.TableValue{{Data: "gpt0", Value: verdict}})
	if err != nil && !errors.Is(err, haproxy.ErrNotFound) {
		log.Printf("security: HAProxy's fingerprint table: %s: %v", fp, err)
	}
	if !on && err == nil && !m.fingerprintSeen(fp) {
		// Refused before any client showed it - a fingerprint published
		// elsewhere: its entry was only the verdict's, and goes with it
		// rather than stay listed as seen by nobody.
		_ = m.HAProxy.TableClear(FPTableName, fp, nil, false)
	}
}

// fingerprintSeen reports whether HAProxy counted a client with fp; true
// when it can't be told.
func (m *Manager) fingerprintSeen(fp string) bool {
	_, entries, _, err := m.HAProxy.TableShow(FPTableName, fp, nil, 1)
	if err != nil {
		return true
	}
	for _, e := range entries {
		if e.Key != fp {
			continue
		}
		for _, d := range e.Data {
			if name, _, _ := strings.Cut(d.Name, "("); name == "gpc0" {
				return d.Value != "0"
			}
		}
	}
	return true
}

// expireFingerprints ends the fingerprint decisions whose time has come.
func (m *Manager) expireFingerprints() {
	for _, d := range m.store.ExpireFingerprints(m.now()) {
		events.Publish("security.fingerprint_allowed", map[string]any{"fingerprint": d.Fingerprint, "by": "its time"})
		m.markFingerprint(d.Fingerprint, false)
	}
}

// syncFingerprints brings the fingerprint table's verdicts in step with
// the fingerprints refused and the mode, as syncTable does the
// addresses'.
func (m *Manager) syncFingerprints() {
	have, err := m.markedVerdicts(FPTableName, fpTableSize)
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return
	}
	want := m.verdictOf(true)
	refused := m.store.Fingerprints()
	for fp := range refused {
		if want != 0 && have[fp] != want {
			m.markFingerprint(fp, true)
		}
	}
	for fp := range have {
		if _, ok := refused[fp]; !ok || want == 0 {
			m.markFingerprint(fp, false)
		}
	}
}
