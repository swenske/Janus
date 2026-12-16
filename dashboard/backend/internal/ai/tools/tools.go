// Package tools is what the AI assistant may call: each tool's name,
// description, strict input schema, the fixed list of RPCs it makes and
// its declared effect. The list is the same for every user and turn (a
// provider caches it with the prompt): a tool a user may not use on a
// node answers "refused for you on this node" (ai/nodecall).
//
// Reads, and proposals (propose*.go). The project on GitHub (github.go)
// is the only thing read off the fleet. A packet capture only as a
// proposal an admin approves (propose_capture). Left out on purpose: file reads and
// copies, the diagnostic bundle, map contents, the VRRP/BGP/Consul/ACME
// configurations (they hold passwords and keys) and Probe - a read in
// rbac, but it sends traffic from the node: an action here.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/nodecall"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

// Effect is what a tool does. Declared, never derived from rbac.
type Effect string

const (
	// Read: reads the fleet, a node or the docs.
	Read Effect = "read"
	// Action: proposes a change a person approves (ai/proposals).
	Action Effect = "action"
)

// Tool is one tool.
type Tool struct {
	Name        string
	Description string
	// Schema is the input's JSON schema: an object, additionalProperties
	// false.
	Schema json.RawMessage
	// RPCs are every RPC it may make ("/janus.v1beta1.Service/Method").
	RPCs   []string
	Effect Effect
	// Online tools reach the internet (the project on GitHub): offered
	// only when the policy allows it; their input goes out as the model
	// wrote it - aliases never put back.
	Online bool
	run    func(ctx context.Context, env Env, in json.RawMessage) (string, error)
}

// Offered says whether t is offered: reads, the proposals' tools when
// changes may be proposed, online tools when they're allowed.
func (t *Tool) Offered(changes, online bool) bool {
	if t.Online && !online {
		return false
	}
	return t.Effect == Read || (t.Effect == Action && changes)
}

// NodeInfo is a node the user sees, as the fleet tool lists it.
type NodeInfo struct {
	// The name first: what the other tools are best given.
	Name    string            `json:"name"`
	ID      string            `json:"id"`
	Labels  map[string]string `json:"labels,omitempty"`
	InFleet bool              `json:"trusts_fleet"`
	Machine bool              `json:"controller_machine,omitempty"`
	// Cluster is the Controller's cluster the node is a member of.
	Cluster string `json:"cluster,omitempty"`
}

// ClusterInfo is one of the Controller's clusters, as fleet_clusters
// tells it: what the Controller holds, not what a member says.
type ClusterInfo struct {
	Name    string
	Managed []string // the domains it manages: haproxy, files, vrrp...
	// Members the user sees, with the version each applied.
	Members []ClusterMember
	// Desired is the version the members should have; Latest the newest
	// saved - above Desired, versions not applied yet.
	Desired, Latest int
	// Versions, newest first (a few).
	Versions []ClusterVersion
	// Pending is what the newest version changes in haproxy.cfg against
	// the desired one, a unified diff of the masked texts, when Latest >
	// Desired.
	Pending string
	Busy    bool
	Phase   string
	Error   string
}

// ClusterMember is a member and its state.
type ClusterMember struct {
	Name     string
	Applied  int
	Drift    []string
	Released []string
	Drained  bool
	PeersUp  int
	Peers    int
	Release  string // the Janus release it reported
	Slot     string
}

// ClusterVersion is one saved version.
type ClusterVersion struct {
	Number  int
	Note    string
	Author  string
	Created time.Time
}

// Env is the user's view of the fleet, given by dashboardd per turn.
type Env interface {
	// Nodes are the nodes the user sees.
	Nodes() []NodeInfo
	// Node is a node the user sees, by name or ID, and whom its calls
	// go as (dashboardd's nodeUserFor, for a read).
	Node(nameOrID string) (*store.Node, nodeproxy.User, error)
	// Change is the same for a change: refused when the user may not
	// change the node.
	Change(nameOrID string) (*store.Node, nodeproxy.User, error)
	// Clusters are the Controller's clusters with a member the user
	// sees.
	Clusters() []ClusterInfo
	// Docs is the documentation index.
	Docs() *knowledge.Index
	// Learn tells the conversation's scrubber the exact secrets a tool
	// masked (a configuration's passwords): wherever they show up later
	// - an error quoting a line - they're removed too.
	Learn(secrets ...string)
}

// Proposer shows a proposal to the user and waits for the decision:
// the agent's, for a turn. check is the text the change writes - a
// pseudonymized conversation refuses one holding an alias.
type Proposer interface {
	Propose(ctx context.Context, p proposals.Proposal, apply proposals.Apply, check string) (proposals.Proposal, error)
}

// Limits.
const (
	// MaxOutput is a tool result's size, in characters: past it the
	// result says how much was cut and how to narrow the call.
	MaxOutput = 30000
	// Timeout is a tool call's.
	Timeout = 60 * time.Second
)

// ErrInput: the model's input doesn't fit the tool's schema - told to
// the model, which may retry.
var ErrInput = errors.New("invalid input")

var registry = map[string]*Tool{}

func register(t *Tool) {
	if _, dup := registry[t.Name]; dup {
		panic("tools: two tools named " + t.Name)
	}
	if !json.Valid(t.Schema) {
		panic("tools: " + t.Name + ": schema isn't JSON")
	}
	registry[t.Name] = t
}

// All are every tool, sorted by name.
func All() []*Tool {
	out := make([]*Tool, 0, len(registry))
	for _, t := range registry {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get is a tool by name.
func Get(name string) (*Tool, bool) {
	t, ok := registry[name]
	return t, ok
}

// Run runs a tool: its input decoded strictly, at most Timeout, its
// output cut at MaxOutput. An error is meant for the model. The output
// is the node's text as it is - logs, captured requests, events may
// hold a token or a cookie: the caller passes it through its
// conversation's redact.Scrubber (and Pseudonymizer) before any
// provider sees it.
func (t *Tool) Run(ctx context.Context, env Env, in json.RawMessage) (string, error) {
	timeout := Timeout
	if t.Effect == Action {
		// A proposal waits for its decision, then is applied.
		timeout = proposals.Wait + 3*time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := t.run(ctx, env, in)
	if err != nil {
		return "", err
	}
	return Cap(out, MaxOutput), nil
}

// Cap cuts s at n characters, saying so.
func Cap(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + fmt.Sprintf("\n[cut: %d more characters - narrow the call (a filter, a limit, a smaller section)]", len(r)-n)
}

// decode reads in into v strictly: no unknown field, no trailing data.
func decode(in json.RawMessage, v any) error {
	if len(bytes.TrimSpace(in)) == 0 {
		in = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrInput, err)
	}
	if dec.More() {
		return fmt.Errorf("%w: trailing data", ErrInput)
	}
	return nil
}

// schema is an object schema: props are "name": {schema} pairs, required
// the names that must be given.
func schema(props string, required ...string) json.RawMessage {
	req, _ := json.Marshal(required)
	if required == nil {
		req = []byte("[]")
	}
	return json.RawMessage(`{"type":"object","properties":{` + props + `},"required":` + string(req) + `,"additionalProperties":false}`)
}

// NormalizeName is a node's name as a model may write it: the
// typographic dashes some print (gpt-oss's "edge‑1", U+2011) as '-',
// spaces and quotes around it gone.
func NormalizeName(s string) string {
	s = strings.NewReplacer("\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-", "\u2014", "-", "\u2212", "-").Replace(s)
	return strings.Trim(strings.TrimSpace(s), "`\"'*")
}

const nodeProp = `"node":{"type":"string","description":"The node's name or ID, as fleet_nodes lists it."}`

// call makes one RPC on a node for the user through nodecall, and turns
// the answer into compact JSON with stable key order.
func call(ctx context.Context, env Env, node, method string, fn func(context.Context, *grpc.ClientConn) (proto.Message, error)) (string, error) {
	n, u, err := env.Node(node)
	if err != nil {
		return "", err
	}
	var msg proto.Message
	err = doNode(ctx, n, u, method, func(ctx context.Context, cc *grpc.ClientConn) error {
		var err error
		msg, err = fn(ctx, cc)
		return err
	})
	if err != nil {
		return "", err
	}
	return stableJSON(msg)
}

// stableJSON is msg as compact JSON, keys sorted (protojson's own
// output varies its spacing on purpose).
func stableJSON(msg proto.Message) (string, error) {
	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(msg)
	if err != nil {
		return "", err
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return "", err
	}
	v = tidy(v)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// tidy makes a node's answer readable as it is meant: a "..._unix"
// field (seconds) becomes the time it is, its key without the suffix -
// a small model read 1797364170 as a version -, and a PEM carried as
// base64 bytes (a CA certificate) is said, not shown: kilobytes the
// model can't use.
func tidy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if name, ok := strings.CutSuffix(k, "_unix"); ok {
				if t, ok := unixTime(val); ok {
					out[name] = t
					continue
				}
			}
			out[k] = tidy(val)
		}
		return out
	case []any:
		for i := range x {
			x[i] = tidy(x[i])
		}
		return x
	case string:
		// "-----BEGIN" in base64.
		if strings.HasPrefix(x, "LS0tLS1CRUdJTi") {
			return fmt.Sprintf("[a PEM block, %d bytes - not shown]", len(x)*3/4)
		}
	}
	return v
}

func unixTime(v any) (string, bool) {
	var sec int64
	switch x := v.(type) {
	case string:
		if _, err := fmt.Sscan(x, &sec); err != nil {
			return "", false
		}
	case float64:
		sec = int64(x)
	default:
		return "", false
	}
	if sec <= 0 {
		return "never", true
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339), true
}

func nodecallDo(ctx context.Context, n *store.Node, u nodeproxy.User, method string, fn func(context.Context, *grpc.ClientConn) error) error {
	return nodecall.Do(ctx, n, u, method, fn)
}
