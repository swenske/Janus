package tools

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// A real HAProxy 3.4 `show stat`: what the model reads is words, the
// backend before its servers, never base64.
func TestStatsText(t *testing.T) {
	raw, err := os.ReadFile("../../../../../internal/api/testdata/show-stat.csv")
	if err != nil {
		t.Fatal(err)
	}
	out, err := statsText("edge-1", raw, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"HAProxy statistics of edge-1",
		"frontend fe: OPEN; sessions 0/0/524258, total 0, rate 0/0\n",
		"backend web (http): UP, servers 1 active 0 backup; sessions 0/0/52426, total 0, rate 0/0, queue 0/0, times queue 0 connect 0 response 0 total 0, seconds since its state changed 1\n",
		"  server web1 127.0.0.1:1: DOWN, check L4CON in 0 ms, weight 1; sessions 0/0, total 0, rate 0/0, queue 0/0, times queue 0 connect 0 response 0 total 0, went down 1, seconds down 1, seconds since its state changed 1\n",
		"  server web2 10.9.9.9:80: no check, weight 1;",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Index(out, "backend web") > strings.Index(out, "server web1") {
		t.Errorf("servers before their backend:\n%s", out)
	}
	one, err := statsText("edge-1", raw, "web")
	if err != nil || strings.Contains(one, "frontend fe") || !strings.Contains(one, "server web2") {
		t.Fatalf("proxy web: %v\n%s", err, one)
	}
	if _, err := statsText("edge-1", raw, "nope"); !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), "empty, fe, web") {
		t.Fatalf("an unknown proxy: %v", err)
	}
}
