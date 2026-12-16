// Package prompt is the AI assistant's system prompt: system.md, then
// the Janus documentation's table of contents (left out by a compact
// connector - a small local model's context). A conversation keeps the
// prompt it started with, whole: a later release's doesn't change it.
package prompt

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"strings"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
)

//go:embed system.md
var base string

// Identity is the prompt's last section: the model the conversation
// asks and the connector it goes through. A model asked which it is
// answers from its training - gpt-oss-20b called itself ChatGPT, GPT-4
// -: the connector's name is the truth, and the Controller shows it at
// the top of the conversation too. "Say exactly that" had gpt-oss-20b
// and qwen3-30b answer the name alone, in no language. Not part of the
// version: the same prompt for every model.
func Identity(model, connector, kind, host string) string {
	via := kind
	if host != "" {
		via += ", " + host
	}
	return "\n# Who you are\n\nYou are the language model `" + model + "`, reached through the Controller's connector \"" + connector + "\" (" + via + "). " +
		"Asked which model you are, say so in the user's language, naming `" + model + "` as written here. Never give another model's or company's name for yourself - " +
		"what your training says of you may be wrong; this line is right.\n"
}

// System is the prompt and its version (a hash of it).
func System(docs *knowledge.Index, compact bool) (text, version string) {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(base))
	if !compact && docs != nil {
		b.WriteString("\n\n# The Janus documentation's pages\n\nSearch them with docs_search; read a section with docs_read.\n\n")
		for _, p := range docs.Contents() {
			b.WriteString("- " + p[0] + " - " + p[1] + "\n")
		}
		b.WriteString("\nThe HAProxy manuals (configuration and management) of the branches " + strings.Join(docs.Branches(), ", ") + " are searched the same way, or with haproxy_keyword for a keyword.\n")
	}
	text = strings.TrimSpace(b.String()) + "\n"
	h := sha256.Sum256([]byte(text))
	return text, hex.EncodeToString(h[:6])
}
