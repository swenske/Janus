// Package conversations keeps the AI assistant's conversations: each
// one its author's only, sealed with the master key under a purpose
// naming its account and ID (a file moved to another account's
// directory doesn't open), kept RetentionDays after its last message.
// Never in a backup or the standby's copy: a conversation holds what
// nodes answered - the Controller's own data is already backed up - and
// one sealed with another master key (a restore, a promotion) is
// dropped at the next sweep.
package conversations

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/provider"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/redact"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/settings"
)

// Dir is the data directory's AI conversations, left out of backups.
const Dir = "ai/conversations"

// MaxPerAccount conversations: past it the oldest goes.
const MaxPerAccount = 200

// ErrNotFound: no such conversation for this account.
var ErrNotFound = errors.New("no such conversation")

// Entry is a step of the conversation as its author sees it.
type Entry struct {
	Kind string    `json:"kind"` // user, identity, assistant, tool, proposal, error
	At   time.Time `json:"at"`
	// Text: the question, or the answer with its aliases put back.
	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	// Page: where the question was asked.
	Page string `json:"page,omitempty"`
	// A tool call: its name, input and output exactly as sent to the
	// provider, how many secrets were removed from it.
	Tool    string          `json:"tool,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	Sent    string          `json:"sent,omitempty"`
	Removed int             `json:"removed,omitempty"`
	IsError bool            `json:"is_error,omitempty"`
	// An answer's model and usage.
	Model string          `json:"model,omitempty"`
	Usage *provider.Usage `json:"usage,omitempty"`
	Stop  provider.Stop   `json:"stop,omitempty"`
	// A proposal, as last decided (its card).
	Proposal *proposals.Proposal `json:"proposal,omitempty"`
}

// Conversation is one, whole.
type Conversation struct {
	ID      string    `json:"id"`
	Account string    `json:"account"`
	Title   string    `json:"title"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	// Frozen at creation: a conversation stays with its connector,
	// model, prompt and tools (Claude's history is bound to them).
	Connector string   `json:"connector"`
	Host      string   `json:"host"`
	Model     string   `json:"model"`
	Prompt    string   `json:"prompt"` // its version
	System    string   `json:"system"`
	Tools     []string `json:"tools"`
	// Pseudonyms: the table, when the policy said so at creation.
	Pseudonyms *redact.Table `json:"pseudonyms,omitempty"`
	// Secrets the conversation learnt (masked configuration words).
	Secrets []string `json:"secrets,omitempty"`
	// Messages are what the provider got, append-only.
	Messages []provider.Message `json:"messages"`
	Entries  []Entry            `json:"entries"`
	Usage    provider.Usage     `json:"usage"`
}

// Summary is a conversation as listed.
type Summary struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Created   time.Time `json:"created"`
	Updated   time.Time `json:"updated"`
	Connector string    `json:"connector"`
	Model     string    `json:"model"`
}

// Sealer seals with the master key.
type Sealer = settings.Sealer

// Store keeps the conversations in dir.
type Store struct {
	dir string
	key Sealer
	mu  sync.Mutex
	now func() time.Time
}

// Open is dir's store.
func Open(dir string, key Sealer) *Store {
	return &Store{dir: dir, key: key, now: time.Now}
}

var idPattern = regexp.MustCompile(`^[a-f0-9]{24}$`)

// NewID is a conversation's ID.
func NewID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func accountDir(account string) string {
	h := sha256.Sum256([]byte(account))
	return hex.EncodeToString(h[:16])
}

func purpose(account, id string) string { return "ai/conversation/" + account + "/" + id }

func (s *Store) path(account, id string) string {
	return filepath.Join(s.dir, accountDir(account), id+".json")
}

type sealedFile struct {
	Sealed []byte `json:"sealed"`
}

// Get is account's conversation id.
func (s *Store) Get(account, id string) (*Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getLocked(account, id)
}

func (s *Store) getLocked(account, id string) (*Conversation, error) {
	if !idPattern.MatchString(id) {
		return nil, ErrNotFound
	}
	b, err := os.ReadFile(s.path(account, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var f sealedFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("conversation %s: %w", id, err)
	}
	plain, err := s.key.Open(f.Sealed, purpose(account, id))
	if err != nil {
		return nil, fmt.Errorf("conversation %s: %w", id, err)
	}
	var c Conversation
	if err := json.Unmarshal(plain, &c); err != nil {
		return nil, fmt.Errorf("conversation %s: %w", id, err)
	}
	if c.Account != account || c.ID != id {
		return nil, ErrNotFound
	}
	return &c, nil
}

// Save writes c (its Updated set now), then keeps the account under
// MaxPerAccount.
func (s *Store) Save(c *Conversation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !idPattern.MatchString(c.ID) || c.Account == "" {
		return errors.New("conversation: bad ID or account")
	}
	c.Updated = s.now().UTC()
	plain, err := json.Marshal(c)
	if err != nil {
		return err
	}
	sealed, err := s.key.Seal(plain, purpose(c.Account, c.ID))
	if err != nil {
		return err
	}
	b, err := json.Marshal(sealedFile{Sealed: sealed})
	if err != nil {
		return err
	}
	if err := settings.WriteDurable(s.path(c.Account, c.ID), b); err != nil {
		return err
	}
	return s.trimLocked(c.Account)
}

func (s *Store) trimLocked(account string) error {
	files, err := s.filesLocked(account)
	if err != nil || len(files) <= MaxPerAccount {
		return err
	}
	for _, f := range files[MaxPerAccount:] {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

type file struct {
	path string
	id   string
	mod  time.Time
}

// filesLocked lists account's files, newest first.
func (s *Store) filesLocked(account string) ([]file, error) {
	dir := filepath.Join(s.dir, accountDir(account))
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []file
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idPattern.MatchString(id) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, file{filepath.Join(dir, e.Name()), id, info.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mod.After(out[j].mod) })
	return out, nil
}

// List is account's conversations, newest first.
func (s *Store) List(account string) ([]Summary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, err := s.filesLocked(account)
	if err != nil {
		return nil, err
	}
	out := []Summary{}
	for _, f := range files {
		c, err := s.getLocked(account, f.id)
		if err != nil {
			continue // sealed with another key: the sweep takes it
		}
		out = append(out, Summary{ID: c.ID, Title: c.Title, Created: c.Created, Updated: c.Updated, Connector: c.Connector, Model: c.Model})
	}
	return out, nil
}

// Delete removes account's conversation id.
func (s *Store) Delete(account, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !idPattern.MatchString(id) {
		return ErrNotFound
	}
	err := os.Remove(s.path(account, id))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// DeleteAccount removes every conversation of account (an account
// deleted).
func (s *Store) DeleteAccount(account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.RemoveAll(filepath.Join(s.dir, accountDir(account)))
}

// Sweep removes what's older than retention, what doesn't open
// (sealed by another master key, broken) and the conversations of an
// account that's no longer among accounts; it returns how many went.
func (s *Store) Sweep(retention time.Duration, accounts []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dirs, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	owner := map[string]string{}
	for _, a := range accounts {
		owner[accountDir(a)] = a
	}
	cutoff := s.now().Add(-retention)
	n := 0
	for _, d := range dirs {
		dir := filepath.Join(s.dir, d.Name())
		account, ok := owner[d.Name()]
		if !d.IsDir() || !ok {
			if ents, _ := os.ReadDir(dir); os.RemoveAll(dir) == nil {
				n += len(ents)
			}
			continue
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			p := filepath.Join(dir, e.Name())
			info, err := e.Info()
			if err != nil {
				continue
			}
			id, isConv := strings.CutSuffix(e.Name(), ".json")
			drop := info.ModTime().Before(cutoff) || !isConv || !idPattern.MatchString(id)
			if !drop {
				_, err := s.getLocked(account, id)
				drop = err != nil
			}
			if drop && os.Remove(p) == nil && isConv {
				n++
			}
		}
		if left, _ := os.ReadDir(dir); len(left) == 0 {
			_ = os.Remove(dir)
		}
	}
	return n, nil
}
