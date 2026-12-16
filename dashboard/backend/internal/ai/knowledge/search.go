package knowledge

import (
	"embed"
	"math"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"

	janus "github.com/swenske/Janus"
)

//go:embed data/*.json.gz
var data embed.FS

// Index is the corpora loaded and indexed.
type Index struct {
	Corpora []*Corpus
	chunks  []*Chunk
	byID    map[string]*Chunk
	urls    map[string]bool      // every section's link, and its page's
	post    map[string][]posting // term -> chunks holding it
	length  []float64            // each chunk's weighted length
	avg     float64
}

type posting struct {
	chunk int
	tf    float64
}

var (
	loadOnce sync.Once
	loaded   *Index
	loadErr  error
)

// Load is the corpora's index, built once on first use (~0.1 s).
func Load() (*Index, error) {
	loadOnce.Do(func() {
		jc, err := JanusDocs(janus.Docs)
		if err != nil {
			loadErr = err
			return
		}
		cs := []*Corpus{jc}
		entries, err := data.ReadDir("data")
		if err != nil {
			loadErr = err
			return
		}
		for _, e := range entries {
			if path.Ext(e.Name()) != ".gz" {
				continue
			}
			b, err := data.ReadFile(path.Join("data", e.Name()))
			if err != nil {
				loadErr = err
				return
			}
			c, err := Decode(b)
			if err != nil {
				loadErr = err
				return
			}
			cs = append(cs, c)
		}
		loaded = NewIndex(cs...)
	})
	return loaded, loadErr
}

// NewIndex indexes corpora.
func NewIndex(cs ...*Corpus) *Index {
	x := &Index{Corpora: cs, byID: map[string]*Chunk{}, urls: map[string]bool{}, post: map[string][]posting{}}
	for _, c := range cs {
		for i := range c.Chunks {
			ch := &c.Chunks[i]
			n := len(x.chunks)
			x.chunks = append(x.chunks, ch)
			x.byID[ch.ID] = ch
			x.urls[normURL(ch.URL)] = true
			page, _, _ := strings.Cut(ch.URL, "#")
			x.urls[normURL(page)] = true
			tf := map[string]float64{}
			// the keyword and headings count three times the body
			for _, t := range Terms(ch.Keyword + " " + ch.Section + " " + ch.Doc) {
				tf[t] += 3
			}
			for _, t := range Terms(ch.Text) {
				tf[t]++
			}
			l := 0.0
			for t, f := range tf {
				x.post[t] = append(x.post[t], posting{n, f})
				l += f
			}
			x.length = append(x.length, l)
			x.avg += l
		}
	}
	if len(x.chunks) > 0 {
		x.avg /= float64(len(x.chunks))
	}
	return x
}

var stop = map[string]bool{"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true, "by": true, "for": true, "from": true, "how": true, "if": true, "in": true, "is": true, "it": true, "of": true, "on": true, "or": true, "that": true, "the": true, "this": true, "to": true, "what": true, "when": true, "which": true, "with": true}

// Terms are a text's search terms: lower-case words of letters, digits,
// '.', '_' and '-' kept whole ("tune.bufsize", "http-request") and also
// cut at those marks ("http", "request").
func Terms(s string) []string {
	var out []string
	add := func(w string) {
		w = strings.Trim(w, "._-")
		if len(w) > 1 && !stop[w] {
			out = append(out, w)
		}
	}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '_' && r != '-' && r <= 0x7f
	}) {
		add(w)
		if strings.ContainsAny(w, "._-") {
			for _, p := range strings.FieldsFunc(w, func(r rune) bool { return r == '.' || r == '_' || r == '-' }) {
				add(p)
			}
		}
	}
	return out
}

// Filter narrows a search: Source "janus" or "haproxy", Branch a HAProxy
// branch ("3.4"); empty means any.
type Filter struct {
	Source string
	Branch string
}

func (f Filter) match(c *Chunk) bool {
	return (f.Source == "" || f.Source == c.Source) && (f.Branch == "" || c.Source != "haproxy" || f.Branch == c.Branch)
}

// Hit is a search result.
type Hit struct {
	Chunk *Chunk
	Score float64
}

// Search returns the n chunks that best match query (BM25), a chunk
// whose keyword is the whole query first.
func (x *Index) Search(query string, f Filter, n int) []Hit {
	const k1, b = 1.2, 0.75
	score := map[int]float64{}
	N := float64(len(x.chunks))
	seen := map[string]bool{}
	for _, t := range Terms(english(query)) {
		if seen[t] {
			continue
		}
		seen[t] = true
		ps := x.post[t]
		idf := math.Log(1 + (N-float64(len(ps))+0.5)/(float64(len(ps))+0.5))
		for _, p := range ps {
			if !f.match(x.chunks[p.chunk]) {
				continue
			}
			norm := p.tf * (k1 + 1) / (p.tf + k1*(1-b+b*x.length[p.chunk]/x.avg))
			score[p.chunk] += idf * norm
		}
	}
	q := strings.ToLower(strings.TrimSpace(query))
	for i, c := range x.chunks {
		if c.Keyword != "" && strings.ToLower(c.Keyword) == q && f.match(c) {
			score[i] += 1000
		}
	}
	hits := make([]Hit, 0, len(score))
	for i, s := range score {
		hits = append(hits, Hit{x.chunks[i], s})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Chunk.ID < hits[j].Chunk.ID
	})
	if len(hits) > n {
		hits = hits[:n]
	}
	return hits
}

// Keyword returns a HAProxy keyword's entries in a branch, in the
// manuals' order.
func (x *Index) Keyword(name, branch string) []*Chunk {
	var out []*Chunk
	name = strings.ToLower(strings.TrimSpace(name))
	for _, c := range x.chunks {
		if c.Source == "haproxy" && c.Branch == branch && strings.ToLower(c.Keyword) == name {
			out = append(out, c)
		}
	}
	return out
}

// Chunk returns a chunk by ID, nil if there is none.
func (x *Index) Chunk(id string) *Chunk { return x.byID[id] }

// HasURL: u is a section's link or its page's, as the index gives
// them (escaped or not).
func (x *Index) HasURL(u string) bool { return x.urls[normURL(u)] }

func normURL(u string) string {
	if v, err := url.PathUnescape(u); err == nil {
		u = v
	}
	return strings.TrimSuffix(u, "#")
}

// Branches lists the HAProxy branches indexed.
func (x *Index) Branches() []string {
	var out []string
	for _, c := range x.Corpora {
		if c.Source == "haproxy" {
			out = append(out, c.Branch)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

// Contents lists the Janus pages: each title and its permalink, for the
// system prompt's table of contents.
func (x *Index) Contents() [][2]string {
	var out [][2]string
	seen := map[string]bool{}
	for _, c := range x.chunks {
		if c.Source != "janus" {
			continue
		}
		page, _, _ := strings.Cut(c.URL, "#")
		if !seen[page] {
			seen[page] = true
			out = append(out, [2]string{c.Doc, page})
		}
	}
	return out
}
