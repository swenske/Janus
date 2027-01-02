# Security: refusing hostile addresses

A node built with the **security** [extension](../image-factory.md)
refuses the connections of hostile addresses before HAProxy takes them:
addresses you block, addresses of lists it fetches, and addresses it
finds hostile by itself. It observes before it blocks, and every decision
says why and until when.

It needs the **nftables** extension in the same image. Without the
security extension the image has none of it, and its calls say so.

## Why

Behind a load balancer an application no longer sees its clients'
addresses - never, when the node passes TCP through as it is. What the
application did about a client that hammers it or guesses passwords,
blocking its address, stops working: every connection comes from the
node. The extension takes that role over, on the node, where the
addresses are.

What the node sees of a client: its address, how many connections it
opens and how fast, and for HTTP its requests and their answers. It never
sees accounts or failed sign-ins inside a connection it passes through
encrypted - the application does, and says so: the node reads
[what it logs](#what-applications-log), or takes a [report](#reports).

## Modes

| Mode | What happens to a match |
|---|---|
| `off` | Nothing is looked at. A node without a policy is off. |
| `observe` | Counted and logged, never refused. What the node would block is recorded as a decision that refuses nothing. |
| `block` | Refused. |

Start with `observe`, read what it would have refused for a few days
(`janusctl security decisions`, `janusctl security status`), then switch
to `block`. A policy that names no mode observes.

## The policy

The policy is one JSON document: the mode, the addresses never refused,
the lists, the [rules by country](#by-country), what the node detects by
itself, and the applications whose logs it hears.

```json title="examples/security/policy.json"
{
  "mode": "observe",
  "allow": [
    "2001:db8:100::/48",
    "203.0.113.0/24"
  ],
  "lists": [
    {
      "name": "spamhaus-drop",
      "url": "https://www.spamhaus.org/drop/drop_v4.json",
      "cause": "reputation",
      "refresh": "24h"
    },
    {
      "name": "spamhaus-drop-v6",
      "url": "https://www.spamhaus.org/drop/drop_v6.json",
      "cause": "reputation",
      "refresh": "24h"
    },
    {
      "name": "ours",
      "url": "https://lists.example.net/collections/blocked.tsv",
      "format": "tsv",
      "field": "1",
      "cause": "abuse",
      "refresh": "10m",
      "header": {
        "name": "Authorization",
        "value": "Bearer replace-me"
      }
    },
    {
      "name": "googlebot",
      "url": "https://developers.google.com/static/crawling/ipranges/common-crawlers.json",
      "action": "allow",
      "crawler": "googlebot",
      "refresh": "24h"
    }
  ],
  "detection": {
    "connections": {
      "over": 300
    },
    "errors": {
      "over": 100
    },
    "probes": {
      "over": 20
    },
    "auth": {
      "over": 20
    },
    "reports": {
      "over": 10
    },
    "ban": [
      "10m",
      "1h",
      "24h",
      "7d"
    ],
    "forget": "7d",
    "rules": {
      "ai_bots": "block",
      "paths": {
        "/internal-only/": 10,
        "/wp-login.php": 0
      }
    }
  },
  "syslog": {
    "sources": [
      {
        "name": "nas",
        "from": [
          "192.0.2.20"
        ],
        "match": [
          "from \\[(?P<addr>[^\\]]+)\\] failed to (sign|log) in"
        ]
      }
    ]
  }
}
```

```sh
janusctl security policy check policy.json   # what is wrong with it, if anything
janusctl security policy apply policy.json   # on trial, then confirmed
janusctl security policy get                 # the saved one
janusctl security policy remove              # no policy: the module off
```

A policy is applied **on trial**, like a firewall ruleset: unless it is
confirmed within a minute over a connection opened after it was applied,
the node puts the previous one back. `janusctl` confirms by itself; a
policy that would cut you off undoes itself. The policy is saved on the
node and applied again at every boot.

| Key | What it says |
|---|---|
| `mode` | `off`, `observe` or `block`. |
| `allow` | Addresses and prefixes never refused, whatever blocks them elsewhere. |
| `lists` | Addresses fetched from elsewhere - [below](#lists). |
| `detection` | What the node finds hostile by itself - [below](#what-the-node-detects). Without it, the node detects nothing; `"detection": {}` turns every detection on with its default. |
| `table` | HAProxy's stick table: `size` (50 000 addresses) and `expire` (`"1h"`). |
| `max_decisions` | How many decisions may be in force (50 000). |

A list source's credential (`header`) is written to the node and never
read back: `policy get` shows `********` in its place, and applying a
policy that still has the mask keeps the saved value.

## Decisions

A decision is one address or prefix, what is done with it - `block` or
`allow` -, why, by whom, and until when.

```sh
janusctl security block -for 12h -note "scanning the shop" 198.51.100.7
janusctl security block 198.51.100.0/24 2001:db8:bad::/48
janusctl security allow 203.0.113.50
janusctl security unblock 198.51.100.7
janusctl security decisions
janusctl security explain 198.51.100.7
```

`explain` says what a new connection from an address gets now, and why:
the decision or the list that holds it, what HAProxy counts against it,
and its last refusals.

The node refuses to block, unless you say `-force`:

- the address your own request comes from - a slip must not lock you out;
- a prefix wider than a /16 (a /32 in IPv6).

And it never blocks, force or not: an address of the node itself, a
loopback or link-local address, an address the policy allows - take it
out of `allow` first -, or a prefix wider than a /8 (a /16 in IPv6).

Decisions are kept on the node across reboots, with what is left of
their time. In IPv6 the node's own detection blocks a /64, not one
address: a host picks its addresses inside the prefix it was given.

Decisions are each node's own: a Controller [shares them](#across-a-fleet)
across a fleet when told to.

## Lists

A list is a URL the node fetches at its own pace and reads into
addresses.

| Key | What it says |
|---|---|
| `name` | Lowercase letters, digits and dashes. |
| `url` | `https://`, or `http://`. |
| `format` | `text` (the default), `json`, `csv`, `tsv` or `crowdsec`. A list that begins with `{` or `[` is read as JSON without being told. |
| `field` | Where the address is: a key's name for JSON, a column's number (from 1) or its header's name for CSV and TSV. |
| `action` | `block` (the default), `allow`, or `observe` - counted only, in block mode too. |
| `cause` | One word that says what the list is about, shown with what it refuses. |
| `crawler` | On an allow list: the word of the `User-Agent` of the crawler whose published ranges the list is - see [crawlers that are who they say](#crawlers-that-are-who-they-say). |
| `refresh` | How often it is fetched (`"6h"`); five minutes at least. |
| `header` | A request header, for a source that wants a credential. |
| `ca_cert` | The certificate authority (PEM) of a source of your own: with it, that authority alone is trusted for this list. |
| `allow_private` | Keeps the list's private and reserved ranges. |
| `max_entries` | The most entries it may hold (100 000; a million at most): a longer list is refused whole - see [what a list costs](#what-a-list-costs). |
| `via` | How this list reaches the node, when it isn't as the policy's `fetch` says: `direct`, `proxy` or `pushed` - see [a node without Internet](#a-node-without-internet). |
| `enabled` | `false` keeps the list in the policy, unused. |

What the formats read:

- **text** - an address or a prefix first on each line; `first last` or
  `first - last` is a range; what follows a `#` or a `;` is a comment.
  FireHOL's netsets, DShield's block list and most published lists read
  as they are.
- **json** - every string that is an address or a prefix, under the key
  `field` names, or anywhere when it names none: an array, one object a
  line, or an object that holds the array - the ranges the crawlers'
  operators publish read as they are.
- **csv**, **tsv** - one column of delimited lines.
- **crowdsec** - the decisions of a CrowdSec you already run: its Local
  API's stream, as a bouncer asks it. The node takes the addresses and
  ranges it bans now.

```json
{
  "name": "crowdsec",
  "url": "https://crowdsec.example.net:8080/v1/decisions/stream?startup=true",
  "format": "crowdsec",
  "refresh": "5m",
  "header": { "name": "X-Api-Key", "value": "the bouncer's key" }
}
```

A list compressed with gzip is read as it is.

What a list can't do:

- **Block the node's own networks.** Private, loopback, link-local and
  reserved ranges are left out of a list that blocks - some published
  lists hold them (bogon lists do) -, unless the list says
  `allow_private`. An allow list keeps them.
- **Block a tenth of the Internet in one line.** A prefix wider than a
  /8 (a /16 in IPv6) is left out.
- **Empty itself by accident.** A fetch that fails, or an answer with no
  address in it - a maintenance page -, leaves the list as it was last
  fetched, says why (`janusctl security lists`), and is tried again
  sooner than the list's pace.

```sh
janusctl security lists         # entries, what was left out, matches, last fetch
janusctl security refresh       # fetch every list now
janusctl security refresh ours  # or one
```

The node fetches the lists itself, with its own resolver and its system
certificate store, unless the policy says [another
way](#a-node-without-internet). The lists are not kept across a reboot: they are
fetched again when the node starts, and block nothing until then.

### A node without Internet

A node that can't reach the lists' hosts gets them another way, which
the policy's `fetch` names - for every list, or for one with the list's
own `via`:

| `via` | How |
|---|---|
| `direct` | The node fetches the list itself (the default). |
| `proxy` | The node fetches it through an HTTP proxy. |
| `pushed` | The node asks nobody: it waits to be given the list, by the Controller or by `janusctl`. |

**Through a proxy:**

```json
{
  "fetch": {
    "via": "proxy",
    "proxy": { "url": "http://proxy.example.net:3128", "username": "janus", "password": "…" }
  }
}
```

`username` and `password` only if the proxy asks for them; the password
reads back as `********`, and applying that back keeps it, for the same
proxy and the same username. An `https://` proxy under an authority of
your own takes its `ca_cert` (PEM). The proxy resolves the lists' names,
the node doesn't have to.

**From the Controller:**

```json
{ "fetch": { "via": "pushed" } }
```

Then an admin turns on **Settings › Lists for the nodes without
Internet** on the Controller, off at first. Every half minute the
Controller asks the nodes which lists they wait for, downloads each one
once for all of them, and hands it over; the node reads and checks it as
if it had fetched it.

- **The node does the refusing.** Without the Controller it keeps the
  lists it has - until it reboots: as after a fetch of its own, nothing
  is kept across a reboot, and it waits for the next ones.
- **A copy serves for half the list's `refresh`**, so that the nodes that
  want it in turn don't each have it downloaded again. **Fetch now** on a
  node may give it that copy.
- **From public addresses only.** What to download comes from the nodes'
  policies, which a node's admin writes: the Controller refuses to be
  led into its own network, unless an admin lists the address on that
  card (`10.1.2.3`, `10.1.2.3:8080`, `10.1.2.0/24`). It goes through no
  proxy, and takes a list of 32 MiB at most.
- **Not a list with a credential.** Its `header` stays on the node, and
  the Controller never has it: the policy is refused until that list has
  its own `via`, `direct` or `proxy`.

**With `janusctl`**, from a machine that has the file - no Controller
needed, an operator's role:

```sh
curl -o drop.txt https://www.spamhaus.org/drop/drop.txt
janusctl security list-put spamhaus-drop drop.txt   # - reads the standard input
```

A list that is due and that nobody gives for ten minutes says so
(`janusctl security lists`, the node's page), and so does
`janus_security_list_error`. What the node already holds stays in use.

### What a list costs

Memory, and more while it loads than once loaded. Measured once on a
build machine, with the node's own HAProxy and nft 1.1 - orders of
magnitude, not a promise:

| | 100 000 entries | 1 000 000 entries |
|---|---|---|
| Kernel memory, single addresses | 7 MiB | 69 MiB |
| Kernel memory, prefixes | 14 MiB | 137 MiB |
| Loading prefixes: time, and memory of the loader meanwhile | about a second, 72 MiB | about ten seconds, 685 MiB |

The node keeps a list's single addresses apart from its prefixes: they
cost half the memory and load several times faster, and most long lists
are addresses. `max_entries` is 100 000 unless a list says more; a
million prefixes is more than a node of 512 MiB can load.

Refusing in the kernel is what makes a long list affordable: in the same
measurements a refused connection cost about a tenth of what it costs
HAProxy to accept and close it, and the legitimate traffic of a node
under a flood of refused connections kept its rate, where refusing in
HAProxy alone left it 40 %.

### Lists worth knowing

Each belongs to its publisher: read its terms before using it, and fetch
it no more often than they ask.

| List | What it is | Worth knowing |
|---|---|---|
| [Spamhaus DROP](https://www.spamhaus.org/blocklists/do-not-route-or-peer/) | Networks hijacked or leased by professional spam and cyber-crime operations: `drop_v4.json`, `drop_v6.json` | Very few false positives. Once a day is enough; Spamhaus asks to be credited. |
| [FireHOL level 1](https://github.com/firehol/blocklist-ipsets) | A sum of lists made for "minimum false positives" | It names the private ranges: the node leaves them out by itself. Levels 2 and 3 are more aggressive - observe them first. |
| [IPsum](https://github.com/stamparm/ipsum) | Addresses that 30 lists or more report, with how many lists name each | Its `levels/3.txt` holds those named by three lists at least. |
| [blocklist.de](https://www.blocklist.de/en/export.html) | Addresses that attacked its contributors in the last 48 hours | Short-lived by nature: fetch it often, observe it first. |
| [Team Cymru fullbogons](https://www.team-cymru.com/bogon-reference-http) | Address space nobody was given | Only for traffic from the Internet - and never more often than every 4 hours. |
| The crawlers' own ranges | [Google](https://developers.google.com/crawling/docs/crawlers-fetchers/verify-google-requests), Bing, Apple, OpenAI and others publish theirs as JSON | As `allow` lists, so a crawler you want is never caught by the detection. |

## By country

A policy can refuse countries, or keep a service for some. A rule has one
of two scopes:

| `scope` | Who refuses | What it reaches |
|---|---|---|
| `node` | The kernel, before HAProxy: the client gets no answer. | **Every service of the node at once** - all the sites, TCP passed through, whatever listens - or the `ports` the rule names. Only the node's own API is left out. |
| `frontend` | HAProxy, with the lines below: a 403, or the connection closed. | The frontends, or the host names, whose configuration asks the rule. |

Refusing in the kernel costs about a tenth of what it costs HAProxy, and
is all or nothing: on a port 443 that serves ten sites, a rule of the
node refuses all ten.

```json title="examples/security/policy-countries.json"
{
  "mode": "observe",
  "countries": {
    "rules": [
      {
        "name": "everywhere",
        "scope": "node",
        "refuse": [
          "aq",
          "bv"
        ],
        "action": "observe"
      },
      {
        "name": "files",
        "scope": "frontend",
        "only": [
          "be",
          "fr"
        ],
        "action": "observe"
      }
    ]
  }
}
```

Here two countries are refused on the whole node, and the service `files`
is for two others. Both rules only observe: each counts what it would
refuse, and starts to refuse once its `action` is `block` in a policy
whose `mode` is `block`.

| Key of a rule | What it says |
|---|---|
| `name` | Lowercase letters, digits and dashes. |
| `scope` | `node` or `frontend`. |
| `refuse`, or `only` | The countries refused, or the only ones let in: [ISO 3166-1](https://www.iso.org/iso-3166-country-codes.html) codes of two letters. |
| `ports` | Scope `node`: the TCP ports it applies to, rather than every one. |
| `every_port` | Scope `node` with `only`: says that the whole node is meant. |
| `action` | `observe` (the default) or `block`. |

- **Allowed first.** An address of `allow`, of an allow decision or of an
  allow list is let in whatever its country, and so are the private
  ranges.
- **The whole node comes before a service.** A country a rule of the node
  refuses can't be let in by another: the policy is refused when two
  rules contradict each other.
- **Only these countries, on the whole node,** would refuse the checks a
  certificate authority makes from several countries - Let's Encrypt's
  HTTP-01 - and certificates would stop renewing: such a rule needs
  `every_port`, or `ports`.
- **Behind another load balancer** the kernel sees that one's address
  only: use the scope `frontend`, which reads the client's from the PROXY
  protocol.

> [!WARNING]
> A country is where an address is thought to be used, not who uses it. A
> VPN, a mobile operator or a traveller gives the wrong one, both ways:
> this cuts noise, it doesn't authenticate anyone. Observe a rule before
> it blocks.

On the Controller, the node's page has the rules under **Apps › Security ›
Countries**: a form writes them into the policy, the node checks it, and
the page shows what changes before it is applied on trial. In a cluster
they are part of its `security.json` ([In a
cluster](#in-a-cluster)), and a service's lines part of its `haproxy.cfg`:
one version holds both, and each member fetches the addresses itself.

### Where the addresses come from

The node downloads the prefixes of the countries its rules name, and of
no other, from [ipverse's
geo-ip-blocks](https://github.com/ipverse/geo-ip-blocks) (public domain),
once a day. They follow the policy's `fetch`, for [a node without
Internet](#a-node-without-internet): through a proxy, given by the
Controller, or by `janusctl security list-put country.fr.4 FILE`. No
client's address ever leaves the node.

| Key of `countries` | What it says |
|---|---|
| `source` | Another URL, with `{country}` (the code, in lowercase) and `{family}` (4 or 6) in it: a mirror of your own. |
| `refresh` | How often (`"24h"`). |
| `via` | `direct`, `proxy` or `pushed`, when it isn't as `fetch` says. |
| `ca_cert` | The certificate authority (PEM) of a source of your own. |

Unlike the other lists, a country's addresses are kept on the node: its
rules hold from the start after a reboot, with the source out of reach,
and while HAProxy reloads.
Two weeks without news are an error (`janusctl security countries`,
`janus_security_country_error`), and the rules go on with what they have.

**What isn't known is let in by `refuse`, and refused by `only`**: an
address no country of the rule has. A rule that lets only some countries
in waits until it has the addresses of all of them, in IPv4 and in IPv6
apart, and refuses nobody until then. A country added to a rule that
already judges doesn't open it: its clients stay refused until its
addresses come.

What they cost, measured once on a build machine: two large countries,
18 400 prefixes, take 0.1 s and 13 MiB to load in the kernel, and about
5 MiB in HAProxy; four of the largest, 65 000 prefixes, 0.35 s and 34 MiB,
and 18 MiB in HAProxy. janusd itself keeps about 16 MiB for the United
States, China, Russia and Brazil in a rule of each scope, 164 000
prefixes.

### A service for some countries

The frontend asks the rule by its name, in front of the client's address:

```haproxy title="examples/security/haproxy-countries.cfg"
# A service kept for a few countries (docs/guide/security-extension.md "By
# country"): the lines marked "security" ask the node's country rule
# "files" what to do with a client. The two maps are the node's own: it
# writes them, and changes them in the running HAProxy. Applied to a real
# node by make qemu-security-countries-test.
global
    log stdout format raw local0
    stats socket /run/janus/haproxy-admin.sock mode 660 level admin
    chroot /var/empty
    uid 1000
    gid 1000

defaults
    mode http
    log global
    timeout connect 5s
    timeout client 30s
    timeout server 30s

# One host name of a frontend: the condition of the first line. Without
# it, the whole frontend.
frontend web
    bind :8080
    # security: the client's country, and what the rule "files" says of it.
    http-request set-var-fmt(txn.janus_country) "files:%[src,map_ip(/etc/haproxy/janus-security/countries.map,--)]" if { req.hdr(host),field(1,:) -i files.example.net }
    http-request set-var(txn.janus_country) var(txn.janus_country),map_beg(/etc/haproxy/janus-security/country-rules.map,pass)
    # security: counted, then refused when the rule blocks.
    http-request set-var(proc.janus_country_files) var(proc.janus_country_files,0),add(1) if { var(txn.janus_country) -m str observe refuse }
    http-request deny deny_status 403 if { var(txn.janus_country) -m str refuse }
    http-request return status 200 content-type text/plain string "ok\n"

# TCP passed as it is: the connection's country, before anything else.
# Behind the PROXY protocol, the same lines as "tcp-request session" rules
# - read once the header has given the client's address.
frontend passthrough
    mode tcp
    bind :6690
    # security
    tcp-request connection set-var-fmt(sess.janus_country) "files:%[src,map_ip(/etc/haproxy/janus-security/countries.map,--)]"
    tcp-request connection set-var(sess.janus_country) var(sess.janus_country),map_beg(/etc/haproxy/janus-security/country-rules.map,pass)
    tcp-request connection set-var(proc.janus_country_files) var(proc.janus_country_files,0),add(1) if { var(sess.janus_country) -m str observe refuse }
    tcp-request connection reject if { var(sess.janus_country) -m str refuse }
    default_backend files

backend files
    mode tcp
    server web 127.0.0.1:8080
```

- Both maps are always there, and the node keeps them: a rule taken out of
  the policy lets everyone in, and the configuration stays valid. New
  addresses reach the running HAProxy without a reload.
- A `-` in the rule's name is a `_` in the variable that counts:
  `proc.janus_country_my_rule` for the rule `my-rule`.
- Two rules in one frontend: two variables, `txn.janus_country_a` and
  `txn.janus_country_b`, and the lines twice.

```sh
janusctl security countries             # the rules, what they matched, each country's addresses
janusctl security explain 198.51.100.7  # its country, and what the rules make of it
janusctl security refresh country.fr.4  # fetch one now
```

## In HAProxy

The kernel refuses what a decision or a list blocks, whatever the port.
HAProxy has its own part: counting what each client does - what the
node's detection reads -, and refusing a blocked client where the kernel
can't tell it apart, behind a proxy that passes the client's address
(the PROXY protocol).

The node gives HAProxy one stick table, `janus_security`, and the maps
its rules read, under `/etc/haproxy/janus-security/`. They are the
node's: it writes them, your `haproxy.cfg` only uses them - with these
lines in each frontend you want protected.

```haproxy title="examples/security/haproxy.cfg"
# The security extension in a haproxy.cfg (docs/guide/security-extension.md):
# the lines marked "security" make a frontend count its clients in the
# node's janus_security table - what the node's detection reads - and
# refuse those the node blocked. The table and the maps under
# /etc/haproxy/janus-security/ are the node's own: it writes them, this
# file only uses them. Applied to a real node by make qemu-security-test.
global
    log stdout format raw local0
    stats socket /run/janus/haproxy-admin.sock mode 660 level admin
    chroot /var/empty
    uid 1000
    gid 1000
    # security: keep what each TLS client says when it greets the server,
    # for the fingerprints below.
    tune.ssl.capture-buffer-size 512

defaults
    mode http
    log global
    option httplog
    timeout connect 5s
    timeout client 30s
    timeout server 30s

frontend web
    bind :8080
    # security: count each client - an IPv4 address, an IPv6 /64 - and
    # refuse the ones the node blocked (sc2, or any counter this
    # configuration doesn't use).
    tcp-request connection track-sc2 src,ipmask(32,64) table janus_security
    tcp-request connection reject if { sc2_get_gpt0 eq 1 }
    # security: the crawlers of AI companies, while the policy blocks them.
    http-request deny deny_status 403 if { req.fhdr(user-agent),lower,map_sub_int(/etc/haproxy/janus-security/ai-bots.map,0) gt 0 }
    # security: known probes add to the client's score - by the path asked
    # for, by the User-Agent of a scanner.
    http-request sc-add-gpc(0,2) path,lower,map_beg_int(/etc/haproxy/janus-security/paths.map,0)
    http-request sc-add-gpc(0,2) req.fhdr(user-agent),lower,map_sub_int(/etc/haproxy/janus-security/agents.map,0)
    # security: a client that says it is a crawler whose ranges the policy
    # has, from an address outside them, is a fake.
    http-request set-var(txn.janus_crawler) req.fhdr(user-agent),lower,map_sub(/etc/haproxy/janus-security/crawlers.map)
    http-request sc-add-gpc(0,2) int(25) if { var(txn.janus_crawler) -m found } !{ src,map_ip(/etc/haproxy/janus-security/crawler-ranges.map),strcmp(txn.janus_crawler) eq 0 }
    # security: a refused sign-in counts against the client.
    http-after-response sc-inc-gpc(1,2) if { status 401 403 }
    default_backend app

# A frontend that ends TLS: the same lines, and the clients counted by TLS
# fingerprint too - what a client's software says when it greets the
# server, whatever address it comes from (JA3). The fingerprint is there
# only with tune.ssl.capture-buffer-size in the global section.
frontend secure
    bind :8443 ssl crt /etc/haproxy/files/certs/site.pem
    # security
    tcp-request connection track-sc2 src,ipmask(32,64) table janus_security
    tcp-request connection reject if { sc2_get_gpt0 eq 1 }
    # security: count each TLS fingerprint, refuse the ones refused (sc1,
    # or any other counter this configuration doesn't use).
    http-request set-var-fmt(txn.janus_fp) "%[ssl_fc_protocol_hello_id],%[ssl_fc_cipherlist_bin(1),be2dec(-,2)],%[ssl_fc_extlist_bin(1),be2dec(-,2)],%[ssl_fc_eclist_bin(1),be2dec(-,2)],%[ssl_fc_ecformats_bin,be2dec(-,1)]" if { ssl_fc_cipherlist_bin(1) -m found }
    http-request track-sc1 var(txn.janus_fp),digest(md5),hex,lower table janus_security_fp if { var(txn.janus_fp) -m found }
    http-request sc-inc-gpc(0,1)
    http-request deny deny_status 403 if { sc1_get_gpt0 eq 1 }
    default_backend app

# TCP passed as it is - TLS to the server itself: HAProxy sees no request,
# only the first two lines apply. With HAProxy 3.2 or later it can still
# read how the client greets the server, without ending TLS: the clients
# are counted, and refused, by that fingerprint too.
frontend passthrough
    mode tcp
    bind :6690
    option tcplog
    # security
    tcp-request connection track-sc2 src,ipmask(32,64) table janus_security
    tcp-request connection reject if { sc2_get_gpt0 eq 1 }
    # security: the fingerprint of TLS passed through (HAProxy 3.2 and later).
    tcp-request inspect-delay 5s
    tcp-request content set-var-fmt(sess.janus_fp) "%[req.ssl_cipherlist,hex],%[req.ssl_supported_groups,hex],%[req.ssl_sigalgs,hex],%[req.ssl_keyshare_groups,hex],%[req.ssl_alpn]" if { req.ssl_hello_type 1 }
    tcp-request content track-sc1 var(sess.janus_fp),digest(md5),hex,lower table janus_security_fp if { var(sess.janus_fp) -m found }
    tcp-request content sc-inc-gpc(0,1) if { var(sess.janus_fp) -m found }
    tcp-request content reject if { sc1_get_gpt0 eq 1 }
    # Not the extension's, and worth having beside it: only the clients
    # that ask for the service by its name get through - a scanner comes
    # by address.
    tcp-request content reject if { req.ssl_hello_type 1 } !{ req.ssl_sni -i files.example.net }
    tcp-request content accept if { req.ssl_hello_type 1 }
    default_backend files

# One port for two kinds of service - TLS passed through for one name,
# ended here for the others: the TCP frontend hands those clients to the
# HTTP one, with their address in a PROXY protocol header. A frontend that
# gets its clients that way - from a frontend of this file as here, or
# from a load balancer in front of the node - takes the two lines as
# "tcp-request session" rules: a "tcp-request connection" rule is read
# before the header, when the only address there is the proxy's, and
# counts nobody. The frontend in front has none of the lines: its clients
# are counted behind it, and would be counted twice.
frontend shared
    mode tcp
    bind :443
    option tcplog
    tcp-request inspect-delay 5s
    tcp-request content accept if { req.ssl_hello_type 1 }
    use_backend files if { req.ssl_sni -i files.example.net }
    default_backend to_sites

frontend sites
    bind abns@sites accept-proxy ssl crt /etc/haproxy/files/certs/site.pem
    # security: behind the PROXY protocol, as session rules - read once
    # the header has given the client's address.
    tcp-request session track-sc2 src,ipmask(32,64) table janus_security
    tcp-request session reject if { sc2_get_gpt0 eq 1 }
    # security: known probes add to the client's score - by the path asked
    # for, by the User-Agent of a scanner.
    http-request sc-add-gpc(0,2) path,lower,map_beg_int(/etc/haproxy/janus-security/paths.map,0)
    http-request sc-add-gpc(0,2) req.fhdr(user-agent),lower,map_sub_int(/etc/haproxy/janus-security/agents.map,0)
    default_backend app

backend to_sites
    mode tcp
    server sites abns@sites send-proxy-v2

backend app
    server app1 192.0.2.10:8080 check

backend files
    mode tcp
    server nas 192.0.2.20:6690 check
```

`janusctl security status` names the frontends that track the table and
those that don't: nothing a frontend without the lines sees is detected.
The kernel still refuses, there too, what a decision or a list blocks.

> [!WARNING]
> A configuration that uses the table is valid only on a node with the
> extension. Take the lines out of `haproxy.cfg` **before** a node gets an
> image without it - another schematic, a release from before the
> extension: HAProxy can't load a configuration that names a table it
> doesn't have. A node with a saved policy refuses to go back to a
> release that doesn't know it; a node with the lines and no policy has
> nothing that stops it.

### Behind the PROXY protocol

A frontend may get its clients from a proxy that passes their address in
a PROXY protocol header - `accept-proxy` on its `bind` line, or a
`tcp-request connection expect-proxy` rule: a load balancer in front of
the node, or a TCP frontend of the same file that splits one port between
services, as `shared` does above for `sites`. HAProxy reads that header
**after** the frontend's `tcp-request connection` rules. The two first
lines, written as the other frontends have them, then see the proxy's
address and never the client's: every client counts as the proxy - or
nobody is counted at all, when the proxy is a frontend of the same file.

There, write them as `tcp-request session` rules - the `http-request`
lines stay as they are:

```haproxy
tcp-request session track-sc2 src,ipmask(32,64) table janus_security
tcp-request session reject if { sc2_get_gpt0 eq 1 }
```

They are read once the header has given the client's address, and count
and refuse the client itself. Three things follow:

- **The frontend in front takes none of the lines.** Its clients are
  counted behind it; with the lines in both, each connection counts
  twice. `janusctl security status` lists it as not tracked: what it
  hands to the frontend behind is counted there, what it passes
  elsewhere - TLS passed through to a server - isn't.
- **The kernel doesn't know these clients**: it sees the proxy. When the
  proxy is another machine, a blocked client is refused by the `reject`
  line alone, at the cost of a connection HAProxy accepts first - and the
  proxy's own address belongs in the policy's `allow`: nothing its
  clients do, and no list, should ever close the node to it.
- **A name can be left out.** With TLS ended on that frontend, a
  condition on the name the client asked for keeps a site's clients out
  of the table altogether:
  `... table janus_security unless { ssl_fc_sni -i private.example.net }`.

## What the node detects

With a `detection` section, the node reads every few seconds what
HAProxy counted for each client of the protected frontends, and blocks
the addresses over a threshold.

The section is what turns detection on - an empty one, `"detection": {}`,
runs every detection below with its default. A policy that observes or
blocks without it, and without a list that blocks or observes, finds
nothing by itself: the node accepts it and says so when the policy is
checked or applied - only the decisions made by hand or shared by the
fleet apply then.

| Detection | What is counted | Default |
|---|---|---|
| `connections` | New connections from one address within 10 seconds | 300 |
| `errors` | Requests of one address answered 4xx within 10 seconds | 100 |
| `probes` | The score of its known probes within a minute | 20 |
| `auth` | Sign-ins refused to it (answers 401 and 403) within a minute | 20 |
| `reports` | The weight [reported](#reports) against it within 10 minutes | 10 |

`{"over": N}` changes a threshold, `{"off": true}` turns a detection
off.

An address over a threshold is blocked for the first duration of `ban`;
if it comes back after that, for the next one, and so on - ten minutes,
an hour, a day, a week by default. The node forgets an address's past
blocks after `forget`. In `observe` mode the same decisions are
recorded, marked as what the node *would* block, and nothing is refused.

An address the policy allows is never blocked by the detection.

Unblocking an address the node blocked forgives it for a minute and a
half: what HAProxy still counts against it - its counts are over the last
ten seconds and the last minute - doesn't block it again at the next
look. If it goes on, it is blocked again after that, for longer.

What HAProxy counts against a client starts again when HAProxy is
reloaded - a configuration applied, a certificate renewed, a policy
whose rules changed or that starts or stops denying the AI crawlers,
which reloads it a moment after the apply has
returned: a client on its way to a threshold gets a fresh count, over
ten seconds or a minute. What the node already refuses is not
forgotten: decisions are the node's, kept in the kernel and on its disk.

> [!NOTE]
> `probes` and `auth` need HAProxy 3.2 or later: an older HAProxy counts
> them, but doesn't let the node read the counts. `connections` and
> `errors` work with every HAProxy a node can run. `policy check` says so
> on a node it concerns.

### Known probes

The image ships the paths only a scanner asks for - `/.env`, `/.git/`,
`/vendor/phpunit/`, a router's `/cgi-bin/luci` - and the names scanning
tools give themselves in `User-Agent` - sqlmap, nuclei, nikto. A request
for one adds its weight to its address's score: 5 for what no visitor
ever asks for, 3 for what a site may legitimately serve.

`detection.rules` adds your own and changes the image's:

- `paths` - request paths and their weight; a path that begins with a
  key matches. A weight of 0 takes a key out: `"/wp-login.php": 0` on a
  node that serves a WordPress.
- `agents` - parts of `User-Agent` values, in lowercase, and their
  weight.
- `builtin: false` leaves the image's rules out.

### AI crawlers

The crawlers of AI companies that name themselves - GPTBot, ClaudeBot,
CCBot, Bytespider and the others - are **denied by default** (403) on
the frontends that have the line for it. `detection.rules.ai_bots` says
otherwise: `"score"` counts each of their requests as a probe, `"allow"`
lets them in. The [ai.robots.txt](https://github.com/ai-robots-txt/ai.robots.txt)
project keeps the reference list of these names.

They are denied only while the mode is `block`. A policy that observes
lets them in and doesn't count them: the 403 is HAProxy's own answer, no
decision of the node stands behind it to record. The line reads a list
of names the node fills while it blocks, and HAProxy reads that list
when it starts: going to `block` or leaving it reloads HAProxy a moment
after the policy is applied.

A crawler that doesn't name itself is not caught by this: it is a client
like another, and the other detections apply to it.

### Crawlers that are who they say

The search engines and several AI companies publish the addresses their
crawlers come from. An allow list of those ranges that names the
crawler - `"crawler": "googlebot"`, the word its `User-Agent` holds - does
two things: the real crawler is never caught by the detection, and a
client that says it is Googlebot from **another** address adds 25 to its
probe score at each request, on the frontends that have the lines for it.
A fake is blocked within seconds with the default threshold.

Nobody is told a fake before the crawler's ranges are known: after a
boot, until its list is fetched.

## Fingerprints

An address is easy to change; the software behind it less so. When a TLS
client greets a server it says which ciphers it offers, in which order,
with which extensions: a **fingerprint** of the program, the same from
every address it uses. A frontend with the lines for it (above) counts
its clients by fingerprint in a second table, `janus_security_fp`, and
refuses the fingerprints you refuse:

```sh
janusctl security fingerprints                    # the busiest first
janusctl security fingerprint-block -for 7d -note "the scraper of last night" 7587a1ac9a4f17b4e4e5fe226716f4df
janusctl security fingerprint-unblock 7587a1ac9a4f17b4e4e5fe226716f4df
```

- On a frontend that **ends TLS**, the fingerprint is JA3's: the MD5 of
  the ClientHello's version, ciphers, extensions, curves and point
  formats, comparable with the JA3 values published elsewhere. It needs
  `tune.ssl.capture-buffer-size` in the `global` section - HAProxy keeps
  nothing of a ClientHello otherwise.
- On **TCP passed through**, HAProxy 3.2 and later read the ClientHello
  without ending TLS. The fingerprint is then the node's own digest of
  what HAProxy shows of it - ciphers, groups, signature algorithms, key
  shares, ALPN: as stable, and not comparable with JA3.

What a fingerprint is good for, and what it isn't:

- It names a **program**, not a person: every Firefox of one version
  shares one. Refuse the fingerprint of a tool that has no business with
  the site - not a browser's.
- A scanner that changes address at every request keeps its fingerprint:
  one refusal covers them all.
- Browsers that shuffle their ClientHello on purpose (Chrome does, for
  its extensions) show many JA3 values: what is stable is the tools'.
  JA4, which sorts the lists to stay the same there, isn't computed:
  HAProxy sorts nothing without Lua, and a node's HAProxy is built
  without it.
- A client that imitates a browser's ClientHello has the browser's
  fingerprint. It is one signal among the others.

> [!TIP]
> On TCP passed through, HAProxy can also read the **name** the client
> asks for (the SNI) without ending TLS, with or without the extension.
> Refusing the clients that don't ask for the service by its name - one
> line of the example above - turns away most scanners: they come by
> address.

A refused fingerprint is refused by HAProxy on the frontends that track
fingerprints - 403 on a frontend that ends TLS, the connection closed on
TCP passed through. The kernel's rules know addresses only.

## Reports

What the node can't see - a sign-in an application refused inside an
encrypted connection - the application, or whoever reads its logs, can
report:

```sh
janusctl security report -cause auth -note "3 failed sign-ins on the NAS" 198.51.100.7
```

Each report adds its weight (1 unless `-weight` says more) to what is
held against the address; over the `reports` threshold within 10
minutes, the address is blocked like any other detection, with the
report's cause and note. A report needs the operator role
(`SecurityService/SecurityReport`).

The node reports against itself, too: an address that sends a wrong
pairing code to a node waiting to be adopted weighs five each time.

## What applications log

An application that refuses a sign-in usually logs it, and most can send
their logs by syslog. Name the application in the policy's `syslog`
section, point its log sending at the node, and each line that says a
sign-in was refused is held against the client that made it - as a
[report](#reports) is, without anyone reading the logs.

```json
"syslog": {
  "listen": ":5514",
  "sources": [
    {
      "name": "nas",
      "from": ["192.0.2.20"],
      "match": ["from \\[(?P<addr>[^\\]]+)\\] failed to (sign|log) in"],
      "weight": 1,
      "within": "60s"
    }
  ]
}
```

| Key | |
|---|---|
| `listen` | where the node takes syslog, over UDP and TCP both: `:5514` when left out. A port above 1023; with an address of the node's, only there - the one that faces the applications. An address the node doesn't hold is accepted, as HAProxy's binds are (a virtual IP comes and goes): nothing arrives there until the node has it |
| `from` | the application's addresses and prefixes, as the node sees them. A line from anywhere else is not read |
| `match` | regular expressions ([RE2 syntax](https://github.com/google/re2/wiki/Syntax)): a line one of them matches is a refused sign-in. A group named `addr` gives the client's address, when the line holds it |
| `cause` | what a block made of these lines says: `auth` |
| `weight` | what one line adds to what is reported against the client: 1. The threshold is `detection.reports` - more than 10 within 10 minutes |
| `within` | how young a client's connection must be for a line that names nobody to be held against it: `60s` |
| `alert_only` | `true`: an event for each line held against a client, and nothing more |

The example reads a line such as `User [bob] from [192.0.2.10] failed to
sign in to [Drive] via [password] due to authorization failure`. The
whole line is matched, its syslog header included, in the old format
(RFC 3164) or the new one (RFC 5424); over TCP, lines ended by a line
feed or counted by their length. A line is read up to 2 KiB, a source up
to 200 lines a second. Up to 16 sources, 16 patterns each.

### Which client a line is held against

- **The line names its client** - the application sees its clients'
  addresses: HTTP behind the node with `X-Forwarded-For`, the PROXY
  protocol. That address, if the node saw it: it has an entry in the
  [stick table](#in-haproxy), so it came through a frontend that counts
  its clients, within the table's expiry. An address the node never saw
  is not believed - a line can't have the node block someone who never
  came.
- **The line names the node, or nobody** - on TCP passed through the
  application sees one client, the node. The node then looks at who is
  connected to that application right when the line arrives: the
  clients with a connection, through HAProxy, to a server at the address
  the line came from, begun within `within`. One client: the line is
  held against it. Several: against nobody. None: nothing.

A sign-in is refused soon after a client connects, which is what
`within` relies on: the clients connected for an hour are not suspects,
and an attacker that tries passwords one connection after the other is
alone each time. It has limits, and the node doesn't guess past them:

- the application must be a `server` of the node's HAProxy, at the
  address its lines come from;
- a sign-in refused on a connection older than `within` - a page left
  open, then a wrong password - is held against nobody;
- the client must still be connected when the line reaches the node: one
  that leaves the instant it is refused may be gone by then, and its
  line is held against nobody (`no client`, in the status). Browsers and
  sync clients keep their connection; a script that opens one for each
  try may not;
- while several new clients reach the application at once, its lines
  are held against nobody: `ambiguous`, in the status. The node's own
  [detection](#what-the-node-detects) still counts each of them.

`janusctl security status` shows, for each source, the lines read, the
ones a pattern matched, and what became of those: held against a client,
several clients, no client. A source whose lines never match has a
pattern to fix; one whose matches find no client has no server at the
sender's address, or no frontend that counts its clients.

### Who may send

Only the senders a source names are read, and the daemon that listens
runs in a domain of its own: it hands the node an address and a time,
never the line - lines name accounts, and none is kept. Over UDP a
sender's address can be forged by a machine on the application's own
network: prefer TCP where the application offers it, give `listen` the
address that faces the applications, and remember what a forged line
can do at most - add to what is held against a client the node itself
saw connect just then. TLS is not read. With a
[firewall](../firewall.md) ruleset on the node, open the port to the
applications.

## Across a fleet

An address that hammers one node tries the next one a moment later. A
Controller can pass each node's blocks on to the others, so that all of
them refuse it first. It is off until an admin turns it on:

```sh
curl -X PUT https://controller.example/api/security-sharing \
  -H "Authorization: Bearer $JANUS_TOKEN" \
  -d '{"enabled": true, "scope": "fleet", "lend": "15m"}'
```

| Setting | What it says |
|---|---|
| `enabled` | Whether blocks are shared. |
| `scope` | `fleet` (the default): every node that has the extension. `cluster`: the other members of the node's cluster only. |
| `lend` | How long a shared block lasts on the nodes that receive it before it must be renewed (`"15m"`; a minute at least). |
| `per_node_per_hour` | The most new blocks one node may give the others in an hour (100). |
| `manual`, `detected` | `false` leaves out the blocks operators made, or those the nodes' own detection made. Both are shared otherwise. |

How it works, and what it never does:

- **A shared block is lent, not given.** It lasts `lend` on the nodes
  that receive it and is renewed while the node that decided it still
  holds it. Unblocked there, or over, it lapses everywhere within `lend`
  by itself. No node is ever told to unblock: a Controller that goes away
  leaves nothing stuck.
- **A received block is never passed on again.** It is recorded as the
  fleet's, with the name of the node it comes from, its cause and its
  note (`janusctl security decisions`, `security explain`).
- **A node that goes wrong can't have the fleet refuse the world**: past
  `per_node_per_hour` new blocks in an hour, the rest of its blocks stay
  its own until the hour has passed.
- **A node keeps its own rules.** It refuses to block what its policy
  allows, its own addresses, and the Controller's address without force:
  such a block is not recorded there, and the Controller says so
  (`GET /api/security-sharing`, each node's `error`).
- A node that only observes gives nothing - it blocks nothing - and
  records what it receives.

`GET /api/security-sharing` shows the settings and, for each node,
whether it has the extension, how many blocks it gives and how many it
holds from the others.

On the Controller's page, the **Blocks shared across the fleet** card
of the Nodes tab is the same: an admin turns the sharing on, chooses who
receives a node's blocks, how long a block is lent, the hourly bound and
which blocks are shared; every account with a role over the whole fleet
sees, node by node, what it gives, what it holds from the others, what
was held back and why a block was refused there.

## In a cluster

A [cluster](clusters.md#the-security-policy) can manage the policy:
every member runs the same one, locked there, and a member that joins
gets it with the rest of the cluster's configuration. A list's
credential isn't in the cluster's version - it reads `********` there -:
the cluster keeps it apart and sends it with the policy, as it does the
password of the lists' proxy.

On a member of such a cluster, applying a policy is refused with the
cluster's name; checking one, blocking and unblocking addresses,
refusing fingerprints and fetching a list stay the node's own.

## How it refuses

- **In the kernel, before HAProxy.** A table of the node's own,
  `janus_security`, beside your [firewall](../firewall.md) ruleset:
  applying a ruleset leaves it in place, and a ruleset can't use its
  name.
- **Only a connection being opened.** The rules judge a TCP SYN and
  nothing else: what the node itself opened towards a blocked address -
  a backend, a list's host - keeps working, without connection tracking.
  A connection established before its address was blocked is not cut.
- **Never the node's own API.** Ports 9505 and 9506 are not judged:
  their callers prove who they are, and a wrong list must not cut a node
  from its operators.
- **Allowed first.** The policy's `allow`, the allow decisions and the
  allow lists leave before anything can refuse them - and so do the
  node's own addresses.

A rescue volume (`janusctl image rescue-volume -skip-firewall`) that tells the node
to skip its firewall ruleset skips the security rules too, for that
boot: they are loaded when the rescue window closes.

## Metrics, events and logs

The node's [exporter](../metrics.md) reports the mode, the decisions in
force, what was refused - by decisions, by lists, by country -, each
list's size, matches and last fetch, each rule by country's matches, and the refused sign-ins the applications logged
(`janus_security_*`).

Every decision made, revoked or ended is an event of the node
(`security.decided`, `security.detected`, `security.revoked`,
`security.expired`), and so is a policy on trial, confirmed or reverted.
What became of an application's lines is one too (`security.heard`, once
a minute for each source and each outcome). They follow the node's
events wherever its
[logs are forwarded](log-forwarding.md). The kernel logs a sample of the
refusals - ten a second at most -, which `janusctl security status`
shows as the last matches.

## From the Controller

On a node's page, **Apps › Security** - listed only for a node whose
image has the extension - shows the mode, what was refused, and seven
tabs:

- **Decisions** - the decisions in force, filtered by what they do or by
  any text. **Block an address…** and **Allow an address…** take one or
  several addresses and prefixes, a duration (an hour, twelve, seven
  days, or until unblocked) and a note; **Unblock…** ends a decision.
  The page's requests reach the node from the Controller's address: when
  the node refuses a block unless forced - that address, a very wide
  prefix -, the page shows its sentence and offers **Block anyway**.
  **Why?** on a row, or **Explain an address**, says what a new
  connection from an address gets now.
- **Lists** - each list's prefixes, what was left out, its matches, its
  last fetch and the failure if any; **Fetch now** for one, **Fetch all
  now** for all.
- **Frontends** - the frontends that track the table and those that
  don't, and the [lines to add](#in-haproxy), to copy.
- **Last matches** - the sample of refusals the kernel logged.
  [Where an address comes from](#where-an-address-comes-from) is shown
  there and under Decisions once an admin turns it on.
- **Fingerprints** - the [TLS fingerprints](#fingerprints) HAProxy
  counted, the busiest first, each to copy. **Refuse…** takes a duration
  and a note, **Let in again** ends a refusal, **Refuse a fingerprint…**
  one published elsewhere. While no frontend has the lines that count
  them, the tab says so and shows the lines.
- **Applications** - what the node heard by
  [syslog](#what-applications-log): where it listens, or why it doesn't;
  the lines of senders no source names; and for each source the lines
  read, those a pattern matched, and what became of them - held against
  a client, several clients, no client -, the lines dropped, the last
  line and the last match. Under the table, what a source's counts say
  there is to look at: lines read and none matched - a pattern to fix,
  unless nobody was refused yet -, matches that found no client - no
  server at the sender's address, or no frontend that counts its
  clients. There is nothing to act on here: the fix is the policy's, or
  HAProxy's configuration's.
- **Policy** - the policy as JSON: **Check** has the node say what is
  wrong with it, **Apply…** applies it on trial and the Controller
  confirms it over a new connection - it tells you if it couldn't -,
  **Remove the policy…** turns the module off. A policy left on trial
  elsewhere (`-no-confirm`) shows a banner with its countdown and
  **Confirm now**.

Reading takes a reader's permission on the node, blocking, unblocking,
refusing a fingerprint and fetching a list an operator's, the policy an
admin's. A decision made from the page names the Controller account
that asked for it.

On a member of a [cluster](clusters.md) that manages the security
policy, the **Policy** tab says the policy is the cluster's, with a link
to it, and offers neither **Apply…** nor **Remove the policy…** - the
node would refuse them. **Check** stays, to try a policy on a member
before making it a version. What a node decides by itself stays its own
there too: its decisions, the fingerprints it refuses, **Fetch now**.

The cluster's page is where its policy changes: a version's
`security.json`, edited and applied under **Configuration** like its
other files, with **Security** among what the cluster manages. A version
never holds a list's credential - write `"********"` as its header's
value. Under the version, **Security lists' credentials** names each
list that takes one, *held* or *missing*: an admin types it in a
write-only field and **Give**s it - **Replace** for one the cluster
holds already, sent at once to the members that run the cluster's
version -, or **Take away…** what it holds. An apply whose policy asks
for a credential the cluster doesn't have stops before any member is
touched, and the page says which list.

### Where an address comes from

An admin can have these pages say which **country** and which **network
operator** an address belongs to: **Settings › Country and operator of
addresses**, off at first. It shows, it refuses nothing.

Decisions, Last matches and **Explain an address** then name both, and
Last matches starts with a summary: the countries and the operators with
the most matches.

- **The Controller does it all.** It downloads two databases and looks
  addresses up itself: no address is sent anywhere, and the nodes -
  whatever their release - have nothing to fetch and nothing to hold.
  `janusctl` asks the nodes, so it doesn't show them.
- **The databases are [DB-IP](https://db-ip.com)'s Lite ones** (CC BY
  4.0), made again each month; about 10 MB in all to download. The last
  good ones stay in use when a download fails, and the card says why it
  did. Backups leave them out: a restored Controller fetches them again.
- **A Controller without Internet** reads them from a mirror of yours:
  the card's **Where the databases come from** takes any http(s) address
  of a MaxMind DB file, plain or gzip, `{month}` standing for the month
  (`2027-01`).
- **It is approximate.** A VPN, a mobile network or a cloud provider puts
  an address in a country its user isn't in. A prefix is shown where its
  first address belongs.

The same over the API, with an admin's token for the settings:

```sh
curl -X PUT https://controller.example/api/geo \
  -H "Authorization: Bearer $JANUS_TOKEN" \
  -H 'Content-Type: application/json' -d '{"enabled": true}'
curl -H "Authorization: Bearer $JANUS_TOKEN" \
  'https://controller.example/api/geo/lookup?addresses=198.51.100.7'
```

## The API

`SecurityService`, in the node's [API](../private-cloud/api-reference.md):
reading the status, the decisions and the policy is a reader's; blocking,
unblocking, reporting, refreshing and giving a list an operator's; the policy an
admin's.
