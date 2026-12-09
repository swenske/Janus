# The AI assistant

The Controller can connect a language model - Claude, an
OpenAI-compatible service, Gemini, or a model running on your own
network - and let the people who run your fleet ask it about their nodes:
why a backend is down, what a configuration does, where the time goes. It
reads what their account may read, searches the Janus and HAProxy
documentation, and answers in a panel that stays open from page to page.
It changes nothing.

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

What it never reads: packet captures, files on the node, the VRRP, BGP
and Consul configurations, the diagnostic bundle. It never runs a
connectivity probe (that sends traffic from the node).

Each tool call that reads a node is in the Controller's audit - the
user, the node, the tool, never what it read -, under *Audit* with
method `AI`.

## Turning it on

*AI assistant* (admins): add a connector, test it, choose who may ask,
then save. Turning it on asks you to confirm what leaves and where.

| Provider | What to give |
| --- | --- |
| Anthropic (Claude) | An API key from the [Claude Console](https://console.anthropic.com) - a Claude Pro or Max subscription has none. Default model `claude-opus-5-5`, effort *medium*. |
| OpenAI-compatible | The API URL (`https://api.openai.com/v1`, `https://api.mistral.ai/v1`, `https://openrouter.ai/api/v1`, a local server) and a key when it needs one. |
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
a model that calls tools well (Qwen3, Llama 3.3, Mistral Small); give it
a context of 32k tokens or more (`OLLAMA_CONTEXT_LENGTH=32768`) - the
default 4k cuts the documentation and the tools' answers. *A short
prompt* leaves the documentation's table of contents out of its
instructions.

## Asking

The *Assistant* button in the top bar of the Controller's page and of
each node's page - or `Alt+Shift+A` - opens the panel. It stays open on
that tab as you move between pages; the conversation shown is the same
in every tab of the browser, and a question asked in one shows in the
others.

- The first time, it tells you what leaves and where; you accept it
  once, again when an admin changes the provider or the aliases.
- Its header always says where the conversation goes, that it reads
  only, that secrets are removed, and whether names are aliased.
- Each tool call unfolds on **exactly what was sent** to the provider.
- Pasting what looks like a key or a password shows a warning: it is
  removed before sending, but better left out.
- *Stop* ends a question being answered.

Conversations are each user's own: an admin can't read them. They are
kept on the Controller 30 days after their last message (the policy
says how long), never in a backup or a standby's copy, and go with the
account.

## What it knows

The assistant's instructions say what Janus is - immutable nodes, roles,
A/B slots, trials that revert, what a node's haproxy.cfg must and may
not say, AWS-LC's limits, the HAProxy branch of each node - and how to
investigate. The documentation isn't in them: it searches this site and
HAProxy's configuration and management manuals of each supported branch
(3.0, 3.2, 3.4) as it needs them, and links the section it used.

A conversation keeps the instructions, the connector and the model it
started with.

## Limits

- It reads; it proposes changes in its answers, and you make them.
- It can be wrong: check what it says before acting on it.
- The chat is for the Controller's page (a session); an API token can't
  use it.
