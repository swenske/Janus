# Release notes

Each release has hand-written notes here, named after its version
(`v2026.09.30-3.md`), committed before the release is cut:
`image-build.yml` refuses to start a release without them. The
published body is an alpha warning, then this file, then GitHub's list
of changes since the newest release (`hack/release-body.sh`).

A [pre-release](../../docs/contributing/releasing.md#pre-releases) has
its notes too, written as for the release it may become: they can
still be completed on `main` while it's tested - `release-promote.yml`
re-reads them, checks them again and publishes them - and are frozen
once it is promoted.

A [maintenance release](../../docs/contributing/releasing.md#maintenance-releases)
has its notes on its branch - its 🔒 section, what the nodes on the
release it fixes should do - copied here on `main` afterwards, for the
record.

Structure: a short **Highlights** section first, then one section per
theme (🌐 network, 🖥️ Controller, 🔒 security, 🐛 fixes, ⚠️ upgrade
notes...), each with an emoji. Write for an operator: what changed for
them and what they have to do, not how it was built. Build them from
`git log <previous tag>..HEAD`, whose `<theme>: message` subjects give
the grouping.

Link the docs on the docs site, by a file's permalink - the file's path
under `docs/` (or in the repository, for a page outside it), an anchor
if it helps: `https://janus.sw-servers.net/docs/vrrp.md#applying`. The
site sends it to the page wherever it lives, in the docs of the newest
release - the one the notes announce once it's out - and
`hack/docscheck` keeps the file and the heading there.

## 🔌 The node API

A change to `api/proto` - a call or a field added, changed, removed, a
call's role - gets a line in the notes: orchestrators that drive nodes
themselves generate their code from each release's `.proto` files
([stability](../../docs/private-cloud/own-orchestrator.md#stability)).

## ⚠️ Deprecated

A release that marks part of the node API deprecated - `[deprecated =
true]` on a field or a value, `option deprecated = true;` on a call or a
message - says so in a `## ⚠️ Deprecated` section: what, what replaces
it, and the earliest release that may remove it (two stable releases
later). `image-build.yml` and `release-promote.yml` refuse notes without
it (`hack/release-notes-check.sh`). The same section announces any other
promised surface going away - a route of the Controller's public API, a
`user-data` key, a metric. CI's `buf breaking` refuses the removal itself
until buf.yaml lets it through.

## 🔒 Security

When the release fixes vulnerabilities - an upstream component, a Go
module, the Go toolchain, an npm package - its notes must have a
`## 🔒 Security` section: `image-build.yml` refuses to publish without
one. Draft it with

```sh
make extensions-amd64   # for the rebuilt Go binaries they carry
make upstream-security-notes FROM=<previous tag> RELEASE=<this version> EXTENSIONS=build/extensions
```

and edit it into the notes: say what it means for an operator (which
nodes, what to update), not just the IDs. A fix to a HAProxy branch or
kernel track concerns only the nodes on it - the draft says which (the
nodes on the default branch or track, the nodes pinned to one) - so the
section says it too, naming each fixed variant's new version ("HAProxy
3.2.26", "Linux 7.2.10"): the workflow refuses to publish notes that
don't. At publish time, the workflow
attaches the same list as `security.json` (read by the Controller) with
an SBOM, adds "🔒 security update" to the release's name, and publishes a
GitHub security advisory when a fix is rated high or worse
([docs/upstreams.md](../../docs/upstreams.md)).
