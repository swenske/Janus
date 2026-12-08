package cpufeatures

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
)

var updateDoc = flag.Bool("update", false, "rewrite docs/guide/cpu-features.md's tables")

// docTable is an architecture's catalog as docs/guide/cpu-features.md
// shows it.
func docTable(arch string) string {
	var b strings.Builder
	b.WriteString("| Instruction sets | Flags | Speeds up | Without them |\n|---|---|---|---|\n")
	for _, f := range Catalog(arch) {
		fmt.Fprintf(&b, "| %s | `%s` | %s | %s |\n", f.Name, strings.Join(f.Flags, "` `"), f.Speeds, f.Without)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// The page's tables are the catalog: go test ./internal/cpufeatures
// -run TestCPUFeaturesDoc -update after a change.
func TestCPUFeaturesDoc(t *testing.T) {
	const file = "../../docs/guide/cpu-features.md"
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(data)
	for _, arch := range []string{"amd64", "arm64"} {
		begin := "<!-- generated: " + arch + " - go test ./internal/cpufeatures -run TestCPUFeaturesDoc -update -->\n"
		end := "<!-- end: " + arch + " -->"
		i, j := strings.Index(doc, begin), strings.Index(doc, end)
		if i < 0 || j < i {
			t.Fatalf("%s has no %q part", file, arch)
		}
		doc = doc[:i+len(begin)] + "\n" + docTable(arch) + "\n\n" + doc[j:]
	}
	if *updateDoc {
		if err := os.WriteFile(file, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if doc != string(data) {
		t.Fatalf("%s isn't what internal/cpufeatures says: go test ./internal/cpufeatures -run TestCPUFeaturesDoc -update", file)
	}
}
