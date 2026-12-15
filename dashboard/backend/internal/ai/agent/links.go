package agent

import (
	"regexp"
	"strings"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/conversations"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
)

// A small model writes links it never got - a manual's section that
// isn't one, an issue number, a page path made up from a title - and
// the panel shows them as links on the documentation's sites. An answer
// is shown with only the links it could know: a documentation section
// or page the index has, a URL a tool or the user wrote in this
// conversation; another link keeps its text, without the link.

var (
	mdLink  = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^)\s]+)\)`)
	bareURL = regexp.MustCompile("(^|[\\s(<])(https?://[^\\s)<>`*]+)")
)

// knownLinks are the URLs the conversation's tools and user gave.
func knownLinks(conv *conversations.Conversation) string {
	var b strings.Builder
	for _, e := range conv.Entries {
		switch e.Kind {
		case "tool":
			b.WriteString(e.Sent)
		case "user":
			b.WriteString(e.Text)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// unlinkUnknown is text with every link it could not know made plain:
// [text](url) is its text; a bare URL goes in backticks (shown, never a
// link).
func unlinkUnknown(text string, docs *knowledge.Index, seen string) string {
	known := func(u string) bool {
		u = strings.TrimRight(u, ".,;:!?")
		if docs != nil && docs.HasURL(u) {
			return true
		}
		return strings.Contains(seen, u) || strings.Contains(seen, strings.ReplaceAll(u, "&", `&`))
	}
	// Code blocks are left as they are: never links.
	parts := strings.Split(text, "```")
	for i := 0; i < len(parts); i += 2 {
		parts[i] = mdLink.ReplaceAllStringFunc(parts[i], func(m string) string {
			sm := mdLink.FindStringSubmatch(m)
			if known(sm[2]) {
				return m
			}
			return sm[1]
		})
		parts[i] = replaceBare(parts[i], known)
	}
	return strings.Join(parts, "```")
}

// replaceBare quotes the bare URLs not known - outside a Markdown link
// and outside inline code.
func replaceBare(s string, known func(string) bool) string {
	var out strings.Builder
	for i, seg := range strings.Split(s, "`") {
		if i > 0 {
			out.WriteByte('`')
		}
		if i%2 == 1 { // inline code
			out.WriteString(seg)
			continue
		}
		// The Markdown links' URLs aside.
		links := mdLink.FindAllStringIndex(seg, -1)
		last := 0
		for _, l := range links {
			out.WriteString(quoteBare(seg[last:l[0]], known))
			out.WriteString(seg[l[0]:l[1]])
			last = l[1]
		}
		out.WriteString(quoteBare(seg[last:], known))
	}
	return out.String()
}

func quoteBare(s string, known func(string) bool) string {
	return bareURL.ReplaceAllStringFunc(s, func(m string) string {
		sm := bareURL.FindStringSubmatch(m)
		u := strings.TrimRight(sm[2], ".,;:!?")
		if known(u) {
			return m
		}
		return sm[1] + "`" + u + "`" + sm[2][len(u):]
	})
}
