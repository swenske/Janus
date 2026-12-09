package conversations

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// sealer binds the purpose like the master key does.
type sealer struct{ key string }

func (s sealer) Seal(p []byte, purpose string) ([]byte, error) {
	return append([]byte(s.key+"|"+purpose+"|"), p...), nil
}

func (s sealer) Open(b []byte, purpose string) ([]byte, error) {
	pre := []byte(s.key + "|" + purpose + "|")
	if !bytes.HasPrefix(b, pre) {
		return nil, errors.New("does not open")
	}
	return b[len(pre):], nil
}

func TestPrivateToItsAuthor(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, sealer{"k1"})
	c := &Conversation{ID: NewID(), Account: "alice", Title: "Why 503?", Connector: "claude", Model: "m"}
	if err := s.Save(c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("bob", c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob read alice's: %v", err)
	}
	// alice's file put in bob's directory doesn't open as bob's
	bob := filepath.Join(dir, accountDir("bob"))
	_ = os.MkdirAll(bob, 0o700)
	b, _ := os.ReadFile(s.path("alice", c.ID))
	_ = os.WriteFile(filepath.Join(bob, c.ID+".json"), b, 0o600)
	if _, err := s.Get("bob", c.ID); err == nil {
		t.Fatal("a moved file opened under another account")
	}
	got, err := s.Get("alice", c.ID)
	if err != nil || got.Title != "Why 503?" {
		t.Fatalf("%v %+v", err, got)
	}
	if l, _ := s.List("alice"); len(l) != 1 || l[0].Title != "Why 503?" {
		t.Errorf("list %+v", l)
	}
}

func TestSweep(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s := Open(dir, sealer{"k1"})
	s.now = func() time.Time { return now }
	keep := &Conversation{ID: NewID(), Account: "alice"}
	old := &Conversation{ID: NewID(), Account: "alice"}
	gone := &Conversation{ID: NewID(), Account: "carol"} // account deleted
	for _, c := range []*Conversation{keep, old, gone} {
		if err := s.Save(c); err != nil {
			t.Fatal(err)
		}
	}
	past := now.Add(-40 * 24 * time.Hour)
	_ = os.Chtimes(s.path("alice", old.ID), past, past)
	// one sealed by another master key (a restore)
	other := Open(dir, sealer{"k2"})
	foreign := &Conversation{ID: NewID(), Account: "alice"}
	_ = other.Save(foreign)

	n, err := s.Sweep(30*24*time.Hour, []string{"alice", "bob"})
	if err != nil || n != 3 {
		t.Fatalf("swept %d: %v", n, err)
	}
	if _, err := s.Get("alice", keep.ID); err != nil {
		t.Errorf("the recent one went: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, accountDir("carol"))); !os.IsNotExist(err) {
		t.Errorf("a deleted account's conversations stayed")
	}
}

func TestTrim(t *testing.T) {
	s := Open(t.TempDir(), sealer{"k"})
	t0 := time.Now()
	for i := range MaxPerAccount + 3 {
		ts := t0.Add(time.Duration(i) * time.Second)
		s.now = func() time.Time { return ts }
		c := &Conversation{ID: NewID(), Account: "a"}
		if err := s.Save(c); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(s.path("a", c.ID), ts, ts)
	}
	if l, _ := s.List("a"); len(l) != MaxPerAccount {
		t.Errorf("%d kept", len(l))
	}
}
