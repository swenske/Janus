package haproxy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// ApplyIf refuses a base that isn't the configuration on disk, before
// validating or writing anything.
func TestApplyIfRefusesAnotherBase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "haproxy.cfg")
	if err := os.WriteFile(path, []byte("global\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewManager(fakeHAProxy(t), path, filepath.Join(dir, "haproxy.pid"), filepath.Join(dir, "sock"))
	read := sha256.Sum256([]byte("global\n    # what was read before someone's change\n"))
	if _, err := m.ApplyIf([]byte("global\n    # the change\n"), hex.EncodeToString(read[:])); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("ApplyIf over another base: %v, want ErrConfigChanged", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "global\n" {
		t.Fatalf("the refused ApplyIf wrote %q", got)
	}
	// No file yet: the base of an empty one.
	m = NewManager(fakeHAProxy(t), filepath.Join(dir, "none.cfg"), filepath.Join(dir, "haproxy.pid"), filepath.Join(dir, "sock"))
	if _, err := m.ApplyIf([]byte("global\n"), hex.EncodeToString(read[:])); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("ApplyIf with no file and a base: %v", err)
	}
}
