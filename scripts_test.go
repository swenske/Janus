package janus

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// echoIntoGrepQ is `echo "$out" | grep -q …`: under pipefail it fails now
// and then, even on a few lines - bash writes echo's output line by line,
// grep -q exits at its first match and the next write gets SIGPIPE. It
// failed v2026.12.07's first build twice in six seconds on a busy runner
// (qemu-firewall-test, qemu-lifecycle-upgrade-relay-test). A here-string,
// `grep -q PATTERN <<<"$out"`, can't.
var echoIntoGrepQ = regexp.MustCompile(`echo "\$[^"]*" *\| *grep -[a-zA-Z]*q`)

func TestScriptsGrepNoEcho(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "build", "bin", "dist":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".sh") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if echoIntoGrepQ.MatchString(line) {
				t.Errorf("%s:%d: echo piped into grep -q fails under pipefail now and then - use grep -q PATTERN <<<\"$var\": %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
