package captures

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

func TestItsAccountsOnly(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, sealer{"k1"})
	c, err := s.Save(Capture{Account: "alice", Node: "n1", NodeName: "edge 1", Interface: "eth0"}, []byte("PCAP"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ID) != 32 || c.Size != 4 || c.Expires.Sub(c.Created) != Keep {
		t.Errorf("%+v", c)
	}
	if !strings.HasPrefix(c.FileName(), "janus-edge_1-eth0-") || !strings.HasSuffix(c.FileName(), ".pcap") {
		t.Errorf("file name %s", c.FileName())
	}
	got, b, err := s.Get("alice", c.ID)
	if err != nil || string(b) != "PCAP" || got.NodeName != "edge 1" {
		t.Fatalf("Get: %+v %q %v", got, b, err)
	}
	if _, _, err := s.Get("bob", c.ID); !errors.Is(err, ErrNone) {
		t.Errorf("another account: %v", err)
	}
	for _, id := range []string{"../x", "", strings.Repeat("g", 32)} {
		if _, _, err := s.Get("alice", id); !errors.Is(err, ErrNone) {
			t.Errorf("id %q: %v", id, err)
		}
	}
	// Another master key (a restore elsewhere) opens nothing.
	if _, _, err := Open(dir, sealer{"k2"}).Get("alice", c.ID); !errors.Is(err, ErrNone) {
		t.Errorf("another key: %v", err)
	}
	// On disk: sealed, 0600.
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*.json"))
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	if info, _ := os.Stat(files[0]); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	if _, err := s.Save(Capture{Account: "alice"}, make([]byte, MaxBytes+1)); err == nil {
		t.Error("too big kept")
	}
}

func TestKeptAWhile(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, sealer{"k"})
	now := time.Now()
	var ids []string
	for i := range PerAccount + 2 {
		// A second apart, as real ones are.
		s.now = func() time.Time { return now.Add(time.Duration(i) * time.Second) }
		c, err := s.Save(Capture{Account: "alice", NodeName: "n", Interface: "eth0"}, []byte{byte(i)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	for i, id := range ids {
		_, _, err := s.Get("alice", id)
		if kept := i >= 2; kept != (err == nil) {
			t.Errorf("capture %d: kept %v, err %v", i, kept, err)
		}
	}
	s.now = func() time.Time { return now.Add(Keep + time.Hour) }
	if _, _, err := s.Get("alice", ids[6]); !errors.Is(err, ErrNone) {
		t.Errorf("expired: %v", err)
	}
	s.Sweep()
	if left, _ := filepath.Glob(filepath.Join(dir, "*", "*")); len(left) != 0 {
		t.Errorf("left after the sweep: %v", left)
	}
}
