package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"google.golang.org/grpc"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
	pb "github.com/swenske/Janus/gen/janus/v1beta1"
)

// DocResult is a documentation section a doc tool returns: what a
// provider's citations point at (Anthropic's search_result blocks).
type DocResult struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Section string `json:"section,omitempty"`
	URL     string `json:"url"`
	Text    string `json:"text"`
}

func result(c *knowledge.Chunk, text string) DocResult {
	title := c.Doc
	if c.Source == "haproxy" {
		title = "HAProxy " + c.Branch + " " + c.Doc + " manual"
		if c.Keyword != "" {
			title += ": " + c.Keyword
		}
		text = notBuilt(c.Keyword+"\n"+c.Section+"\n"+text) + text
	}
	return DocResult{ID: c.ID, Title: title, Section: c.Section, URL: c.URL, Text: text}
}

// builtWithout are what HAProxy's manuals describe that a Janus node's
// HAProxy is built without (docs/haproxy-config.md): a section about
// one says so first. gpt-oss-20b read the manual's Lua sections and
// told the user Lua works on a node, the prompt's "no Lua" aside.
var builtWithout = []struct {
	re   *regexp.Regexp
	note string
}{
	{regexp.MustCompile(`(?i)\blua\b|\blua-|\blua\.`), "Lua (lua-load, lua.<name> actions and fetches, core.*): a node refuses a configuration that uses it"},
	{regexp.MustCompile(`(?i)\bquic\b|\bquic[-+4-6]|\bhttp/3\b|\bh3\b`), "QUIC and HTTP/3 (quic4@/quic6@ binds, quic-* settings): a node refuses them"},
}

// notBuilt is the note a section gets for what it mentions that Janus's
// HAProxy doesn't have, "" if none.
func notBuilt(s string) string {
	var notes []string
	for _, b := range builtWithout {
		if b.re.MatchString(s) {
			notes = append(notes, b.note)
		}
	}
	if len(notes) == 0 {
		return ""
	}
	return "[Janus builds HAProxy without " + strings.Join(notes, "; and without ") + ". What this section says of it doesn't apply on a Janus node.]\n"
}

func docsJSON(rs []DocResult) (string, error) {
	b, err := json.Marshal(rs)
	return string(b), err
}

func init() {
	register(&Tool{
		Name: "docs_search",
		Description: "Search the Janus documentation and HAProxy's configuration and management manuals. Returns the best sections " +
			"(id, title, link, the passage that matches best); read a whole one with docs_read when the passage doesn't settle it. Cite the link of what you use.",
		Effect: Read,
		Schema: schema(`"query":{"type":"string","description":"Words to look for, in English - the documentation's language: a keyword (timeout http-keep-alive), a feature (update a node), an error message."},`+
			`"source":{"type":"string","enum":["janus","haproxy"],"description":"Only this documentation; both when empty."},`+
			`"haproxy_branch":{"type":"string","description":"Only this HAProxy branch's manual (3.4, 3.2, 3.0) - the node's (node_version)."},`+
			`"limit":{"type":"integer","minimum":1,"maximum":10}`, "query"),
		run: func(_ context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Query, Source string
				Branch        string `json:"haproxy_branch"`
				Limit         int
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			if a.Limit <= 0 || a.Limit > 10 {
				a.Limit = 5
			}
			var rs []DocResult
			for _, h := range env.Docs().Search(a.Query, knowledge.Filter{Source: a.Source, Branch: a.Branch}, a.Limit) {
				rs = append(rs, result(h.Chunk, knowledge.Passage(h.Chunk.Text, a.Query, 700)))
			}
			if len(rs) == 0 {
				return "nothing found - try other words, or the other source", nil
			}
			return docsJSON(rs)
		},
	})

	register(&Tool{
		Name:        "docs_read",
		Description: "Read a documentation section whole, by the id docs_search or haproxy_keyword gave.",
		Effect:      Read,
		Schema:      schema(`"id":{"type":"string"}`, "id"),
		run: func(_ context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct{ ID string }
			if err := decode(in, &a); err != nil {
				return "", err
			}
			c := env.Docs().Chunk(a.ID)
			if c == nil {
				return "", fmt.Errorf("%w: no section %q - take an id from docs_search", ErrInput, a.ID)
			}
			return docsJSON([]DocResult{result(c, c.Text)})
		},
	})

	register(&Tool{
		Name: "haproxy_keyword",
		Description: "A HAProxy keyword's or runtime command's entry in the manual (`timeout http-keep-alive`, `balance`, `show info`), " +
			"for the branch a node runs when node is given, else the branch named, else the newest.",
		Effect: Read, RPCs: []string{pb.SystemService_Version_FullMethodName},
		Schema: schema(`"name":{"type":"string"},"branch":{"type":"string"},`+nodeProp, "name"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct{ Name, Branch, Node string }
			if err := decode(in, &a); err != nil {
				return "", err
			}
			x := env.Docs()
			if a.Branch == "" && a.Node != "" {
				n, u, err := env.Node(a.Node)
				if err != nil {
					return "", err
				}
				err = doNode(ctx, n, u, pb.SystemService_Version_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
					v, err := sys(cc).Version(ctx, empty)
					a.Branch = v.GetHaproxy().GetVariant()
					return err
				})
				if err != nil {
					return "", err
				}
			}
			if a.Branch == "" {
				if bs := x.Branches(); len(bs) > 0 {
					a.Branch = bs[0]
				}
			}
			var rs []DocResult
			for _, c := range x.Keyword(a.Name, a.Branch) {
				rs = append(rs, result(c, c.Text))
			}
			if len(rs) == 0 {
				var near []string
				for _, h := range x.Search(a.Name, knowledge.Filter{Source: "haproxy", Branch: a.Branch}, 5) {
					if h.Chunk.Keyword != "" {
						near = append(near, h.Chunk.Keyword)
					}
				}
				return fmt.Sprintf("no keyword %q in HAProxy %s's manuals; near: %s", a.Name, a.Branch, strings.Join(near, ", ")), nil
			}
			return docsJSON(rs)
		},
	})
}
