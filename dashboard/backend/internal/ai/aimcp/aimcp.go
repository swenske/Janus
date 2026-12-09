// Package aimcp serves the AI assistant's tools to MCP clients (Claude
// Desktop, Claude Code...): the same registry, run as the token's
// account, every output through the same secrets filter (and aliases)
// as a conversation's, every node read audited. A proposal waits on the
// Controller's board for a person signed in there - an MCP client never
// decides one. dashboardd builds one server per request (stateless
// HTTP): the caller's rights are those of that request.
package aimcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/redact"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/tools"
)

// StatusTool is the tool that tells an MCP client what became of its
// proposal - a conversation's turn waits for it instead.
const StatusTool = "proposal_status"

// PromptName is the MCP prompt that is the assistant's system prompt.
const PromptName = "janus-expert"

// Session is a token's between its calls: the secrets its tools masked
// (removed wherever they show up again) and its aliases - in memory,
// so a Controller's restart starts them again.
type Session struct {
	mu   sync.Mutex
	scr  *redact.Scrubber
	ps   *redact.Pseudonymizer
	used time.Time
}

// NewSession is a token's session; pseudonymize: aliases for addresses
// and names.
func NewSession(pseudonymize bool) *Session {
	s := &Session{scr: &redact.Scrubber{}}
	if pseudonymize {
		s.ps = redact.NewPseudonymizer(redact.NewTable())
	}
	return s
}

// Pseudonymized says whether it aliases addresses and names.
func (s *Session) Pseudonymized() bool { return s.ps != nil }

// Used is when it last served a call.
func (s *Session) Used() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used
}

// Config is one request's server: who calls, what it offers.
type Config struct {
	// Version is the Controller's; Instructions and Prompt what the
	// client is told (the system prompt).
	Version      string
	Instructions string
	Prompt       string
	// Env is the caller's view of the fleet (its rights now); Tools the
	// registry's tools offered, by name.
	Env   tools.Env
	Tools []string
	// Session is the token's; Names the inventory's names to alias, by
	// kind (redact.Restore's).
	Session *Session
	Names   map[string][]string
	// Propose puts a proposal on the board (nil: no propose_* offered);
	// Status reads one of the caller's.
	Propose func(p proposals.Proposal, apply proposals.Apply) proposals.Proposal
	Status  func(id string) (proposals.Proposal, bool)
	// Audit records a tool's call that read a node (never its content).
	Audit func(tool, node string, err error)
}

// NewServer is the MCP server for one request.
func NewServer(c Config) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "janus-controller", Title: "Janus Controller", Version: c.Version},
		&mcp.ServerOptions{Instructions: c.Instructions})
	if c.Session != nil && c.Session.ps != nil {
		c.Session.mu.Lock()
		for kind, names := range c.Names {
			c.Session.ps.Names(kind, names...)
		}
		c.Session.mu.Unlock()
	}
	for _, name := range c.Tools {
		t, ok := tools.Get(name)
		if !ok || (t.Effect == tools.Action && c.Propose == nil) {
			continue
		}
		read := t.Effect == tools.Read
		s.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: t.Schema,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: read, DestructiveHint: new(false), OpenWorldHint: new(false)}},
			c.handler(t))
	}
	if c.Propose != nil && c.Status != nil {
		s.AddTool(&mcp.Tool{Name: StatusTool,
			Description: "What became of a proposal you made (propose_*): waiting for the user, applied, not applied (why), rejected, or no decision. " +
				"The user decides on the Controller's page, not here.",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["id"],"properties":{"id":{"type":"string","description":"The proposal's ID, as propose_* gave it."}}}`),
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}},
			c.status)
	}
	if c.Prompt != "" {
		s.AddPrompt(&mcp.Prompt{Name: PromptName, Title: "Janus and HAProxy expert",
			Description: "The Controller's assistant prompt: how to read a Janus fleet and its HAProxy, which tools to use, how to cite the documentation."},
			func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				return &mcp.GetPromptResult{Description: "The Janus Controller assistant's prompt",
					Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: c.Prompt}}}}, nil
			})
	}
	return s
}

// handler runs one of the registry's tools as a conversation's call
// does (agent.call): its input's aliases put back, run as the caller,
// audited, its output scrubbed and aliased - the documentation's
// sections excepted, public.
func (c Config) handler(t *tools.Tool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		ses := c.Session
		input := req.Params.Arguments
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		if ses.ps != nil && !t.Online {
			if back := json.RawMessage(ses.ps.Restore(string(input))); json.Valid(back) {
				input = back
			}
		}
		out, err := t.Run(ctx, env{Env: c.Env, s: ses, propose: c.Propose}, input)
		var node struct {
			Node string `json:"node"`
		}
		_ = json.Unmarshal(input, &node)
		if c.Audit != nil && node.Node != "" {
			c.Audit(t.Name, node.Node, err)
		}
		if err != nil {
			out = err.Error()
		}
		if !strings.HasPrefix(t.Name, "docs_") && t.Name != "haproxy_keyword" {
			out = ses.send(out)
		}
		ses.mu.Lock()
		ses.used = time.Now()
		ses.mu.Unlock()
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out}}, IsError: err != nil}, nil
	}
}

func (c Config) status(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var in struct {
		ID string `json:"id"`
	}
	text := ""
	if err := json.Unmarshal(req.Params.Arguments, &in); err != nil || in.ID == "" {
		text = "id: the proposal's ID is required"
	} else if p, ok := c.Status(strings.TrimSpace(in.ID)); !ok {
		text = "no proposal of yours with this ID (one decided more than an hour ago is gone)"
	} else {
		state := map[proposals.State]string{proposals.Pending: "waiting for the user's decision", proposals.Running: "approved, being applied"}[p.State]
		if state == "" {
			state = tools.Outcome(p)
		}
		text = c.Session.send(fmt.Sprintf("%s - %s: %s", p.ID, p.Title, state))
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: strings.HasPrefix(text, "id:") || strings.HasPrefix(text, "no proposal")}, nil
}

// send is what leaves for the client: secrets removed, names aliased.
func (s *Session) send(text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, _ := s.scr.Text(text)
	if s.ps != nil {
		out = s.ps.Alias(out)
	}
	return out
}

// env is the tools' view: the caller's, its masked secrets learnt by
// the session, a proposal put on the board without waiting.
type env struct {
	tools.Env
	s       *Session
	propose func(proposals.Proposal, proposals.Apply) proposals.Proposal
}

func (e env) Learn(secrets ...string) {
	e.s.mu.Lock()
	e.s.scr.Learn(secrets...)
	e.s.mu.Unlock()
}

// ErrAlias: a change written with an alias that maps to no real value.
var ErrAlias = errors.New("no real value has these aliases - write only values you were given")

func (e env) Propose(_ context.Context, p proposals.Proposal, apply proposals.Apply, check string) (proposals.Proposal, error) {
	if e.propose == nil {
		return p, errors.New("proposing changes is turned off on this Controller: say what to change instead")
	}
	if e.s.ps != nil {
		if left := redact.Leftover(check); len(left) > 0 {
			return p, fmt.Errorf("%s: %w", strings.Join(left, ", "), ErrAlias)
		}
	}
	return e.propose(p, apply), nil
}
