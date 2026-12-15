package knowledge

import (
	"strings"
	"testing"
)

const root = "../../../../.."

// TestHAProxyDataMatchesPins: each branch Janus builds has a corpus made
// from its pinned tarball - else run `make ai-knowledge` (it downloads).
func TestHAProxyDataMatchesPins(t *testing.T) {
	pins, err := HAProxyPins(root)
	if err != nil {
		t.Fatal(err)
	}
	x, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]*Corpus{}
	for _, c := range x.Corpora {
		if c.Source == "haproxy" {
			have[c.Branch] = c
		}
	}
	for _, p := range pins {
		c := have[p.Branch]
		if c == nil || c.Version != p.Version || c.TarballSHA256 != p.SHA256 {
			t.Errorf("haproxy %s: corpus of %v, versions.mk pins %s (%s): run `make ai-knowledge`", p.Branch, c, p.Version, p.SHA256)
		}
		delete(have, p.Branch)
	}
	for b := range have {
		t.Errorf("haproxy %s: a corpus for a branch Janus no longer builds", b)
	}
}

func TestEveryPublishedPageIndexed(t *testing.T) {
	x, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(x.Contents()); n < 80 {
		t.Errorf("%d Janus pages indexed", n)
	}
	for _, c := range x.chunks {
		if len(c.Text) > maxChunk && strings.Contains(c.Text, "\n") {
			t.Errorf("%s: %d bytes", c.ID, len(c.Text))
		}
		if c.Source == "janus" && !strings.HasPrefix(c.URL, SiteBase) {
			t.Errorf("%s: URL %s", c.ID, c.URL)
		}
	}
}

func TestSearch(t *testing.T) {
	x, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, br := range x.Branches() {
		hits := x.Search("timeout http-keep-alive", Filter{Source: "haproxy", Branch: br}, 3)
		if len(hits) == 0 || hits[0].Chunk.Keyword != "timeout http-keep-alive" {
			t.Errorf("%s: timeout http-keep-alive: %v", br, ids(hits))
			continue
		}
		if want := "https://docs.haproxy.org/" + br + "/configuration.html#4.2-timeout%20http-keep-alive"; hits[0].Chunk.URL != want {
			t.Errorf("%s: URL %s, want %s", br, hits[0].Chunk.URL, want)
		}
		if k := x.Keyword("show info", br); len(k) == 0 || !strings.Contains(k[0].URL, "management.html#9.3-show%20info") {
			t.Errorf("%s: show info: %v", br, k)
		}
		if k := x.Keyword("bind", br); len(k) == 0 {
			t.Errorf("%s: no bind", br)
		}
	}
	hits := x.Search("keepalived vrrp virtual address", Filter{Source: "janus"}, 5)
	found := false
	for _, h := range hits {
		found = found || strings.Contains(h.Chunk.URL, "/docs/vrrp.md")
	}
	if !found {
		t.Errorf("vrrp page not found: %v", ids(hits))
	}
}

func TestTerms(t *testing.T) {
	got := strings.Join(Terms("The tune.bufsize and http-request of HAProxy"), " ")
	if got != "tune.bufsize tune bufsize http-request http request haproxy" {
		t.Errorf("Terms = %q", got)
	}
}

func ids(hs []Hit) []string {
	var out []string
	for _, h := range hs {
		out = append(out, h.Chunk.ID)
	}
	return out
}

func TestEnglish(t *testing.T) {
	for in, want := range map[string]string{
		"Comment mettre à jour un nœud Janus ?":  "update upgrade node janus",
		"Sur quel port écoute l'API d'un nœud ?": "port listen api node",
		"http-check comment":                     "http-check comment",
		"timeout http-keep-alive":                "timeout http-keep-alive",
		"don't show the node's stats":            "don't show the node's stats",
	} {
		if got := english(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
