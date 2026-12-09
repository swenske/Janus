package proposals

import (
	"strings"
	"testing"

	"github.com/swenske/Janus/internal/haproxy"
)

const cfg = `global
    chroot /var/empty

userlist admins
    user ops insecure-password s3cret-ed

backend app
    server app1 10.0.0.11:80 check
    server app2 10.0.0.12:80 check
    http-request set-header Authorization "Bearer tok-ed"
`

func TestApplyEdits(t *testing.T) {
	out, err := ApplyEdits([]byte(cfg), []Edit{{Old: "    server app2 10.0.0.12:80 check\n", New: "    server app2 10.0.0.12:80 check\n    server app3 10.0.0.13:80 check\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "app3 10.0.0.13") || !strings.Contains(string(out), "s3cret-ed") || !strings.Contains(string(out), "tok-ed") {
		t.Fatalf("applied: %s", out)
	}
	d := Diff(string(maskedOf(cfg)), string(maskedOf(string(out))), 1)
	if strings.Contains(d, "s3cret") || !strings.Contains(d, "+    server app3") {
		t.Fatalf("diff: %s", d)
	}
	if a, r := Counts(d); a != 1 || r != 0 {
		t.Fatalf("counts: +%d -%d", a, r)
	}

	refused := map[string]Edit{
		"a masked line":          {Old: "    user ops insecure-password <redacted>", New: "    user ops insecure-password x"},
		"a masked line by range": {Old: "userlist admins\n    user ops", New: "userlist admins\n    user root"},
		"a secret written":       {Old: "    server app1 10.0.0.11:80 check\n", New: "    server app1 10.0.0.11:80 check\n    http-request set-header Cookie \"s=1\"\n"},
		"not there":              {Old: "server app9", New: "x"},
		"twice":                  {Old: "check", New: "check inter 2s"},
		"empty":                  {Old: "", New: "x"},
	}
	for name, e := range refused {
		if _, err := ApplyEdits([]byte(cfg), []Edit{e}); err == nil {
			t.Errorf("%s: applied", name)
		}
	}
}

func TestDiffHunks(t *testing.T) {
	a := "1\n2\n3\n4\n5\n6\n7\n8\n9\n"
	b := "1\n2\nthree\n4\n5\n6\n7\n8\n9\nten\n"
	d := Diff(a, b, 1)
	want := "@@ line 2 @@\n 2\n-3\n+three\n 4\n@@ line 9 @@\n 9\n+ten\n"
	if d != want {
		t.Fatalf("diff:\n%s\nwant:\n%s", d, want)
	}
	if Diff(a, a, 3) != "" {
		t.Fatal("no change, a diff")
	}
}

func maskedOf(s string) []byte { return haproxy.RedactConfig([]byte(s)) }
