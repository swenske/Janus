// Package agent runs the AI assistant's turns: the question, scrubbed
// and pseudonymized, to the conversation's provider; each tool it calls
// run with the asker's own rights - checked again before every call -,
// audited, its output scrubbed and pseudonymized before it leaves; the
// answer's aliases put back for its author. Read tools only: what the
// assistant may change comes later, through proposals a human approves.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/conversations"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/prompt"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/provider"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/redact"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/settings"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/tools"
)

// retryable says whether err is the provider's own failure: a 5xx, or an
// error the server sent in its stream - never a refusal of the request
// (4xx: a key, a limit, a model that doesn't exist).
func retryable(err error) bool {
	var pe *provider.Error
	return errors.As(err, &pe) && (pe.Status == 0 || pe.Status >= 500)
}

// Errors a page is told.
var (
	ErrDisabled  = errors.New("the AI assistant is turned off")
	ErrBusy      = errors.New("this conversation is already answering")
	ErrTooMany   = errors.New("the assistant answers too many conversations at once - try again in a moment")
	ErrBudget    = errors.New("your daily token budget for the assistant is spent")
	ErrConnector = errors.New("no such connector or model")
)

// Agent runs the conversations' turns.
type Agent struct {
	Settings *settings.Store
	Store    *conversations.Store
	Docs     *knowledge.Index
	Budget   *Budget
	// NewProvider makes a connector (provider.New; tests swap it).
	NewProvider func(provider.Config) (provider.Provider, error)
	// MaxRuns at once on this Controller (default 8).
	MaxRuns int
	// Board holds the proposals waiting for their decision.
	Board *proposals.Board
	now   func() time.Time

	mu   sync.Mutex
	runs map[string]*Run
}

// New is an agent.
func New(s *settings.Store, st *conversations.Store, docs *knowledge.Index, b *Budget) *Agent {
	return &Agent{Settings: s, Store: st, Docs: docs, Budget: b, NewProvider: provider.New, MaxRuns: 8, Board: &proposals.Board{}, now: time.Now, runs: map[string]*Run{}}
}

// Create starts account's conversation on a connector (empty: the
// default) and model (empty: the connector's).
func (a *Agent) Create(account, connector, model string, changes bool) (*conversations.Conversation, error) {
	s := a.Settings.Get()
	if !s.Policy.Enabled {
		return nil, ErrDisabled
	}
	c, ok := a.Settings.ConnectorFor(account, connector)
	if !ok {
		return nil, ErrConnector
	}
	if model == "" {
		model = c.Model
	}
	if model != c.Model && !contains(c.Models, model) {
		return nil, ErrConnector
	}
	system, version := prompt.System(a.Docs, c.Compact)
	system += prompt.Identity(model, c.Name, kindName(c.Kind), "")
	conv := &conversations.Conversation{
		ID: conversations.NewID(), Account: account, Created: a.now().UTC(),
		Connector: c.Ref(), Host: c.Host(), Model: model, Prompt: version, System: system,
	}
	// The proposals' tools when the policy has them and the account may
	// change something somewhere - fixed for the conversation (the
	// provider caches the tools); each call checks the node again.
	for _, t := range tools.All() {
		if t.Offered(s.Policy.Proposals && changes, !s.Policy.GitHubOff) {
			conv.Tools = append(conv.Tools, t.Name)
		}
	}
	if s.Policy.Pseudonymize {
		conv.Pseudonyms = redact.NewTable()
	}
	if err := a.Store.Save(conv); err != nil {
		return nil, err
	}
	return conv, nil
}

// kindName is a connector's kind as the prompt and the panel say it.
func kindName(k provider.Kind) string {
	switch k {
	case provider.Anthropic:
		return "Anthropic's API"
	case provider.OpenAI:
		return "an OpenAI-compatible API"
	case provider.Gemini:
		return "Google's Gemini API"
	case provider.Fake:
		return "the test connector, no model"
	}
	return string(k)
}

// identity is the line the conversation opens its answers with: the
// model that answered - as the provider said - and where it was asked.
func identity(served, asked string, c settings.Connector) string {
	m := served
	if m == "" {
		m = asked
	}
	s := m
	if served != "" && asked != "" && !strings.EqualFold(served, asked) && !strings.HasPrefix(served, asked) {
		s += " (asked for " + asked + ")"
	}
	s += " - connector " + c.Name + ", " + kindName(c.Kind)
	if h := c.Host(); h != "" {
		s += ", " + h
	}
	return s
}

func contains(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}

// Turn is a question and who asks it.
type Turn struct {
	Account  string
	Question string
	// Page is the route the question was asked on; Context the
	// Controller's note for the turn (role, page, mode) - Controller-made
	// values only, never the user's.
	Page    string
	Context string
	// Env is the asker's view of the fleet; Names the inventory's names
	// for pseudonyms, by the kinds redact.Restore knows: host (node
	// names), cluster, label.
	Env   tools.Env
	Names map[string][]string
	// Check says whether the asker may still go on: account, session or
	// token, sign-in steps.
	Check func() error
	// Audit records a tool's call that sent a node's data to the
	// provider (never its content).
	Audit func(tool, node string, err error)
}

// Run is the conversation's current or last run.
func (a *Agent) Run(account, conv string) *Run {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.runs[conv]
	if r == nil || r.Account != account {
		return nil
	}
	return r
}

// Ask answers t in conversation id, in the background.
func (a *Agent) Ask(id string, t Turn) (*Run, error) {
	s := a.Settings.Get()
	if !s.Policy.Enabled {
		return nil, ErrDisabled
	}
	conv, err := a.Store.Get(t.Account, id)
	if err != nil {
		return nil, err
	}
	c, ok := a.Settings.ConnectorFor(t.Account, conv.Connector)
	if !ok {
		return nil, fmt.Errorf("%w: this conversation's connector was removed - start a new one", ErrConnector)
	}
	// The shared connectors' budget: an account's own connector is its
	// own bill.
	if a.Budget != nil && !c.Personal && !a.Budget.Left(t.Account, s.Policy.DailyTokens, a.now()) {
		return nil, ErrBudget
	}
	a.mu.Lock()
	if r := a.runs[id]; r != nil && !r.Done() {
		a.mu.Unlock()
		return nil, ErrBusy
	}
	active := 0
	for k, r := range a.runs {
		if r.Done() {
			delete(a.runs, k)
		} else {
			active++
		}
	}
	if active >= a.MaxRuns {
		a.mu.Unlock()
		return nil, ErrTooMany
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := newRun(id, t.Account, cancel)
	a.runs[id] = r
	a.mu.Unlock()
	go func() {
		defer cancel()
		a.run(ctx, r, conv, t, c, s.Policy)
	}()
	return r, nil
}

func title(q string) string {
	q = strings.Join(strings.Fields(q), " ")
	if utf8.RuneCountInString(q) > 80 {
		return string([]rune(q)[:80]) + "…"
	}
	return q
}

// learnEnv feeds the secrets a tool masked to the conversation, and
// shows its proposals.
type learnEnv struct {
	tools.Env
	scr     *redact.Scrubber
	propose func(context.Context, proposals.Proposal, proposals.Apply, string) (proposals.Proposal, error)
}

func (e learnEnv) Learn(secrets ...string) { e.scr.Learn(secrets...) }

func (e learnEnv) Propose(ctx context.Context, p proposals.Proposal, apply proposals.Apply, check string) (proposals.Proposal, error) {
	return e.propose(ctx, p, apply, check)
}

// actions says whether conv has the proposals' tools.
func actions(conv *conversations.Conversation) bool {
	for _, name := range conv.Tools {
		if t, ok := tools.Get(name); ok && t.Effect == tools.Action {
			return true
		}
	}
	return false
}

func (a *Agent) run(ctx context.Context, r *Run, conv *conversations.Conversation, t Turn, c settings.Connector, pol settings.Policy) {
	scr := &redact.Scrubber{}
	scr.Learn(conv.Secrets...)
	var ps *redact.Pseudonymizer
	if conv.Pseudonyms != nil {
		ps = redact.NewPseudonymizer(conv.Pseudonyms)
		for kind, names := range t.Names {
			ps.Names(kind, names...)
		}
	}
	send := func(s string) (string, int) {
		out, n := scr.Text(s)
		if ps != nil {
			out = ps.Alias(out)
		}
		return out, n
	}
	show := func(s string) string {
		if ps != nil {
			return ps.Restore(s)
		}
		return s
	}
	entry := func(e conversations.Entry) {
		e.At = a.now().UTC()
		conv.Entries = append(conv.Entries, e)
		r.publish(Event{Type: "entry", Entry: &e})
	}
	save := func() error {
		conv.Secrets = scr.Learnt()
		return a.Store.Save(conv)
	}
	fail := func(err error) {
		msg := err.Error()
		if errors.Is(err, context.Canceled) {
			msg = "stopped"
		}
		entry(conversations.Entry{Kind: "error", Text: show(msg)})
		_ = save()
		r.publish(Event{Type: "failure", Text: show(msg)})
	}

	// A proposal: shown to the asker, waited for, its outcome kept in
	// the conversation.
	propose := func(ctx context.Context, p proposals.Proposal, apply proposals.Apply, check string) (proposals.Proposal, error) {
		if !a.Settings.Get().Policy.Proposals {
			return p, errors.New("proposing changes is turned off on this Controller: say what to change instead")
		}
		if ps != nil {
			if left := redact.Leftover(check); len(left) > 0 {
				return p, fmt.Errorf("%s: no real value has these aliases - write only values you were given", strings.Join(left, ", "))
			}
		}
		p = a.Board.Open(t.Account, p, apply, func(q proposals.Proposal) {
			r.publish(Event{Type: "proposal", Proposal: &q})
		})
		entry(conversations.Entry{Kind: "proposal", Proposal: &p})
		at := len(conv.Entries) - 1
		if err := save(); err != nil {
			return p, err
		}
		out := a.Board.Await(ctx, p.ID)
		conv.Entries[at].Proposal = &out
		return out, save()
	}

	mode := "Mode: read-only (tools read; say what to change in the answer)."
	if actions(conv) && pol.Proposals {
		mode = "Mode: you may propose changes with the propose_* tools; the user approves or rejects each."
	}
	q, _ := send(t.Question)
	note, _ := send(strings.TrimSpace(t.Context + "\n" + mode + "\n" + languageNote(t.Question)))
	conv.Messages = append(conv.Messages, provider.Message{Role: provider.User, Text: q, Context: note})
	entry(conversations.Entry{Kind: "user", Text: t.Question, Page: t.Page})
	if conv.Title == "" {
		conv.Title = title(t.Question)
	}
	if err := save(); err != nil {
		fail(err)
		return
	}
	pc, err := c.Config(conv.Model)
	if err != nil {
		fail(err)
		return
	}
	p, err := a.NewProvider(pc)
	if err != nil {
		fail(err)
		return
	}
	var defs []provider.Tool
	for _, name := range conv.Tools {
		if tl, ok := tools.Get(name); ok {
			defs = append(defs, provider.Tool{Name: tl.Name, Description: tl.Description, Schema: tl.Schema})
		}
	}

	calls, overLimit, retried, askedAgain := 0, false, false, false
	// The calls of this turn: the same one again gets its first result's
	// place, not a second run - a small model called haproxy_stats twelve
	// times with the same input.
	called := map[string]bool{}
	refused := 0
	for round := 0; ; round++ {
		req := provider.Request{System: conv.System, Tools: defs, Messages: conv.Messages}
		if len(defs) > 0 {
			req.Choice = choice(round, refused, overLimit, c.Kind, t, t.Names["host"])
			req.Tools = roundTools(req.Choice, defs)
		}
		if err := t.Check(); err != nil {
			fail(err)
			return
		}
		if a.Budget != nil && !c.Personal && !a.Budget.Left(t.Account, pol.DailyTokens, a.now()) {
			fail(ErrBudget)
			return
		}
		var text, thinking strings.Builder
		textOut, thinkOut := &restorer{show: show}, &restorer{show: show}
		// talked: a round that must call a tool answered in text past
		// forcedTextLimit, and was cut.
		talked := false
		stream := func() (provider.Answer, error) {
			sctx, cut := context.WithCancel(ctx)
			defer cut()
			return p.Stream(sctx, req, func(e provider.Event) {
				switch e.Kind {
				case provider.EventText:
					text.WriteString(e.Text)
					// A round that must call a tool shows no text while
					// it runs: its entry shows what it kept.
					if req.Choice == provider.ChoiceTool {
						if text.Len() > forcedTextLimit && !talked {
							talked = true
							cut()
						}
						return
					}
					if s := textOut.add(e.Text); s != "" {
						r.publish(Event{Type: "text", Text: s})
					}
				case provider.EventThinking:
					thinking.WriteString(e.Text)
					if s := thinkOut.add(e.Text); s != "" {
						r.publish(Event{Type: "thinking", Text: s})
					}
				case provider.EventCall:
					if e.Text != skipLookup {
						r.publish(Event{Type: "tool", Text: e.Text})
					}
				}
			})
		}
		ans, err := stream()
		// Made to call a tool, the model answered in text instead: a
		// server that holds it to tool_choice "required" with a grammar
		// (llama.cpp) never lets it end - qwen3-30b wrote 19,000 tokens
		// of made-up turns, the question's whole time. Cut, the round is
		// asked again with every tool and the model's choice.
		if talked && ctx.Err() == nil {
			text.Reset()
			req.Choice, req.Tools = provider.ChoiceAuto, defs
			ans, err = stream()
		}
		// A server's own failure mid-answer - a local server that
		// couldn't parse what its model wrote ("output that does not
		// match the expected format") - is asked once more, once a turn,
		// when nothing of the answer was shown yet.
		if err != nil && !retried && text.Len() == 0 && ctx.Err() == nil && retryable(err) {
			retried = true
			ans, err = stream()
		}
		// An answer with nothing in it - gpt-oss-20b, now and then,
		// after a search - is asked once more, told to answer: the user
		// would see nothing.
		if err == nil && empty(ans) && !askedAgain && len(req.Tools) > 0 && ctx.Err() == nil {
			askedAgain = true
			conv.Usage.Add(ans.Usage)
			if a.Budget != nil && !c.Personal {
				a.Budget.Add(t.Account, ans.Usage.Input+ans.Usage.Output, a.now())
			}
			req.Choice = provider.ChoiceNone
			ans, err = stream()
		}
		if err != nil {
			fail(err)
			return
		}
		conv.Usage.Add(ans.Usage)
		if a.Budget != nil && !c.Personal {
			a.Budget.Add(t.Account, ans.Usage.Input+ans.Usage.Output, a.now())
		}
		// Nothing to look up (skipLookup): the round leaves nothing
		// behind - the next one offers every tool.
		if req.Choice == provider.ChoiceTool {
			if rest, skipped := withoutSkip(ans.Message.Calls); skipped {
				if len(rest) == 0 {
					continue
				}
				ans.Message.Calls = rest
			}
		}
		conv.Messages = append(conv.Messages, ans.Message)
		// Who answers: said by the Controller on the conversation's
		// first answer, and again when another model answers (a
		// provider's fallback).
		if who := lastIdentity(conv); who == nil {
			entry(conversations.Entry{Kind: "identity", Model: or(ans.Model, conv.Model), Text: identity(ans.Model, conv.Model, c)})
		} else if ans.Model != "" && !strings.EqualFold(ans.Model, who.Model) {
			entry(conversations.Entry{Kind: "identity", Model: ans.Model, Text: identity(ans.Model, conv.Model, c)})
		}
		u := ans.Usage
		if ans.Message.Text != "" || ans.Message.Thinking != "" || len(ans.Message.Calls) == 0 {
			// Shown with only the links it could know (links.go).
			shown := unlinkUnknown(show(ans.Message.Text), a.Docs, knownLinks(conv))
			entry(conversations.Entry{Kind: "assistant", Text: shown, Thinking: show(ans.Message.Thinking), Model: ans.Model, Usage: &u, Stop: ans.Stop})
		}
		if err := save(); err != nil {
			fail(err)
			return
		}
		if ans.Stop != provider.StopTools {
			r.publish(Event{Type: "done"})
			return
		}
		// Told to answer, it called again anyway: past the limit, the
		// turn ends; a server that ignores the choice gets its calls
		// refused or run, up to the limit.
		if overLimit {
			fail(fmt.Errorf("the assistant kept calling tools past this turn's limit (%d)", pol.MaxToolCalls))
			return
		}
		var results []provider.Result
		for _, call := range ans.Message.Calls {
			calls++
			res := provider.Result{CallID: call.ID, Name: call.Name}
			if calls > pol.MaxToolCalls {
				overLimit = true
				res.IsError, res.Content = true, fmt.Sprintf("Not run: this turn's limit of %d tool calls is reached. Answer with what you have, saying what you couldn't check.", pol.MaxToolCalls)
				results = append(results, res)
				continue
			}
			if err := t.Check(); err != nil {
				fail(err)
				return
			}
			if key := callKey(call); called[key] {
				refused++
				res.IsError, res.Content = true, "Not run again: you already called "+call.Name+" with this same input in this turn - its result is above. Use it, call another tool, or answer."
				results = append(results, res)
				entry(conversations.Entry{Kind: "tool", Tool: call.Name, Input: json.RawMessage(show(string(call.Input))), Sent: res.Content, IsError: true})
				continue
			} else {
				called[key] = true
			}
			out, ent := a.call(ctx, conv, t, scr, call, show, send, propose)
			res.Content, res.IsError, res.Sources = out.Content, out.IsError, out.Sources
			results = append(results, res)
			entry(ent)
			if ctx.Err() != nil {
				fail(ctx.Err())
				return
			}
		}
		conv.Messages = append(conv.Messages, provider.Message{Role: provider.User, Results: results})
		if err := save(); err != nil {
			fail(err)
			return
		}
	}
}

// call runs one tool call: its input's aliases put back, run as the
// asker, audited, its output scrubbed (and pseudonymized) - the
// documentation's sections excepted, public and citable.
func (a *Agent) call(ctx context.Context, conv *conversations.Conversation, t Turn, scr *redact.Scrubber, call provider.Call,
	show func(string) string, send func(string) (string, int),
	propose func(context.Context, proposals.Proposal, proposals.Apply, string) (proposals.Proposal, error)) (provider.Result, conversations.Entry) {
	ent := conversations.Entry{Kind: "tool", Tool: call.Name}
	tl, ok := tools.Get(call.Name)
	if !ok || !contains(conv.Tools, call.Name) {
		msg := fmt.Sprintf("no tool %q", call.Name)
		ent.Sent, ent.IsError, ent.Input = msg, true, call.Input
		return provider.Result{Content: msg, IsError: true}, ent
	}
	input := json.RawMessage(show(string(call.Input)))
	if !json.Valid(input) || tl.Online {
		input = call.Input
	}
	ent.Input = input
	out, err := tl.Run(ctx, learnEnv{t.Env, scr, propose}, input)
	var node struct {
		Node string `json:"node"`
	}
	_ = json.Unmarshal(input, &node)
	if t.Audit != nil && node.Node != "" {
		t.Audit(call.Name, node.Node, err)
	}
	res := provider.Result{}
	if err != nil {
		res.IsError = true
		out = err.Error()
	}
	if strings.HasPrefix(call.Name, "docs_") || call.Name == "haproxy_keyword" {
		res.Content = out
		if !res.IsError {
			var docs []tools.DocResult
			if json.Unmarshal([]byte(out), &docs) == nil {
				for _, d := range docs {
					head := d.Title
					if d.Section != "" {
						head += " - " + d.Section
					}
					res.Sources = append(res.Sources, provider.Source{Title: head, URL: d.URL, Text: "[id " + d.ID + "]\n" + d.Text})
				}
			}
		}
	} else {
		res.Content, ent.Removed = send(out)
	}
	ent.Sent, ent.IsError = res.Content, res.IsError
	return res, ent
}

// lastIdentity is the conversation's last identity entry.
func lastIdentity(conv *conversations.Conversation) *conversations.Entry {
	for i := len(conv.Entries) - 1; i >= 0; i-- {
		if conv.Entries[i].Kind == "identity" {
			return &conv.Entries[i]
		}
	}
	return nil
}

// callKey is a call's tool and input, keys sorted.
func callKey(c provider.Call) string {
	var v any
	if json.Unmarshal(c.Input, &v) != nil {
		return c.Name + "\x00" + string(c.Input)
	}
	b, _ := json.Marshal(v)
	return c.Name + "\x00" + string(b)
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// restorer puts the aliases back in a stream: only up to the last
// whitespace (an alias has none), so one cut in two is restored whole.
type restorer struct {
	show    func(string) string
	raw     string
	emitted int // bytes of show(raw[:stable]) sent
}

func (r *restorer) add(piece string) string {
	r.raw += piece
	cut := strings.LastIndexAny(r.raw, " \n\t")
	if cut < 0 {
		return ""
	}
	shown := r.show(r.raw[:cut+1])
	if len(shown) <= r.emitted {
		return ""
	}
	out := shown[r.emitted:]
	r.emitted = len(shown)
	return out
}

// empty says whether an answer ended with nothing for the user: no
// text, no call.
func empty(ans provider.Answer) bool {
	return ans.Stop == provider.StopEnd && strings.TrimSpace(ans.Message.Text) == "" && len(ans.Message.Calls) == 0
}
