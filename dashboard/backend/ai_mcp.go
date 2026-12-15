package main

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/aimcp"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/prompt"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/tools"
	"github.com/swenske/Janus/dashboard/backend/internal/auth"
	"github.com/swenske/Janus/dashboard/backend/internal/ratelimit"
)

// The AI assistant's MCP endpoint (docs/guide/ai-assistant.md "MCP
// clients"): the assistant's tools for an MCP client - Claude Desktop
// through janusctl mcp, Claude Code over HTTP -, with an API token made
// for it (auth.Token.MCP) and nothing else. Stateless: one server per
// request, built from that request's account and the settings then -
// the token is checked again at every call.

const mcpPath = "/api/mcp"

// mcpInstructions is what an MCP client is told when it connects; the
// full guidance is the janus-expert prompt.
const mcpInstructions = "Janus Controller: tools that read the Janus nodes this token's account sees - HAProxy (configuration, " +
	"backends, statistics, stick tables, errors), network, system, logs, events - and search the Janus and HAProxy documentation. " +
	"Start with fleet_nodes; cite the documentation you rely on. Secrets are removed from every output. " +
	"The propose_* tools, when offered, only propose: the user approves or rejects each on the Controller's page (proposal_status tells). " +
	"The janus-expert prompt holds the full guidance."

type mcpState struct {
	handler  http.Handler
	limiter  *ratelimit.Limiter
	mu       sync.Mutex
	sessions map[string]*aimcp.Session // by token ID
}

func (a *app) startMCP() {
	a.ai.mcp = &mcpState{
		// 60 calls at once, then one a second, per token.
		limiter:  ratelimit.New(60, time.Second),
		sessions: map[string]*aimcp.Session{},
	}
	a.ai.mcp.handler = mcp.NewStreamableHTTPHandler(a.mcpServer, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

func (a *app) registerMCPRoutes(mux *http.ServeMux) {
	// Tokens only (authenticate keeps a token made for MCP to this path,
	// and any other off it); not audited per request - each tool's read
	// of a node is (aiAudit).
	mux.HandleFunc(mcpPath, a.gate(anyone, anyone, a.handleMCP))
	// The proposals MCP clients made, for their account's page; decided
	// by the routes the conversations' use.
	mux.HandleFunc("GET /api/ai/proposals", a.sessionGate(anyone, anyone, a.aiOrMCPUser(a.handleAIProposals)))
}

// mcpAllowed says why p may not use the MCP endpoint ("" = may).
func (a *app) mcpAllowed(p principal) string {
	s := a.ai.settings.Get()
	if !s.MCP {
		return "MCP clients are turned off on this Controller (AI assistant page)"
	}
	if min := auth.Role(s.Policy.MinRole); !p.Max.AtLeast(min) {
		return fmt.Sprintf("the AI assistant needs the %s role", min)
	}
	return ""
}

// mcpProposals says whether p's MCP clients may propose changes.
func (a *app) mcpProposals(p principal) bool {
	return a.mcpAllowed(p) == "" && a.ai.settings.Get().Policy.Proposals && p.Max.AtLeast(auth.Operator)
}

// aiOrMCPUser lets in an account the assistant's policy allows, or its
// MCP clients'.
func (a *app) aiOrMCPUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalOf(r)
		if why := a.aiAllowed(p); why != "" && a.mcpAllowed(p) != "" {
			writeError(w, http.StatusForbidden, why)
			return
		}
		next(w, r)
	}
}

func (a *app) handleMCP(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	if p.Token == "" {
		writeError(w, http.StatusForbidden, "the MCP endpoint takes an API token made for MCP clients, not a session")
		return
	}
	if why := a.mcpAllowed(p); why != "" {
		writeError(w, http.StatusForbidden, why)
		return
	}
	if ok, wait := a.ai.mcp.limiter.Allow(p.Token); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "too many calls with this token - try again later")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	a.ai.mcp.handler.ServeHTTP(w, r)
}

// mcpSession is the token's session, started again when the policy's
// aliases changed.
func (a *app) mcpSession(token string, pseudonymize bool) *aimcp.Session {
	m := a.ai.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[token]
	if !ok || s.Pseudonymized() != pseudonymize {
		s = aimcp.NewSession(pseudonymize)
		m.sessions[token] = s
	}
	return s
}

// sweepMCP forgets the sessions unused for a day.
func (a *app) sweepMCP(now time.Time) {
	m := a.ai.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, s := range m.sessions {
		if u := s.Used(); now.Sub(u) > 24*time.Hour {
			delete(m.sessions, id)
		}
	}
}

// mcpServer is the request's MCP server: its account's view now.
func (a *app) mcpServer(r *http.Request) *mcp.Server {
	p, _ := principalOf(r)
	s := a.ai.settings.Get()
	tok, _ := a.tokens.Get(p.Token)
	env := &aiEnv{a: a}
	env.set(p)
	may := a.mcpProposals(p)
	var names []string
	for _, t := range tools.All() {
		if t.Offered(may, !s.Policy.GitHubOff) {
			names = append(names, t.Name)
		}
	}
	system, _ := prompt.System(a.ai.docs, false)
	c := aimcp.Config{
		Version: version, Instructions: mcpInstructions, Prompt: system,
		Env: env, Tools: names,
		Session: a.mcpSession(p.Token, s.Policy.Pseudonymize),
		Names:   map[string][]string{"host": a.nodeNames(p), "cluster": a.clusterNames(p)},
		Audit: func(tool, node string, err error) {
			a.aiAudit(p, "mcp", mcpPath+"/tools/"+tool+"?token="+tok.ID, node, err)
		},
	}
	if may {
		c.Propose = func(prop proposals.Proposal, apply proposals.Apply) proposals.Proposal {
			prop.Via = tok.Name
			return a.ai.agent.Board.OpenDetached(p.User, prop, apply)
		}
		c.Status = func(id string) (proposals.Proposal, bool) { return a.ai.agent.Board.Get(p.User, id) }
	}
	return aimcp.NewServer(c)
}

func (a *app) handleAIProposals(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	writeJSON(w, http.StatusOK, a.ai.agent.Board.Pending(p.User))
}
