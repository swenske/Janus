// Package captures keeps the packet captures the AI assistant ran -
// each approved by the user who asked - for that user to download: one
// file each, sealed with the master key under a purpose naming its
// account and ID (a capture holds whatever crossed the wire: cookies,
// cleartext passwords). Kept Keep, at most PerAccount an account, never
// in a backup (backups.go), readable by its account only.
package captures

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// Dir is where captures live, under the data directory.
const Dir = "ai/captures"

// Keep is how long a capture stays; PerAccount how many an account
// keeps (the oldest go first); MaxBytes the biggest kept.
const (
	Keep       = 24 * time.Hour
	PerAccount = 5
	MaxBytes   = 32 << 20
)

// Sealer seals with the master key.
type Sealer interface {
	Seal(plaintext []byte, purpose string) ([]byte, error)
	Open(sealed []byte, purpose string) ([]byte, error)
}

// Capture says what a capture is.
type Capture struct {
	ID        string    `json:"id"`
	Account   string    `json:"account"`
	Node      string    `json:"node"`
	NodeName  string    `json:"node_name"`
	Interface string    `json:"interface"`
	Filter    string    `json:"filter,omitempty"`
	Packets   int       `json:"packets"`
	Size      int       `json:"size"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
}

// FileName is what a download is called.
func (c Capture) FileName() string {
	safe := regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	return "janus-" + safe.ReplaceAllString(c.NodeName, "_") + "-" + safe.ReplaceAllString(c.Interface, "_") + "-" +
		c.Created.UTC().Format("20060102T150405Z") + ".pcap"
}

// ErrNone: no such capture for this account (or it expired).
var ErrNone = errors.New("no such capture: it may have expired")

// Store is the captures' directory.
type Store struct {
	dir string
	key Sealer
	now func() time.Time
	mu  sync.Mutex
}

// Open is the store in dir.
func Open(dir string, key Sealer) *Store {
	return &Store{dir: dir, key: key, now: time.Now}
}

type file struct {
	Capture Capture `json:"capture"`
	Sealed  []byte  `json:"sealed"`
}

var idRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

func accountDir(account string) string {
	h := sha256.Sum256([]byte(account))
	return hex.EncodeToString(h[:16])
}

func purpose(account, id string) string { return "ai/capture/" + account + "/" + id }

func (s *Store) path(account, id string) string {
	return filepath.Join(s.dir, accountDir(account), id+".json")
}

// Save keeps pcap as c's (its ID, size, dates set here) and drops the
// account's oldest beyond PerAccount.
func (s *Store) Save(c Capture, pcap []byte) (Capture, error) {
	if c.Account == "" {
		return Capture{}, errors.New("capture: no account")
	}
	if len(pcap) > MaxBytes {
		return Capture{}, errors.New("capture: too big to keep")
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return Capture{}, err
	}
	c.ID = hex.EncodeToString(b)
	c.Size = len(pcap)
	c.Created = s.now().UTC()
	c.Expires = c.Created.Add(Keep)
	sealed, err := s.key.Seal(pcap, purpose(c.Account, c.ID))
	if err != nil {
		return Capture{}, err
	}
	data, err := json.Marshal(file{Capture: c, Sealed: sealed})
	if err != nil {
		return Capture{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.dir, accountDir(c.Account))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Capture{}, err
	}
	tmp := s.path(c.Account, c.ID) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return Capture{}, err
	}
	if err := os.Rename(tmp, s.path(c.Account, c.ID)); err != nil {
		_ = os.Remove(tmp)
		return Capture{}, err
	}
	// The file's time is the capture's: what pruning and Sweep go by.
	_ = os.Chtimes(s.path(c.Account, c.ID), c.Created, c.Created)
	s.pruneLocked(c.Account)
	return c, nil
}

func (s *Store) read(account, id string) (file, error) {
	var f file
	if !idRE.MatchString(id) {
		return f, ErrNone
	}
	b, err := os.ReadFile(s.path(account, id))
	if errors.Is(err, os.ErrNotExist) {
		return f, ErrNone
	}
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, err
	}
	if f.Capture.Account != account || f.Capture.ID != id || !s.now().Before(f.Capture.Expires) {
		return f, ErrNone
	}
	return f, nil
}

// Get is account's capture id and its bytes.
func (s *Store) Get(account, id string) (Capture, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read(account, id)
	if err != nil {
		return Capture{}, nil, err
	}
	pcap, err := s.key.Open(f.Sealed, purpose(account, id))
	if err != nil {
		return Capture{}, nil, ErrNone // sealed with another master key
	}
	return f.Capture, pcap, nil
}

// pruneLocked keeps the account's newest PerAccount.
func (s *Store) pruneLocked(account string) {
	dir := filepath.Join(s.dir, accountDir(account))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type kept struct {
		name string
		at   time.Time
	}
	var all []kept
	for _, e := range ents {
		info, err := e.Info()
		if err != nil || e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		all = append(all, kept{e.Name(), info.ModTime()})
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].at.Equal(all[j].at) {
			return all[i].at.After(all[j].at)
		}
		return all[i].name > all[j].name
	})
	for _, k := range all[min(len(all), PerAccount):] {
		_ = os.Remove(filepath.Join(dir, k.name))
	}
}

// DeleteAccount removes every capture of account (an account deleted).
func (s *Store) DeleteAccount(account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.RemoveAll(filepath.Join(s.dir, accountDir(account)))
}

// Sweep removes what expired, and what an interrupted save left.
func (s *Store) Sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	accounts, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, a := range accounts {
		if !a.IsDir() {
			continue
		}
		dir := filepath.Join(s.dir, a.Name())
		ents, _ := os.ReadDir(dir)
		left := 0
		for _, e := range ents {
			p := filepath.Join(dir, e.Name())
			info, err := e.Info()
			if err != nil {
				continue
			}
			// A capture's file is written once, at its creation.
			if s.now().Sub(info.ModTime()) >= Keep || filepath.Ext(e.Name()) == ".tmp" && s.now().Sub(info.ModTime()) > time.Hour {
				_ = os.Remove(p)
				continue
			}
			left++
		}
		if left == 0 {
			_ = os.Remove(dir)
		}
	}
}
