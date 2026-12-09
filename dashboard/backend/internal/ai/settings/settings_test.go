package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// plainSealer seals nothing: enough to test the store.
type plainSealer struct{}

func (plainSealer) Seal(p []byte, purpose string) ([]byte, error) {
	return append([]byte(purpose+":"), p...), nil
}

func (plainSealer) Open(s []byte, purpose string) ([]byte, error) {
	return s[len(purpose)+1:], nil
}

func claude() Connector {
	return Connector{ID: "claude", Name: "Claude", Kind: "anthropic", APIKey: "sk-ant-secret", Model: "claude-opus-5-5"}
}

func TestSetKeepsTheKeyForTheSameDestination(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, plainSealer{}, false)
	if err != nil {
		t.Fatal(err)
	}
	next := Defaults()
	next.Policy.Enabled, next.Policy.Default = true, "claude"
	next.Connectors = []Connector{claude()}
	if _, err := s.Set(next); err != nil {
		t.Fatal(err)
	}
	// the page sends what it shows: no key
	shown := s.Get().Redacted()
	if shown.Connectors[0].APIKey != "" {
		t.Fatal("redacted settings hold the key")
	}
	shown.Connectors[0].Model = "claude-sonnet-5-5"
	got, err := s.Set(shown)
	if err != nil || got.Connectors[0].APIKey != "sk-ant-secret" {
		t.Fatalf("key lost: %v", err)
	}
	// another destination: the key isn't carried
	moved := s.Get().Redacted()
	moved.Connectors[0].BaseURL = "https://attacker.example"
	if _, err := s.Set(moved); err == nil || !strings.Contains(err.Error(), "an API key") {
		t.Fatalf("a key followed a new URL: %v", err)
	}
	// reopened from disk
	s2, err := Open(dir, plainSealer{}, false)
	if err != nil || s2.Get().Connectors[0].Model != "claude-sonnet-5-5" {
		t.Fatalf("reopen: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "settings.json")); !strings.Contains(string(b), "sealed") {
		t.Errorf("file: %s", b)
	}
}

func TestLocked(t *testing.T) {
	s, _ := Open(t.TempDir(), plainSealer{}, true)
	next := Defaults()
	next.Policy.Enabled, next.Policy.Default = true, "claude"
	next.Connectors = []Connector{claude()}
	if _, err := s.Set(next); err != ErrLocked {
		t.Fatalf("locked: %v", err)
	}
	next.Policy.Enabled = false
	if _, err := s.Set(next); err != nil {
		t.Fatalf("connectors may still be set: %v", err)
	}
}

func TestValidate(t *testing.T) {
	bad := Defaults()
	bad.Connectors = []Connector{
		{ID: "Bad ID", Name: "x", Kind: "anthropic", APIKey: "k", Model: "m"},
		{ID: "local", Name: "Ollama", Kind: "openai", BaseURL: "http://192.168.1.5:11434/v1", Model: "qwen3"},
		{ID: "fake", Name: "Test", Kind: "fake", Model: "fake"},
	}
	errs := strings.Join(bad.Validate(false), "\n")
	for _, want := range []string{`connector "Bad ID": an id`, `connector "local": base_url`, `connector "fake": the test connector`} {
		if !strings.Contains(errs, want) {
			t.Errorf("missing %q in:\n%s", want, errs)
		}
	}
	bad.Connectors[1].AllowHTTP = true
	if strings.Contains(strings.Join(bad.Validate(false), "\n"), `"local"`) {
		t.Error("a local model over http refused with allow_http")
	}
}

func TestNoticeVersionMovesWithWhatUsersAreTold(t *testing.T) {
	s, _ := Open(t.TempDir(), plainSealer{}, false)
	next := Defaults()
	next.Connectors = []Connector{claude()}
	a, _ := s.Set(next)
	next.Connectors[0].Model = "claude-sonnet-5-5"
	b, _ := s.Set(next)
	next.Policy.Pseudonymize = true
	c, _ := s.Set(next)
	if a.Policy.NoticeVersion != 2 || b.Policy.NoticeVersion != 2 || c.Policy.NoticeVersion != 3 {
		t.Errorf("versions %d %d %d", a.Policy.NoticeVersion, b.Policy.NoticeVersion, c.Policy.NoticeVersion)
	}
}
