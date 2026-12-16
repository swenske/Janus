package tools

import (
	"strings"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"

	pb "github.com/swenske/Janus/gen/janus/v1beta1"
)

// The version the node runs comes first and alone: gpt-oss-20b, given
// the JSON, answered with the other slot's version.
func TestVersionText(t *testing.T) {
	v := &pb.VersionResponse{
		Version: "v2026.12.15", ActiveSlot: "A", Arch: "amd64",
		Haproxy:      &pb.ImageComponent{Variant: "3.4", Version: "3.4.9", ReleaseDefault: true},
		Kernel:       &pb.ImageComponent{Variant: "stable", Version: "7.3.9"},
		Extensions:   []*pb.ExtensionInfo{{Name: "keepalived", Version: "2.3.4", Description: strings.Repeat("long text ", 500)}},
		SecureBoot:   pb.SecureBoot_SECURE_BOOT_ON,
		InactiveSlot: &pb.SlotImage{Slot: "B", Version: "v2026.12.14-3", Haproxy: &pb.ImageComponent{Version: "3.4.8"}},
		SlotBytes:    128 << 20,
	}
	got := VersionText("edge-1", v)
	first, _, _ := strings.Cut(got, "\n")
	if first != "edge-1 runs Janus v2026.12.15, from its active slot A. Architecture amd64." {
		t.Errorf("first line %q", first)
	}
	for _, want := range []string{
		"HAProxy 3.4.9 (branch 3.4, the release's default).",
		"Kernel 7.3.9 (track stable).",
		"keepalived 2.3.4",
		"Secure Boot: on.",
		"Its other slot, B, is not running: it holds Janus v2026.12.14-3, HAProxy 3.4.8",
		"Each slot holds 128 MiB.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "long text") || len(got) > 1000 {
		t.Errorf("extension descriptions sent (%d bytes)", len(got))
	}
	if got := VersionText("dev", &pb.VersionResponse{Version: "v1"}); !strings.Contains(got, "not booted from an A/B slot") {
		t.Errorf("no slot: %q", got)
	}
}

func TestTidy(t *testing.T) {
	v := tidy(map[string]any{
		"joined_unix":  "1797364170",
		"never_unix":   "0",
		"ca_cert":      "LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCk1JSUJ",
		"nested":       []any{map[string]any{"at_unix": float64(1797364170)}},
		"count":        "12",
		"profile_unix": "not a number",
	}).(map[string]any)
	if v["joined"] != "2026-12-15T19:49:30Z" || v["never"] != "never" {
		t.Errorf("times: %v", v)
	}
	if s, _ := v["ca_cert"].(string); !strings.HasPrefix(s, "[a PEM block") {
		t.Errorf("PEM: %v", v["ca_cert"])
	}
	if n := v["nested"].([]any)[0].(map[string]any); n["at"] != "2026-12-15T19:49:30Z" {
		t.Errorf("nested: %v", n)
	}
	if v["profile_unix"] != "not a number" || v["count"] != "12" {
		t.Errorf("other fields changed: %v", v)
	}
}

func TestBackendsText(t *testing.T) {
	got := backendsText(&pb.BackendListResponse{Backends: []*pb.Backend{
		{Name: "app", Servers: []*pb.BackendServer{{Name: "app1", Address: "10.0.0.1:80", State: "up"}, {Name: "app2", Address: "10.0.0.2:80", State: "down"}}},
		{Name: "wiki", Servers: []*pb.BackendServer{{Name: "w1", Address: "10.0.0.3:80", State: "maint"}}},
		{Name: "broken"},
	}})
	want := "3 backends, 3 servers: 1 DOWN, 1 MAINT, 1 UP. DOWN: app/app2 (10.0.0.2:80). MAINT: wiki/w1 (10.0.0.3:80). Backends without a server: broken."
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got := backendsText(&pb.BackendListResponse{Backends: []*pb.Backend{{Name: "a", Servers: []*pb.BackendServer{{Name: "s", State: "up"}}}}}); !strings.Contains(got, "Every server is UP.") {
		t.Errorf("all up: %q", got)
	}
}

func TestStickTableLines(t *testing.T) {
	cfg := `global
    chroot /var/empty
frontend www
    bind :80
    stick-table type ip size 100k expire 10m store http_req_rate(10s)
backend st_login
    stick-table type string size 1k store gpc0
peers mypeers
    table sessions type ip size 1m store conn_cur
`
	got := StickTableLines(cfg)
	if got["www"] != "stick-table type ip size 100k expire 10m store http_req_rate(10s)" || got["st_login"] == "" {
		t.Errorf("%v", got)
	}
	if got["mypeers/sessions"] == "" {
		t.Errorf("peers table: %v", got)
	}
}

func TestNormalizeName(t *testing.T) {
	for in, want := range map[string]string{"edge‑1": "edge-1", " `edge-2` ": "edge-2", "edge–3": "edge-3", "**edge-1**": "edge-1"} {
		if got := NormalizeName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestClusterText(t *testing.T) {
	got := clusterText(ClusterInfo{
		Name: "edge", Managed: []string{"haproxy", "files"}, Desired: 1, Latest: 2,
		Members:  []ClusterMember{{Name: "edge-1", Applied: 1, PeersUp: 1, Peers: 1}, {Name: "edge-2", Applied: 1, Drift: []string{"haproxy"}}},
		Versions: []ClusterVersion{{Number: 2, Note: "clients get 45 s", Author: "admin"}, {Number: 1, Author: "admin"}},
		Pending:  "-    timeout client 30s\n+    timeout client 45s",
	})
	for _, want := range []string{
		"Cluster edge - the Controller manages its members' haproxy, files.",
		"- edge-1: applied version 1; peers connected 1/1",
		"- edge-2: applied version 1; changed outside the cluster (drift): haproxy",
		"Newest saved version: 2 - not applied yet.",
		`- 2 "clients get 45 s" by admin`,
		"(not applied)",
		"+    timeout client 45s",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

// The passage around the rare word, not the section's start.
func TestPassage(t *testing.T) {
	text := "8.5. Stream state at disconnection\n" + strings.Repeat("The state of the stream is told by the termination state field.\n", 30) +
		"     cD   The client did not send nor acknowledge any data for as long as the\n          \"timeout client\" delay.\n" +
		strings.Repeat("Another state line.\n", 10)
	got := knowledge.Passage(text, "cD termination state", 300)
	if !strings.Contains(got, "cD   The client did not send") || !strings.HasPrefix(got, "… ") {
		t.Errorf("%q", got)
	}
	if got := knowledge.Passage("short text about cD", "cD", 300); got != "short text about cD" {
		t.Errorf("%q", got)
	}
}

// A section of HAProxy's manual about what Janus's HAProxy is built
// without says so first; the others, and Janus's own pages, don't.
func TestNotBuilt(t *testing.T) {
	lua := &knowledge.Chunk{Source: "haproxy", Branch: "3.4", Doc: "configuration", Keyword: "lua-load", Text: "lua-load <file> [ <arg1> ... ]\n  Loads a Lua script."}
	quic := &knowledge.Chunk{Source: "haproxy", Branch: "3.4", Doc: "configuration", Section: "5.1. Bind options", Text: "Use quic4@ to listen with QUIC."}
	plain := &knowledge.Chunk{Source: "haproxy", Branch: "3.4", Doc: "configuration", Keyword: "timeout client", Text: "Set the maximum inactivity time on the client side."}
	janus := &knowledge.Chunk{Source: "janus", Doc: "haproxy-files.md", Text: "Lua scripts were never built."}
	if r := result(lua, lua.Text); !strings.HasPrefix(r.Text, "[Janus builds HAProxy without Lua") || strings.Contains(r.Text, "QUIC") {
		t.Errorf("lua: %q", r.Text)
	}
	if r := result(quic, quic.Text); !strings.HasPrefix(r.Text, "[Janus builds HAProxy without QUIC") {
		t.Errorf("quic: %q", r.Text)
	}
	for _, c := range []*knowledge.Chunk{plain, janus} {
		if r := result(c, c.Text); r.Text != c.Text {
			t.Errorf("%s: %q", c.Doc, r.Text)
		}
	}
}
