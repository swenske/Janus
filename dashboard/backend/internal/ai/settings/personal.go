package settings

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/egress"
)

// PersonalPrefix starts a personal connector's ID where a conversation
// names it: "me/claude" is the account's own "claude" - never a shared
// one ("/" is no shared ID's).
const PersonalPrefix = "me/"

// MaxPersonal is the most connectors an account keeps.
const MaxPersonal = 10

// ErrPersonalOff: the policy doesn't let users add their own.
var ErrPersonalOff = errors.New("personal connectors are turned off: an admin offers them (AI › Let users add their own connectors)")

type personalFile struct {
	Account string `json:"account"`
	Sealed  []byte `json:"sealed"`
}

func (s *Store) personalPath(account string) string {
	h := sha256.Sum256([]byte(account))
	return filepath.Join(s.dir, "personal", hex.EncodeToString(h[:16])+".json")
}

func personalPurpose(account string) string { return "ai/personal/" + account }

// readPersonal is account's own connectors as saved, keys included.
func (s *Store) readPersonal(account string) ([]Connector, error) {
	b, err := os.ReadFile(s.personalPath(account))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f personalFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.Account != account {
		return nil, nil
	}
	plain, err := s.key.Open(f.Sealed, personalPurpose(account))
	if err != nil {
		return nil, fmt.Errorf("%s's connectors don't open (another master key)", account)
	}
	var l []Connector
	if err := json.Unmarshal(plain, &l); err != nil {
		return nil, err
	}
	return l, nil
}

// PersonalSaved is account's own connectors as saved, keys included -
// whether the policy allows them now or not.
func (s *Store) PersonalSaved(account string) ([]Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readPersonal(account)
}

// Personal is account's own connectors ready to use - each marked
// Personal, with its address check -, none while the policy doesn't
// allow them.
func (s *Store) Personal(account string) ([]Connector, error) {
	pol := s.Get().Policy
	if !pol.Personal {
		return nil, nil
	}
	l, err := s.PersonalSaved(account)
	if err != nil {
		return nil, err
	}
	allowed, err := egress.ParseAllowed(pol.PrivateHosts)
	if err != nil {
		return nil, err
	}
	for i := range l {
		l[i].Personal, l[i].guard = true, allowed.Personal()
	}
	return l, nil
}

// Guarded is c as a personal connector, checked against the policy's
// private addresses - to test one before it's saved.
func (s *Store) Guarded(c Connector) (Connector, error) {
	pol := s.Get().Policy
	if !pol.Personal {
		return c, ErrPersonalOff
	}
	allowed, err := egress.ParseAllowed(pol.PrivateHosts)
	if err != nil {
		return c, err
	}
	c.Personal, c.guard = true, allowed.Personal()
	if errs := s.validatePersonal([]Connector{c}, pol); len(errs) > 0 {
		return c, errors.New(strings.Join(errs, "; "))
	}
	return c, nil
}

// SetPersonal replaces account's own connectors: a key sent empty keeps
// the saved one (same connector, same destination). Refused while the
// policy doesn't allow them.
func (s *Store) SetPersonal(account string, next []Connector) ([]Connector, error) {
	pol := s.Get().Policy
	if !pol.Personal {
		return nil, ErrPersonalOff
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, err := s.readPersonal(account)
	if err != nil {
		return nil, err
	}
	for i := range next {
		c := &next[i]
		c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
		c.APIKey = strings.TrimSpace(c.APIKey)
		c.Name = strings.TrimSpace(c.Name)
	}
	merged := Settings{Connectors: next}
	merged.MergeSecrets(Settings{Connectors: saved})
	next = merged.Connectors
	if errs := s.validatePersonal(next, pol); len(errs) > 0 {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	if len(next) == 0 {
		if err := os.Remove(s.personalPath(account)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, nil
	}
	plain, err := json.Marshal(next) //nolint:gosec // G117: the keys are sealed with the master key just below, never written plain
	if err != nil {
		return nil, err
	}
	sealed, err := s.key.Seal(plain, personalPurpose(account))
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(personalFile{Account: account, Sealed: sealed})
	if err != nil {
		return nil, err
	}
	if err := WriteDurable(s.personalPath(account), b); err != nil {
		return nil, err
	}
	return next, nil
}

// DeletePersonal removes account's own connectors (an account deleted).
func (s *Store) DeletePersonal(account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(s.personalPath(account)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// validatePersonal: a shared connector's rules, plus no proxy, no more
// than MaxPersonal, and an address the policy lets them reach when the
// URL names one (a name is checked when it's dialed).
func (s *Store) validatePersonal(l []Connector, pol Policy) []string {
	errs := validateConnectors(l, s.AllowFake)
	if len(l) > MaxPersonal {
		errs = append(errs, fmt.Sprintf("%d connectors at most", MaxPersonal))
	}
	allowed, err := egress.ParseAllowed(pol.PrivateHosts)
	if err != nil {
		return append(errs, err.Error())
	}
	guard := allowed.Personal()
	for _, c := range l {
		at := fmt.Sprintf("connector %q: ", c.ID)
		if c.Proxy != "" {
			errs = append(errs, at+"a personal connector connects directly: no proxy (ask an admin for a shared connector)")
		}
		if c.BaseURL == "" {
			continue
		}
		u, err := url.Parse(c.BaseURL)
		if err != nil {
			continue // validateConnectors said it
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		ip, err := netip.ParseAddr(u.Hostname())
		n, perr := strconv.ParseUint(port, 10, 16)
		if err == nil && perr == nil {
			if err := guard(netip.AddrPortFrom(ip.Unmap(), uint16(n))); err != nil {
				errs = append(errs, at+err.Error())
			}
		}
	}
	return errs
}

// ConnectorFor is the connector id names for account: a shared one, or
// (PersonalPrefix) one of account's own while the policy allows them.
// Empty: the default - the shared one, else account's first own.
func (s *Store) ConnectorFor(account, id string) (Connector, bool) {
	set := s.Get()
	if rest, ok := strings.CutPrefix(id, PersonalPrefix); ok {
		l, err := s.Personal(account)
		if err != nil {
			return Connector{}, false
		}
		for _, c := range l {
			if c.ID == rest {
				return c, true
			}
		}
		return Connector{}, false
	}
	if c, ok := set.Connector(id); ok || id != "" {
		return c, ok
	}
	if l, err := s.Personal(account); err == nil && len(l) > 0 {
		return l[0], true
	}
	return Connector{}, false
}

// Ref is how a conversation names c: its ID, PersonalPrefix first for
// an account's own.
func (c Connector) Ref() string {
	if c.Personal {
		return PersonalPrefix + c.ID
	}
	return c.ID
}

// SweepPersonal removes the connectors of accounts no longer among
// accounts (removed from outside the page).
func (s *Store) SweepPersonal(accounts []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keep := map[string]bool{}
	for _, a := range accounts {
		keep[a] = true
	}
	dir := filepath.Join(s.dir, "personal")
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var f personalFile
		if json.Unmarshal(b, &f) != nil || !keep[f.Account] {
			_ = os.Remove(p)
		}
	}
}
