# Janus Controller UI - design notes

How the Controller's web UI is built and the principles to keep when
changing it. Usage is in [`dashboard/README.md`](../dashboard/README.md);
the API it drives is in [`api-routes.md`](api-routes.md).

## Two pages, one design system

| Page | Served on | Source | Built into |
|---|---|---|---|
| Node list (login, approvals, node cards, provisioning) | the main port | `dashboard/frontend/index.html`, `src/App.jsx` | `dashboard/backend/static` |
| One node's page | the main port, under `/nodes/<id>/` (`node_pages.go`) | `dashboard/frontend/node/index.html`, `src/node/` | `dashboard/backend/internal/nodeproxy/static` |

The node page is a second app on the same origin, opened in its own tab
(`openNode`): its page at `/nodes/<id>/`, its hashed assets at
`/node-app/` (`vite.node.config.js`'s `base: '/node-app/'`,
`nodeproxy.Static`) - the same files for every node, so a browser caches
them once, immutable, rather than once per node -, its API calls go
through `apiURL` (`src/shared/base.js`: `/api/...` under `/nodes/<id>`,
from the page's own location), with the session cookie. Its static
files are public like the main page's; its API needs a reader for a
read and an operator for a change, and the Controller relays it for the
account (`nodeproxy.WithUser`, `os:<role>`) - the node checks that role
itself, and refuses what the role doesn't allow (403 with the node's
message). A node that doesn't trust the fleet yet is reached with its
service credential: only an admin uses its page. The page shows the
account in the sidebar (`/api/me`), a banner for a reader, and a banner
when the session ended (`SIGNED_OUT` from `api.js`). Its reads are
background requests unless the user touched the page in the last
minute (`src/shared/activity.js`). They share everything
else from `src/shared/`:

- `theme.css` - design tokens (`--bg`, `--surface`, `--text`, `--muted`,
  `--accent`, `--ok`/`--warn`/`--danger`/`--info` and their `-soft`
  backgrounds, `--chart-1..5`) and the base components (cards, buttons,
  inputs, badges, tables, notices, meters). Colors come from the logo:
  warm off-white and near-black, and the brand orange (`#C2502A`).
  **The site imports it too** (`site/`): its colours are the Janus
  palette's, and a change to it, `theme.jsx` or `ui.jsx` changes the
  site's build.
- `theme.jsx` - `ThemeToggle` (system → light → dark, remembered per
  browser) and `Logo`: the site's; the Controller has its own (below).
- The Controller's own, imported by both of its pages after
  `theme.css` (never by the site): see [Appearance](#appearance) -
  `palettes.css`, `appearance.js`, `ThemePicker.jsx`, `BrandMark.jsx`,
  `controller.css` (its look over theme.css: cards, pills, figures,
  the page's glows, gauges), `Gauge.jsx`, and `chart/` - the charts
  ([Charts](#charts)).
- `ui.jsx` - `Card`, `Stat`, `Badge` (+ `stateTone`), `Tabs`,
  `PageHeader`, `Meter`, `Loading`/`ErrorBox`/`Empty`, toasts
  (`useToast`), the confirmation dialog (`useConfirm`) and `useAction`
  (busy state + success/error toast around an async call).
- `Editor.jsx` - `Editor` (a text editor with line numbers) and
  `DiffView`, over `diff.js`'s line diff (`lineDiff`, `hunks`): the
  node page's configurations and the Controller's clusters.
- `route.js` - hash routing (`useHashRoute`, `navigate`); `sse.js` -
  `useSSE`. Both pages use them (the node page re-exports them from
  `src/node/hooks.jsx`).
- `Splash.jsx` - the splash a page shows while it first loads
  (`SplashProvider`, `useSplashStep`, `useSplash`): see
  [The splash](#the-splash).

Rules:

- **Use the tokens, never raw colors.** Every color must work in every
  palette, light and dark; dark mode is not an afterthought. Check new
  screens in several (`hack/ui-preview.sh check` walks them all). A new
  token goes in every block of `palettes.css` - `npm test` holds each
  one to the same tokens and to WCAG AA. A tint (`--ok-soft`...) is
  translucent, and the test holds it over `--surface` and `--bg`: a
  status pill lays its tint over `--surface` itself (`controller.css`),
  so a strip in `--surface-2` under it changes nothing - something new
  that puts a tint on another surface does the same.
- **Reuse the shared primitives** before writing new ones. Something
  both pages could use goes in `src/shared/`.
- Icons come from `lucide-react` (tree-shaken, only what's imported ships).
- No UI or chart library beyond that: the chart is our own SVG component
  (`src/shared/chart/`) - small, and it does what we need.
- **A card's title is set in small capitals** (`controller.css`); one
  that names something - a backend, a file, a certificate, a flow node,
  a daemon, a version - or is a sentence, as a notice's is, keeps its
  case: `className="data-title"` on its `Card`, or a title in `.mono`. Figures are in the monospace face (`--mono`: JetBrains Mono,
  shipped with the pages - `src/shared/fonts/jetbrains-mono/README.md`).

### Appearance

Eighteen palettes, each light and dark (`palettes.css`): **Janus** -
the default, theme.css's own colours -, **Abysse** (a deep night blue,
slightly translucent cards, cyan and green), and the well-known ones,
each from its makers' colours, light and dark: Ayu, Catppuccin
(Latte, Mocha), Dracula (Alucard, Dracula), Everforest, Flexoki,
GitHub, Gruvbox, Kanagawa (Lotus, Wave), Night Owl (Light Owl, Night
Owl), Nightfox (Dayfox, Nightfox), Nord, One (Light, Dark), Rosé Pine
(Dawn, Main), Solarized, Tokyo Night (Day, Night) and Tomorrow - a
colour that falls short of AA here moved in lightness just enough, its
hue kept. The top bar's palette button (`ThemePicker`, on both pages and the
sign-in screen) chooses the mode - the system's, light or dark - and the
palette, from tiles drawn in each palette's own colours - and **T**,
anywhere but in a field, takes the next palette, shift+T the previous,
its name said a moment at the window's foot (a key alone: the picker
turns it off, WCAG 2.1.4; `janus-palette-shortcut`): a block of
`palettes.css` applies to any element carrying `data-palette` and
`data-theme`, not only to the page. Remembered per browser
(`appearance.js`: `janus-theme`, the site's key for the mode, and
`janus-palette`) and followed at once by every open page of the
Controller (`storage` events) and by the system turning dark.

`<html>` always carries the palette and the mode in effect
(`data-palette`, `data-theme`), set before the page paints by
`public/theme-boot.js` - a module script runs too late, and a dark
palette would flash the light default; keep its lists equal to
`appearance.js`' (a test runs it). `BrandMark` draws the symbol in the
palette's accent and text colours (the favicon follows only the system's
mode).

Every block defines the same tokens - theme.css's, plus the Controller's
own: `--card-bg` (a card's background, translucent in Abysse;
`--surface` stays opaque for sticky table headers and inputs),
`--card-shadow`, `--glow-1`/`--glow-2` (the page's two faint glows),
`--danger-solid` (a solid danger button's fill) and the traffic flow's
`--flow-tcp`/`--flow-log`/`--flow-api`. `palettes.test.js` holds each
block to WCAG AA: text and muted text 4.5:1 on the page and its
surfaces, `--accent-ink` and the status colours 4.5:1 on the page and
on their `-soft` tints (composited), `--accent-ink` on `--surface-2`
too (a pressed ghost button under the pointer), a danger button's text,
the accent 3:1, chart colours 3:1 on a card, a flow badge's text 4.5:1 -
and theme.css to the Janus blocks. Not `--accent-ink` on `--surface-3`,
a plain button's hover: a pressed button (`button.active`, the
Cards/List switch) keeps its tint under the pointer, its border
darkening instead - over `--surface-3` it fell under 4.5:1 in three
dark modes (#869); the test keeps that rule.

**Gauges** (`Gauge.jsx`, `GaugeStat`): how full something is, a half
circle of 28 segments lit from the left in a chart colour, amber past
75 % and red past 90 % (Meter's thresholds), a `meter` to assistive
technology - a node's CPU, memory, STATE and LOGS on its Overview, each
writable filesystem on Storage, a hypervisor's CPU, memory and pool.
LOGS (`/api/log-boots`, every 30 s, SystemService/LogBoots: the raw
partition 7, never mounted - Mounts doesn't list it) is a ring of 1 MiB
segments, full by design once it went round, so its gauge leads with
how far back the logs go (`logsVolume.js`): in its middle the span from
the oldest segment it still holds ("2d 9h", the days alone past a
month), around it the ring's fill - full once it went round, never
amber or red (`thresholds={[100, 100]}`) -, under it since when, then
its boots and the rate it's written at (used over span, "~214 MiB/day",
from an hour on) or, still filling, its share and "none written over";
the tooltip says what a full ring means, when a filling one fills, and
how to keep logs longer (a log target, HAProxy's access logs off LOGS).
With it, Overview's six tiles fill one
row, then two of three, then three of two (`.overview-six`); without
(a node installed before it, the ISO, local-dev), five as before.
`Meter` stays for bars in tables and relative sizes.

## The main page

Five tabs (hash routes `#/`, `#/clusters`, `#/hypervisors`, `#/tokens`, `#/settings`), and seven more for an admin (`#/accounts`, `#/audit`, `#/log-forwarding`, `#/letsencrypt`, `#/consul`, `#/assistant`, `#/backups`). They fit one row at 1280 px: a long name gets a short label and the whole name as the tab's `title` (*Tokens* = API tokens, *Logs* = Log forwarding, *AI* = AI assistant) - its page's heading keeps the whole name. A new tab keeps that row: shorten a label, or the last one wraps alone.

**Nodes**: until the fleet is set up, **Secure your fleet**
(`Fleet.jsx`: create it, store the recovery kit and its passphrase,
give both back - `/api/fleet/*`, session only); pending approvals, then
the nodes as cards - each with its last five minutes (CPU, HAProxy's
requests, its traffic: `NodeSparklines`, see [Live data](#live-data))
and its **Trust** once the fleet is ready
(`fleet`, `needs an update`, `needs the recovery kit`, an error) - then
the **Fleet** card (its root, its issuing CA, the renewal: a `KitForm`
for **Renew the issuing CA** and **Reach them with the recovery kit**,
`POST /api/fleet/renew|rescue`; `fleetAlert.js` - a notice from 180
days before the issuing CA ends, danger in the last 30, and from 60 a
badge in the header for admins, beside the backups'), the security
extension's **Blocks shared across the fleet** (below, [Live
data](#live-data)) and provisioning. A node the Controller created on a hypervisor shows its
virtual machine on its card (state, shut down/reset/force-off/start,
console) and
**Destroy** instead of Remove; a pending registration from a machine it
created (an image too old to present its registration token) says so,
and approving it links the node to the machine. A cluster's members
come together (`groupByCluster` in `clusters.js`, `/api/clusters`): as
cards, framed under the cluster's heading (`ClusterHeading`: its name -
a link to `#/clusters/<id>` -, its members, the version they run against
the one it wants, its health); in the list, under a heading row; the
nodes in none after, "Not in a cluster".

**Clusters** (`Clusters.jsx`, its logic in `clusters.js` - `npm test`;
[guide/clusters.md](guide/clusters.md)): the clusters as cards (health:
busy with its phase, failed, so many problems, in sync), **New cluster**
for an admin (name; then **Nodes already there** - the nodes in no
cluster yet, each with its member name and the address the others reach
it on - guessed from the node's name and address unless that's a
loopback -, one of them the source - or **New machines**, offered when a
hypervisor is trusted: how many, the anti-affinity, size, release, the
hypervisors - each with the host it reaches -, a network common to them
in a datalist, extensions, and **Start from** - a new node's own
configuration, or a node's: the first machine takes its state). A cluster on hypervisors shows its
**Placement** in the header, each member the host it runs on under its
node, and a **Scaling** card under the members (the count to set; the
auto-scaling's mode and bounds, what it says now, the members' load).
Every cluster has a **Balancer in front** card below (its hook's URL,
how calls go, when it was last told and the failure if any; admins
change it - the secret write-only, "unchanged" its placeholder -, call
it now or remove it; readers see it only once set). Its **Kind**
selects a webhook or a RouterOS router (ECMP routes): the router's
user, service prefixes, distance, routing table and check-gateway, its
password in the secret's field; a webhook's *It answers check calls*
(`confirm`) lets an update wait for it.
`#/clusters/<id>` is one cluster: its problems in a notice, the Janus
releases its members run (a newer release's badge when there is one -
the cluster's card on the list says it too: `behindLatest` against
`/api/catalog`'s newest), **Check now**, **Update** (`UpdateCluster`:
the release - the newest suggested -, the members with each one's
release, those on it greyed and skipped, kexec, another image from the
catalog, `UpdateTraffic`'s choices from `GET
/api/clusters/{id}/upgrade-options` - wait for the balancer, the
connections handed over (and their grace), a pause between members,
each greyed out with the server's why when the cluster can't have it -,
a confirmation naming the release, then `POST
/api/clusters/{id}/upgrade`; each member's stage shows in the Members
tab while it runs), **Delete** (type the name; a box to destroy the members' virtual
machines too, when some are the Controller's), and five tabs - **Members** (version
run, peers up, stick tables in sync, member certificate's end, drained /
drifted / released, an update's stage; Drain/Undrain, the variables its templates use,
**Recycle** - a new machine like it when it is one of the Controller's
(`machine_id` in the member's view), else a node picked, its release,
"another image" -, remove - drained first, or forced; add a member;
where the secrets come from), **Configuration** (the versions, newest first; a version's
files; **Edit** makes a new version from it in `Editor`; **Apply** asks
first, showing what the cluster will manage and each file's change from
the desired version in `DiffView`; a version's `security.json` is the
security extension's policy - JSON, the same on every member: its
editor says so where a template's shows the variables (`TEMPLATES`) -
and makes **Security** one of the domains to manage, as `firewall.nft`
does the firewall; under the version, **Security lists' credentials** -
`SecurityCredentials`, shown when the cluster manages the security
policy, holds a credential, or the version shown asks for one: a row
for each list the version shown asks a credential for (`credentialLists`
reads its `security.json`, a draft's too - the Controller only says
what is missing once the cluster manages the policy), each one the
Controller says the cluster lacks (`security_secrets_missing`: what its
newest version asks for, else the one its members run - the cluster's
problems, above the tabs, name that version) and each one held
(`security_secrets` - names only), *held* or *missing*; for an admin a
write-only field - "unchanged" its placeholder, as the balancer's
secret - with **Give** or **Replace**
(`PUT /api/clusters/{id}/security/secrets/{list}`: a 502 means kept,
and not on every member yet - its sentence stays under the table) and
**Take away…**, confirmed (`DELETE`); a reader or an operator sees the
rows and who may give one; the Apply confirmation warns when the
version asks for one the cluster lacks, and the apply the engine then
refuses shows among the cluster's problems), **Certificates** (upload one for
every member, pull everything again), **Let's Encrypt**
(`ClusterLetsEncrypt.jsx`, `GET /api/clusters/{id}/letsencrypt`: who
orders, whether the cluster manages the configuration - **Stop
managing…** applies the desired version again without `acme` -, each
member's way to the CA and certificates; then the node page's editors,
shared from `shared/ACMEConfig.jsx` - the way to the CA with its **Test**
on every member (each member's answer under it; a check, kept while
read-only, for admins), the account with an account key for every
member, the certificates with their state on each member and **Renew**
through the orderer, the DNS providers, the JSON -, each change shown as
a diff then `PUT` to the cluster, a refusal's errors under the cards; a
`409` (a newer version waiting, not applied) asks which version to start
from, then sends it again) and
**Journal**. The page polls every 2 s while the cluster is busy, 15 s
otherwise.

**Hypervisors** ([hypervisors.md](hypervisors.md)) - the hosts, then
the machines, each as cards or a list (`ViewToggle`, remembered per
browser as `janus-hypervisors-view` and `janus-machines-view`; a row's
set-up steps, errors, notices and history on a row below it): one card per host -
libvirt, Proxmox VE or external (the form's **Kind**, fixed once added; a
Proxmox token's secret, and an external hypervisor's token, are
write-only: `has_token_secret`; an external one has no host preparation) - added in steps (for
libvirt the command that authorizes the Controller's key; then the SSH
host key or the API's certificate read and compared with the host's
own, then trusted - a Proxmox node given its CA needs none), then its
software, CPU, memory, pool and networks - and for Proxmox the CPU
model its machines get, with the host's `machine_cpu_error` in red when
its processor can't run it (in the list: under the CPU, the error on
the row below); its labels (`HVLabels`, under
its name on the card and in the list; the form's **Labels its nodes
inherit** field, `dc`, `room`, `rack` suggested - `saveBody` sends them,
`{}` when the field is empty, while `HostPrep`'s body leaves them
out) - and below, the machines: their
phase while they're created (the page polls every 3 s while one is under
way), their virtual machine's state, history, retry, destroy (type the
name) and the console. A machine waiting for its node shows the
`warning` the Controller read on the node's console (why it can't
register, with a hint). **Show host preparation** (`HostPrep`) - in the
add/edit form once its required fields are filled in, and in a modal
from a card not trusted yet, key included - shows the steps the backend
writes (`POST /api/hypervisors/preparation`, again 250 ms after each
change), each with Copy, plus Copy all and Download; the edit form warns
when a change to the account, pool, networks or prefix means preparing
the host again. A Proxmox form's **CPU model its machines get**
(`CPUModelField`) is a select of the x86-64 levels and `host`, with a
line under it on what the model gives HAProxy's TLS and which hosts it
runs on, or **Other** and a field for a named QEMU model; the edit form
of a hypervisor with machines says, when the model changes, that they
keep theirs until **Apply settings** - nothing restarts. **Create
node** takes the hypervisor (with the labels its node will inherit,
when it has some), name, size,
interfaces (network, name, static/DHCP/none), DNS/NTP, the version and the
image factory's extensions, or an image by URL and SHA-256. The console
(`Console.jsx`) is read-only, follows the SSE stream from
`/api/machines/{id}/console?follow=1` - across the machine's stops and
restarts: each `closed` event becomes a dimmed line of the page's own in
the output (`consoleNote`), and the Controller opens the console again -,
keeps the terminal's colors and attributes
(SGR - `ansi.js`, unit-tested with `npm test`; a terminal's dark
background in both themes, so the node's banner shows in its colors),
and cleans every other terminal sequence out of the
whole text - an escape sequence can be cut across two messages.

A machine's card shows:
- what manages it as code (`ManagedBadge`), and its lock (`LockNotice`,
  with **Release**, confirmed);
- what its firmware does with Secure Boot, as its node says
  (`SecureBootBadge`, the machine's `secure_boot`, in the list's State
  column too): **Secure Boot** with a shield when it's on, a crossed-out
  shield alone when it's off, nothing without UEFI or from a node too
  old to say;
- what its node's processor gives Janus's code (`MachineCPU`, the
  machine's `cpu`, a **CPU** row under Size): AES-GCM in hardware, or a
  warning badge and HAProxy's ChaCha20-Poly1305; the missing
  instruction sets its host has - what its CPU model hides, with a link
  to the CPU model's docs - and those the host hasn't either (Proxmox
  VE, which says its processor's flags), or simply those missing
  (libvirt, the host's own processor); nothing from a node too old to
  say. `machineCpu.js` (npm test) sorts them;
- when its record was last read from its node and hypervisor;
- the node's hostname when its page changed it;
- its hypervisor settings that aren't the ones the Controller gives
  machines today (`DriftNotice`, the machine's `hardware_drift`: a
  Proxmox CPU model without AES-NI or other than its hypervisor's, the
  guest agent's option), with
  **Apply settings** for an admin - confirmed, since it restarts the
  machine (`POST /api/machines/{id}/apply-settings`).

**Edit** (`EditMachine`) is the hardware only: vCPUs, memory, interfaces
added, removed or moved, Secure Boot (ticked as its node has it - the
spec's for a node that doesn't say; `SecureBootNotice` on the card when
the spec wants it on and the node says off) - and the machine's auto-scaling
(`Autoscale.jsx`: mode, maxima, thresholds prefilled with the defaults
from `GET /api/machines/{id}/autoscale`, a threshold left at its default
not sent, whether the kernel parameters follow). An existing interface's addresses are shown read-only -
they're the node's, changed on its page - and editable only once the
interface is added or moved. A hardware change - its maxima included -
or Secure Boot turned on or off asks first (restart).

A machine with auto-scaling shows its mode, maxima and status line on
its card (`AutoscaleSummary`) and its journal on demand; **Size** says
what it has now, or what observing would have given.

A locked machine shows neither Edit nor Destroy. Its node's page shows a
banner (`/api/node`'s `locked_by`), and refuses network changes and
updates with 423.

**API tokens** (the *Tokens* tab, `Tokens.jsx`): create one (name, role up to the
account's, validity) - shown once, with a copy button - see each one's
last use, revoke. Each account sees its own, an admin everyone's (an
**Account** column). Sessions only, never a token.

**Accounts** and **Audit** (`Users.jsx`, `Audit.jsx`) are admin tabs:
accounts with their role (a select, applied at once - "None": its
grants only), their **grants** (`GrantsEditor`, a dialog: per grant a
role, the labels it picks nodes by, the domains it's narrowed to),
**Reset password** / **Disable** / **Delete**, a new account's or a
reset's password shown once (`GivenPassword`), the session policy; an
account a single sign-on provider made shows its provider (`SSOBadge`,
"lapsed" past its life), its role as a badge and no grants button (its
provider's rules decide - the Controller answers 409 anyway), no
**Reset password**; a local account with linked identities, their
providers and **Unlink**. Under the accounts, **Single sign-on**
(`SingleSignOn.jsx`, its own chunk): the providers, and a dialog per
provider - its kind (presets from `/api/sso/providers`, what to set up
at the provider), the redirect and post-logout URIs to copy (the
Controller as the page opened it), issuer, client, write-only secret,
claims, how its certificate is trusted, the rules (`RuleRows`: group,
role, labels, domains), a default role, the accounts' life, the second
factor's mode, the switches a provider may need, and **Test**
(`/api/sso/test`: discovery, keys, warnings); the
audit, a hundred entries at a time, newest first - **Load older** for
the next hundred, the count matching above the table. Each entry names
what it was about, as it was named then (*Node* **edge-1**: a link to
its page while it exists, "(removed)" once it's gone), its path under
it, and a button that keeps only the entries about it. The filters
(`audit.js`, `npm test`) are the server's, combined: the account and
how it came (a session, an API token or one of them, no credential),
what it's about (every node, machine, cluster... the audit names, the
removed ones too - `?facets=1`), the kind of action (sign-ins, nodes,
clusters, fleet and PKI, accounts and tokens, machines and hypervisors,
settings), the result (succeeded, refused, failed), the method, a time
range, the client's address or its start, text in the path or the
name. They're kept in the hash (`#/audit?user=rita&result=refused`): a
filtered view can be shared or bookmarked. The pickers apply at once,
the fields typed in on Enter or when left. A node card
shows its labels (`NodeLabels`): its own, edited in place by an admin,
then those it inherits from its machine's hypervisor (`InheritedLabels`:
"from kvm01", dashed badges, one its own label overrides struck
through - `inheritedRows` in `labels.js`, `npm test`), read-only; the
node list shows both under each name. **Add a node** (`AddNodeForm`,
admins) takes the node's pairing code by default - name, address, code,
the pairing address only when it isn't the API's host on 9506; without
a fleet, a note sends to Secure your fleet instead of the fields -, an
older node's `.pfx` or PEM as the other two choices. Under the
Provision panel (which takes an enrollment token into its commands),
**Enrollment tokens** (`Enroll.jsx`, admins): made with a name, a
number of nodes, a validity and labels, shown once with where it goes;
listed with their uses, revoked. They stay with the nodes' provisioning
- an admin's, presented once by a node when it registers, opening
nothing of the API - linked both ways: **Add a node** and the API tokens
page point to `#/enrollment-tokens` (the Nodes page, scrolled to the
card). The API tokens page takes a scope - labels and domains - and
lists it. A node's trust error (`TrustBadge`) is a short badge with the
message below it, wrapped anywhere and three lines at most, the whole
of it in the tooltip; a card's details and labels wrap rather than run
out of it.

**Settings** (`Settings.jsx`, `#/settings`, every account): **Your
pages** - how often the Nodes page asks the nodes' status and the
Hypervisors page each hypervisor's (5 s to 60 s, 10 s to 2 min; 3 s
while a machine moves), the **Node figures** (off: no
`/api/nodes/metrics` - the Controller stops sampling the nodes for the
page ten minutes later) and their **Node charts** (off: the figures
alone - and a node's Traffic flow without particles; greyed while the
figures are off), **Times** in the browser's zone or in UTC, **Traffic**
in bytes (KiB/s) or bits (Mbit/s) a second, **Pages open** read-only
or read-write and **Back to read-only after** (the Read-only switch's,
[Read-only mode](#read-only-mode); shown to an account that may change
something, the delay greyed while pages open read-write), **Reset to the
defaults**.
They're the account's, kept on the Controller (`GET`/`PUT
/api/me/preferences`, a session's, `internal/auth/preferences.go`;
`preferences.js` + `PreferencesProvider.jsx`), so they follow it to any
browser; the node pages read the same (`node/display.js`, before the
page renders). Every time and rate shown goes through `shared/units.js`
(`fmtDateTime`/`fmtTime`/`fmtDate`, `fmtRate` - `node/format.js`'s
`dateTime`/`time`/`rate` call them; a time in UTC says "UTC", a chart's
ticks don't): no `toLocale*String` of a date anywhere else. Then, for an
admin, **This Controller**: the **Refresh floors** (`/api/settings`'s
`nodes_refresh_floor_seconds`, `hypervisors_refresh_floor_seconds`: the
shortest refresh any account may choose - the choices start there, an
account that chose faster follows it) and the **HTTPS certificate**
(`HTTPSCert.jsx`, folded): what the page is served with (self-signed,
uploaded, or from `-tls-cert`), a bundle checked before it's served,
and back to self-signed - then the Controller's identity (`identity` of
`/api/controller/tls`: its CA's SHA-256 and end, the certificate's end,
**Download the identity CA**, and a dated notice while a Controller
made before it kept a CA still serves its first certificate); **High
availability** (`HighAvailability.jsx`, `/api/ha`, refreshed every 30
s, docs/guide/controller-standby.md): without a standby, **Add a
standby** (`POST /api/ha/pairing`, a session's) shows the pairing token
once with the `dashboardd standby` command and its end; with one, its
name and address, when it was paired, its last copy (the time it took
one, the version it runs - a warning past 5 minutes), the active's last
look at it (its role and epoch, or why it didn't answer), the epoch,
the witness (where it is - Consul or the S3 bucket -, the epoch it holds
and whose, or why it can't be read; "none" with what to set up), then
**Switch over** (`POST /api/ha/switchover`, a session's, its name
typed: the page then says the standby is taking over) and **Remove the
standby** (`DELETE /api/ha/standby`); **Lists for the nodes without
Internet** (`SecurityLists.jsx`, `/api/security-lists`): on or off, each
list given since the Controller started - when it was fetched, to which
nodes, or why not -, and the private addresses a list may come from
(folded); **Country and operator of
addresses** (`Geolocation.jsx`, `/api/geo`): on or off, the two
databases - what each says it is, when it was made and fetched, the last
failure -, **Fetch now**, and where they come from (folded); and the
**Usage report** (`Telemetry.jsx`,
`/api/telemetry`, sessions only, docs/guide/telemetry.md): on or off -
locked off by `JANUS_CONTROLLER_TELEMETRY=off` -, its ID with **New
ID**, when it was last sent and goes next, **Exactly what is sent**
(the report as `telemetryReport` builds it now) and **Send now**. The
setup screen offers it too, unticked (`SetupForm`; its text is
`telemetry.js`'s).

**Your account** (`AccountButton`, a dialog): second factors
(`MFAPanel`), **Trusted browsers** (`TrustedBrowsers`: "this browser"
marked, each forgotten), SSH keys (`SSHKeys` - from a trusted browser's
sign-in, `SecondFactorForm confirming` first), **Single sign-on**
(`Identities`, `SSO.jsx`: the identities linked, **Link <provider>**
with the password again - a trusted browser's sign-in gives its second
factor first (`SecondFactorForm confirming`) -, each forgotten - or, for
an account a provider made, how long it works), the password (only
`has_password`); its first line and the button's tooltip say how the
session signed in (`me.provider`). `#/account?link=<id>` opens it on
linking that provider, its password field focused: where a sign-in
refused for a name the Controller has sends the browser (**Sign in with
its password to link it**, `SSODone`). Giving the
second factor offers "Trust this browser for N h" when the policy
(Accounts › Sessions) allows it. Without a password, `MFAPanel`
confirms a change with a code (app or recovery) or a passkey
(`/api/auth/mfa/passkey/*?confirm=1`, then the change within five
minutes).

**Single sign-on** (`SSO.jsx`, `docs/guide/sso.md`): the sign-in screen
lists `/api/auth/status`'s `sso` providers under the form
(`SSOButtons`); a button `POST`s `/api/auth/sso/<id>/start` with the
route to come back to (`#/...`, the janusctl pages' included) and goes
to the `redirect` it answers with `location.assign` - never a form: the
page's policy has `form-action 'self'`. The provider sends the browser
back to `#/sso-done`, which `AuthGate` handles before anything else
(`SSODone`): `POST /api/auth/sso/finish`, then `history.replaceState`
to the route it answers and the status read again - or the error and
its reference (`call`'s error carries the answer in `data`). Signing out
follows the `redirect` `/api/auth/logout` may answer (the provider's
sign-out, which comes back to the page).

**Roles on the page.** `AuthGate` gives the signed-in account
(`/api/auth/status`'s `user`) to `MeContext` (`me.jsx`); a component asks
`useCan()('admin' | 'operator')` and leaves out what the role would be
refused - buttons, forms, tabs - rather than showing them disabled. The
backend refuses anyway (`gate` in `auth_handlers.go`, one role for reads
and one for changes per route; `TestRoutesNeedTheirRole`). Reader:
reads. Operator: + `PowerButtons` (start/shut down/reset/force-off,
console; a shut down machine followed until off -
`useMachineActions().stopping`).
Admin: the rest. An account's grants (`me.grants`) count where a node is:
`nodeCan(me, labels, role, domain)` (`me.jsx`, the Controller's
`access.go` mirrored) - `PowerButtons` takes the node's effective labels
(`effectiveLabels` in `labels.js`: the inherited ones, its own on top,
as the Controller's `nodeLabels`) and the machines domain. An account without a role over everything gets neither
the Hypervisors tab, nor the Controller's update card, nor the fleet's
(`/api/fleet` isn't asked); the Controller answers its node list and
statuses with the nodes it reaches, hypervisors and pending ones empty. A session that needs something first (`needs`) gets only that:
`mfa` - `SecondFactorForm` (passkey, app code, recovery code) -, then
`password` - the forced change -, then `mfa_enroll` - `EnrollMFA`, the
role's required first factor, then its recovery codes once
(`RecoveryCodes`) - not when the session's provider stood for it
(`mfa.by_provider`). The account button opens `MFAPanel` (factors, add,
remove and new recovery codes with the password), `SSHKeys` (janusctl's
keys: add - only once the account has a second factor -, remove, and the
`janusctl login` command with the Controller's fingerprint from
`/api/controller-info`) and the password form. `#/cli-login` and `#/cli-device` (`CliLogin.jsx`,
rendered in place of the tabs once signed in) approve a janusctl
certificate: the key's fingerprint, and what it carries - the account's
role, or for an account with grants "what your account may do, node by
node" (a scoped certificate) -, or a lower role up to the account's
highest (`max_role`); the first sends the browser back to janusctl's
`127.0.0.1` listener.

A failed backup, or none for twice the interval, puts **Backup
failing**/**Backup late** in the main page's header for admins (a link
to the tab, `backupAlert.js`) and a notice on the tab.

**Backups** (`Backups.jsx`, admins): the backup kit - the fleet
wizard's three steps (`Step` from `Fleet.jsx`) -, then the bucket and
schedule (the secret write-only: "kept - type to change it"), **Back up
now**, **Download a backup**, the recent runs and the signing key. A new
Controller's first page offers **Restore a backup instead**
(`Restore.jsx`): the bucket (listed) or a file, the kit and its
passphrase; it then waits for the Controller to start again and reloads
into its sign-in.
Passkeys go through `webauthn.js` (base64url options to
`navigator.credentials` and back); they're offered only where the page's
host is a name (`mfa.rp_id`), and the TOTP QR code is an SVG the
Controller draws, shown as an `<img>`. Checked with Chromium's virtual
authenticator (CDP `WebAuthn.addVirtualAuthenticator`) on
`https://localhost`, the Controller's certificate accepted with
`--ignore-certificate-errors-spki-list` - Chromium refuses WebAuthn on a
page with a certificate error.

**Sessions on the page.** A request the page makes by itself - every
periodic refresh - is `call(path, { background: true })` (or
`backgroundHeaders()` for a raw `fetch`): it carries `X-Janus-Background`
unless the user touched the page (pointer, keys, wheel) in the last
minute, and the Controller doesn't count it as use - an idle page lets
its session end. Any 401 outside `/api/auth/` sends `SIGNED_OUT`:
`AuthGate` shows the sign-in again ("Your session ended"). A dialog
opened from the top bar renders in a portal (`createPortal`): the bar's
backdrop blur would hold a fixed element inside it.

On the Nodes tab, above the rest, `ControllerUpdate.jsx` is the
Controller's own update
(`GET`/`POST /api/controller/update`, `dashboard/backend/selfupdate.go`):
a newer release than this Controller's `main.version`
(`updaterapi.Newer` - CalVer, a git-describe build counts as after its
release), with **Update to vX** when janus-controller-updater is ready,
or what keeps it from being ready and the manual `.env` line otherwise;
during an update it polls `/api/auth/status` every 2 s and reloads into
sign-in once the new Controller answers (sessions are in memory); after
it, how the update ended with the updater's log, dismissable per
browser. The updater itself, its contract with the Controller
(`dashboard/updater/updaterapi`) and the Compose setup:
`dashboard/README.md`, "Updating the Controller".

**Security updates.** A release's `security.json` asset lists what it
fixes, per target ([upstreams.md](upstreams.md)). `nodeproxy`'s release
fetch reads it for every release (once each: a release doesn't change),
and `ReleaseInfo.SecurityUpdate(version, target, NodeImage)` is the
worst severity the releases after a version fix - an extension's fix
only for a node that has it, a HAProxy branch's or kernel track's only
for the nodes its audience names: those taking the default, or pinned
to it (`NodeSchematic`: what the node's image reports) - `security_update` in `/api/nodes/status`,
a node's `/api/update-check` (with `security_release`) and
`/api/controller/update`; empty for a development build. Where an update
shows, a security update shows instead: `SecurityBadge.jsx` (a shield,
`danger` for critical/high, `warn` below; `severity.js` for the tone and
the sentence), on the node card, the header's count, the node page's top
bar, its Update view (with a notice linking the release's notes), the
Controller's update card, and the node page's Update dot. The top bar's
badge points at the update to install, never at the version the node
runs: while no update built for the node's image has the fixes, it names
`security_release`, and the Update view's badge says `Fixed in
<release>`. A node with extensions gets its updates from the image
factory, whose answer `factoryUpdate` caches under the newest release
the Controller knows. A release it learns of asks the factory again at
once, which starts the build, so that gap lasts only as long as the build.

**Pre-releases** (GitHub's prerelease flag, [releasing](contributing/releasing.md#pre-releases))
are never an update. `fetchLatestRelease` takes the newest release that
isn't one; `ReleaseInfo.Prerelease` is the newest pre-release when newer
than it, offered only to what runs an older version (`PrereleaseFor`) -
`prerelease` in a node's `/api/update-check` and in
`/api/controller/update`, `running_prerelease` beside them,
`prerelease` in `/api/nodes/status` and the machine catalog,
`prereleases` in janusctl's sign-ins and inventory. A pre-release's
fixes never count in security updates, and it never moves
`update_available`, a badge or the fleet's counts. Where it shows, it is
folded away (`<details className="prerelease-offer">`) - under the
node's latest release, on the Controller's update card for an admin -
and using it takes its version typed (`useConfirm`'s `typeToConfirm`):
on a node it only fills the installation form in (a node with
extensions asks `POST /api/factory/prerelease` for the factory's build,
only then - viewing the page never starts one), and the installation's
confirmation repeats the warning; the Controller's `POST` needs
`"prerelease": true`. `PrereleaseBadge.jsx` marks what runs one. A node
running a pre-release changes its image on its pre-release track
(`ReleaseInfo.PrereleaseTrack`: the one it runs, or the newest when
newer), never back to the release: the node page's `GET
/api/factory/catalog` is that version's catalog (`prerelease: true`) and
`POST /api/factory/update` resolves that version itself with
`ResolveBundle` (`target_prerelease` in its answer) - the site's
`/api/v1/updates` never names a pre-release. The machine catalog takes
`?version=`: the create-a-node form asks it for the pre-release once it's
typed in.

**Maintenance releases** ([releasing](contributing/releasing.md#maintenance-releases))
are releases, never the latest: `fetchLatestRelease` sorts GitHub's list
by version (`calver.SortNewestFirst` - GitHub orders it by the date of
each tag's commit) and keeps those whose name says "- maintenance of vX"
(`ReleaseInfo.MaintenanceOf`). `MaintenanceFor` gives a node the newest
one of its release's day, newer than it - `maintenance` in its
`/api/update-check`; never for a development build, never instead of
the update. The node's Update page shows it in full under the update
(`MaintenanceOffer`, a `.notice`: it is supported); **Use this
maintenance release** fills the installation form in, the default
schematic's at once, another's through `POST /api/factory/prerelease`
(which prepares the release on offer, either kind) - the same
`useOfferPrep` as a pre-release, without the typed version.

## The node page

Hash routing (`#/haproxy/config`, `#/tools/files?path=/etc`), a sidebar
grouped by intent, and a sticky top bar with the node's identity, health
badges - and, on a cluster member, its cluster (`ClusterBadge`: the
cluster and member name, a link to the cluster's page on the Controller
unless it's a janusctl cluster; its VRRP role when the cluster manages
VRRP; when it manages BGP, what the node announces - "BGP announcing",
"withdrawn" (its `haproxy_*` routes held down), "down" (`bgpState`,
`cluster.js`) - and, when the cluster's RouterOS hook reads the router,
the router's choice - "router: multipath", "master", "backup", "absent"
(`GET /api/cluster/router`, the Controller's `nodeproxy.ClusterRouter`);
drained) -, version (and available update), the refresh interval and the
appearance picker. On a wide screen with a mouse the sidebar is a rail
of its icons (`rail.js`, `node.css`) that opens over the page - never
pushing it - while the pointer or the keyboard's focus is in it, or
stays open pinned ("Keep it open", remembered per browser as
`janus-sidebar`); folding moves nothing - the labels only fade, still
read by assistive technology. A touch screen keeps it open, a narrow one
has its drawer. Its groups:

- **Monitoring** - overview, metrics, traffic flow, processes, network
  (the interfaces; the sockets, filtered by protocol, IP version - from
  the address: an IPv4 client of a `tcp6` socket is IPv4's - and
  state, each TCP connection with its bytes a second received and sent -
  Netstat's counters, `tcp_info`'s, between two answers: `sockets.js`),
  storage
- **Logs** - service logs, events, kernel (dmesg)
- **Apps** - HAProxy (with its own tabs) and the Janus exporter (built
  into janusd: its settings and a scrape example), then only what the
  node's image has: the extensions' apps (Node exporter - status and
  settings; QEMU guest agent - status, what the hypervisor may do;
  Security and WAF - below) and the modules (bird, keepalived, nftables) -
  HAProxy's tabs include
  Backends (a tile per backend, or a list - a row per server of every
  backend, filtered and sorted; the choice remembered per browser as
  `janus-backends-view`, the same `ViewToggle` and `useStoredView` as
  the node list's Cards/List), Configuration (the editor, then the History panel - `views/haproxy/
  ConfigHistory.jsx`: the versions, a version's diff against the running
  configuration or the one before it, "Open in the editor", "Apply this
  version…" when `may` allows ApplyConfig - a POST naming the version),
  Files (`/etc/haproxy/files`: error pages, maps, certificates; edit,
  upload, remove, each refused by the node when haproxy.cfg wouldn't
  load with it; files holding a private key are never shown), Stick
  tables, Sessions and Errors (`views/haproxy/StickTables.jsx`,
  `Sessions.jsx`, `Errors.jsx`, relayed by `nodeproxy/haproxy_runtime.go`
  as protojson - 64-bit numbers arrive as strings; a node older than them
  answers 501, `RuntimeError.jsx` says to update it;
  docs/guide/haproxy-runtime.md) - Let's Encrypt (first how the node
  reaches the CA - the modes side by side as radio tiles, four in a
  row, then two, then one (never a lone tile), who talks to the CA and
  what must be open, the chosen one's settings - **Through this
  Controller** fills the relay's address and the Controller's identity,
  **Ordered by this Controller** the account's thumbprint, both from
  `GET /api/haproxy/acme/controller` (answered by the Controller,
  `nodeproxy.ACMERelay`/`ACMEOrdering`), each saying when it isn't set
  up (a link to the Controller's tab), moved or another account's -,
  **Test** (not for ordered)
  fetching the CA's directory that way (POST `/api/haproxy/acme/check-path`,
  a minute), and what this node's certificates need open, from their
  challenges -; then the account, the HTTP-01 rule, certificates and DNS
  providers as forms - secrets never shown, kept when left empty - and
  the configuration as JSON) and Consul
  (agent, the layer the Controller manages - **Managed by the
  Controller**, read only, from `GET /api/network/consul/managed`
  (`ConsulManagedGet`, readers: its secrets come back as `has_*`):
  datacenter, node name, servers, advertised address, gossip key and
  token set or not, RPC TLS, what it registers, the last sync and its
  error, the node metadata; only when `managed_by` is set -, the agent's
  **Services** (`services` of `GET /api/network/consul`, every reader:
  an instance a row - service, ID, address:port, tags, the meta that
  matters (a URL's `url`, an exporter's `scheme` and `metrics_path`, a
  frontend's name), its health - passing, warning, critical,
  maintenance -, the checks' outputs on hover and a failing one's or a
  maintenance's reason under it, and who declared it: Janus (`janus:*`)
  or the configuration; chips by kind - frontends, URLs (dozens, on a
  node with a big hosts.map), exporters (tag `prometheus`), other - with
  their counts, the table's own filter and sort (`DataTable`, 60 vh);
  its model in `src/node/consulServices.js` (`npm test`). Instead of
  the table: why it can't be read - the agent not running, or refusing
  anonymous reads without a managed layer - or that nothing is
  registered yet), members, the configuration's files, the
  configuration in the shared ModuleConfigEditor - the agent runs on
  the managed layer alone when nothing is saved). Polled every 5 s, the
  managed layer every 15 s. An app the node doesn't have
  isn't listed - "Add or remove apps…", last, opens the Update page's
  image panel.
  Firewall: its state (`src/node/firewall.js`, `npm test`: the saved
  ruleset's - `Active`, `No ruleset` - told from the security
  extension's own rules, which close no port: `Security only ·
  observing`), ruleset editor (check, diff, apply on trial - the Controller
  confirms over a *fresh* connection, never the shared one, which
  conntrack keeps open whatever the ruleset), live sets, live ruleset.
  VRRP (and BGP): instances/sessions, then the daemon's configuration in
  the shared ModuleConfigEditor (check by the daemon itself, diff, apply,
  remove).
  Security (`views/Security.jsx`, its words and the lines it offers in
  `src/node/security.js` - `npm test`; relayed by `nodeproxy/security.go`
  under `/api/security/`; docs/guide/security-extension.md; listed by
  the image's `security` extension, so a node without it is never
  asked): the mode as a pill, a policy on trial as a banner with
  **Confirm now**, the module's error, the daemon's version; four tiles
  (decisions in force,
  refused by decisions, by lists, observed - a fifth, by country, while
  the policy has such rules); then tabs that are routes
  (`#/apps/security/lists`, as HAProxy's) - **Decisions** (`DataTable`;
  chips ask the node for one action; **Block an address…** and **Allow
  an address…** in a dialog: targets, an hour / twelve / seven days /
  until unblocked, a note - a block the node refuses unless forced comes
  back as a 409 with its sentence, and the dialog offers **Block
  anyway**; **Unblock…** asks first; **Why?** and **Explain an address**
  show SecurityExplain, the address in the route:
  `#/apps/security?explain=198.51.100.7`; while the Controller's
  geolocation is on, a country and an operator beside each address here
  and in **Last matches**, which then starts with a summary by both -
  `src/node/usePlaces.js` asks the Controller's own `/api/geo/lookup`, never
  the node, and DB-IP's credit link must stay on every view that shows
  them), **Lists** (**Fetch now**, **Fetch
  all now**), **Countries** (`views/security/Countries.jsx`, its words,
  the policy a form makes and the lines it offers in
  `src/node/countries.js` - `npm test`, held to
  `examples/security/haproxy-countries.cfg`: the rules by country, what
  each matched and the frontends that ask it; **Add a rule…**, **Edit…**,
  **Remove…** in a dialog of two steps - the form, then the node's check
  of the policy it makes with its diff and warnings - applied on trial as
  **Policy** does, from the policy *saved*, so a draft left there is
  dropped; a rule of the whole node names the frontends it reaches, and
  "only these countries" on every port has to be ticked; the addresses
  the node has of each country; the lines a frontend takes. While the
  module observes, a rule shows as observing whatever its action: the
  status says what is done, the form what is written), **Frontends**
  (which track the table, and the lines to add
  with **Copy** - `HTTP_LINES`/`TCP_LINES`, held to
  `examples/security/haproxy.cfg` by `security.test.js`), **Last
  matches**, **Fingerprints** (`views/security/Fingerprints.jsx`: the TLS
  fingerprints HAProxy counted, busiest first, each with a copy button;
  **Refuse…** - a dialog with Block's durations and a note -, **Let in
  again**, **Refuse a fingerprint…** for one typed; while the node's
  `tracked` is false, a notice and the lines that count them -
  `TLS_FINGERPRINT_LINES`/`TCP_FINGERPRINT_LINES`, the example's too -,
  folded otherwise), **Applications** (what the node heard by syslog from
  the applications behind it - the status's `syslog`: a badge and the
  address it listens on, or in red why it doesn't; the lines of senders
  no source names; a row a source - lines read, matched, held against a
  client, several clients, no client, dropped, last line, last match -;
  under the table what a source's counts say there is to look at
  (`sourceHints`: lines read and none matched - said plainly, nobody may
  have been refused yet -, matches that found no client and lines
  dropped - warnings) and what each column counts; without `syslog`,
  one line and the guide's link - a paragraph, not `.empty`: a link in
  running text is underlined. A tab of its own rather than a card under
  Lists: a list is addresses fetched from elsewhere, this is what the
  node's own applications say, with its own table and its own things
  to fix - and nothing to act on, so the tab is the same read-only),
  **Policy** (the JSON in `Editor`, **Check**, **Apply…** with
  its diff - on trial, confirmed by the Controller over a fresh
  connection for the account that applied it -, **Remove the policy…**; a
  credential reads back masked, kept when left as it is; the draft
  outlives a look at another tab; on a member of a cluster that manages
  the security policy, `ClusterLockNotice` above it and neither Apply nor
  Remove - **Check** stays: `may(method, 'validate-locked')`, the node
  lets a validate-only call through its lock). Its status, decisions and
  fingerprints are asked every 5 s whatever the refresh interval
  (`POLL_MS`): each answer has the node list its rules' counters or
  HAProxy's tables. Reads are a reader's; `may` gives the decisions, the
  fingerprints' refusal and the lists' fetch to an operator, the policy
  to an admin.
  WAF (`views/Waf.jsx`, its words and what it makes of the engine's
  matches and of a policy's document in `src/node/waf.js` - `npm test`;
  relayed by `nodeproxy/waf.go` under `/api/haproxy/waf/`;
  docs/guide/waf-extension.md; listed by the image's `waf` extension and
  `HAProxyService/WAFStatus`, so a node without it is never asked - a
  route opened by hand there shows `Module`'s "not in this image"): a
  **State** card - the engine and the mode as pills, the mode's switch
  (**Off**, **Detect**, **Block**: `withMode` rewrites the saved
  policy's `mode`, nothing else), then what `janusctl haproxy waf
  status` says: engine and rule set versions, whether HAProxy reaches
  the engine, what is inspected, what an inspected request gets when the
  engine doesn't answer, the frontends, the rules taken out; in a line of
  its own, an engine that doesn't run (the node's `error`, and what
  `on_error` then does), no frontend with the lines, and a saved policy
  that has every request inspected (`inspectsEverything`). Then tabs
  that are routes (`#/apps/waf/policy`) -
  **Matches**, the first: what the mode means for what is below (detect:
  nothing is refused, with **Switch to block…**), four tiles (requests
  with a match, refused, would be refused, rules that matched), **the
  rules by how often they matched** (`rankRules`: matches, requests,
  those over the threshold, what its severity adds to a score; a
  request count is a button that filters the requests below by the
  rule; **Take this rule out…** adds its number to the policy's
  `exclude` - `withExcluded` -, the confirmation saying it is out for
  every request the policy inspects; **Put it back…** on one taken out;
  neither for a rule of the policy's own directives, which `exclude`
  doesn't reach - `canExclude`), and the **requests** (`groupRequests`:
  the rows of `GET /api/haproxy/waf/matches?limit=500` gathered by the
  engine's request identifier, newest first - client, path, the query
  dimmed and cut, each rule's number, message, severity and matched
  data, and the outcome as a badge with the score: *refused*, *would be
  refused*, *under the threshold*, *no score*; a text filter -
  `filterRequests` -, twenty-five at a time). The relay's rows say whose
  rule matched (`from`: the rule set's, the engine's own settings', the
  policy's), its `severity`, and `blocking` - the engine's "disruptive",
  which it says of **every** match while it refuses and of none in
  detect mode: a request was refused when the rule set's evaluation of
  its score (rules 949xxx, `kindOf`) matched while blocking, and would
  have been when it matched otherwise; the evaluation and the scores'
  report (980xxx) give the score and the threshold and aren't ranked.
  The node never cuts a request at the limit (`more` says there were
  older matches). The matches are the node's own account
  (`HAProxyService/WAFMatches`, the last ones it keeps since its daemon
  started), an operator's there: without it the tab says so and nothing
  is asked. A line marks where the policy last changed (`judgedBefore`,
  the status' `policy_changed_unix`): the requests under it were judged
  by the one before, and the switch to block says how many of those
  that would have been refused are among them. **Frontends**: those with the lines, the HTTP ones without, and
  the node's own `frontend_lines` in the Security page's `CopyBlock` -
  what **Copy** gives is `janusctl haproxy waf lines`. **Policy**: the
  JSON in `Editor` (a node without one gets `STARTER`: detect, two
  paths), **Check**, **Apply…**, **Revert**, **Remove the policy…**,
  import and download, the node's errors as it words them and its
  warnings (`Warnings`: the one for a policy that has every request
  inspected first, with its sign); the draft outlives a look at another
  tab and follows the saved policy until it is edited. **Every change
  goes one way** (`useChange`): the saved policy read again - a quick
  change never starts from the editor's draft -, the new document
  checked by the node (`POST …/policy/check`), a confirmation with what
  it warns about and the diff - *danger* when requests will be refused
  or nothing will be inspected any more -, then `PUT …/policy`; a
  refusal stays on the page in the node's words. No trial: a WAF policy
  can't cut the node's API off. On a member whose cluster manages the
  `waf` domain, `ClusterLockNotice` says so above the state and `may`
  offers no change (`LOCKED_WRITES`); **Check** stays
  (`validate-locked`). The state says how many inspected requests the
  engine didn't judge in time (`unjudged_requests`, HAProxy's own count)
  and which frontends have an earlier release's lines
  (`outdated_frontends`: protected, in no count); in block mode the
  Matches tab's notice then says that *refused* is the engine's verdict -
  a 403 only where it came in time - in place of "got a 403", never
  beside it. Status, policy and - on the Matches tab
  only - the matches are asked every 5 s whatever the refresh interval
  (`POLL_MS`): a status has the node ask HAProxy whether it reaches the
  engine. Reads are a
  reader's; `may` gives the policy - the switch and a rule taken out
  with it - to an operator, **Check** to whoever may apply, read-only or
  not (`may(method, 'validate')`). The policy isn't a cluster's: no
  lock.
- **Tools** - packet capture, files, connectivity test (`views/Probe.jsx`:
  each step as the node streams it - POST `/api/system/probe`, NDJSON,
  read with fetch: an EventSource would run the probe again once it
  ended), diagnostic bundle (`views/Support.jsx`: what the bundle holds
  for the account, from `may`; GET `/api/support`, `nodeproxy/support.go`:
  `internal/support` with the account's permissions, streamed; the
  Controller's audit records each download)
- **System** - network (hostname, interfaces, VLANs, DNS, NTP, and the
  neighbour table under the interfaces - its own call, `NeighborList`,
  shown when `may` allows it), sysctl
  (the kernel parameters HAProxy depends on: edited in the table, checked
  as typed from the node's own bounds, tested on trial with a countdown -
  Apply over a fresh connection, Cancel -, reset one or all; values
  suggested for the node - a chip under the value, **Why** opens the rule,
  its measurements and sources, **Use** fills the field, never more -
  and **What the node observed**, the signals they rest on by hour; the
  CIS benchmark's controls, locked; the read-only ones; the history), services,
  update, access (who the node lets in - its fleet's root, bundle and
  issuing CAs, its own CA -; replacing its own CA, the new admin
  credential for a key the browser makes with WebCrypto (P-256, the
  private half never sent) - the only way since the node makes no admin
  key any more -, refused
  while the Controller holds a credential that CA issued; client
  certificates: role, name, validity - the Controller refuses a
  certificate the node didn't issue as asked, which an older node does),
  power

**Overview › Node** names the processor (`cpuModels`, `cpuShape`,
`format.js`) and, under it, what HAProxy's TLS gets from it - "TLS:
AES-GCM in hardware", or in amber "TLS: no AES-GCM in hardware - HAProxy
prefers ChaCha20-Poly1305" - then, folded, each instruction set the
node's code looks for: ✓ or ✗ with its flags, what it speeds up and,
missing, which flags and what runs instead (`cpuFeatures.js`, the
relay's `cpu.features` = `internal/cpufeatures` over CPUInfo's `flags`;
docs/guide/cpu-features.md). A virtual machine (x86's `hypervisor` flag)
missing one gets a link to the CPU model doc; a node that doesn't report
its flags, nothing. Below, the CPU mitigations: "CPU mitigations on: N
mitigated, M not affected", or in amber "CPU mitigations off (the
image's schematic): N unmitigated" - folded, each flaw the processor
has in the kernel's words (`shared/mitigations.js`, the relay's
`cpu.mitigations` = CPUInfo's `mitigations` and `vulnerabilities`,
`summarizeMitigations`; nothing from a node before them).

**Only what the role may do.** `/api/me` carries `may`: the RPCs the
account's permissions on the node allow - roles and domains
(`internal/rbac`, the tables janusd enforces; `nodeproxy.User.May`).
Nothing is offered, and no view mounts, before it's known (a loader).
Reading a configuration is its domain's: HAProxy's configuration, maps,
certificates and files tabs, Let's Encrypt, the network's saved
configuration, the firewall's ruleset and sets, VRRP's and BGP's
configuration aren't fetched without it (`readMethod` on
`ModuleConfigEditor`) - the state stays. `useMay()` (`src/node/may.js`) answers per RPC: the nav hides
what the role can't open (logs, dmesg, capture, files, connectivity test, "Add or remove
apps…"), a group left empty goes too, a route opened by hand says the
role doesn't reach it; views hide their actions (Apply, Reload, maps,
certificates, servers' state, the modules' check/apply, power actions
one by one, updates, the CA) and keep what reads - an editor stays
editable, to validate and download. Consul's configuration (it may hold
secrets) isn't even fetched. The node still refuses anything else.

On a cluster member, `useMay()` doesn't offer the writes to what the
cluster manages there either (`lockedDomain`, `src/node/cluster.js` -
the node's own `cluster_lock.go` refuses them: HAProxy's configuration,
its files and certificates, VRRP, BGP, the firewall's ruleset, Let's
Encrypt's configuration, the security policy - the policy alone: a
node's decisions, its refused fingerprints and its lists' fetches stay
its own), from
`GET /api/cluster` (ClusterGet: the managed domains, the cluster, the
member - polled every minute, `clusterContext.js`). Those pages say so
(`ClusterLockNotice`): managed by the cluster, a link to it, and for an
admin **Release this node's lock…** (`POST /api/cluster/release`,
ClusterRelease: an emergency change on this node only, reported as
drift by the cluster, taken back by its next apply).

The sidebar shows the Controller's version under its name, as the main
page does under its title (`dashboardd`'s `main.version`, stamped by the
Makefile and the Docker image's `VERSION` build argument).

Updates follow the node's image schematic (`GET /api/update-check`,
`nodeproxy/update.go`): a node with the default schematic gets the
newest GitHub release; a node with extensions gets the newest release
the image factory has built from its schematic (`dashboardd
-image-factory`, janus.sw-servers.net by default), shown as "building"
until it's ready - never a plain release, which would drop its
extensions. When the factory can't be reached, its mirror answers
(`-image-factory-mirror`, `nodeproxy/mirror.go`: `via: "mirror"`, the
Update page's "Source" line says so). The Update page shows the node's schematic and extensions,
its HAProxy (version, branch, pinned or the default) and its kernel
track, from what the node's image reports (`VersionResponse`'s
`schematic`, `haproxy`, `kernel` - `nodeproxy.NodeSchematic`, the
extensions alone for a node from before images said), and installing a
bundle from another schematic takes an explicit checkbox
(`allow_schematic_change`). **Change the image…** opens a panel with the
factory's catalog for the version it builds, the newest release or the
node's pre-release (`imageCatalog`, above; `GET /api/factory/catalog`:
extensions, HAProxy branches with their end of upstream support, kernel
tracks, `cpu_mitigations` - the box shown only when the catalog lists
the choice, `shared/mitigations.js`); **Prepare the update** sends the
choices to `POST /api/factory/update` (`extensions`, and
`haproxy`/`kernel`/`cpu_mitigations` - left out, the node's own), which registers that schematic with the factory and
asks for its update - the same resolution as the node's own check, so
going back to no extension and the defaults means GitHub - and the
panel follows a build every 20 s until it's ready. It only fills in the
installation form (URL, sha256, the schematic-change checkbox); the
confirmation lists what the node gains and loses, and installing stays
the usual A/B update - with the automatic revert forced on when the
HAProxy branch changes (another branch may refuse the configuration).
A node pinned to a HAProxy branch gets a `support` in its update check
and status (`nodeproxy.EndOfSupport`, from the factory's newest
catalog): `SupportBadge.jsx` warns from six months before the branch's
end of upstream support, and turns red once the releases no longer
offer it (no newer update will come), with a notice on the Update page.
The node card shows the HAProxy version and the kernel and its track, and what the other slot holds (`version.inactive_slot`) - the release an install writes over, which its confirmation names. A release that renamed one of the node's
extensions (the catalog's `replaces`) is offered as a rename: the update
check reports `renamed` and the migrated schematic, "Use this update"
fills the form in as a schematic change, and the confirmation says
"Renamed" rather than added and removed.

The bundle reaches the node one of three ways, the choice remembered
per browser: **the node downloads it** (`upgrade-url`), **the Controller
pushes it** (`upgrade-relay`: dashboardd downloads the four files and
streams each into `UploadReleaseFile` as it arrives - sha256 checked on
the way - then calls `Upgrade` on the staged copy; progress comes back
as NDJSON and the page shows it), or **upload files** from the browser
(`upgrade-upload`: an `XMLHttpRequest`, whose `upload.onprogress` says
which file is going out and how much of it - `src/node/upload.js` - a
fetch says nothing while it uploads; the node's NDJSON read from the
growing `responseText` after). The node verifies the bundle's signature in every
case. What the page filled the form in with - the latest release (**Use
this update**, offered only when it's newer than the node's), the
pre-release, the prepared image - it names, while the URL is still that
one: in the form, and in the confirmation's title and button. Older
than what the node runs (`releases.js`' `compareRelease`, the Go
`updaterapi.Newer`'s rule), the form and the confirmation say so in red,
and installing takes the version typed. A URL or files typed by hand
have no version here. **Reboot through kexec** (off each time the page opens) sends
`reboot_mode: "kexec"` with any of the three, `"firmware"` otherwise:
the node's last stage message - the toast, then the label the page
follows the reboot under - says whether it jumps into the new kernel or
why it goes through the firmware instead. Power's Reboot has the same
box (`mode: "kexec"` on `/api/system/power`); the node refuses that
one, nothing rebooted, when it can't kexec.

Shared caches (latest release, factory updates, catalog) fetch with a
context detached from the request that triggers them
(`sharedFetchContext`): a browser leaving the page must never put
"context canceled" in a cache every node's page reads.

A new feature goes into the group matching what the operator is trying
to do, not into whichever page has room. A page that grows several
distinct concerns gets tabs (as HAProxy does) rather than a longer
scroll.

### Traffic flow

Monitoring › Traffic flow (`views/Flow.jsx`, the logic in `flow.js` -
pure, `npm test`) draws the node in one of three shapes: columns left
to right - interfaces, Janus (its HAProxy: the node in the middle, the
symbol in the palette's colours), frontends, backends, servers - with the
labels under the nodes (`across`) or beside them (`dense`: a name above
the line its links leave by, the numbers below it, rows half as tall,
for many backends), or rows top to bottom (`down`), the backends'
servers hanging below them on a trunk. A label's size never follows its
numbers - room is kept for them - so a refresh never moves the map.
**Auto**, the default, measures the room (`useRoom`: the layout's width,
the window's height below the card) and `arrange` picks the shape and
the side panel's place - beside the map or below it - that show the map
whole in the window the biggest, between 75 % and 150 % of its size
(any at full size or more counting as one, the earlier shape winning
when nearly as big); when none can be whole, at 75 % still, the
shortest of those as wide as their card, the page scrolling down the
rest - a window a few pixels too short never jumps to a map twice as
big; else the one overflowing less, scrolling in its card, opened on
Janus. **Horizontal** keeps to
the two left-to-right shapes, **Vertical** to top to bottom. The page
drops its 1500 px limit for it: a full screen is room. With the panel
below, a selected node's details are pinned to the window's bottom,
over the map, with a close button. The choice is remembered per
browser, like the **Servers** chip that hides the servers (past eight,
"+N more"). `show stat`
(`/api/haproxy/stats`, at the refresh interval) gives the proxies and
their counters - traffic is a second's average over the last 10 s
(`flow.js` `RATE_WINDOW_MS`, `windowRates`: `bin`/`bout` from the
window's first answer to its last, over the time that really passed
between them - see below why -, from the first answer after a counter
went back - a reload -, none without two, nor across a gap of more than
35 s) - but never which frontend sends
to which backend: that's read from the configuration
(`/api/haproxy/config`, every 30 s and again when HAProxy's uptime goes
back - a reload): `default_backend` (a `defaults` section's too),
`use_backend` with its condition, a listen section's own servers, and a
`use_backend %[...]` through the maps it reads - directly or through a
`set-var` - whose values name the backends and whose keys say for what
(`/api/haproxy/maps/<path>`, every 30 s). A `use_backend` nothing
resolves is said in the frontend's details.

What the numbers count, and why a window: HAProxy adds a stream's
bytes to its counters only when it handles the stream (its
`stream_process_counters`) - every 5 s along it with `option
contstats`, else when it ends: a request in HTTP, the whole connection
in TCP. Measured on 3.4.7: a 160 MiB transfer at 8 MiB/s through a TCP
and an HTTP frontend (TLS or not) counted 0 for 19 s, then all of it;
with `option contstats`, 40 MiB every 5 s; neither
`tune.disable-zero-copy-forwarding` nor splicing changes it. So between
two answers a second apart a busy frontend reads 0, then five seconds'
worth - ten seconds hold two of contstats' updates. An interface's
traffic is the kernel's count, each packet as it goes (`interfaceRates`:
the metrics' samples, `rx_bytes`/`tx_bytes` of `/proc/net/dev`, over the
same window), of everything it carries both ways: what HAProxy forwards
crosses it twice when its clients and its servers are both on it - in
from one side, out to the other -, with the API, the logs, health
checks, packet headers, TLS and retransmissions - about twice the
frontends' sum on a node with one interface, never comparable with them
answer by answer. Both say so in their tooltips, the legend and the
details. A TCP frontend without contstats (`lateCounted`, from the
configuration: `parseTopology`'s `contstats`, inherited from its
`defaults` - a named one starts over without it) wears an hourglass at
its ring's bottom left: a long connection - a tunnel, a relay, a
database's - shows nothing until it closes. A frontend's details say
when it's counted, an HTTP one's too.

Where traffic goes, a link is lit and particles run along it - glowing
dots with a short trail, closer together and faster the more bytes
(`flow.js` `particles`). A link's dots are made once (`maxDots`: as
many as fit its length at the closest spacing, at most eight), each a
Web Animation along the path as the page drew it (`motionFrames`: the
dot's place and heading, its trail behind it), and more traffic lights
more of the same dots (`dotsShown`, faded): a refresh never makes them
again nor restarts them. Their speed is their `playbackRate`, eased to a
new one in 0.9 s (`LinkMotion`, `speedAt`; one `requestAnimationFrame`
loop, only while a speed changes), which keeps each dot where it is.
When a link's traffic drops to 0, its light and dots stay a moment
(`lingerFor`: the refresh interval and half a second, 1.5 to 5 s - a
rate touching 0 once doesn't blink), then fade out in 0.3 s and the
dots pause; the traffic back, they fade in where they were. None under
`prefers-reduced-motion`, nor when the account turned its **node
charts** off in its Controller preferences (`nodeCharts.js`: `GET
/api/me/preferences` - the Controller's own route, not the node's -,
`node_charts`; on when absent or when the Controller doesn't have the
route, whose 404 `hack/ui-preview.sh check` lets through): the link is
only lit, a flash only a colour. A backend fed by several frontends has its
traffic on each link at most the smaller side's, as HAProxy doesn't
count the split. A link's colour is its protocol's - HTTP the accent,
TCP `--flow-tcp`, logs `--flow-log` (tokens of `node.css`, each 3:1 on
the surface in both themes, the badges' text 4.5:1) - from HAProxy's
`mode` in `show stat`: a frontend's up to it, a backend's from its
frontend on (a TCP frontend may hand its connections to an HTTP
backend); an interface's link, all of its traffic, is neutral. A
frontend or backend wears its mode as a badge at its ring's top left,
where no link comes in nor label goes. The log targets
(`/api/log-forwarding`, at the refresh interval, records and bytes a
second from `sent` and `bytes_sent`) sit beyond the interfaces - a
column left of them, a row above them top to bottom, only when the node
has some, so a map without them is the one it was - each linked to the
interface its traffic leaves by (the node's `interface`: the kernel's
route to the target's connection), its pulse going out of the node; a
target no interface on the map says (not connected yet, a node older
than that field) is drawn unlinked, its details saying why. In the
same column, first, who is connected to the node's API
(`/api/system/clients` = `SystemService.ClientList`, at the refresh
interval): the Controller - the connection this very page comes
through - and the direct clients (janusctl, its tui, a script with a
certificate of its own), one node each per interface they come by
(`apiPeers`), with their calls and bytes a second (TLS included,
counted by janusd's listener) and a pulse going into the node, in
`--flow-api`; a badge at the ring's top left counts the users the
Controller acts for, or the direct clients. The Controller's details
list those users - whom its calls were for in the last 2 minutes (each
call names one, `janus-as-user`), with their role, last call and open
streams, the viewer marked *you*, `automation` and `auto-scaling` being
the Controller's own work; the direct clients', each connection. The
node gives names and addresses to an admin only: anyone else gets the
Controller's users counted, the direct clients nameless. A number
that starts from zero - a node's traffic, sessions, requests,
connections, records, calls - flashes (`figures` and `risen` in
`flow.js`, `useFlashes`): a ring widening off the node, the number in the accent
a moment, its link lit; CSS animations replayed by a new key, only the
colour under `prefers-reduced-motion`; a number unknown before (the
first sample, a counter that went back) never flashes. Ctrl (or ⌘) +
scroll zooms the map - a trackpad's pinch too - around the pointer
(a non-passive `wheel` listener on the card: a scroll alone still
scrolls the page), from 30 % to 400 % of its size, as do the − and +
buttons; zoomed, the map scrolls in its card, as tall as the window,
and the mouse drags it; **Fit** is back to `arrange`'s size, as is a
change of orientation. Hovering a node or link brings its paths forward;
selecting one shows its counters and rules in the side panel - a
server's Ready/Drain/Maint (`ServerStateButtons`, shared with HAProxy ›
Backends). Without `HAProxyService/GetConfig` (a grant narrowed to other
domains) the configuration and maps aren't asked: the page says so, and
links only servers to their backends. A backend holding a stick table
and no server (`backend st_abuse` + `stick-table`, which frontend rules
track clients into) is the table's: drawn with the Stick tables tab's
icon, neutral (`show stat` says such a backend is DOWN), never dashed
as unlinked, its entries used of its size under it, its details saying
what it is - known from `/api/haproxy/tables` (`show table`'s headers,
every 30 s, only with `HAProxyService/TableList`: a table declared in a
proxy is named after it), not from the configuration, so
`internal/haproxyflow` doesn't change; a backend with servers names its
table in its details. The legend adds the symbol when the map has one.
`janusctl tui` reads
configurations the same way in Go (`internal/haproxyflow`): both are
held to `internal/haproxyflow/testdata/cases.json` - change one, run
both tests.

### Live data

- **Polling** follows the global refresh interval (Off, 1 s … 30 s,
  every second by default, remembered per browser) through `usePoll`,
  and pauses while the tab is
  hidden. Use a longer fixed `every` only for slow-changing data. A
  failed poll is retried after 5 s at most, so a node coming back from
  a reboot replaces what it left on screen quickly. A repeated request
  has a timeout (`getJSON(path, { timeout })`, `call(path, { timeout
  })`: a few periods, 30 s at least for `usePoll`, 10 s for the
  metrics): one sent on a connection that died while the computer
  slept never answers, and a poll waiting for it stopped for good - the
  charts froze until the page was reloaded.
- **The node itself** (`/api/system/overview`, `/api/update-check`:
  version, CPU, boot time, latest release, security fixes) lives in
  `NodeStatusProvider` - one fetch for the top bar, the Update dot and
  every page (`useNodeStatus()`, never a page's own `usePoll` of
  them). It's reloaded as soon as the node changes: the metrics poll
  seeing a new boot time or the node answering again, `WaitForNode`
  seeing it back, or "Refresh now".
- **Releases** come from GitHub's list, which the Controller keeps ten
  minutes (`nodeproxy` `releaseCache`, shared by every page). A Refresh
  button - the node page's "Refresh now" (`recheck`), the Controller's
  header (`ControllerUpdate`'s `checkNow`) - asks with `?refresh`
  (`/api/update-check`, `/api/controller/update`, `RefreshAsked`): the
  list is read again unless it's younger than 30 s, and kept when GitHub
  fails. Only a click asks for it - never a poll: GitHub allows 60 calls
  an hour without a token. The list is read in the background, one read
  shared by every page (`releaseFetch`, up to 3 minutes - GitHub slow
  takes more than 30 s to bring it): a page waits 30 s at most, and is
  answered once the releases are known, the `security.json` following -
  an answer meanwhile has those read so far, newest first (a 🔒 badge
  needs the newest ones). A list cut short (GitHub 4 s away reset it) is
  read again at once. A file that didn't come (a `security.json`, a pre-release's checksum)
  is read again 3 minutes later from the same list, GitHub's API not
  asked again.
- **Metrics history** lives in `MetricsProvider`, app-wide, so charts
  keep their data across page changes; it holds the last 900 samples in
  the browser only. Unlike `usePoll`, it goes on sampling while the tab
  is hidden - for 15 minutes, then stops until the tab shows again
  (`HIDDEN_SAMPLING_MS`): a look at another tab leaves no hole, a tab
  forgotten in the background doesn't keep its node busy. Its requests
  are background ones (no pointer or key reaches a hidden tab): they
  never keep the session alive - measured, a page sampling every second,
  shown or hidden, untouched, signed out on time. Once a 401 says the
  session ended, nothing polls again: the banner asks to sign in and
  reload. Counters are turned into rates client-side, and a
  counter going backwards (HAProxy reload, a node's interfaces after a
  reboot) gives no point rather than a negative rate.
- **Charts** leave gaps where data is missing (e.g. during a reboot)
  and where samples are more than 2.5 intervals and 2 s apart (`isGap`:
  a tab hidden long, the node away), instead of drawing a line through
  them - a time with no sample is shaded (`.chart-gap`), so it reads as
  one, not as zero -, follow the data until the time
  window is full, and use binary steps for bytes - see [Charts](#charts).
  Each sample carries its interval (`iv`); `MetricsProvider` gives every
  chart of the page one clock (`clock`), so they scroll together.
- **Metrics' breakdowns** (`breakdown.js`, `Donut`): below the charts,
  what HAProxy's own counters say since it started (`/api/haproxy/
  stats`, every 5 s; HAProxyService/Stats): its frontends' responses by
  status class, their requests by HTTP version, their TLS handshakes -
  full, resumed (`ssl_sess` counts the new sessions only, the resumed
  ones in `ssl_reused_sess`), failed -, the bytes each backend and each
  frontend moved, what went wrong (**Errors and refusals**: bad and
  denied requests, denied connections and responses on the frontends'
  side - HAProxy counts a denial in the backend too, the frontend's is
  taken -, failed connections and responses, retries, redispatches on
  the backends'), and how fast each backend answers (averages over its
  last 1024 requests) in a sortable table (`DataTable`, slowest first),
  with its bytes a second in and out now - the difference between the
  last two answers (`useStatSamples`; the Traffic flow averages over 10 s, `windowRates`). No counter says which TLS version or cipher a connection
  used: only the access log does (`%sslv`, `%sslc` - `option httpslog`
  ends its lines with them). So **TLS versions** and **Ciphers** come
  from HAProxy's last log lines (`/api/haproxy/tls-log`, every 30 s, for
  whoever may read the node's logs - SystemService.Logs, the services
  domain): the Controller reads them on the node (this boot's 5000,
  from memory) and counts the version and cipher each line ends with
  (`nodeproxy/tlslog.go`) - a sample of what was logged, said under
  them, not every request since HAProxy started. With nothing to count,
  a card keeps its place - an empty ring, the reason under it: the role
  doesn't read logs, no TLS handshake yet, no access log on the node
  (`access`: lines with HAProxy's date), or one without the version and
  cipher - the last two with a link to how to log them
  (haproxy-config.md, "TLS versions and ciphers on Metrics"). The same
  lines say which IP version each client came over - an access line
  starts with its address (`clientFamily`: HAProxy writes an IPv6 one
  without brackets, an IPv4 client of an IPv6 listener as `::ffff:`) -:
  **IP versions**, shown once the node has an IPv6 address beyond its
  links' (`/api/network/status`, every 60 s) or a client came over IPv6.
  However many cards there are, the last row is full (`.metrics-donuts`:
  six tracks, two a card - two left take three each, one alone all six;
  in two columns an odd last one both). A donut's figure shrinks to fit its
  ring (`fitSize`), a hovered part's name is cut (`clip`) - the legend
  has it whole.
- **The node list's curves** (`NodeSparklines.jsx`, `nodeMetrics.js`):
  `GET /api/nodes/metrics` - each node the account sees, its last
  minutes of CPU, HAProxy requests and traffic, from the Controller's
  sampler (below), the last two minutes at a reading every 2 s, asked
  only for what's newer (`?since=`), at the sampler's pace, only while
  the Nodes tab shows - each request keeps the sampling going ten more
  minutes, so the list back from the background has no hole -, as a
  background request.

### Charts

`src/shared/chart/`: `Chart` (and `Sparkline`, a chart reduced to its
curve), its arithmetic in `math.js` (unit-tested), one animation loop
for every chart (`scheduler.js`).

- **They move continuously** while the page samples: the time axis
  scrolls every frame, its right edge about one sampling interval behind
  the samples' clock (`ServerClock`: the Controller's, a sample's time
  being when it asked the node; the browser's offset smoothed) - each
  new sample is already there, just off the edge, when the line reaches
  it, so the line grows instead of jumping a step per sample. The edge
  keeps to 0.75-1.25 times the real pace, never goes back, and stops at
  the newest sample when samples stop; the value axis eases to a new
  scale. A pause (`isGap`) isn't counted in the edge's distance (it
  held the edge up to 32 s behind once samples came back), and an edge
  behind by a gap's length (`snapDistance`) jumps instead of catching
  up - at 1.25 times the pace, a node's 13 s reboot took it most of a
  minute.
- **Curves are monotone cubics** (Steffen's tangents): between two
  samples the line stays between their values - never below zero beside
  a burst, never past 100 % - the first series' area (or any with
  `fill`) fading down to the baseline.
- **Cheap frames**: a chart builds its paths once per sample, in the
  samples' own units; a frame sets one transform on them (the lines
  keep their width, `vector-effect`), the time ticks' and the hovered
  sample's - set directly, no render. Asleep off screen
  (IntersectionObserver) and in a hidden tab.
- **Still** - redrawn per sample, the edge on the newest sample - under
  "reduce motion", with sampling off, or `motion="static"`: what the
  docs' screenshots take (Playwright's clock drives animation frames
  too).
- Value axes end on round quarters (`niceMax`), time ticks on round
  times, scrolling with the data and fading at the ends; the left margin
  is the widest label's.
- Every series has its area, fading down to the baseline. The legend
  shows the newest figures, each in room of its own (a changing value
  never moves the next); hovering shows the sample under the pointer -
  its time and values - in a tooltip beside it, on the side it fits,
  riding with the sample as it scrolls.
- **The time shown**: Overview and Metrics share one choice
  (`WindowPicker`, `chartWindow.js`: 1 min - the default -, 5 min,
  15 min, all the history kept), remembered per browser as
  `janus-chart-window`. At one sample a second over a minute, the
  charts move about as fast as the eye follows. Overview opens on the
  node's traffic, the widest chart, its figures in its header.
- **Events** (Logs › Events): the node's event log, kept on its STATE -
  the last thousand, across reboots and updates; each `janusd.started` is
  drawn as a line of its own (version, slot), the events of another day
  have their date.
- **Streams** (logs, events, dmesg) are Server-Sent Events via `useSSE` /
  `LogViewer`. A node-side error arrives as a `failure` event - never
  `error`, which `EventSource` uses for its own connection problems.
- **Log forwarding** (the Controller's *Logs* tab, admins; a node's Logs ›
  Forwarding): both edit targets with `src/shared/LogTargets.jsx` (the
  model in `src/shared/logTargets.js`: sources, defaults, `cleanTarget`
  - an empty secret field keeps the saved secret, the server merges it).
  Each target shows folded - name, kind, where, its state and counts
  (the status merged in, by name), *not saved* when it differs from the
  saved one - with Test, Pause (Resume once paused), Edit and Remove;
  Edit or a new target opens the editor (Done folds it). Pause flips the
  target's `disabled` in the list like an edit (`withPaused`: resumed
  before a save, the target is the same as saved); a paused target says
  so once - the `paused` badge, not its status `disabled` nor its counts
  (none while stopped). Nothing applies until the page is saved: an
  `UnsavedBar` (sticky) says so with Save and Discard; a save or a
  discard bumps the list's `key`, so everything folds again. Test sends
  the target as shown (the Controller's `POST /api/log-forwarding/test`
  takes it as `config`, the saved secrets merged by name). The
  Controller's page saves its own targets and the fleet profiles whole
  (`PUT /api/log-forwarding`), lists each node's state with the
  profiles, tests a target from the Controller or a profile's node. A
  node's page is read-only while `managed_by` is set (a profile's).
  `fieldset.plain` (theme.css) has no frame: a fieldset there only
  disables a group of fields.
- **Let's Encrypt** (the Controller's tab, admins, `src/LetsEncrypt.jsx`):
  the relay for the nodes (`GET`/`PUT /api/acme-relay`) - on/off, where
  it listens, the address nodes are given, the destinations allowed
  besides the built-in ones (folded list under the form, with what can't
  go through), the janusctl command and the Controller's identity to
  download, and the recent tunnels (refreshed every 15 s as background
  requests; the form's draft is kept); then the ordering for the nodes
  (`GET`/`PUT /api/acme`, `POST /api/acme/run`) - the account, its DNS
  providers (`src/shared/ACMEProviderForm.jsx`, shared with a node's
  page) and the ordered certificates by node.
- **Consul** (the Controller's tab, admins, `src/Consul.jsx`, its model
  in `src/consul.js` - `npm test`; docs/guide/consul-controller.md):
  the **Consul server** (on/off, its https address, how its certificate
  is trusted, the Controller's token - write-only, "set - leave empty
  to keep it" its placeholder -, the servers' RPC CA, folded: what the
  token needs), **Test** with the settings as shown - saved or not, the
  saved token where it's left empty (`POST /api/consul/test`: each
  check a line, ok or why not); **The nodes' layer** (the label
  selector, which services each node registers, the labels as node
  metadata); an `UnsavedBar` until saved (`PUT /api/consul`, session
  only). **Read from Consul** is the last pass's (datacenter, version,
  servers, gossip key, its error), **Check the nodes now** `POST
  /api/consul/run`; **Nodes** (`GET /api/consul/nodes`): each node's
  name in Consul, its layer's state (applied, not picked, removed, no
  extension, unsupported, another controller, error with its message,
  off, waiting), its agent in the LAN pool (alive, failed...), its
  services and URLs in the catalog, its token's accessor. Refreshed
  every 15 s as background requests; the draft is kept.
- **Blocks shared across the fleet** (a card of the Nodes tab, under
  the Fleet card; `src/SecuritySharing.jsx` in its own chunk, its model
  in `src/securitySharing.js` - `npm test`;
  docs/guide/security-extension.md "Across a fleet"): the blocks the
  nodes' security extension makes, passed on across the fleet (`GET`/
  `PUT /api/security-sharing`, `security_share.go`). A card there and
  not a tab of its own, as the Controller's other services for the
  nodes have: twelve tabs are what one row holds at 1280 px, and the
  Nodes tab is where the fleet's own cards are - the Fleet card,
  provisioning, the enrollment tokens. Like the enrollment tokens' it
  has an address, `#/security-sharing`: the Nodes page scrolled to it.
  It shows to every account with a role over everything, as the API
  does - an operator's block on one node is what becomes every node's:
  on or off, who receives a node's blocks (the fleet, its cluster), how
  long a block is lent, the new blocks a node may give in an hour,
  which blocks are shared (the operators', the nodes' own) - an admin's
  to change (`useAct`), greyed for anyone else and while read-only;
  **Save** and **Discard** in the card as the Nodes tab's other cards
  have theirs (no `UnsavedBar`), every setting sent as shown, a 400's
  `errors` under the fields. Then what each node gives, holds from the
  others, had held back, and its last error - a node without the
  extension dimmed; **Its decisions** opens the node's own Security
  page. A fleet none of whose nodes has the extension, nothing shared:
  one line. Asked every 5 s as a background request - the Controller
  answers from its last round, no node is asked -, the draft kept.
- **Previous boots** (Logs › Service logs, Logs › Kernel): a node with a
  LOGS partition lists its earlier boots (`/api/log-boots`) in a
  `BootSelect` next to the page's other controls - only once there is
  one; once the ring went round, its oldest boot says from when it's
  kept, its start may be written over. A previous boot is fetched whole (`/api/logs?boot=`,
  `/api/dmesg?boot=`, plain text) by `BootLog` and shown in `LogViewer`
  with `text` - no pause, follow or clear, a "previous boot" badge.

### The splash

Each page opens on Janus's logo while its first data comes in: the
logo's orange bar fills up with the steps done, its two faces light in
turn, and the step waited for is written under it.

- **Its steps** are the page's own (`SplashProvider steps=` in each
  `main.jsx`, `useSplashStep(key, label, done)` where the data is):
  the main page waits for the session, the fleet (`/api/nodes`...) and
  the nodes' status (`/api/nodes/status`, up to 4 s per node); a node's
  page for the node, `/api/me`, its overview and its first metrics.
- **A second at least, 8 s at most**, then a fade, then it leaves the
  DOM - it never stands in front of a click. A step that hangs leaves
  the page to say why. These times are CSS animations
  (`.splash-clock`), not timers: a test that holds the page's clock
  (`hack/browser/shots.mjs`) doesn't hold the splash - it waits for
  the page's first render (`#root` not empty: the splash is in it),
  then for `.splash` to be detached. Detached alone passes at once
  before React mounted it.
- **`finish()`** ends it as soon as its second is up: the main page for
  a form (sign-in, setup, a second factor), a node's page when the node
  doesn't answer (its banner says so). **`reset()`** shows it again:
  after a sign-in, for the fleet's first load.
- Only a page's first load: never on a route change or a poll. With
  `prefers-reduced-motion`, the faces stay still and the bar jumps.
- A page whose first load gets a new slow call: give it a step.

### Read-only mode

The **Read-only** switch (`shared/readOnly.jsx`, #527) sits left of the
Refresh button in both headers. While it's on, the pages show nothing
that changes a node, a cluster, a machine, a hypervisor or the
Controller itself - **hidden, not greyed out**: the point is a lighter
page and no wrong click. One click turns it to **Editing** (pencil, the
accent's tint); the page then offers what the account's role allows, as
it always did. It's a convenience of the pages, **never a permission**:
RBAC still decides on the Controller and on the node, and API tokens,
janusctl and Terraform don't see it.

- **What reads stays**, diagnosis included: the connectivity test,
  packet capture, the diagnostic bundle, **Check now** (a cluster's
  reconcile, the Consul page's check) and every **Validate/Check** of an
  editor - the editors stay editable in the browser, only Apply goes.
  The account's own items stay too: its password, second factors, SSH
  keys, trusted browsers, linked identities and Settings › Your pages.
- **Node pages**: `may` (`node/may.js` `mayFor`) answers false for any
  RPC that changes the node while read-only. The Controller's `/api/me`
  gives `may` and `reads` - those of them that only read
  (`internal/rbac` `Effect`, `read`/`change` per RPC, a test fails on a
  new RPC without one: `TestEffectsCoverEveryRPC`; roles don't say it -
  Logs is an operator's yet reads, PacketCapture reads yet no reader
  opens it). Validate is the apply RPC with `validate_only` for most
  modules: an editor asks `may(method, 'validate')` for its Check
  button, which ignores the switch. HAProxy's own `ValidateConfig` is a
  read. Every view gated by `may` follows with no code of its own.
- **Main page**: `useAct()` (`me.jsx`) gates the actions -
  `act('admin')` is the account's role *and* edit mode -, `useReadOnly()`
  the ungated ones of the admin tabs; `useCan()` still decides which
  tabs and cards show (Accounts, Audit... stay, their actions go).
- **No switch** for an account that can only read (a reader with no
  grant above that, `changesAnything`; on a node page, an account with no
  RPC that changes the node: `changesSomething`): there's nothing to hide.
- **State**: the tab's (`sessionStorage`, wrapped in try/catch), so a page
  and the next one in the tab agree; a node page opens in a new tab
  (`noopener`: no copy of sessionStorage) and gets it through its address
  (`?edit=1`, taken off at once - `carryEditing`). A new tab, a sign-in
  or a sign-out (`forgetReadOnly`) start from the account's preference.
- **Preferences** (Settings › Your pages, `pages_open` and
  `read_only_after_minutes`): pages open **read-only** (default) or
  **read-write**; in edit mode the page goes **back to read-only after**
  5, 15 (default), 30 or 60 minutes without activity, or never - not at
  all while pages open read-write (never put back behind the account's
  back). Activity is `shared/activity.js`'s (`lastEventAt`), kept with
  the state so the count follows the tab across its pages, checked
  every 15 s and whenever the page shows again (a sleeping laptop's
  timers stop: a tab left open overnight is read-only when looked at).
  A toast says it happened.
- **Never in the middle of an action** (`shared/holds.js`): an open
  confirmation (`ConfirmProvider`), a request running (`useAction`), a
  trial waiting for its Confirm (firewall, sysctl, the security policy),
  the security page's block and refuse dialogs, an upgrade followed
  (`Update.jsx`) hold the edit mode; the delay counts from their end.
  Text typed in an editor stays: read-only only hides its Apply.

### The AI assistant's panel

`src/assistant/` (docs/guide/ai-assistant.md), on both pages:

- `Launcher.jsx` in each top bar, beside the read-only switch: nothing
  at all unless `/api/ai/status` says the account may use it, so a page
  without the assistant - and the documentation's screenshots - look as
  before. `Alt+Shift+A` toggles it.
- `Panel.jsx` comes in its own chunk at the first opening, through a
  portal on `document.body`; `body.ai-pushed` (≥ 1200 px wide) pads the
  page by `--ai-width`, below it the panel covers the page.
- Its requests are absolute (`api.js`, `/api/ai/...`), never
  `apiURL()`/`useSSE`: on a node page those go to `/nodes/<id>/api`.
- State: open/closed in sessionStorage (each tab), the conversation
  shown, the width and the accepted notice in localStorage, followed
  through `storage` events (`state.js`); a tab follows a run's events
  only while its panel is open and visible.
- Answers go through `markdown.js` (blocks, no HTML) and `Markdown.jsx`:
  a link only to janus.sw-servers.net or docs.haproxy.org - never a
  same-origin one, whatever the model wrote.
- Asking is not a change: the panel works in read-only mode. A
  proposal's card (`Proposal.jsx`, `proposal.js`) shows Approve/Reject
  in edit mode only (`useEditing`) - the server decides once, from the
  author's session, whatever the page shows. The MCP clients' proposals
  (`/api/ai/proposals`, asked every 15 s in the background by
  `Launcher.jsx`) are counted on the button and listed above the
  conversation (`Waiting.jsx`) - with the chat off, in a reduced panel
  (`ProposalsPanel.jsx`). The admin page
  (`Admin.jsx`, `#/assistant`) saves through `UnsavedBar`; while
  read-only its fields are disabled (`fieldset`) and adding or removing
  a connector isn't offered - *Test* stays. A save sends
  `SETTINGS_CHANGED` (`state.js`) so the top bar's button shows at once.

### Interaction rules

- **Read-only first**: a new action that changes something is gated by
  `may` (node page) or `useAct`/`useReadOnly` (main page) - hidden while
  the page is read-only ([Read-only mode](#read-only-mode)); a
  validate-only or diagnosis button isn't.
- **Anything that disrupts traffic or the node asks first** (`useConfirm`
  with `danger`), and says what will happen in plain words. Irreversible
  actions make the user type a word (reset: the node's hostname).
- **Show before applying**: config changes are validated on demand and
  their diff against the running config is shown in the confirmation.
- **Follow disruptive actions through** (`WaitForNode`): restart,
  reboot and update show progress until the node answers again, then
  report what came back. When the node can't come back to this
  Controller (reset regenerates its PKI), say so instead of waiting.
- **Errors are shown as the node reports them** - relays pass the gRPC
  status message and a matching HTTP status - and never as a broken
  download: a stream's first message is awaited before headers are sent.
- **Changes that can cut the node off are trials**: System › Network
  applies on trial and the Controller confirms by reaching the node
  again (recording its new address if it moved); unconfirmed, the node
  reverts by itself. The outcome stays on the page, not only in a toast.
- Every async action goes through `useAction`: disabled buttons while
  busy, a toast on success, the real error on failure.
- Explain the non-obvious once, near the control (what a soft stop does,
  why a module shows "n/a"), not in a separate help page.
- **An option the node's release doesn't know is greyed, and says why
  in a line under it** - a tooltip alone is nothing on a touch screen,
  and read-only mode greys things too: `knows()` decides,
  `needs()` (`src/node/settings.js`) names the release it needs and the
  one the node runs - **+ Dummy** on System › Network (#783). A new
  option gated this way gets its release in `since` (its test checks it
  against `internal/settingscompat/history.json`).

## Backend (dashboard/backend/internal/nodeproxy)

- **One gRPC connection per node** (`dialNode`), shared by every handler
  and closed only when the node's listener stops. Callers must not close
  it. Its reconnect backoff is capped at 5 s so a rebooted node reappears
  quickly.
- A new API method gets a relay next to its siblings (`system.go`,
  `ops.go`, `lifecycle.go`, `pcap.go`) using `unary` / `relayData` /
  `streamLines`, so error mapping and streaming behave like the rest.
- The Controller never exposes its service credential, and the
  browser's certificate is never used to reach the node (see the package
  doc) - a new feature must not change that.
- **The node list's curves** (`internal/nodemetrics`, `nodes_metrics.go`):
  one sampler however many pages look, reading a node (`nodeproxy.
  ReadCounters`: SystemStat, NetworkDeviceStats, ShowInfo) every 2 s
  while a page asks for it and ten minutes after - each request renews
  a 10 min lease -, 16 at once at most, 4 s each, detached from the
  request; it keeps 10 minutes, so a page opened again, or a tab back
  from the background, finds its curves whole. A lease that lapsed
  starts again without a rate across the time nothing was read. It reads as
  the Controller (`Automation`, like `/api/nodes/status`): those calls
  are a reader's, in the observe domain every permission on a node
  includes, so whoever sees a node may read its figures anyway; a node
  that doesn't trust the fleet yet gets curves for an admin only, like
  its page.

## Content Security Policy

Every response of the Controller's main port - the page, the API, each
node's page - carries an enforced `Content-Security-Policy`
(`dashboard/backend/security_headers.go`). It allows what the two built
frontends load, nothing else:

| Directive | Allows | For |
|---|---|---|
| `default-src 'self'` | this origin | whatever isn't named below: fonts, the manifest |
| `script-src 'self'` | the built scripts and `theme-boot.js` | no inline script, no `eval` |
| `style-src 'self' 'unsafe-inline'` | the built stylesheets, inline styles | React's `style` props |
| `img-src 'self' data: blob:` | this origin's images, `data:` and `blob:` URLs | the TOTP QR code, downloads |
| `connect-src 'self'` | `fetch` and `EventSource` to this origin | the API, the node relays |
| `object-src 'none'`, `base-uri 'self'`, `form-action 'self'`, `frame-ancestors 'none'` | - | no plugin, no other base URL, forms post here, never framed |

What it blocks, the browser reports to `/csp-report`, and the Controller
logs it: `csp: "<page>" blocked "<directive>": "<what>"`, ten lines a
minute at most. A change that loads anything else - a font or a script
from a CDN, an inline script, a worker made from a `blob:`, a request
to another origin - changes the policy in the same PR:
`hack/ui-preview.sh check` fails on a violation, in a page's console or
in the Controller's log, and so does `make controller-sso-test`.

## Verifying a change

1. `make dashboard-frontend-build` (both pages) and commit the built
   assets with the source - `go build` embeds them and needs no Node.js.
2. `npx oxlint src` in `dashboard/frontend`: no errors.
3. Run it for real: a node from `make local-dev-image`, a native
   `bin/dashboardd` (`-data-dir` in a scratch directory), the node added
   through the API, then every touched page in a real browser - both
   themes, zero page/console errors, zero failed requests, and each new
   action actually performed and its effect checked on the node.
   Headless Chromium with Playwright works well for this - `make
   browser-image` builds a pinned one (`hack/browser`: `docker run
   --network host -v $PWD/check.mjs:/browser/check.mjs janus-browser
   node check.mjs`) - sign in through the page, for each role the change
   concerns:

   ```js
   const ctx = await browser.newContext({
     ignoreHTTPSErrors: true, // the Controller's self-signed identity
     colorScheme: 'dark',
   })
   ```

   Passkeys need a certificate Chromium accepts (it refuses WebAuthn on
   a certificate error): launch it with
   `--ignore-certificate-errors-spki-list=<the identity's SPKI SHA-256>`
   and open `https://localhost`, then add a virtual authenticator (CDP
   `WebAuthn.addVirtualAuthenticator`).

   Look at the screenshots, not only at the absence of errors.

   `make ui-preview` (`hack/ui-preview.sh`) sets all of that up at once,
   to look at a page or a `janusctl tui` screen yourself: the Controller
   and janusd built from the tree, three `local-dev` nodes under traffic
   that comes and goes - HTTP and TCP frontends - sending their logs to
   rsyslog and Elasticsearch (edge-1 through two interfaces; edge-3 runs
   `many.cfg`, two dozen backends as a big load balancer has), a second
   account (lea's) on edge-1's page now and then and a janusctl
   following its events - the Traffic flow's Controller users and
   direct clients -, the Controller on `https://127.0.0.1:18443`
   (`ssh -N -L 18443:127.0.0.1:18443 HOST` from another machine, or
   published on one of its addresses: `UI_PREVIEW_BIND=ADDRESS
   UI_PREVIEW_HOST=NAME`, the name in its certificate - its passwords
   are fixed), its account and the `janusctl login` printed.
   `hack/ui-preview.sh reload` after a change (the binaries built again,
   the Controller and nodes restarted, their state kept; `reload ui`:
   the Controller alone, after a frontend build), `check` to walk its
   pages in every palette and mode (`hack/ui-preview/check.mjs`: axe -
   the pressed Cards/List button under the pointer too -,
   no error, the appearance, motion and the sidebar - its screenshots
   in `build/ui-preview/check`), `down` to remove it.
4. Anything the `local-dev` container can't show (dmesg, A/B slots,
   reboot, SELinux) gets checked against a real node booted from
   `build/rootfs/disk.img` under QEMU/OVMF.
5. New relays get an assertion in `hack/qemu-dashboard-test.sh`, which
   runs against a real enforcing node in `image-build.yml`. The sign-in
   screen, the account dialog and the Accounts tab's single sign-on:
   `make controller-sso-test` (a real Keycloak, `hack/browser/sso.mjs`:
   axe, no error, screenshots in `build/controller-sso-test/out`).
6. A page the docs show (`hack/browser/shots.yaml`) changed: `make
   docs-screenshots` takes the docs' screenshots again - a real
   Controller, three `local-dev` nodes - and rewrites those that
   changed; commit them with the change. `image-build.yml` reports a
   screenshot that drifted.
