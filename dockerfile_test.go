package janus

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The Controller's image builds dashboardd from what dashboard/Dockerfile
// copies, not from the whole tree: since the AI assistant's knowledge
// imports this package, its Go files and every go:embed pattern must be
// copied too - v2026.12.09-2's first build failed on it while CI's go
// build, from the whole tree, passed.
func TestControllerImageHasTheRootPackage(t *testing.T) {
	data, err := os.ReadFile("dashboard/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[0] != "COPY" || strings.HasPrefix(f[1], "--") {
			continue
		}
		sources = append(sources, f[1:len(f)-1]...)
	}
	copied := func(p string) bool {
		for _, s := range sources {
			if s == p || strings.HasSuffix(s, "/") && strings.HasPrefix(p, s) {
				return true
			}
			if ok, _ := path.Match(s, p); ok {
				return true
			}
		}
		return false
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	embed := regexp.MustCompile(`(?m)^//go:embed (.+)$`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		if !copied(f) {
			t.Errorf("dashboard/Dockerfile doesn't copy %s", f)
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range embed.FindAllStringSubmatch(string(src), -1) {
			for _, p := range strings.Fields(m[1]) {
				if !copied(p) && !copied(p+"/") && !slices.Contains(sources, p+"/") {
					t.Errorf("dashboard/Dockerfile doesn't copy %s, which %s embeds", p, f)
				}
			}
		}
	}
}
