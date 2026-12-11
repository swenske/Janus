package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// TestGoRecordsPerTarget: a Go change gets a record for each target that
// links the code (#865) - the toolchain for every target with a program
// built from the go.mod's module, a module for each target linkedModules
// found it in -, and a second go.mod doesn't repeat what the first made.
func TestGoRecordsPerTarget(t *testing.T) {
	stdFix := vuln{ID: "GO-2026-5001", Title: "net/http: ...", Severity: "high"}
	netFix := vuln{ID: "GO-2026-5002", Title: "x/net/html: ...", Severity: "medium"}
	asked := map[string]int{}
	update := func(name, from, to string) (*updateRecord, error) {
		asked[name+" "+from+" "+to]++
		u := &updateRecord{Name: name, From: from, To: to}
		switch name {
		case "stdlib":
			u.Fixes = []vuln{stdFix}
		case "golang.org/x/net":
			u.Fixes = []vuln{netFix}
		}
		return u, nil
	}
	linked := map[[2]string][]string{
		{"golang.org/x/net", "v0.64.0"}:          {"node", "client", "controller"},
		{"github.com/coder/websocket", "v1.9.0"}: {"controller"},
		{"github.com/a/b", "v1.1.0"}:             {"client", "node"},
	}
	oldRoot := map[string]string{"toolchain": "go1.27.4", "golang.org/x/net": "v0.63.0", "github.com/coder/websocket": "v1.8.0", "github.com/a/b": "v1.0.0", "github.com/same/one": "v1.0.0"}
	newRoot := map[string]string{"toolchain": "go1.27.5", "golang.org/x/net": "v0.64.0", "github.com/coder/websocket": "v1.9.0", "github.com/a/b": "v1.1.0", "github.com/same/one": "v1.0.0"}
	seen := map[string]bool{}
	got, err := goRecords(".", oldRoot, newRoot, linked, seen, update)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, u := range got {
		lines = append(lines, fmt.Sprintf("%s %s→%s %s %q fixes=%d", u.Name, u.From, u.To, u.Target, u.Title, len(u.Fixes)))
	}
	want := []string{
		`github.com/a/b v1.0.0→v1.1.0 node "github.com/a/b (Go module)" fixes=0`,
		`github.com/a/b v1.0.0→v1.1.0 client "github.com/a/b (Go module)" fixes=0`,
		`github.com/coder/websocket v1.8.0→v1.9.0 controller "github.com/coder/websocket (Go module)" fixes=0`,
		`golang.org/x/net v0.63.0→v0.64.0 node "golang.org/x/net (Go module)" fixes=1`,
		`golang.org/x/net v0.63.0→v0.64.0 controller "golang.org/x/net (Go module)" fixes=1`,
		`golang.org/x/net v0.63.0→v0.64.0 client "golang.org/x/net (Go module)" fixes=1`,
		`go 1.27.4→1.27.5 node "Go toolchain (standard library)" fixes=1`,
		`go 1.27.4→1.27.5 controller "Go toolchain (standard library)" fixes=1`,
		`go 1.27.4→1.27.5 client "Go toolchain (standard library)" fixes=1`,
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("records:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}

	// The Terraform provider's go.mod, bumped to the same toolchain and
	// x/net: its client is already there - nothing new, nothing asked.
	tf, err := goRecords("terraform-provider-janus",
		map[string]string{"toolchain": "go1.27.4", "golang.org/x/net": "v0.63.0"},
		map[string]string{"toolchain": "go1.27.5", "golang.org/x/net": "v0.64.0"}, linked, seen, update)
	if err != nil {
		t.Fatal(err)
	}
	if len(tf) != 0 {
		t.Errorf("the second go.mod repeats %v", tf)
	}
	for q, n := range asked {
		if n != 1 {
			t.Errorf("%s asked %d times", q, n)
		}
	}

	// Its own toolchain alone moving: the clients only.
	alone, err := goRecords("terraform-provider-janus", map[string]string{"toolchain": "go1.27.5"}, map[string]string{"toolchain": "go1.27.6"}, linked, map[string]bool{}, update)
	if err != nil {
		t.Fatal(err)
	}
	if len(alone) != 1 || alone[0].Target != "client" || alone[0].Name != "go" {
		t.Errorf("the provider's toolchain: %+v", alone)
	}
}

// TestProgramTargets: every program the root module builds links the
// standard library - nodes, janusctl, the Controller.
func TestProgramTargets(t *testing.T) {
	if got := fmt.Sprint(goTargets(programTargets("."))); got != "[node controller client]" {
		t.Errorf("root module: %s", got)
	}
	if got := fmt.Sprint(programTargets("terraform-provider-janus")); got != "[client]" {
		t.Errorf("provider: %s", got)
	}
}

// TestNotesNameAGoFixOnce: the 🔒 draft and the advisory show a change
// made for several targets once, saying everyone it reaches.
func TestNotesNameAGoFixOnce(t *testing.T) {
	fix := []vuln{{ID: "GO-2026-5001", Title: "net/http: ...", Severity: "high"}}
	rec := func(target string) updateRecord {
		return updateRecord{Name: "go", Title: "Go toolchain (standard library)", Target: target, From: "1.27.4", To: "1.27.5", Fixes: fix}
	}
	d := &securityDoc{Version: "v2026.12.12", Previous: "v2026.12.11", MaxSeverity: "high", Updates: []updateRecord{
		{Name: "janusd", Title: "Janus node software", Target: "node", From: "v2026.12.11", To: "v2026.12.12", FirstParty: true, Fixes: []vuln{{ID: "JANUS-2026-040", Severity: "low"}}},
		rec("node"), rec("controller"), rec("client"),
		{Name: "golang.org/x/net", Title: "golang.org/x/net (Go module)", Target: "node", From: "v0.63.0", To: "v0.64.0", Fixes: fix},
		{Name: "golang.org/x/net", Title: "golang.org/x/net (Go module)", Target: "controller", From: "v0.63.0", To: "v0.64.0", Fixes: fix},
		{Name: "haproxy", Title: "HAProxy", Target: "node", Component: "haproxy", Variant: "3.4", Audience: []string{"default"}, From: "3.4.9", To: "3.4.10", Fixes: fix},
	}}
	var b bytes.Buffer
	writeNotesDraft(&b, d)
	notes := b.String()
	for _, want := range []string{
		"- **Go toolchain (standard library) 1.27.4 → 1.27.5** (nodes, the Controller, janusctl and the Terraform provider):",
		"- **golang.org/x/net (Go module) v0.63.0 → v0.64.0** (nodes and the Controller):",
		"- **HAProxy 3.4.9 → 3.4.10** (nodes on the default HAProxy branch, now HAProxy 3.4):",
	} {
		if strings.Count(notes, want) != 1 {
			t.Errorf("the notes don't say once %q:\n%s", want, notes)
		}
	}
	if n := strings.Count(notes, "1.27.4 → 1.27.5"); n != 1 {
		t.Errorf("the toolchain named %d times:\n%s", n, notes)
	}

	a := advisory(d, "https://github.com/swenske/Janus/releases/tag/v2026.12.12")
	if a["summary"] != "Janus before v2026.12.12 ships known vulnerabilities (Go toolchain (standard library), golang.org/x/net, HAProxy)" {
		t.Errorf("summary: %v", a["summary"])
	}
	desc := a["description"].(string)
	if strings.Count(desc, "### Go toolchain") != 1 || !strings.Contains(desc, "(nodes, the Controller, janusctl and the Terraform provider)") {
		t.Errorf("description:\n%s", desc)
	}
}

func TestJoinWhere(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{[]string{"nodes"}, "nodes"},
		{[]string{"nodes", "the Controller"}, "nodes and the Controller"},
		{[]string{"nodes", "janusctl and the Terraform provider"}, "nodes, janusctl and the Terraform provider"},
		{[]string{"the Controller", "janusctl and the Terraform provider"}, "the Controller, janusctl and the Terraform provider"},
	} {
		if got := joinWhere(tc.in); got != tc.want {
			t.Errorf("joinWhere(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
