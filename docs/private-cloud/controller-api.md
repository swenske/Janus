<!-- Generated from dashboard/backend/public_routes.go: go test ./dashboard/backend -run TestControllerAPIDoc -update -->

# Controller API

The Controller's HTTP routes a program may rely on from one release to
the next - the Terraform provider, `janusctl`, scripts and the
automation these pages show. Every other route serves the Controller's
own pages and may change with them.

- **Reaching it**: the Controller's main port, over HTTPS, with an API
  token sent as `Authorization: Bearer janus_...` - made on the
  **Tokens** tab, acting as its account with its role or a lower one
  ([automated deployment](automation.md#the-controllers-api)). A few
  routes take a session only: they say so.
- **What's kept**: a public route keeps its method, its path, the JSON
  fields it reads and answers, and its status codes. It is removed only
  after the release notes announced it deprecated, two stable releases
  before.
- **What may change**: an answer may gain fields - ignore those you
  don't know. A request naming a field the Controller doesn't know is
  refused with `400`: an option a newer client relies on is
  never silently ignored by an older Controller.
- **Errors** are `{"error": "..."}` with the status; a role
  that may not make the call gets `403`.
- **The fields**: each guide's tables, linked from each section below.

## Nodes

The nodes the Controller manages ([automated deployment](automation.md)).

| Route | What it does |
|---|---|
| `GET /api/nodes` | The nodes the account reaches: name, address, labels, state. |
| `POST /api/nodes` | Adds a node: by its pairing code, or by an older node's credential. |
| `PATCH /api/nodes/{id}` | Sets a node's labels. |
| `DELETE /api/nodes/{id}` | Forgets a node. |
| `GET /api/pending` | The nodes that announced themselves and wait for approval. |
| `GET /nodes/{id}/api/haproxy/config` | A node's HAProxy configuration, through the Controller (masked as the caller's role requires). |
| `POST /nodes/{id}/api/haproxy/config` | Validates and applies a node's HAProxy configuration, through the Controller. |

## Machines and hypervisors

The nodes the Controller creates on its hypervisors ([hypervisors](../hypervisors.md), [auto-scaling](../guide/auto-scaling.md)).

| Route | What it does |
|---|---|
| `GET /api/hypervisors` | The hypervisors. |
| `POST /api/hypervisors` | Adds a hypervisor (libvirt or Proxmox VE). |
| `GET /api/hypervisors/{id}` | One hypervisor. |
| `PATCH /api/hypervisors/{id}` | Changes a hypervisor's settings. |
| `DELETE /api/hypervisors/{id}` | Removes a hypervisor. |
| `POST /api/hypervisors/{id}/probe` | What the host presents: its SSH host key (libvirt) or its API's certificate (Proxmox VE). |
| `POST /api/hypervisors/{id}/trust` | Pins the host key or certificate, if the host presents that one. |
| `GET /api/hypervisors/{id}/status` | The host, its CPU use and each of its machines' state. |
| `POST /api/hypervisors/preparation` | What to run on a host for these settings. |
| `GET /api/machines` | The machines. |
| `POST /api/machines` | Creates a machine: its virtual machine, its image, its node. |
| `GET /api/machines/{id}` | One machine; `?refresh=true` reads the hypervisor first. |
| `PATCH /api/machines/{id}` | Changes a machine: network, size, hardware, version, extensions. |
| `DELETE /api/machines/{id}` | Destroys a machine; `?forget=true` forgets it without touching the hypervisor. |
| `POST /api/machines/{id}/power` | `start`, `shutdown`, `force-off` or `reset`. |
| `POST /api/machines/{id}/retry` | A failed creation, again. |
| `POST /api/machines/{id}/apply-settings` | Gives a machine the hypervisor settings it drifted from: a clean shutdown, then a start. |
| `GET /api/machines/{id}/console` | A machine's serial console, as server-sent events; `?follow=1` follows it across the machine's restarts. |
| `GET /api/machines/{id}/autoscale` | A machine's auto-scaling journal. |
| `GET /api/catalog` | The newest release and the image factory's extensions. |

## Clusters

Clusters of nodes sharing one configuration ([clusters](../guide/clusters.md)).

| Route | What it does |
|---|---|
| `GET /api/clusters` | The clusters. |
| `POST /api/clusters` | Creates a cluster. |
| `GET /api/clusters/{id}` | One cluster: each member's applied version, drift, state. |
| `PATCH /api/clusters/{id}` | Changes `secrets_from` or the members' `vars`. |
| `DELETE /api/clusters/{id}` | Deletes a cluster: every member leaves. |
| `GET /api/clusters/{id}/versions` | The versions of the cluster's configuration. |
| `POST /api/clusters/{id}/versions` | A new version. |
| `GET /api/clusters/{id}/versions/{n}` | One version, with its files. |
| `POST /api/clusters/{id}/apply` | Applies a version. |
| `POST /api/clusters/{id}/check` | Looks at every member now. |
| `POST /api/clusters/{id}/pull` | The members pull the secrets again. |
| `GET /api/clusters/{id}/journal` | What happened to the cluster. |
| `GET /api/clusters/{id}/router` | Its RouterOS router's routes, as read. |
| `POST /api/clusters/{id}/members` | Adds a member. |
| `DELETE /api/clusters/{id}/members/{name}` | Removes a member. |
| `POST /api/clusters/{id}/members/{name}/drain` | Takes a member out of service. |
| `POST /api/clusters/{id}/members/{name}/undrain` | Puts it back. |
| `POST /api/clusters/{id}/members/{name}/address` | Moves a member to another address. |
| `POST /api/clusters/{id}/certificates` | A certificate for every member. |
| `POST /api/clusters/{id}/recycle` | Replaces members one at a time. |
| `POST /api/clusters/{id}/scale` | Brings a cluster made on hypervisors to a number of members, one step at a time. |
| `PUT /api/clusters/{id}/autoscale` | Its auto-scaling. |
| `GET /api/clusters/{id}/upgrade-options` | Which ways of updating the members this cluster allows. |
| `POST /api/clusters/{id}/upgrade` | Updates the members in place, one at a time. |
| `PUT /api/clusters/{id}/balancer` | Its balancer hook. |
| `DELETE /api/clusters/{id}/balancer` | No balancer hook any more. |
| `POST /api/clusters/{id}/balancer/sync` | Calls the hook with the members now. |
| `PUT /api/clusters/{id}/security/secrets/{list}` | Gives the cluster the credential of one of its security policy's lists: write-only, sent to the members with the policy. |
| `DELETE /api/clusters/{id}/security/secrets/{list}` | Takes a list's credential away. |
| `GET /api/clusters/{id}/letsencrypt` | Its Let's Encrypt: the orderer's configuration (secrets empty), each member's state. |
| `PUT /api/clusters/{id}/letsencrypt` | Makes a Let's Encrypt configuration the cluster's. |
| `POST /api/clusters/{id}/letsencrypt/check` | Checks a configuration on the orderer, changing nothing. |
| `POST /api/clusters/{id}/letsencrypt/check-path` | Every member fetches the CA's directory the way a path says. |
| `POST /api/clusters/{id}/letsencrypt/renew` | The orderer obtains certificates now. |

## Consul

The nodes' Consul agents, managed by the Controller ([Consul](../guide/consul-controller.md)).

| Route | What it does |
|---|---|
| `GET /api/consul` | The Consul settings. |
| `PUT /api/consul` | Sets them. |
| `POST /api/consul/test` | Tries settings against the Consul servers. |
| `POST /api/consul/run` | Brings every node in line now. |
| `GET /api/consul/nodes` | Each node's agent, as the Controller last saw it. |

## Security

The security extension's blocks, passed from one node to the others ([security extension](../guide/security-extension.md#across-a-fleet)).

| Route | What it does |
|---|---|
| `GET /api/security-sharing` | Whether and how the nodes' blocks are shared, and for each node: its extension, the blocks it gives and those it holds from the others. |
| `PUT /api/security-sharing` | Sets the sharing: on or off, its scope (the fleet, or each cluster), how long a shared block is lent, a node's hourly bound. |
| `GET /api/security-lists` | Whether the Controller gives the nodes the address lists their security policies have pushed, the private addresses it may fetch them from, and each list given: its source, its last fetch, the nodes that got it. |
| `PUT /api/security-lists` | Turns it on or off (`enabled`) and sets the private addresses a list may come from (`private_addresses`: `10.1.2.3`, `10.1.2.3:8080`, `10.1.2.0/24`). |
| `GET /api/geo` | Whether the Controller says which country and operator an address belongs to, and its two databases: where each comes from, when it was made and fetched, the last failure. |
| `PUT /api/geo` | Turns it on or off (`enabled`) and sets where the databases come from (`country_url`, `asn_url`; empty: DB-IP's). |
| `POST /api/geo/refresh` | Fetches both databases now. |
| `GET /api/geo/lookup` | The country and operator of up to 200 addresses or prefixes (`?addresses=198.51.100.7,2001:db8::1`). |

## The Controller

The Controller itself ([the Controller](../../dashboard/README.md), [metrics](../metrics.md), [warm standby](../guide/controller-standby.md)).

| Route | What it does |
|---|---|
| `GET /api/version` | The Controller's version. |
| `GET /api/controller-info` | What nodes are provisioned with: the Controller's address and CA. |
| `PUT /api/controller/tls` | Sets the certificate the main port serves. |
| `GET /api/metrics` | The Controller's Prometheus metrics: its clusters and their members. |
| `GET /api/ha/active` | 200 on the active Controller of a warm standby pair, 503 on the standby. |
| `GET /api/audit` | The Controller's audit log. |
| `POST /api/users` | Creates an account. |
| `GET /api/tokens` | The API tokens: the account's own, everyone's for an admin (from a session). |
| `POST /api/tokens` | Creates an API token, shown once (from a session). |
| `DELETE /api/tokens/{id}` | Revokes an API token (from a session). |
| `POST /api/mcp` | The Model Context Protocol endpoint (the AI assistant's tools); its tools describe themselves. |

## janusctl

What `janusctl login` and its contexts call ([the Controller](../../dashboard/README.md)): an older or newer janusctl keeps logging in.

| Route | What it does |
|---|---|
| `POST /api/cli/certificate` | A short-lived node certificate for the account, from a token or a session. |
| `GET /api/cli/inventory` | The nodes the account reaches, for janusctl's contexts. |
| `POST /api/cli/challenge` | A challenge to sign with an SSH key. |
| `POST /api/cli/ssh-login` | The certificate for a signed challenge. |
| `POST /api/cli/grant` | Grants a waiting janusctl a code: the browser login's page (from a session). |
| `POST /api/cli/exchange` | The certificate for a granted code. |
| `POST /api/cli/device` | Starts a device login. |
| `GET /api/cli/device/{code}` | A device login, as its approval page shows it (from a session). |
| `POST /api/cli/device/token` | The certificate, once the device login is approved. |
| `GET /api/auth/ssh-keys` | The account's SSH keys (from a session). |
| `POST /api/auth/ssh-keys` | Adds an SSH key to the account (from a session that passed its second factor). |
| `DELETE /api/auth/ssh-keys/{fingerprint...}` | Removes one (from a session). |
