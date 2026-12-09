package prompt

import (
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
)

var update = flag.Bool("update", false, "rewrite testdata/system.golden")

// The prompt as it is sent: a change to it - or to the documentation's
// pages - is seen in review (`go test ./dashboard/backend/internal/ai/prompt -update`).
func TestGolden(t *testing.T) {
	x, err := knowledge.Load()
	if err != nil {
		t.Fatal(err)
	}
	got, version := System(x, false)
	if *update {
		if err := os.WriteFile("testdata/system.golden", []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/system.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the prompt changed: go test ./dashboard/backend/internal/ai/prompt -update")
	}
	compact, v2 := System(x, true)
	if strings.Contains(compact, "documentation's pages") || v2 == version || len(compact) >= len(got) {
		t.Error("the compact prompt holds the table of contents")
	}
	// Nothing that changes from a day or a user to the next.
	for _, bad := range []string{"{{", "%!"} {
		if strings.Contains(got, bad) {
			t.Errorf("the prompt holds %q", bad)
		}
	}
}
