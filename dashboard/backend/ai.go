package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/agent"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/captures"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/conversations"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/provider"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/settings"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/tools"
	"github.com/swenske/Janus/dashboard/backend/internal/audit"
	"github.com/swenske/Janus/dashboard/backend/internal/auth"
	"github.com/swenske/Janus/dashboard/backend/internal/machines"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
	"github.com/swenske/Janus/internal/haproxy"
)

// The AI assistant (docs/guide/ai-assistant.md): an admin connects a
// model provider; an account with the policy's role asks it about the
// fleet it sees. Read-only: its tools read nodes with the asker's own
// rights; secrets never leave; addresses and names may be aliased.

// aiMgmt is the assistant's state.
type aiMgmt struct {
	settings *settings.Store
	conv     *conversations.Store
	captures *captures.Store
	agent    *agent.Agent
	docs     *knowledge.Index
	mcp      *mcpState
}

// startAI opens the assistant's settings and conversations; locked:
// JANUS_CONTROLLER_AI=off.
func (a *app) startAI(key settings.Sealer, locked, allowFake bool) error {
	dir := filepath.Join(a.dataDir, "ai")
	st, err := settings.Open(dir, key, locked)
	if err != nil {
		return err
	}
	st.AllowFake = allowFake
	docs, err := knowledge.Load()
	if err != nil {
		return err
	}
	conv := conversations.Open(filepath.Join(a.dataDir, conversations.Dir), key)
	caps := captures.Open(filepath.Join(a.dataDir, captures.Dir), key)
	tools.Captures = caps
	a.ai = &aiMgmt{settings: st, conv: conv, captures: caps, docs: docs,
		agent: agent.New(st, conv, docs, agent.OpenBudget(filepath.Join(dir, "budget.json")))}
	a.startMCP()
	go a.aiSweepLoop(context.Background())
	return nil
}

func (a *app) aiSweepLoop(ctx context.Context) {
	for {
		days := a.ai.settings.Get().Policy.RetentionDays
		var accounts []string
		for _, u := range a.auth.Users() {
			accounts = append(accounts, u.Name)
		}
		if n, err := a.ai.conv.Sweep(time.Duration(days)*24*time.Hour, accounts); err != nil {
			log.Printf("ai: sweeping conversations: %v", err)
		} else if n > 0 {
			log.Printf("ai: %d conversation(s) removed (past %d days, or unreadable)", n, days)
		}
		a.sweepMCP(time.Now())
		a.ai.captures.Sweep()
		a.ai.settings.SweepPersonal(accounts)
		t := time.NewTimer(time.Hour)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (a *app) registerAIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ai/settings", a.gate(auth.Admin, auth.Admin, a.handleAISettings))
	mux.HandleFunc("PUT /api/ai/settings", a.sessionGate(auth.Admin, auth.Admin, a.handleAISettingsSet))
	mux.HandleFunc("POST /api/ai/connectors/test", a.sessionGate(auth.Admin, auth.Admin, a.handleAIConnectorTest))
	mux.HandleFunc("GET /api/ai/my-connectors", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIMine)))
	mux.HandleFunc("PUT /api/ai/my-connectors", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIMineSet)))
	mux.HandleFunc("POST /api/ai/my-connectors/test", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIMineTest)))
	mux.HandleFunc("GET /api/ai/status", a.gate(anyone, anyone, a.handleAIStatus))
	mux.HandleFunc("GET /api/ai/conversations", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIConversations)))
	mux.HandleFunc("POST /api/ai/conversations", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIConversationNew)))
	mux.HandleFunc("GET /api/ai/conversations/{id}", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIConversation)))
	mux.HandleFunc("DELETE /api/ai/conversations/{id}", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIConversationDelete)))
	mux.HandleFunc("POST /api/ai/conversations/{id}/messages", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIMessage)))
	mux.HandleFunc("GET /api/ai/conversations/{id}/events", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIEvents)))
	mux.HandleFunc("POST /api/ai/conversations/{id}/stop", a.sessionGate(anyone, anyone, a.aiUser(a.handleAIStop)))
	// A proposal's decision: the page's only (never a token or MCP), its
	// author's only, once.
	mux.HandleFunc("POST /api/ai/proposals/{pid}/approve", a.sessionGate(anyone, anyone, a.aiOrMCPUser(a.handleAIDecide(true))))
	mux.HandleFunc("POST /api/ai/proposals/{pid}/reject", a.sessionGate(anyone, anyone, a.aiOrMCPUser(a.handleAIDecide(false))))
	mux.HandleFunc("GET /api/ai/proposals/{pid}", a.sessionGate(anyone, anyone, a.aiOrMCPUser(a.handleAIProposal)))
	mux.HandleFunc("GET /api/ai/captures/{id}", a.sessionGate(anyone, anyone, a.aiOrMCPUser(a.handleAICapture)))
	// A change applied on trial: confirmed or undone the same way, before
	// the node undoes it itself.
	mux.HandleFunc("POST /api/ai/proposals/{pid}/confirm", a.sessionGate(anyone, anyone, a.aiOrMCPUser(a.handleAISettle(true))))
	mux.HandleFunc("POST /api/ai/proposals/{pid}/undo", a.sessionGate(anyone, anyone, a.aiOrMCPUser(a.handleAISettle(false))))
	a.registerMCPRoutes(mux)
}

// aiAllowed says why p may not use the assistant ("" = may).
func (a *app) aiAllowed(p principal) string {
	s := a.ai.settings.Get()
	if !s.Policy.Enabled {
		return "the AI assistant is turned off"
	}
	if min := auth.Role(s.Policy.MinRole); !p.Max.AtLeast(min) {
		return fmt.Sprintf("the AI assistant needs the %s role", min)
	}
	return ""
}

// aiUser lets in an account the policy allows.
func (a *app) aiUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalOf(r)
		if why := a.aiAllowed(p); why != "" {
			writeError(w, http.StatusForbidden, why)
			return
		}
		next(w, r)
	}
}

// --- settings (admins) ---

type aiSettingsView struct {
	settings.Settings
	Locked bool `json:"locked"`
	// HasKey: the connectors whose key is saved (it never comes back).
	HasKey map[string]bool `json:"has_key"`
}

func (a *app) aiSettingsView() aiSettingsView {
	s := a.ai.settings.Get()
	v := aiSettingsView{Settings: s.Redacted(), Locked: a.ai.settings.Locked(), HasKey: map[string]bool{}}
	if v.Connectors == nil {
		// A list, never null: the page adds to it (a null one blanked it).
		v.Connectors = []settings.Connector{}
	}
	for _, c := range s.Connectors {
		v.HasKey[c.ID] = c.APIKey != ""
	}
	return v
}

func (a *app) handleAISettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.aiSettingsView())
}

func (a *app) handleAISettingsSet(w http.ResponseWriter, r *http.Request) {
	var s settings.Settings
	if !decodeBody(w, r, &s) {
		return
	}
	if _, err := a.ai.settings.Set(s); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, settings.ErrLocked) {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a.aiSettingsView())
}

// handleAIConnectorTest asks a connector - as the page holds it, its
// key filled from the saved one by the same rule as a save - for its
// models: the key, the URL and the trust work.
func (a *app) handleAIConnectorTest(w http.ResponseWriter, r *http.Request) {
	var c settings.Connector
	if !decodeBody(w, r, &c) {
		return
	}
	s := settings.Settings{Policy: a.ai.settings.Get().Policy, Connectors: []settings.Connector{c}}
	s.Policy.Enabled = false
	s.MergeSecrets(a.ai.settings.Get())
	c = s.Connectors[0]
	if errs := s.Validate(a.ai.settings.AllowFake); len(errs) > 0 {
		writeError(w, http.StatusBadRequest, strings.Join(errs, "; "))
		return
	}
	testConnector(w, r, c)
}

// testConnector answers the models c's provider lists.
func testConnector(w http.ResponseWriter, r *http.Request, c settings.Connector) {
	pc, err := c.Config("")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p, err := provider.New(pc)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	models, err := p.Models(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the provider answered: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models, "host": c.Host()})
}

// --- status (every account) ---

type aiConnectorView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Host      string   `json:"host"`
	Model     string   `json:"model"`
	Models    []string `json:"models"`
	Retention string   `json:"retention,omitempty"`
	Local     bool     `json:"local"`
	// Personal: the account's own (its ID starts with "me/").
	Personal bool `json:"personal,omitempty"`
}

func connectorView(c settings.Connector) aiConnectorView {
	models := append([]string{c.Model}, c.Models...)
	return aiConnectorView{ID: c.Ref(), Name: c.Name, Kind: string(c.Kind), Host: c.Host(), Model: c.Model, Models: dedupe(models),
		Retention: c.Retention, Local: c.AllowHTTP || isLocalHost(c.Host()), Personal: c.Personal}
}

func (a *app) handleAIStatus(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	s := a.ai.settings.Get()
	why := a.aiAllowed(p)
	out := map[string]any{"enabled": s.Policy.Enabled, "allowed": why == "", "why": why, "locked": a.ai.settings.Locked(), "user": p.User,
		// MCP clients' proposals come to this account's page.
		"mcp": a.mcpAllowed(p) == "", "mcp_proposals": a.mcpProposals(p)}
	if why == "" {
		cs := []aiConnectorView{}
		for _, c := range s.Connectors {
			cs = append(cs, connectorView(c))
		}
		mine, err := a.ai.settings.Personal(p.User)
		if err != nil {
			log.Printf("ai: %s's own connectors: %v", p.User, err)
		}
		for _, c := range mine {
			cs = append(cs, connectorView(c))
		}
		out["connectors"] = cs
		def := s.Policy.Default
		if c, ok := a.ai.settings.ConnectorFor(p.User, ""); ok {
			def = c.Ref()
		}
		out["default_connector"] = def
		out["personal_connectors"] = s.Policy.Personal
		out["pseudonymize"] = s.Policy.Pseudonymize
		out["proposals"] = s.Policy.Proposals
		out["github"] = !s.Policy.GitHubOff
		out["notice_version"] = s.Policy.NoticeVersion
		out["retention_days"] = s.Policy.RetentionDays
		out["daily_tokens"] = s.Policy.DailyTokens
		out["used_today"] = a.ai.agent.Budget.UsedToday(p.User, time.Now())
	}
	writeJSON(w, http.StatusOK, out)
}

func dedupe(l []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range l {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func isLocalHost(host string) bool {
	h := host
	if i := strings.LastIndexByte(h, ':'); i > 0 && !strings.HasSuffix(h, "]") {
		h = h[:i]
	}
	h = strings.Trim(h, "[]")
	return h == "localhost" || strings.HasPrefix(h, "127.") || h == "::1"
}

// --- conversations ---

func (a *app) handleAIConversations(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	l, err := a.ai.conv.List(p.User)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (a *app) handleAIConversationNew(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	var in struct {
		Connector string `json:"connector"`
		Model     string `json:"model"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	c, err := a.ai.agent.Create(p.User, in.Connector, in.Model, p.Max.AtLeast(auth.Operator))
	if err != nil {
		writeError(w, aiStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, aiConversationView(c, nil))
}

type aiConversation struct {
	ID        string                `json:"id"`
	Title     string                `json:"title"`
	Created   time.Time             `json:"created"`
	Updated   time.Time             `json:"updated"`
	Connector string                `json:"connector"`
	Host      string                `json:"host"`
	Model     string                `json:"model"`
	Prompt    string                `json:"prompt"`
	Tools     []string              `json:"tools"`
	Pseudo    bool                  `json:"pseudonymized"`
	Entries   []conversations.Entry `json:"entries"`
	Usage     provider.Usage        `json:"usage"`
	Running   bool                  `json:"running"`
	// Seq is the run's events already in Entries: follow from there.
	Seq int `json:"seq"`
}

func aiConversationView(c *conversations.Conversation, run *agent.Run) aiConversation {
	v := aiConversation{ID: c.ID, Title: c.Title, Created: c.Created, Updated: c.Updated, Connector: c.Connector, Host: c.Host,
		Model: c.Model, Prompt: c.Prompt, Tools: c.Tools, Pseudo: c.Pseudonyms != nil, Entries: c.Entries, Usage: c.Usage}
	if v.Entries == nil {
		v.Entries = []conversations.Entry{}
	}
	if run != nil && !run.Done() {
		v.Running = true
		evs, _, _ := run.Since(0)
		v.Seq = len(evs)
	}
	return v
}

func (a *app) handleAIConversation(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	id := r.PathValue("id")
	// The run first: what it published is then in the saved
	// conversation or after Seq.
	run := a.ai.agent.Run(p.User, id)
	c, err := a.ai.conv.Get(p.User, id)
	if err != nil {
		writeError(w, aiStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, aiConversationView(c, run))
}

func (a *app) handleAIConversationDelete(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	id := r.PathValue("id")
	if run := a.ai.agent.Run(p.User, id); run != nil {
		run.Stop()
	}
	if err := a.ai.conv.Delete(p.User, id); err != nil {
		writeError(w, aiStatus(err), err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) handleAIStop(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	if run := a.ai.agent.Run(p.User, r.PathValue("id")); run != nil {
		run.Stop()
	}
	w.WriteHeader(http.StatusNoContent)
}

// pagePattern: the route a question was asked on (#/nodes/<id>/haproxy),
// passed to the model as the Controller's - nothing else gets in.
var pagePattern = regexp.MustCompile(`^#?/[A-Za-z0-9/_.=-]{0,160}$`)

func (a *app) handleAIMessage(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	var in struct {
		Text string `json:"text"`
		Page string `json:"page"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	in.Text = strings.TrimSpace(in.Text)
	if in.Text == "" || len(in.Text) > 16000 {
		writeError(w, http.StatusBadRequest, "a question, 16000 characters at most")
		return
	}
	if !pagePattern.MatchString(in.Page) {
		in.Page = ""
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	env := &aiEnv{a: a, p: p}
	s := a.ai.settings.Get()
	turn := agent.Turn{
		Account:  p.User,
		Question: in.Text,
		Page:     in.Page,
		Context:  a.aiContext(p, in.Page, s),
		Env:      env,
		Names:    map[string][]string{"host": a.nodeNames(p), "cluster": a.clusterNames(p)},
		Check:    func() error { return a.aiRecheck(cookie.Value, env) },
		Audit: func(tool, node string, err error) {
			a.aiAudit(p, "assistant", "/api/ai/conversations/"+r.PathValue("id")+"/tools/"+tool, node, err)
		},
	}
	if _, err := a.ai.agent.Ask(r.PathValue("id"), turn); err != nil {
		writeError(w, aiStatus(err), err.Error())
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// aiContext is the Controller's note for a turn: values it made only.
func (a *app) aiContext(p principal, page string, s settings.Settings) string {
	role := string(p.Role)
	if role == "" {
		role = "none over every node; roles on some nodes (grants)"
	}
	lines := []string{
		"The user's role: " + role + ".",
		"Controller version: " + version + ".",
	}
	if page != "" {
		lines = append(lines, "The page the user looks at: "+page)
	}
	if s.Policy.Pseudonymize {
		lines = append(lines, "Addresses and names are aliased.")
	}
	return strings.Join(lines, "\n")
}

func (a *app) nodeNames(p principal) []string {
	var out []string
	for _, n := range a.visibleNodes(p) {
		out = append(out, n.Name)
	}
	return out
}

// aiRecheck: before each round and each tool call, the session still
// lives (without keeping it alive), needs nothing first, the account
// still may - its latest rights then rule the next node call.
func (a *app) aiRecheck(session string, env *aiEnv) error {
	u, ss, ok := a.auth.Session(session, false)
	if !ok || u.Disabled {
		return errors.New("your session ended")
	}
	if needs := a.auth.Needs(u, ss); len(needs) > 0 {
		return errors.New(needsMessage[needs[0]])
	}
	p := principal{User: u.Name, Role: u.Role, Base: u.Role, Grants: u.Grants, Max: u.MaxRole(), MFA: ss.MFA, Trusted: ss.Trusted}
	if why := a.aiAllowed(p); why != "" {
		return errors.New(why)
	}
	env.set(p)
	return nil
}

// aiAudit records a tool's read of a node whose answer went to the
// provider or an MCP client (via): who, which node, which tool - never
// what.
func (a *app) aiAudit(p principal, via, path, node string, err error) {
	if a.audit == nil {
		return
	}
	n := a.aiFindNode(p, node)
	e := audit.Entry{Time: time.Now().UTC(), User: p.User, Via: via, Method: "AI", Path: path, Status: http.StatusOK}
	if err != nil {
		e.Status = http.StatusForbidden
	}
	if n != nil {
		e.Subject = &audit.Subject{Kind: "node", ID: n.ID, Name: n.Name}
	}
	if err := a.audit.Append(e); err != nil {
		log.Printf("audit: %v", err)
	}
}

func (a *app) aiFindNode(p principal, nameOrID string) *store.Node {
	name := tools.NormalizeName(nameOrID)
	for _, n := range a.visibleNodes(p) {
		if n.ID == name || strings.EqualFold(n.Name, name) {
			return n
		}
	}
	return nil
}

// aiEnv is a turn's view of the fleet: the asker's, updated by each
// recheck.
type aiEnv struct {
	a  *app
	mu sync.Mutex
	p  principal
}

func (e *aiEnv) set(p principal) {
	e.mu.Lock()
	e.p = p
	e.mu.Unlock()
}

func (e *aiEnv) principal() principal {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.p
}

func (e *aiEnv) Nodes() []tools.NodeInfo {
	out := []tools.NodeInfo{}
	for _, n := range e.a.visibleNodes(e.principal()) {
		out = append(out, tools.NodeInfo{ID: n.ID, Name: n.Name, Labels: e.a.nodeLabels(n), InFleet: n.TrustsFleet(), Cluster: e.a.clusterNameOf(n.ID)})
	}
	return out
}

// clusterNameOf is the name of the cluster node id is a member of.
func (a *app) clusterNameOf(id string) string {
	if a.clusters == nil {
		return ""
	}
	if c, ok := a.clusters.Store.Get(a.clusters.Store.ClusterOf(id)); ok {
		return c.Name
	}
	return ""
}

// clusterNames are the clusters with a member p sees: aliased like the
// nodes' names.
func (a *app) clusterNames(p principal) []string {
	var out []string
	for _, c := range a.aiClusters(p) {
		out = append(out, c.Name)
	}
	return out
}

func (e *aiEnv) Clusters() []tools.ClusterInfo { return e.a.aiClusters(e.principal()) }

// aiClusters are the clusters with a member p sees, as fleet_clusters
// tells them: only those members, the pending version's haproxy.cfg
// change masked like a node's configuration.
func (a *app) aiClusters(p principal) []tools.ClusterInfo {
	if a.clusters == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, n := range a.visibleNodes(p) {
		seen[n.ID] = true
	}
	var out []tools.ClusterInfo
	for _, c := range a.clusters.Store.List() {
		st := a.clusters.Store.State(c.ID)
		ci := tools.ClusterInfo{Name: c.Name, Managed: c.Managed, Desired: c.Desired, Phase: c.Phase, Error: c.Error, Busy: a.clusters.isBusy(c.ID)}
		for _, m := range c.Members {
			if !seen[m.NodeID] {
				continue
			}
			ms := st.Members[m.Name]
			ci.Members = append(ci.Members, tools.ClusterMember{Name: m.Name, Applied: ms.Applied, Drift: ms.Drift, Released: ms.Released,
				Drained: ms.Drained, PeersUp: ms.PeersUp, Peers: ms.PeersTotal, Release: ms.Release, Slot: ms.Slot})
		}
		if len(ci.Members) == 0 {
			continue
		}
		versions, _ := a.clusters.Store.Versions(c.ID)
		sort.Slice(versions, func(i, j int) bool { return versions[i].Version > versions[j].Version })
		for i, v := range versions {
			if v.Version > ci.Latest {
				ci.Latest = v.Version
			}
			if i < 5 {
				ci.Versions = append(ci.Versions, tools.ClusterVersion{Number: v.Version, Note: v.Note, Author: v.Author, Created: v.Created})
			}
		}
		if ci.Latest > ci.Desired && ci.Desired > 0 {
			ci.Pending = a.clusterPendingDiff(c.ID, ci.Desired, ci.Latest)
		}
		out = append(out, ci)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// clusterPendingDiff is what version to changes in haproxy.cfg against
// from, both masked (passwords never leave).
func (a *app) clusterPendingDiff(id string, from, to int) string {
	vf, err1 := a.clusters.Store.Version(id, from)
	vt, err2 := a.clusters.Store.Version(id, to)
	if err1 != nil || err2 != nil {
		return ""
	}
	before := string(haproxy.RedactConfig(vf.Content["haproxy.cfg"]))
	after := string(haproxy.RedactConfig(vt.Content["haproxy.cfg"]))
	if before == after {
		return "(no change to haproxy.cfg; other files: " + strings.Join(vt.Files, ", ") + ")"
	}
	return tools.Cap(proposals.Diff(before, after, 2), 4000)
}

func (e *aiEnv) Node(nameOrID string) (*store.Node, nodeproxy.User, error) {
	p := e.principal()
	n := e.a.aiFindNode(p, nameOrID)
	if n == nil {
		return nil, nodeproxy.User{}, e.unknownNode(p, nameOrID)
	}
	u, err := e.a.nodeUserFor(p, n, false)
	return n, u, err
}

func (e *aiEnv) Change(nameOrID string) (*store.Node, nodeproxy.User, error) {
	p := e.principal()
	n := e.a.aiFindNode(p, nameOrID)
	if n == nil {
		return nil, nodeproxy.User{}, e.unknownNode(p, nameOrID)
	}
	u, err := e.a.nodeUserFor(p, n, true)
	if err != nil {
		return nil, nodeproxy.User{}, fmt.Errorf("the user may not change %s: %w", n.Name, err)
	}
	return n, u, nil
}

// unknownNode says so with the names to use: a small model copying a
// node's 16-digit ID cut it short ("bfe...") and tried again with
// another bad one.
func (e *aiEnv) unknownNode(p principal, nameOrID string) error {
	var names []string
	for _, n := range e.a.visibleNodes(p) {
		names = append(names, n.Name)
	}
	sort.Strings(names)
	if len(names) > 40 {
		names = append(names[:40], fmt.Sprintf("and %d more (fleet_nodes lists them)", len(names)-40))
	}
	if len(names) == 0 {
		return fmt.Errorf("no node %q among those you see: you see none", nameOrID)
	}
	if near := nearNames(tools.NormalizeName(nameOrID), names); len(near) == 1 {
		// Said as what to do: gpt-oss-20b, told "did you mean edge-2?",
		// asked the user instead of reading edge-2.
		return fmt.Errorf("no node %q among those you see - did you mean %s? Call again with %q now, and tell the user you read %s. The nodes: %s",
			nameOrID, near[0], near[0], near[0], strings.Join(names, ", "))
	} else if len(near) > 1 {
		return fmt.Errorf("no node %q among those you see - did you mean %s? Copy a name exactly: %s",
			nameOrID, strings.Join(near, " or "), strings.Join(names, ", "))
	}
	return fmt.Errorf("no node %q among those you see - give a node's name, copied exactly: %s", nameOrID, strings.Join(names, ", "))
}

// nearNames are the names a mistyped one may mean: the nearest, two
// edits away at most ("egde-2", "sdlpbub01"), or matched with its '?' and '...' as
// unknown characters (a model's "edge-??" when it lost the digit).
func nearNames(typed string, names []string) []string {
	typed = strings.ToLower(typed)
	var re *regexp.Regexp
	if parts := unknownRun.Split(typed, -1); len(parts) > 1 {
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		re = regexp.MustCompile("^" + strings.Join(parts, ".*") + "$")
	}
	var out []string
	best := 3 // the nearest names only, two edits at most
	for _, n := range names {
		ln := strings.ToLower(n)
		if re != nil {
			if re.MatchString(ln) {
				out = append(out, n)
			}
			continue
		}
		switch d := editDistance(typed, ln); {
		case d < best:
			best, out = d, []string{n}
		case d == best:
			out = append(out, n)
		}
	}
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

// unknownRun is what a model writes for characters it lost.
var unknownRun = regexp.MustCompile(`[?…]+|\.{2,}`)

// editDistance counts insertions, deletions, substitutions and swaps of
// two neighbours ("egde": one).
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	d := make([][]int, len(ra)+1)
	for i := range d {
		d[i] = make([]int, len(rb)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(ra); i++ {
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(ra)][len(rb)]
}

func (e *aiEnv) Docs() *knowledge.Index { return e.a.ai.docs }
func (e *aiEnv) Learn(...string)        {}

// handleAIEvents streams a run's events from ?since=: the page's
// conversation is whole up to its Seq.
func (a *app) handleAIEvents(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	id := r.PathValue("id")
	since, _ := strconv.Atoi(r.URL.Query().Get("since"))
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	run := a.ai.agent.Run(p.User, id)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(ev string, v any) bool {
		b, _ := json.Marshal(v)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, b); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	if run == nil {
		send("idle", map[string]any{})
		return
	}
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		evs, wake, done := run.Since(since)
		for _, e := range evs {
			name := e.Type
			if name == "failure" || name == "done" {
				name = "end"
			}
			if !send(name, e) {
				return
			}
			since = e.Seq
		}
		if done {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
			// The session must still live to keep listening.
			if c, err := r.Cookie(sessionCookieName); err != nil {
				return
			} else if _, _, ok := a.auth.Session(c.Value, false); !ok {
				return
			}
		}
	}
}

func aiStatus(err error) int {
	switch {
	case errors.Is(err, conversations.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, agent.ErrBusy):
		return http.StatusConflict
	case errors.Is(err, agent.ErrTooMany):
		return http.StatusServiceUnavailable
	case errors.Is(err, agent.ErrBudget):
		return http.StatusTooManyRequests
	case errors.Is(err, agent.ErrDisabled):
		return http.StatusForbidden
	case errors.Is(err, agent.ErrConnector):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// handleAIDecide approves or rejects a proposal: its author, from a
// session, with the rights they have now - applied as them, once.
func (a *app) handleAIDecide(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalOf(r)
		id := r.PathValue("pid")
		prop, ok := a.ai.agent.Board.Get(p.User, id)
		if !ok {
			writeError(w, http.StatusNotFound, proposals.ErrNone.Error())
			return
		}
		noteAuditSubject(r, "node", prop.Node, prop.NodeName)
		var u nodeproxy.User
		if approve {
			if !a.ai.settings.Get().Policy.Proposals {
				writeError(w, http.StatusForbidden, "proposing changes is turned off: reject it")
				return
			}
			n := a.aiFindNode(p, prop.Node)
			if n == nil {
				writeError(w, http.StatusForbidden, "you no longer see this node")
				return
			}
			var err error
			if u, err = a.nodeUserFor(p, n, true); err != nil {
				writeError(w, http.StatusForbidden, err.Error())
				return
			}
		}
		// Applied whole even if the page goes away meanwhile.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
		defer cancel()
		out, err := a.ai.agent.Board.Decide(ctx, p.User, id, approve, u)
		switch {
		case errors.Is(err, proposals.ErrNone):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, proposals.ErrDecided):
			writeError(w, http.StatusConflict, err.Error())
		case err != nil:
			writeError(w, http.StatusInternalServerError, err.Error())
		default:
			writeJSON(w, http.StatusOK, out)
		}
	}
}

// handleAIProposal is one of the account's proposals still on the board
// - a card asks where its trial is.
func (a *app) handleAIProposal(w http.ResponseWriter, r *http.Request) {
	p, _ := principalOf(r)
	prop, ok := a.ai.agent.Board.Get(p.User, r.PathValue("pid"))
	if !ok {
		writeError(w, http.StatusNotFound, proposals.ErrNone.Error())
		return
	}
	writeJSON(w, http.StatusOK, prop)
}

// handleAISettle confirms or undoes a proposal applied on trial: its
// author, from a session, with the rights they have now, once - as
// System › Sysctl would. Undoing is always offered; the node undoes it
// by itself anyway.
func (a *app) handleAISettle(confirm bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalOf(r)
		id := r.PathValue("pid")
		prop, ok := a.ai.agent.Board.Get(p.User, id)
		if !ok {
			writeError(w, http.StatusNotFound, proposals.ErrNone.Error())
			return
		}
		noteAuditSubject(r, "node", prop.Node, prop.NodeName)
		if prop.Trial == nil || prop.Trial.Settled != "" {
			writeError(w, http.StatusConflict, proposals.ErrNoTrial.Error())
			return
		}
		n := a.aiFindNode(p, prop.Node)
		if n == nil {
			writeError(w, http.StatusForbidden, "you no longer see this node")
			return
		}
		u, err := a.nodeUserFor(p, n, true)
		if err != nil {
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
		defer cancel()
		out, err := a.ai.agent.Board.Settle(ctx, p.User, id, confirm, u)
		switch {
		case errors.Is(err, proposals.ErrNone):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, proposals.ErrNoTrial), errors.Is(err, proposals.ErrTrialOver):
			writeError(w, http.StatusConflict, err.Error())
		case err != nil:
			writeError(w, http.StatusBadGateway, err.Error())
		default:
			writeJSON(w, http.StatusOK, out)
		}
	}
}

// SysctlFollowed says whether auto-scaling makes the node's kernel
// parameters follow its memory - its machine's policy: the assistant
// never proposes those (tools.SysctlFollower).
func (e *aiEnv) SysctlFollowed(nodeID string) bool {
	n, ok := e.a.store.Get(nodeID)
	if !ok || n.MachineID == "" {
		return false
	}
	m, ok := e.a.machines.Get(n.MachineID)
	return ok && m.Spec.Autoscale != nil && m.Spec.Autoscale.Sysctl && m.Spec.Autoscale.Mode != machines.AutoscaleOff
}
