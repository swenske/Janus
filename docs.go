package janus

import "embed"

// Docs is the documentation the docs site publishes, as Markdown, with
// the site's structure (site/docs/structure.yaml): the Controller's AI
// assistant searches it (dashboard/backend/internal/ai/knowledge), so a
// Controller reads the docs of its own source tree. A page published
// from outside docs/ needs its file on this line too
// (knowledge.TestEveryPublishedPageIndexed fails otherwise).
//
//go:embed site/docs/structure.yaml docs/*.md docs/guide docs/internals docs/contributing docs/private-cloud
//go:embed dashboard/README.md SECURITY.md local-dev/README.md image/disk/README.md image/iso/README.md image/pxe/README.md
var Docs embed.FS
