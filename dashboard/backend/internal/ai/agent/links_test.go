package agent

import (
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/conversations"
)

func TestUnlinkUnknown(t *testing.T) {
	conv := &conversations.Conversation{Entries: []conversations.Entry{
		{Kind: "tool", Sent: `[{"url":"https://github.com/swenske/Janus/releases/tag/v2026.12.15"}]`},
		{Kind: "user", Text: "see https://github.com/swenske/Janus/issues/900"},
	}}
	seen := knownLinks(conv)
	for in, want := range map[string]string{
		// From the index: a section, its page.
		"[timeouts](https://docs.haproxy.org/3.4/configuration.html#4.2-timeout%20client)": "[timeouts](https://docs.haproxy.org/3.4/configuration.html#4.2-timeout%20client)",
		"[manual](https://docs.haproxy.org/3.4/configuration.html)":                        "[manual](https://docs.haproxy.org/3.4/configuration.html)",
		// Given by a tool, by the user.
		"[notes](https://github.com/swenske/Janus/releases/tag/v2026.12.15).": "[notes](https://github.com/swenske/Janus/releases/tag/v2026.12.15).",
		"Voir https://github.com/swenske/Janus/issues/900.":                   "Voir https://github.com/swenske/Janus/issues/900.",
		// Made up.
		"[SSL](https://docs.haproxy.org/3.4/ssl.html#tls) dit":                 "SSL dit",
		"[#826](https://github.com/swenske/Janus/issues/826)":                  "#826",
		"see https://www.haproxy.org/download/3.4/doc/configuration.txt, then": "see `https://www.haproxy.org/download/3.4/doc/configuration.txt`, then",
		"```\ncurl https://example.com/x\n```":                                 "```\ncurl https://example.com/x\n```",
		"run `curl https://example.com/x` there":                               "run `curl https://example.com/x` there",
	} {
		if got := unlinkUnknown(in, docs, seen); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}
