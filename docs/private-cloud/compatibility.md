# Compatibility

What an integration can count on from one Janus release to the next - an
orchestrator of your own, Terraform, scripts around `janusctl` or the
Controller's API, dashboards and alerts - and how a change that breaks
one of them is announced before it's made.

> [!NOTE]
> This promise starts with the beta: the first release whose API is
> `janus.v1beta1`. The alpha's releases made none - their API,
> `janus.v1alpha1`, stays served by nodes throughout the beta (below).

## The rule

- **Additions come at any release**: a new call, field, enum value,
  route, JSON field, `user-data` key, metric, label or event type. An
  integration must take them in its stride: ignore a field or key it
  doesn't know, treat an enum value it doesn't know as "other".
- **A change that breaks something** - removing or renaming any of what
  the table below promises, or changing what it means - is announced as
  deprecated in the release notes' "⚠️ Deprecated" section, and made
  **two stable releases later at the earliest**. Pre-releases don't count.
- **Except for security**: a fix may tighten at once - a role a call
  needs, a value a check refuses, a default - and the release notes' 🔒
  section says so.

## What's promised

| Surface | Promised | Not promised |
|---|---|---|
| The node's gRPC API, `janus.v1beta1` (`api/proto/janus/v1beta1`) | every call and message; a field's number, name, type and meaning (a removed field's number is `reserved`, never reused); the refusal codes the [API reference](api-reference.md) documents; the role and the domain each call needs | the text of error messages; the order of a stream's messages where its comment doesn't give one |
| `janus.v1alpha1` | nodes answer every call under this name too, for the whole beta - the alpha's `.proto` files, frozen (below) | calls added after the first beta: only under `v1beta1` |
| The Controller's REST API | its [public routes](controller-api.md): their paths, methods, JSON fields and status codes - what the Terraform provider and the documented automation use | every other route: the Controller's own pages call them |
| NoCloud `user-data` ([first boot](first-boot.md)) | every key and what it means; a top-level key a release doesn't know is ignored, a field inside `network` it doesn't know is refused - a network configuration is never half applied | - |
| The release bundle | the asset names (`rootfs.squashfs`, `rootfs.squashfs.sha256`, `rootfs.verity`, `uki-a.efi`, `uki-b.efi`), their signature, `image.json` inside the image | - |
| First contact | the console line `pki: this node's CA: SHA-256 <hex>`, the registration protocol, the pairing window ([first contact](first-contact.md)) | - |
| Certificates ([the profile](orchestrator-certificates.md)) | roles in the subject's Organization, a cluster member's SAN URI, the scoped extension | the scoped extension's OID: `2.999.1.1` is provisional and will move to Janus's own arc - nodes will accept both, announced like any change |
| STATE, a node's persistent partition | a release reads the STATE any older release of the beta left and carries it forward ([which releases update directly](../guide/updates.md#which-releases-update-directly)); the release before it still starts on it (a rollback: both slots share STATE) | how its files are laid out |
| [Metrics](../metrics.md#metrics) | the `janus_*` names and their labels | values' precision |
| Logs and events | the fields [sent to a log target](../guide/log-forwarding.md#whats-sent) (ECS for Elasticsearch, syslog's), the events' types and their payload's fields | the text of a log line |
| `janusctl` | its commands and flags, and what they do; what a command prints as data (a file, a configuration, a capture) | the text it prints for people, colours, the TUI |
| The Controller's data directory | the Controller migrates it itself when it updates | how its files are laid out |

## The API's two names

The beta's API is the alpha's under a new package name: the same
messages, the same field numbers - the same bytes on the wire. Only a
call's path changes, `/janus.v1beta1.SystemService/Version` instead of
`/janus.v1alpha1.SystemService/Version`.

- **A node answers both.** Every service is served under each name with
  the same code and the same roles, so a client built before the beta -
  an older `janusctl`, an older Controller, stubs your orchestrator
  generated from the alpha's `.proto` files - keeps working against a
  beta node. The alpha's files stay in the repository, frozen: nothing
  is ever added to them.
- **Janus's own clients speak `v1beta1`** and fall back to `v1alpha1` on
  a node from before the beta: a node that answers "unknown service" to
  the new name gets the call again under the old one. `janusctl`, the
  Controller and nodes between themselves (a cluster's members) all do.
  A service added since the beta has no `v1alpha1` name at all: it is
  served and called under `v1beta1` alone, and a node that doesn't know
  it is simply a node released before it.
- **Your own clients**: generate your stubs from
  `api/proto/janus/v1beta1` at the release your nodes run, or any later
  one - a node answers stubs generated from an older release of the
  beta. Until your nodes all run the beta, either keep the alpha's
  stubs (beta nodes answer them) or fall back as Janus's clients do.
- `v1alpha1` goes away with v1 - announced, like any change, two stable
  releases before.

## How it's held

- `buf breaking` compares the `.proto` files of every pull request with
  the branch it targets and with the newest stable release: a change the
  rule doesn't allow fails CI before it ships.
- `internal/apicompat`'s tests keep the alpha's files byte for byte, keep
  every alpha call, message, field and value in `v1beta1` under the same
  name and number, call a beta node with the alpha's stubs and an alpha
  node with the beta's, and fail if any client dials a node or any
  service is served without the other name.
- [The Controller's public routes](controller-api.md) are a list in the
  code, checked against what the Terraform provider and `janusctl` call
  and what the documentation shows.
- The contracts of [your own orchestrator](own-orchestrator.md) - the
  console line, the registration protocol, the bundle, the certificate
  profile - are what `make qemu-orchestrator-test` and the nodes' own
  tests check; STATE carried from the previous release and from the
  oldest that updates directly is what
  `make qemu-lifecycle-upgrade-from-release-test` and
  `make qemu-lifecycle-upgrade-from-oldest-test` check - and
  `make controller-update-from-oldest-test` a Controller's data.

## Announcing a change

A deprecated call or field carries `[deprecated = true]` in its `.proto`
file and says what replaces it in its comment; the release that marks
it lists it under "⚠️ Deprecated" in its notes (CI refuses the notes
otherwise). The same section announces any other deprecated surface of
the table - a route, a `user-data` key, a metric. Two stable releases
later at the earliest, the change is made, and that release's notes say
so.
