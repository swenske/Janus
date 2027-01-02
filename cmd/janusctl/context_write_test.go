package main

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Several janusctl on one context at once: each write ends whole.
func TestWriteFileAtomicAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "janusctl", "janusctl.json")
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if err := writeFileAtomic(path, bytes.Repeat([]byte{byte('a' + i)}, 4096), 0o600); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	data, err := os.ReadFile(path)
	if err != nil || len(data) != 4096 || bytes.Count(data, data[:1]) != len(data) {
		t.Errorf("%d bytes, %v", len(data), err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %s", st.Mode())
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
		t.Errorf("left behind: %v", left)
	}
}
