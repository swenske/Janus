package janus

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The oldest release that updates directly to the tree is what the image
// builds test from (Makefile, OLDEST_UPDATABLE): the pages that promise it
// name the same one.
func TestOldestUpdatableIsDocumented(t *testing.T) {
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^OLDEST_UPDATABLE := (v\d{4}\.\d{2}\.\d{2}(?:-\d+)?)$`).FindSubmatch(makefile)
	if m == nil {
		t.Fatal("the Makefile has no OLDEST_UPDATABLE := vYYYY.MM.DD[-N]")
	}
	for page, heading := range map[string]string{
		"docs/guide/updates.md": "\n## Which releases update directly\n",
		"dashboard/README.md":   "\n### From an older release\n",
	} {
		data, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		_, section, found := strings.Cut(string(data), heading)
		if !found {
			t.Errorf("%s has no section %q", page, strings.TrimSpace(heading))
			continue
		}
		section, _, _ = strings.Cut(section, "\n## ")
		if !regexp.MustCompile(regexp.QuoteMeta(string(m[1])) + `\b[^-]`).MatchString(section) {
			t.Errorf("%s: the section %q doesn't name %s, the Makefile's OLDEST_UPDATABLE", page, strings.TrimSpace(heading), m[1])
		}
	}
}
