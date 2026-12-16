package prompt

import (
	"regexp"
	"strings"
	"testing"

	janus "github.com/swenske/Janus"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
)

// The prompt's ports are the documentation's (private-cloud/networking.md
// "Ports"): each one the prompt names is in that section's tables, and
// the link it gives is a section of the index.
func TestPortsAsTheDocsSay(t *testing.T) {
	var line string
	for _, l := range strings.Split(base, "\n") {
		if strings.HasPrefix(l, "- Ports (") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("no Ports line in system.md")
	}
	page, err := janus.Docs.ReadFile("docs/private-cloud/networking.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(page)
	i := strings.Index(doc, "\n## Ports\n")
	if i < 0 {
		t.Fatal("networking.md has no Ports section")
	}
	section := doc[i:]
	if j := strings.Index(section[10:], "\n## "); j >= 0 {
		section = section[:10+j]
	}
	ports := regexp.MustCompile(`\b(\d{3,5})/tcp\b`).FindAllStringSubmatch(line, -1)
	if len(ports) < 7 {
		t.Fatalf("only %d ports in %q", len(ports), line)
	}
	for _, p := range ports {
		if !strings.Contains(section, p[1]+"/tcp") && !strings.Contains(section, "("+p[1]+")") {
			t.Errorf("port %s isn't in networking.md's Ports section", p[1])
		}
	}
	docs, err := knowledge.Load()
	if err != nil {
		t.Fatal(err)
	}
	url := regexp.MustCompile(`https://\S+#ports`).FindString(line)
	if !docs.HasURL(url) {
		t.Errorf("%q isn't a section of the index", url)
	}
}
