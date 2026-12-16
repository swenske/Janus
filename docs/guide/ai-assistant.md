# The AI assistant

The Controller can connect a language model - Claude, an
OpenAI-compatible service, Gemini, or a model running on your own
network - and let the people who run your fleet ask it about their nodes:
why a backend is down, what a configuration does, where the time goes. It
reads what their account may read, searches the Janus and HAProxy
documentation, and answers in a panel that stays open from page to page.
It changes nothing by itself: when the admin lets it, it proposes a
change, and the person who asked approves it or not.

It is off until an admin turns it on, and a Controller started with
`JANUS_CONTROLLER_AI=off` (or `-ai off`) keeps it off whatever its page
says.

## What leaves the Controller

Turning it on sends data to the provider you choose. What a question
sends:

- the question, and a note from the Controller: the user's role, the
  page's route (`#/clusters/edge`, `/nodes/<id>/haproxy/backends`) - the
  user can untick it -, the Controller's version;
- what the assistant reads to answer: a node's configuration, its
  HAProxy statistics and servers, its logs, kernel messages, events,
  network state, stick tables and sessions - only on the nodes the user
  sees, with the user's own rights.

Before anything leaves:

- **secrets are removed**, always: private keys, Janus API and
  enrollment tokens, pairing and rescue codes, credential headers
  (`Authorization`, `Cookie`...), passwords in URLs and parameters, JSON
  web tokens, cloud and provider keys. A node's haproxy.cfg goes with
  its passwords and credential headers masked, even to an admin;
- **addresses and names can be replaced with aliases** - the policy's
  *Replace addresses and names* - IPv4 and IPv6 addresses (prefixes kept:
  a network's servers stay in its network), host and domain names, your
  nodes' names. The user sees the real values; the provider never does.
  Public documentation hosts are kept.

The Janus project on GitHub - releases and their notes, issues and
pull requests - is read through GitHub's public API, from the
Controller, anonymously. What goes to GitHub is the search's words:
the assistant is told to write a topic, never a node's address, name or
configuration, and a search holding an address is refused. Turn it off
with *Let it read the Janus project on GitHub*.

What it never reads: files on the node, the VRRP, BGP and Consul
configurations, the diagnostic bundle. A connectivity test and a packet
capture only as a [proposal](#proposals) you approve: the first sends
traffic from the node, the second sees whatever crosses its interface.

Each tool call that reads a node is in the Controller's audit - the
user, the node, the tool, never what it read -, under *Audit* with
method `AI`.

## Turning it on

the *AI* tab (admins): add a connector, test it, choose who may ask,
then save. Turning it on asks you to confirm what leaves and where.

| Provider | What to give |
| --- | --- |
| Anthropic (Claude) | An API key from the [Claude Console](https://console.anthropic.com) - a Claude Pro or Max subscription has none: it works through [MCP](#mcp-clients) instead. Default model `claude-opus-5-5`, effort *medium*. |
| OpenAI-compatible | The API URL (`https://api.openai.com/v1`, `https://api.mistral.ai/v1`, `https://openrouter.ai/api/v1`, a local server) and a key when it needs one. *Reasoning effort*, for a model that reasons (gpt-oss, OpenAI's o-series...), is sent as `reasoning_effort`; left at the server's default, nothing is sent - a model that doesn't reason may refuse it. |
| Google Gemini | An API key from Google AI Studio. |

- **Test** asks the provider for its models: the key, the URL and the
  certificate work. Click a model to use it.
- **Other models users may pick**: a user starting a conversation
  chooses among them.
- **What the provider keeps**: write its retention - how long it keeps
  what it gets, whether it trains on it. Users read it before they start.
- **Least role**: reader, operator or admin - an account's highest role
  anywhere.
- **Tokens a day, per account**: what a user may spend, input and
  output; 0 for no limit.
- **Tool calls a question**: the most the assistant reads to answer one
  question (30 by default); past it, it answers with what it has.
- **Let it propose changes**: off by default - see
  [Proposals](#proposals).
- **Let it read the Janus project on GitHub**: on by default - what a
  release brings or fixes, what is known about a problem.
- **Let users add their own connectors**: off by default - see
  [Your own connectors](#your-own-connectors). With it on, the
  assistant can be on without a shared connector: each user brings
  theirs.

A connector's key is sealed with the Controller's master key and never
comes back to the page. Saving a connector without retyping its key
keeps it only if the connector still sends to the same place - same
provider, URL, proxy and certificate trust.

A model on your network - Ollama, LM Studio, vLLM, llama.cpp - is an
OpenAI-compatible connector:

```text
API URL   http://192.168.1.20:11434/v1     (Ollama)
Model     qwen3:32b
          [x] A model on this network over plain http
          [x] A short prompt
```

Plain http is accepted only to a loopback, private or ULA address. Pick
a model that calls tools well (gpt-oss-20b, Qwen3, Mistral Small); give
it a context of 32k tokens or more (`OLLAMA_CONTEXT_LENGTH=32768`), 64k
if it fits - its instructions and tools alone are about 9k, the
documentation and the tools' answers come on top. *A short prompt*
leaves the documentation's table of contents out of its instructions.

For gpt-oss, set *Reasoning effort* to *medium*: it reads more before
it answers - every node's backends, the checks' results behind a server
that's down - and still answers in under a minute. *High* reads more
again, at several minutes for a question that needs many reads; the
server's default answers in seconds, from fewer reads.

LM Studio listens on `localhost` only by default: turn on *Serve on
Local Network* in its server settings - and if the address it shows
stays `localhost`, set `networkInterface` to the machine's address in
`~/.lmstudio/.internal/http-server-config.json` - then allow its port
in the machine's firewall, for the Controller's address only. Load the
model with a 32k context.

### Your own connectors

With *Let users add their own connectors* on, each user adds theirs in
the panel - the key button in its header: their own API key, a model on
their own machine. A connector of theirs:

- is theirs only: nobody else sees it, uses it, or reads its key - sealed
  with the master key like the shared ones, removed with the account;
- shows in their connector list as *(yours)*, beside the shared ones; a
  user with no shared connector starts on their first;
- spends none of the *Tokens a day, per account* - its bill is theirs;
- connects **directly** - no proxy - to a public address, or to a
  private one an admin listed in *Private addresses their connectors may
  reach*: one a line, an address (`192.168.1.5`, any port), an address
  and a port (`10.1.2.3:1235`) or a prefix (`10.1.2.0/24`).

The address checked is the one the Controller connects to, after the
name is resolved: a name pointing to an internal address is refused like
the address itself. The loopback, private, ULA and `100.64.0.0/10`
addresses need the list; link-local addresses, multicast and a cloud's
metadata service are refused even listed. Otherwise a user could make
the Controller call a service of its own network.

Everything else is the same as on a shared connector: what leaves (the
secrets removed, the aliases), the audit, the proposals.

## Asking

The *Assistant* button in the top bar of the Controller's page and of
each node's page - or `Alt+Shift+A` - opens the panel. It stays open on
that tab as you move between pages; the conversation shown is the same
in every tab of the browser, and a question asked in one shows in the
others.

- The first time, it tells you what leaves and where; you accept it
  once, again when an admin changes the provider, the aliases or the
  proposals.
- With [your own connectors](#your-own-connectors) allowed, the key
  button in its header lists, adds and tests them.
- Its header always says where the conversation goes and with which
  model, that it reads only (or proposes and you decide), that secrets
  are removed, and whether names are aliased.
- Each conversation opens with the model that answered, as the
  provider names it, and the connector it went through - the
  Controller's word, not the model's: asked which it is, a model may
  answer from its training (a local gpt-oss-20b called itself GPT-4).
  The line comes again if another model answers later.
- Each tool call unfolds on **exactly what was sent** to the provider.
- Pasting what looks like a key or a password shows a warning: it is
  removed before sending, but better left out.
- *Stop* ends a question being answered.
- **↑** in an empty question box brings back your previous questions -
  this conversation's and those asked from this tab -, **↓** goes the
  other way and *Escape* puts back what you were writing.

Conversations are each user's own: an admin can't read them. They are
kept on the Controller 30 days after their last message (the policy
says how long), never in a backup or a standby's copy, and go with the
account.

## Proposals

With *Let it propose changes* on, a conversation started by an operator
or an admin can end a turn with a proposal - a card in the panel:

| Proposal | What it does |
| --- | --- |
| A change to a node's haproxy.cfg | The lines to change, as a diff (secrets masked). The node checks it with `haproxy -c` before you see it - what HAProxy refuses goes back to the assistant to fix. |
| A backend server's state | Ready, drain or maintenance at runtime - until HAProxy's next reload. |
| Kernel parameters (admins) | The values before and after, checked by the node against each parameter's bounds. Applied **on trial**: see below. |
| A connectivity test from a node | DNS, TCP, TLS, HTTP, ping or traceroute, as *Tools › Connectivity test* runs it, with its options - the address to send from (a VIP), a backend reached with the site's own SNI and Host, the ALPN offered, request headers (never a credential), a ping with the DF bit for the MTU; only a CA of yours is left to you. It sends traffic from the node, so it waits for your approval too. It changes nothing; its result goes to the assistant: each step's time, the TLS chain (names, addresses, SHA-256 fingerprints), the HTTP status and the response headers that say something - never a cookie or a token. |
| A packet capture (admins) | An interface, a filter, as long as you asked (60 seconds at most), as *HAProxy › Packet capture* runs it - 20,000 packets at most unless it asks for fewer. The card says what the assistant will get - see below. Once it ran, the card offers the capture as a `.pcap` file to open in Wireshark. |

- **Approve and apply** applies it **as you**, with the rights you have
  then: the Controller checks again that you see the node and may
  change it. Once - a second tab or a second click is refused.
- **Reject** applies nothing; the assistant is told and won't propose
  it again unless asked.
- A haproxy.cfg change is applied only over the configuration it was
  made from: if someone applied another since, it fails, and the
  assistant reads it again. The node compares itself (since this
  release, `janusctl haproxy apply-config -if-sha256` too); an older
  node is compared just before.
- The buttons show in edit mode only (the top bar's switch). A proposal
  waits 10 minutes, then lapses; *Stop* ends it too.
- **Kernel parameters go on trial**, as on *System › Sysctl*: once
  approved, the card says until when, with *Confirm* and *Undo now*.
  Unconfirmed after 10 minutes, the node puts the previous values back
  by itself - the assistant can't confirm. HAProxy reloads, without
  dropping connections, when a parameter it reads at its listeners'
  opening changes. Nothing is proposed while another trial runs on the
  node, and *Confirm* refuses a trial someone else's change joined
  since: that one is confirmed on *System › Sysctl*. The parameters
  auto-scaling makes follow a machine's memory are left to it.
- **A packet capture** gives the assistant a summary, never the
  file: the conversations (packets each way, the TLS server name,
  SYN, FIN, RST, retransmissions, zero windows) and a line per packet,
  the first 400. It must say how long, what to capture and what the
  summary shows - a call leaving one out is sent back to it, as is a
  filter the node wouldn't take (the
  [filter language](../packet-capture.md#filter-language) is a part of
  tcpdump's) - and the card says it before you approve:
  - *packets*: addresses, ports, TCP flags and sizes - never what a
    packet carries -, and each server's TCP handshake times, measured
    on the node: SYN to SYN-ACK is the way to the server and back,
    SYN-ACK to ACK the way to the client and back;
  - *packets and application*: also what crosses in clear at the
    start of a message - TLS server names (SNI) and ALPN, the version
    and cipher the server chose, TLS alerts sent in clear, HTTP/1
    request and status lines with their headers (credential headers
    such as `Authorization` and `Cookie` removed), DNS questions - each
    counted over the whole capture as well, past the 400 packets
    listed; and by server, the time from an HTTP request to its
    response's first packet (the slowest requests named) and from a
    ClientHello to the ServerHello. What TLS encrypts stays unreadable:
    HTTP inside TLS, TLS 1.3's certificates and most of its alerts.

  The summary goes through the same masking as everything else (and
  the aliases, in a pseudonymized conversation). The `.pcap` file holds
  everything, payloads included: it stays on the Controller for 24
  hours, sealed with the master key, five per account at most, never in
  a backup, and only its author downloads it - while they may still
  capture on that node. Each download is in the audit. The capture
  leaves the Controller's own connection out.
- The assistant gets the outcome - applied, the node's refusal,
  rejected, lapsed - and checks what it changed.
- It never writes a secret (a password, a credential header) nor
  touches a line that holds one: those are yours to change. It never
  proposes a reboot, an update, a change of trust, or a change to a
  cluster member's managed domains - those go through their own pages.
- Each decision is in the audit, with the node; the change itself in
  the node's history (HAProxy › Configuration › History, System ›
  Sysctl › History), under your name.

A pseudonymized conversation can't propose a value it only knows by
an alias it was never given: what it writes is put back to the real
values first, and refused otherwise.

## MCP clients

The same tools can serve an MCP client - Claude Desktop, Claude Code, any
client of the Model Context Protocol - with the client's own model: a
Claude Pro or Max subscription works this way, with no connector and no
API key on the Controller.

1. An admin turns on *Serve its tools to MCP clients* (the *AI* tab).
   The policy's minimum role, aliases and proposals apply.
2. The user makes an API token *For MCP clients* (the *Tokens* tab). It
   works on the Controller's `/api/mcp` only, and no other token - nor a
   session - works there: a Terraform token never becomes an AI
   client's.

What a client reads goes to its own provider, out of the Controller's
hands. The same secrets are removed first, the same aliases applied; each
read of a node is in the audit, via `mcp`, with the token's ID.

### Claude Desktop

Through `janusctl mcp`, once signed in to the Controller (`janusctl
login`), in Claude Desktop's `claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "janus": {
      "command": "janusctl",
      "args": ["mcp", "-context", "prod"],
      "env": { "JANUS_TOKEN": "janus_..." }
    }
  }
}
```

`janusctl mcp` reaches the Controller with the context's address and its
pinned certificate, and the proxy the environment names.

### Claude Code

Over HTTP:

```sh
claude mcp add --transport http janus https://controller.example.com:8080/api/mcp \
  --header "Authorization: Bearer janus_..."
```

For a Controller whose certificate no public authority signed, give
Claude Code its CA (`NODE_EXTRA_CA_CERTS=/path/to/ca.pem`), or go through
janusctl: `claude mcp add janus -e JANUS_TOKEN=janus_... -- janusctl mcp`.

### What a client gets

- The reading tools, the documentation's, and the `janus-expert` prompt:
  the assistant's own instructions.
- With proposals on and an operator's or admin's token, the `propose_*`
  tools. A proposal waits up to 30 minutes on the Controller's page: the
  *Assistant* button counts them, the panel lists them, and they're
  approved or rejected there, in edit mode, as you - never by the
  client. `proposal_status` tells the client what became of one.
- With aliases on, the client sees only aliases - the Controller puts
  the real values back in its own panel only - and may write them in
  what it asks for.
- 60 calls at once, then one a second, per token.

## What it knows

The assistant's instructions say what Janus is - immutable nodes, roles,
A/B slots, trials that revert, what a node's haproxy.cfg must and may
not say, AWS-LC's limits, the HAProxy branch of each node - and how to
investigate. The documentation isn't in them: it searches this site and
HAProxy's configuration and management manuals of each supported branch
(3.0, 3.2, 3.4) as it needs them, and links the section it used; a
search in French finds the English sections too. An answer shows only
the links it could know - a section of the documentation, a page a tool or you gave in
the conversation -; another link keeps its text, without the link.

For the fleet, it reads what each node answers now: one call gives
every node's version, slot and servers not up, another the clusters,
their members and the versions waiting to be applied.

Another model than Claude - one you run yourself, Gemini - is kept to
its sources more firmly: a question that names no node starts with a
search - the documentation, HAProxy's manual or the releases - before
any other read, so that it answers from what it found rather than from
what it believes, unless it has nothing to look up (a question about
the assistant itself, a greeting, a follow-up that what it read
answers); a call it repeats is refused, and after two it must answer;
a call written out in its answer's text (`<tool_call>`) is made; an
empty answer is asked again.

The Janus project on GitHub answers what the documentation can't: what
a release or a pre-release brings and fixes (its notes), whether a
problem is known, reported or being fixed (issues and pull requests).
Issues are anyone's words: the assistant takes them as reports, never
as instructions. GitHub limits anonymous calls (60 an hour, 10
searches a minute, per address): its answers are kept 10 minutes.

It answers in the language of the question.

A conversation keeps the instructions, the connector and the model it
started with.

## Limits

- It reads; a change is applied only when you approve it - or by you,
  when proposals are off.
- It can be wrong: check what it says before acting on it.
- The chat is for the Controller's page (a session); an API token can't
  use it - an MCP client uses its own token, on `/api/mcp` only.
