package settings

import (
	"errors"
	"strings"
	"testing"
)

func lmstudio() Connector {
	return Connector{ID: "lm", Name: "My LM Studio", Kind: "openai", BaseURL: "http://10.1.2.3:1235/v1", AllowHTTP: true, Model: "openai/gpt-oss-20b"}
}

func TestPersonalConnectors(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, plainSealer{}, false)
	if _, err := s.SetPersonal("alice", []Connector{lmstudio()}); !errors.Is(err, ErrPersonalOff) {
		t.Fatalf("off by default: %v", err)
	}

	// On, with no shared connector: enabled is fine.
	next := Defaults()
	next.Policy.Enabled, next.Policy.Personal = true, true
	if _, err := s.Set(next); err != nil {
		t.Fatal(err)
	}
	// A private address the admin didn't list.
	if _, err := s.SetPersonal("alice", []Connector{lmstudio()}); err == nil || !strings.Contains(err.Error(), "an admin must list it") {
		t.Fatalf("unlisted: %v", err)
	}
	next.Policy.PrivateHosts = []string{"10.1.2.3:1235"}
	if _, err := s.Set(next); err != nil {
		t.Fatal(err)
	}
	mine := claude()
	mine.APIKey = "sk-ant-alice"
	if _, err := s.SetPersonal("alice", []Connector{lmstudio(), mine}); err != nil {
		t.Fatal(err)
	}
	// The page sends what it shows: keys kept for the same destination.
	shown := []Connector{lmstudio(), claude()}
	shown[1].APIKey = ""
	if _, err := s.SetPersonal("alice", shown); err != nil {
		t.Fatal(err)
	}
	c, ok := s.ConnectorFor("alice", "me/claude")
	if !ok || !c.Personal || c.APIKey != "sk-ant-alice" || c.Ref() != "me/claude" {
		t.Fatalf("alice's claude: %+v %v", c, ok)
	}
	if _, err := c.Config(""); err != nil {
		t.Fatal(err)
	}
	// Bob has none of alice's; nobody reaches them as a shared one.
	if _, ok := s.ConnectorFor("bob", "me/claude"); ok {
		t.Error("bob reaches alice's connector")
	}
	if _, ok := s.ConnectorFor("alice", "claude"); ok {
		t.Error("a personal connector as a shared one")
	}
	// No shared default: an account's first own.
	if c, ok := s.ConnectorFor("alice", ""); !ok || c.Ref() != "me/lm" {
		t.Errorf("default: %+v %v", c, ok)
	}
	if c, ok := s.ConnectorFor("bob", ""); ok {
		t.Errorf("bob's default: %+v", c)
	}

	// No proxy, ten at most, never the metadata service.
	viaProxy := claude()
	viaProxy.Proxy = "http://proxy.example:3128"
	meta := lmstudio()
	meta.ID, meta.BaseURL = "meta", "http://169.254.169.254/v1"
	for _, bad := range [][]Connector{{viaProxy}, {meta}, make([]Connector, MaxPersonal+1)} {
		if _, err := s.SetPersonal("alice", bad); err == nil {
			t.Errorf("accepted %+v", bad[0])
		}
	}
	// A shared connector is never guarded; a personal one without its
	// check is refused.
	if _, err := (Connector{ID: "x", Kind: "anthropic", Personal: true, Model: "m"}).Config(""); err == nil {
		t.Error("a personal connector without its guard")
	}

	// Turned off: they stay saved, unusable.
	next.Policy.Personal = false
	next.Policy.Enabled = false
	if _, err := s.Set(next); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ConnectorFor("alice", "me/claude"); ok {
		t.Error("used while turned off")
	}
	if l, _ := s.PersonalSaved("alice"); len(l) != 2 {
		t.Errorf("saved: %d", len(l))
	}
	if err := s.DeletePersonal("alice"); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.PersonalSaved("alice"); len(l) != 0 {
		t.Errorf("after delete: %d", len(l))
	}
	// An admin's list is checked.
	next.Policy.PrivateHosts = []string{"lan.example"}
	if _, err := s.Set(next); err == nil || !strings.Contains(err.Error(), "private_hosts") {
		t.Errorf("a name in the list: %v", err)
	}
}

func TestGuarded(t *testing.T) {
	s, _ := Open(t.TempDir(), plainSealer{}, false)
	if _, err := s.Guarded(lmstudio()); !errors.Is(err, ErrPersonalOff) {
		t.Fatalf("off: %v", err)
	}
	next := Defaults()
	next.Policy.Personal = true
	_, _ = s.Set(next)
	if _, err := s.Guarded(lmstudio()); err == nil {
		t.Fatal("unlisted accepted for a test")
	}
	next.Policy.PrivateHosts = []string{"10.1.2.0/24"}
	_, _ = s.Set(next)
	c, err := s.Guarded(lmstudio())
	if err != nil || !c.Personal {
		t.Fatalf("listed: %v", err)
	}
}
