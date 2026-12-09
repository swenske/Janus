// Package knowledge is the documentation the AI assistant reads on
// demand - the published Janus docs and HAProxy's configuration and
// management manuals for each branch Janus builds - cut into sections,
// searched with BM25. Too big for a prompt (Janus's pages alone are
// ~300k tokens, a configuration.txt as much again), small enough to
// embed: the model asks for what it needs and cites the section's link.
//
// The Janus pages are cut when first searched, from the Markdown the
// repository root embeds (janus.Docs): always this tree's. HAProxy's
// manuals are generated from the pinned tarballs (make ai-knowledge) and
// committed under data/ as gzip; TestHAProxyDataMatchesPins fails when
// versions.mk moved without them.
package knowledge

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// Chunk is one section of a document.
type Chunk struct {
	ID      string `json:"id"`
	Source  string `json:"source"` // "janus" or "haproxy"
	Branch  string `json:"branch,omitempty"`
	Doc     string `json:"doc"`               // a page's title, or "configuration" / "management"
	Section string `json:"section,omitempty"` // the heading, or "4.2. Alphabetically sorted keywords reference"
	Keyword string `json:"keyword,omitempty"` // a HAProxy keyword or command
	URL     string `json:"url"`
	Text    string `json:"text"`
}

// Corpus is one source's chunks.
type Corpus struct {
	Source        string  `json:"source"`
	Branch        string  `json:"branch,omitempty"`
	Version       string  `json:"version,omitempty"`
	TarballSHA256 string  `json:"tarball_sha256,omitempty"`
	Chunks        []Chunk `json:"-"`
}

// maxChunk: a longer section is cut at paragraphs.
const maxChunk = 6000

// SiteBase is where the Janus docs are published: a file's permalink is
// SiteBase + its path under docs/ (hack/docscheck checks them).
const SiteBase = "https://janus.sw-servers.net/docs/"

var structureEntry = regexp.MustCompile(`(?:^|[{\s,])(?:file|index):\s*([^\s,}]+)`)

// JanusDocs cuts the pages site/docs/structure.yaml publishes, read
// from fsys (the repository's root), at their ##-#### headings.
func JanusDocs(fsys fs.FS) (*Corpus, error) {
	f, err := fsys.Open("site/docs/structure.yaml")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var files []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		if m := structureEntry.FindStringSubmatch(line); m != nil && !seen[m[1]] {
			seen[m[1]] = true
			files = append(files, m[1])
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	c := &Corpus{Source: "janus"}
	for _, file := range files {
		b, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, fmt.Errorf("%w (a page published from outside docs/ goes on janus.Docs's go:embed line)", err)
		}
		c.Chunks = append(c.Chunks, pageChunks(file, string(b))...)
	}
	return c, nil
}

func pageChunks(file, text string) []Chunk {
	page := SiteBase + strings.TrimPrefix(file, "docs/")
	var (
		out     []Chunk
		title   string
		section string
		anchor  string
		body    []string
		fence   string
		slugs   = map[string]int{}
	)
	emit := func() {
		t := strings.TrimSpace(strings.Join(body, "\n"))
		if t == "" {
			return
		}
		u, id := page, file
		if anchor != "" {
			u += "#" + anchor
			id += "#" + anchor
		}
		for i, part := range split(t, maxChunk) {
			cid := id
			if i > 0 {
				cid = fmt.Sprintf("%s~%d", id, i+1)
			}
			out = append(out, Chunk{ID: cid, Source: "janus", Doc: title, Section: section, URL: u, Text: part})
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if f := fenceOf(line); f != "" {
			if fence == "" {
				fence = f
			} else if f == fence {
				fence = ""
			}
		}
		level := 0
		if fence == "" {
			level = len(line) - len(strings.TrimLeft(line, "#"))
			if level > 6 || level > 0 && !strings.HasPrefix(line[level:], " ") {
				level = 0
			}
		}
		if level == 0 {
			body = append(body, line)
			continue
		}
		heading := headingText(strings.TrimSpace(line[level:]))
		slug := githubSlug(heading)
		if n := slugs[slug]; n > 0 {
			slug = fmt.Sprintf("%s-%d", slug, n)
		}
		slugs[githubSlug(heading)]++
		if level == 1 && title == "" {
			title = heading
			body = append(body, line)
			continue
		}
		if level > 4 {
			body = append(body, line)
			continue
		}
		emit()
		section, anchor, body = heading, slug, []string{line}
	}
	emit()
	return out
}

func fenceOf(line string) string {
	t := strings.TrimLeft(line, " ")
	for _, f := range []string{"```", "~~~"} {
		if strings.HasPrefix(t, f) {
			return f
		}
	}
	return ""
}

var (
	mdLink   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	mdMarks  = regexp.MustCompile("[`*]")
	htmlTags = regexp.MustCompile(`<[^>]+>`)
)

// headingText and githubSlug are hack/docscheck's: a heading's text as
// GitHub renders it, and GitHub's anchor for it.
func headingText(s string) string {
	s = strings.TrimRight(s, " #")
	s = mdLink.ReplaceAllString(s, "$1")
	s = htmlTags.ReplaceAllString(s, "")
	return mdMarks.ReplaceAllString(s, "")
}

func githubSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.M, r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// split cuts t at blank lines into parts of at most n bytes; a longer
// paragraph is cut at line ends (a line longer than n stays whole).
func split(t string, n int) []string {
	if len(t) <= n {
		return []string{t}
	}
	var out []string
	var cur strings.Builder
	add := func(p, sep string) {
		if cur.Len() > 0 && cur.Len()+len(p)+len(sep) > n {
			out = append(out, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteString(sep)
		}
		cur.WriteString(p)
	}
	for _, p := range strings.Split(t, "\n\n") {
		if len(p) <= n {
			add(p, "\n\n")
			continue
		}
		for i, l := range strings.Split(p, "\n") {
			sep := "\n"
			if i == 0 {
				sep = "\n\n"
			}
			add(l, sep)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

var (
	sectionLine = regexp.MustCompile(`^(\d+(?:\.\d+)*)\.\s+(\S.*)$`)
	keywordLine = regexp.MustCompile(`^([a-z0-9][a-z0-9._-]*(?: [a-z][a-z0-9._-]*)*)(?:[ (].*)?$`)
)

// HAProxyDocs cuts a branch's configuration.txt and management.txt into
// their numbered sections and, inside them, keyword entries: a keyword
// line (or several, the variants) at column 0 followed by indented text.
// URLs are docs.haproxy.org's anchors: #<section>-<keyword>.
func HAProxyDocs(branch, version, sha string, docs map[string][]byte) *Corpus {
	c := &Corpus{Source: "haproxy", Branch: branch, Version: version, TarballSHA256: sha}
	for _, doc := range []string{"configuration", "management"} {
		c.Chunks = append(c.Chunks, manualChunks(branch, doc, string(docs[doc]))...)
	}
	return c
}

func manualChunks(branch, doc, text string) []Chunk {
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	page := fmt.Sprintf("https://docs.haproxy.org/%s/%s.html", branch, doc)
	var (
		out      []Chunk
		sec      string // "4.2"
		secTitle string
		keyword  string
		start    = -1
	)
	emit := func(end int) {
		if start < 0 || sec == "" {
			return
		}
		t := strings.TrimRight(strings.Join(lines[start:end], "\n"), "\n ")
		t = strings.Trim(t, "\n")
		if strings.TrimSpace(t) == "" {
			return
		}
		u, id := page+"#"+sec, fmt.Sprintf("haproxy-%s:%s:%s", branch, doc, sec)
		if keyword != "" {
			u = page + "#" + sec + "-" + url.PathEscape(keyword)
			id += ":" + keyword
		}
		for i, part := range split(t, maxChunk) {
			cid := id
			if i > 0 {
				cid = fmt.Sprintf("%s~%d", id, i+1)
			}
			out = append(out, Chunk{ID: cid, Source: "haproxy", Branch: branch, Doc: doc, Section: sec + ". " + secTitle, Keyword: keyword, URL: u, Text: part})
		}
	}
	indented := func(i int) bool {
		return i < len(lines) && strings.HasPrefix(lines[i], "  ") && strings.TrimSpace(lines[i]) != ""
	}
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if m := sectionLine.FindStringSubmatch(l); m != nil && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "---") {
			emit(i)
			sec, secTitle, keyword, start = m[1], strings.TrimSpace(m[2]), "", i
			i++
			continue
		}
		if sec == "" || l == "" || l[0] == ' ' {
			continue
		}
		// a run of column-0 lines followed by an indented one: a keyword
		// entry, named by the run's first line
		j := i
		for j < len(lines) && lines[j] != "" && lines[j][0] != ' ' && keywordLine.MatchString(lines[j]) {
			j++
		}
		if j == i || !indented(j) || prose[strings.SplitN(l, " ", 2)[0]] || len(strings.Fields(keywordName(l))) > 4 {
			continue
		}
		emit(i)
		keyword, start = keywordName(l), i
		i = j
	}
	emit(len(lines))
	return out
}

// prose: first words of a sentence that the keyword rule would take for
// a keyword - no HAProxy keyword starts with them.
var prose = map[string]bool{"a": true, "all": true, "an": true, "and": true, "any": true, "as": true, "but": true, "each": true, "example": true, "examples": true, "for": true, "if": true, "in": true, "it": true, "note": true, "only": true, "see": true, "so": true, "some": true, "that": true, "the": true, "then": true, "there": true, "these": true, "this": true, "those": true, "to": true, "when": true, "with": true}

// keywordName is a keyword line's name: its leading words, up to the
// first argument ("<x>", "[x]", "{", "(").
func keywordName(l string) string {
	m := keywordLine.FindStringSubmatch(l)
	return m[1]
}

// Encode writes a corpus: its header line, then one chunk per line.
func Encode(w io.Writer, c *Corpus) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(c); err != nil {
		return err
	}
	for i := range c.Chunks {
		if err := enc.Encode(&c.Chunks[i]); err != nil {
			return err
		}
	}
	return nil
}

// EncodeGzip is Encode, gzip-compressed with a fixed header (no name, no
// time) so the same corpus gives the same bytes.
func EncodeGzip(w io.Writer, c *Corpus) error {
	zw, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	if err := Encode(zw, c); err != nil {
		return err
	}
	return zw.Close()
}

// Decode reads what Encode wrote.
func Decode(b []byte) (*Corpus, error) {
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		if b, err = io.ReadAll(zr); err != nil {
			return nil, err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	c := &Corpus{}
	if err := dec.Decode(c); err != nil {
		return nil, err
	}
	for dec.More() {
		var ch Chunk
		if err := dec.Decode(&ch); err != nil {
			return nil, err
		}
		c.Chunks = append(c.Chunks, ch)
	}
	return c, nil
}

// Pin is a HAProxy branch's pinned release (variants.mk, versions.mk).
type Pin struct{ Branch, Version, SHA256 string }

var mkVar = regexp.MustCompile(`(?m)^([A-Z0-9_]+)\s*:=\s*(.*?)\s*$`)

// HAProxyPins reads the branches Janus builds and their pins.
func HAProxyPins(root string) ([]Pin, error) {
	vars := map[string]string{}
	for _, f := range []string{"variants.mk", "versions.mk"} {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			return nil, err
		}
		for _, m := range mkVar.FindAllStringSubmatch(string(b), -1) {
			vars[m[1]] = m[2]
		}
	}
	var out []Pin
	for _, br := range strings.Fields(vars["HAPROXY_BRANCHES"]) {
		k := "HAPROXY_" + strings.ReplaceAll(br, ".", "_")
		p := Pin{Branch: br, Version: vars[k+"_VERSION"], SHA256: vars[k+"_SHA256"]}
		if p.Version == "" || p.SHA256 == "" {
			return nil, fmt.Errorf("versions.mk: no %s_VERSION/_SHA256", k)
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("variants.mk: no HAPROXY_BRANCHES")
	}
	return out, nil
}
