# WAF: judging requests before they go on

A node built with the **waf** [extension](../image-factory.md) has the
requests you choose judged by the
[OWASP Core Rule Set](https://coreruleset.org/) before HAProxy lets them
on to your servers: SQL injection, cross-site scripting, path traversal,
known scanners. It detects before it blocks, and it inspects the paths
worth it rather than every request.

Without the extension the image has none of it, and its calls say so.

## What it is, and what it costs

The engine is [Coraza](https://coraza.io/), run by
[coraza-spoa](https://github.com/corazawaf/coraza-spoa) beside HAProxy,
which hands it a request through its SPOE filter and waits for its
verdict. The node keeps the **policy** - what is inspected, how strictly,
what happens when the engine doesn't answer - and writes from it what the
engine and HAProxy read. A frontend takes a few fixed lines; everything
that changes is the policy's.

Judging a request is work: the rule set is hundreds of regular
expressions.

| Measured on one processor core | |
|---|---|
| A `GET` | about 3 ms of the engine's processor |
| A `POST` with a 2 KiB body | 20 to 30 ms |
| Requests a second, a core | a few hundred `GET`, a few tens of `POST` |
| HAProxy alone, the same core | tens of thousands |
| The engine's memory | 60 to 85 MiB |

So a policy names what is worth it - a sign-in form, an administration
area, an API that takes what users type - and leaves the rest alone: a
request the policy doesn't name never reaches the engine, and costs
nothing. Inspecting every request of a busy site makes the engine the
node's limit; the node says so when a policy asks for it.

## Modes

| Mode | What happens |
|---|---|
| `off` | Nothing is sent to the engine, which is stopped. The policy is kept. |
| `detect` | The requests the policy names are judged and what the engine finds is logged; none is refused. **A new policy starts here.** |
| `block` | A request the engine refuses gets a 403. |

Run a policy in `detect` on real traffic before `block`: the rule set
refuses some of what applications legitimately do, and the engine's log
says which rule would have refused what.

## The policy

One JSON document.

```json title="examples/waf/policy.json"
{
  "mode": "detect",
  "inspect": {
    "paths": [
      "/admin",
      "/login"
    ]
  },
  "paranoia": 1,
  "threshold": 5,
  "on_error": "pass",
  "exclude": [
    920350
  ]
}
```

| Key | |
|---|---|
| `mode` | `off`, `detect` (when left out) or `block` |
| `inspect.paths` | the beginnings of the paths that are judged. None: every path |
| `inspect.methods` | the methods that are judged (`POST`, `PUT`...). None: every method. With paths too, a request must match both |
| `paranoia` | the rule set's paranoia level, 1 (when left out) to 4: a higher level catches more, and refuses more that was legitimate |
| `threshold` | the anomaly score from which a request is refused: 5 when left out - one critical match. Each rule that matches adds to a request's score |
| `on_error` | what an inspected request gets when the engine doesn't answer: `pass` (when left out) - it goes on, uninspected - or `deny` - a 503 |
| `exclude` | rules taken out, by their number: the ones that refuse what your application legitimately does (the engine's log names them) |
| `directives` | rules of your own, in the engine's language ([SecLang](https://coraza.io/docs/seclang/)), one a line, read after the rule set |

```sh
janusctl haproxy waf check policy.json   # what is wrong with it, if anything
janusctl haproxy waf apply policy.json   # saved, given to the engine and to HAProxy
janusctl haproxy waf get                 # the saved one
janusctl haproxy waf remove              # no policy: nothing inspected
janusctl haproxy waf status
janusctl haproxy waf matches             # what the engine matched, by request
```

A policy is checked before anything changes, its rules **by the engine
itself**: a directive it can't read is refused in its words, and the
policy in force stays. The node sets a few things itself and refuses them
in `directives`: whether the engine refuses (`SecRuleEngine` - the mode
says), and where it reads and writes (`Include`, `SecAuditLog`,
`SecDataDir`...) - on a node it reads one file and writes none.

Applying a policy reloads HAProxy only when what HAProxy reads of it
changed - what is inspected, the mode going to or from `off`, `on_error`.
A change of rules, paranoia or threshold is the engine's alone: it reads
it in place.

The policy is saved on the node's STATE partition and survives reboots
and updates.

## In HAProxy

A frontend is protected once its section has these lines - `janusctl
haproxy waf lines` prints them as they read on the node:

```haproxy title="examples/waf/haproxy.cfg"
# The waf extension in a haproxy.cfg (docs/guide/waf-extension.md): the
# lines marked "waf" have a frontend's requests judged - the ones the
# policy names - before they go on. The file the filter names and the
# backend that reaches the engine are the node's own: it writes them,
# this file only uses them. Applied to a real node by make qemu-waf-test.
global
    log stdout format raw local0
    stats socket /run/janus/haproxy-admin.sock mode 660 level admin
    chroot /var/empty
    uid 1000
    gid 1000

defaults
    mode http
    log global
    option httplog
    timeout connect 5s
    timeout client 30s
    timeout server 30s

frontend web
    bind :8080
    # waf: the requests the policy names are judged before they go on
    # (their bodies too, up to what HAProxy buffers).
    option http-buffer-request
    filter spoe engine coraza config /etc/haproxy/janus-waf.spoe
    # waf: counted - what is refused on the engine's verdict, and what the
    # engine didn't judge in time.
    http-request set-var(proc.janus_waf_refused) var(proc.janus_waf_refused),add(1) if { var(txn.coraza.action) -m str deny }
    http-request set-var(proc.janus_waf_unjudged) var(proc.janus_waf_unjudged),add(1) if { var(txn.coraza.error) -m int gt 0 }
    http-request deny deny_status 403 if { var(txn.coraza.action) -m str deny }
    # waf: a request the engine couldn't judge is refused when the policy
    # says so (on_error).
    http-request deny deny_status 503 if { var(txn.coraza.error) -m int gt 0 } { var(proc.janus_waf_closed) -m int gt 0 }
    default_backend app

# With the security extension too: what the engine holds against a
# request counts against its client, and the node then refuses that
# client by itself - in the kernel, before it costs the engine anything.
# The score is added before the request is refused: a refusal ends the
# rules.
frontend scored
    bind :8081
    # security
    tcp-request connection track-sc2 src,ipmask(32,64) table janus_security
    tcp-request connection reject if { sc2_get_gpt0 eq 1 }
    # security: what the waf holds against a request adds to its client's
    # score, as a known probe does.
    http-request sc-add-gpc(0,2) var(txn.coraza.anomaly_score) if { var(txn.coraza.anomaly_score) -m int gt 0 }
    # waf: the requests the policy names are judged before they go on
    # (their bodies too, up to what HAProxy buffers).
    option http-buffer-request
    filter spoe engine coraza config /etc/haproxy/janus-waf.spoe
    # waf: counted - what is refused on the engine's verdict, and what the
    # engine didn't judge in time.
    http-request set-var(proc.janus_waf_refused) var(proc.janus_waf_refused),add(1) if { var(txn.coraza.action) -m str deny }
    http-request set-var(proc.janus_waf_unjudged) var(proc.janus_waf_unjudged),add(1) if { var(txn.coraza.error) -m int gt 0 }
    http-request deny deny_status 403 if { var(txn.coraza.action) -m str deny }
    # waf: a request the engine couldn't judge is refused when the policy
    # says so (on_error).
    http-request deny deny_status 503 if { var(txn.coraza.error) -m int gt 0 } { var(proc.janus_waf_closed) -m int gt 0 }
    default_backend app

backend app
    server app1 192.0.2.10:8080 check
```

The lines are the same whatever the policy says. The file the filter
names (`janus-waf.spoe`) and the backend that reaches the engine
(`janus_waf`) are the node's: it writes them again at every start and
check of HAProxy, with the paths and methods of the policy in force. A
frontend without the lines is never inspected; `janusctl haproxy waf
status` lists the frontends that have them and the HTTP ones that don't.

A request is judged **before** the frontend's own `http-request` rules
run. What the engine says is in variables those rules can read:

| Variable | |
|---|---|
| `txn.coraza.action` | `deny` when the engine refuses the request (block mode) |
| `txn.coraza.anomaly_score` | the request's score, in detect mode too: 0 for a request nothing matched |
| `txn.coraza.error` | set when the engine didn't answer |
| `txn.coraza.id` | the engine's identifier for the request, as its log has it |

## What it doesn't see

- **Bodies beyond HAProxy's buffer.** With `option http-buffer-request`
  the engine gets a request's body up to `tune.bufsize` - 16 kB unless
  your `global` section says otherwise. A longer body is judged on its
  beginning. A well-formed body cut there - a long JSON document, a
  multipart upload - can be refused as malformed: take the paths that
  receive large bodies out of `inspect.paths`, or the rule out
  (`exclude`), after seeing it in detect mode.
- **Responses.** Only requests are judged.
- **What isn't HTTP.** TCP passed through as it is has no request to
  judge: the [security extension](security-extension.md) is what counts
  its clients.

## When the engine doesn't answer

HAProxy checks the engine every second. While it is down, an inspected
request isn't kept waiting: it goes on at once (`on_error: pass`), or is
refused with a 503 (`on_error: deny`). Requests the policy doesn't name
are never affected. An engine slower than half a second on one request is
treated the same way, for that request.

Under more requests than it can judge the engine falls behind, and that
is what happens: with `pass` the excess goes on uninspected, with `deny`
it is refused. Choose `deny` only for paths where an uninspected request
is worse than a refused one - and keep what is inspected small.

> [!WARNING]
> With `pass`, a client that sends more than the engine can judge gets
> its requests through, attacks among them. On a node with two
> processors, forty connections posting 2 KiB bodies to an inspected path
> were enough in our lab: most injections sent meanwhile were answered
> 200. With `deny` the same load got a 503 for every request, and nothing
> through. `pass` keeps a site up when its engine fails; it is not a
> defence against someone who aims at the engine.

The node counts the inspected requests that got no verdict - **not
judged**, in `janusctl haproxy waf status`, on the node's page and in
`janus_waf_unjudged_requests_total` - and the example alert rules have
one for it. HAProxy counts them itself, with the requests it refuses on
the engine's verdict: the engine logs a verdict whether HAProxy still
waited for it or not, so in `janusctl haproxy waf matches` a request
marked *refused* was refused by the engine, and got its 403 only where
the verdict came in time. While that count grows, read the list with it
in mind.

The count comes from the frontend's lines. A frontend that has the lines
of an earlier release is still protected, and counts nothing: the status
names it - take the lines again.

It is within a few percent of what happened, not exact: two of HAProxy's
threads counting at once lose one now and then - about one in a hundred
under heavy load in our lab -, a reload of HAProxy under load loses what
the process it replaces counts while it finishes, and a request still
waiting for a verdict when its client gives up is counted too. What
HAProxy refused on the engine's verdict is counted exactly.

## With the security extension

The engine judges requests; it doesn't remember clients. The
[security extension](security-extension.md) does: with the line the
example's `scored` frontend has, what the engine holds against a request
adds to its client's score - a request with one critical match counts
for five - and a client over the security policy's `probes` threshold is
refused **in the kernel**, before it costs the engine anything more.

It works in detect mode too: the engine refuses nothing, and whoever
keeps tripping it is blocked all the same - a careful way to start.

## What the engine matched

The node keeps the last rules the engine matched - two thousand of them,
since its daemon started - and gathers them by request: who asked, what,
the rules that found something, and what became of it.

```sh
janusctl haproxy waf matches             # by request, the newest first
janusctl haproxy waf matches -rules      # the rules, the one that matched most first
janusctl haproxy waf matches -rule 942100   # only the requests this rule matched
```

```text
2026-12-31 13:31:00  2001:db8::9  refused · score 5  /admin
    913100  Found User-Agent associated with security scanner (critical)
            Matched Data: sqlmap found within REQUEST_HEADERS:user-agent: sqlmap/1.8.2
2026-12-31 13:30:00  198.51.100.7  would be refused · score 5  /login?id=1+UNION+SELECT
    942100  SQL Injection Attack Detected via libinjection (critical)
            Matched Data: 1 UNION SELECT found within ARGS:id
```

A request is **refused** when its score reached the policy's threshold in
block mode - it got a 403 -, **would be refused** when it reached it in
detect mode and went on, **under the threshold** when rules matched and
their sum stayed below it. A critical match adds 5 to a score, an error
4, a warning 3, a notice 2: with the default threshold, 5, one critical
match refuses.

This is what a policy is tuned from, in detect mode, before it blocks:
look at the requests that would be refused; where one is your
application's own, take the rule that matched it out (`exclude`) - for
every request the policy inspects, not for one path -; once only attacks
are left, switch to block. A line in the list marks where the policy
last changed: what is under it was judged by the one before, by rules it
may have taken out since.

A number in `exclude` that names no rule of the rule set is said when the
policy is checked: nothing is taken out for it. A rule of the policy's
own `directives` is changed there, not by `exclude`.

What clients sent is in these matches, as it is in a service's log:
reading them takes an operator's permission on the node.

## Logs and status

Each match is also a line of the engine's log, as JSON: the client's
address, the rule's number and message, the request's path, what was
found.

```sh
janusctl system logs waf
```

It follows the node's other logs wherever they are
[forwarded](log-forwarding.md) (the `extensions` source) - where matches
older than the node keeps are. The node's events record each policy
applied (`waf.policy`).

`janusctl haproxy waf status` says the mode, the engine's version and the
rule set's, what is inspected, whether HAProxy reaches the engine, the
frontends with and without the lines, how much was matched and refused
since the node's daemon started, and how many inspected requests the
engine [didn't judge](#when-the-engine-doesnt-answer).

The node's [metrics](../metrics.md) have the mode, whether the engine runs
and HAProxy reaches it, the rules that matched, the requests refused or
detected and those not judged in time (`janus_waf_*`); the example alert
rules have one for an engine that is down and one for requests it
doesn't judge.

## The engine on the node

The engine runs in a SELinux domain of its own: it listens on the
loopback (`127.0.0.1:10058`), reads the one file the node writes for it,
and logs. It opens no connection and writes no file - it is built without
access to the filesystem for request bodies, which stay in memory.

The rule set comes with the engine: a Janus release carries one version
of both, named by `janusctl haproxy waf status` and in the release's
[SBOM](../upstreams.md).

## In a cluster

A [cluster](clusters.md#the-waf-policy) can manage the policy: the
domain `waf`, the file `waf.json` of a version. Every member then runs
the same one, a member that joins gets it, and a change made on one
member alone is refused - `janusctl haproxy waf check` still answers
there.

```sh
janusctl -n lb-1 haproxy waf get > edge/waf.json
janusctl cluster apply edge edge/ -manage haproxy,files,waf
```

What the engine matched stays each member's: tune the policy from one
member's matches - or all of them, `janusctl -all haproxy waf matches` -,
change `waf.json`, apply the version.

## From the Controller

On a node's page, **Apps › WAF** - listed only for a node whose image
has the extension - shows the engine's state and three tabs.

The **State** card has the mode, with a switch between **Off**,
**Detect** and **Block** that changes the saved policy's `mode` and
nothing else; the engine - running, or why not - and its version and the
rule set's; whether HAProxy reaches it; what is inspected; what an
inspected request gets when the engine doesn't answer. Switching to
block asks first, and says how many of the last requests the engine
matched would have been refused. A policy that has every request
inspected, a policy with no frontend to inspect, an engine that doesn't
run: each is said there, in a line of its own.

- **Matches** - what the engine matched since the node started, a
  request at a time, the newest first: the client, the path, the rules
  that found something - their number, their message, what they
  matched - and what became of the request: *refused* (a 403, in block
  mode), *would be refused* (it went on, in detect mode: block mode
  refuses it), or *under the threshold*, each with its score. A field
  filters them by any text: an address, a path, a rule's number. Above
  them, **the rules by how often they matched** - how many times, on how
  many requests, how many of those over the threshold, and what each
  adds to a score - with **Take this rule out…**: its number goes into
  the policy's `exclude`, once the node has checked the policy and you
  have confirmed what changes. A rule is taken out for every request the
  policy inspects, not for one path - the page says so before it does
  it - and **Put it back…** undoes it. This is where a policy is tuned
  in detect mode: look at the requests that would be refused, take out
  the rules that match what your application legitimately does, then
  switch to block. A line marks where the policy last changed: what is
  under it was judged by the one before.
- **Frontends** - the frontends that have [the lines](#in-haproxy), the
  HTTP ones that don't, and the lines as they read on the node, to copy.
- **Policy** - the policy as JSON: **Check** has the node - and, for the
  rules, its engine - say what is wrong with it, **Apply…** shows what
  changes and what the node warns about, then applies it, **Remove the
  policy…** leaves nothing inspected. A node without a policy gets a
  starting point: detect mode, two paths.

Nothing here is on trial: a WAF policy can't cut the node off from its
API, so a change applies at once and stays.

On a member of a cluster that [manages the policy](#in-a-cluster), the
page says so and offers no change: the switch, a rule taken out and the
policy are the cluster's - a new version of it. **Check** and the
matches stay.

Reading the state and the policy takes a reader's permission on the
node; checking and applying a policy, the mode's switch and taking a
rule out, an operator's. The matches are an operator's too - what
clients sent is in them: a reader's page says so in their place.

## The API

Four calls of `HAProxyService`, in the node's
[API](../private-cloud/api-reference.md): `WAFStatus`, `WAFGetPolicy`,
`WAFApplyPolicy` (with `validate_only` to check) and `WAFMatches`.
Reading the state and the policy takes a reader's permission; applying a
policy and reading what was matched, an operator's.
