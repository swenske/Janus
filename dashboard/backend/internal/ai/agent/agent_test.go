package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/conversations"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/knowledge"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/provider"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/settings"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/tools"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

type sealer struct{}

func (sealer) Seal(p []byte, purpose string) ([]byte, error) {
	return append([]byte(purpose+"|"), p...), nil
}

func (sealer) Open(b []byte, purpose string) ([]byte, error) {
	if !bytes.HasPrefix(b, []byte(purpose+"|")) {
		return nil, errors.New("no")
	}
	return b[len(purpose)+1:], nil
}

var docs *knowledge.Index

func init() {
	var err error
	if docs, err = knowledge.Load(); err != nil {
		panic(err)
	}
}

// env: one node whose labels hold what must never leave.
type env struct{}

const (
	apiToken = "janus_0a1b2c_00112233445566778899aabbccddeeff"
	realIP   = "10.20.30.40"
	nodeName = "edge-paris-1"
)

func (env) Nodes() []tools.NodeInfo {
	return []tools.NodeInfo{{ID: "n1", Name: nodeName, Labels: map[string]string{"note": "token=" + apiToken, "vip": realIP}}}
}
func (env) Node(string) (*store.Node, nodeproxy.User, error) {
	return nil, nodeproxy.User{}, errors.New("no node in this test")
}
func (env) Change(string) (*store.Node, nodeproxy.User, error) {
	return nil, nodeproxy.User{}, errors.New("no node in this test")
}
func (env) Docs() *knowledge.Index        { return docs }
func (env) Clusters() []tools.ClusterInfo { return nil }
func (env) Learn(...string)               {}

func setup(t *testing.T, pseudo bool, steps ...provider.Step) (*Agent, *provider.Script, *conversations.Conversation) {
	t.Helper()
	dir := t.TempDir()
	ss, err := settings.Open(dir, sealer{}, false)
	if err != nil {
		t.Fatal(err)
	}
	ss.AllowFake = true
	s := settings.Defaults()
	s.Policy.Enabled, s.Policy.Default, s.Policy.Pseudonymize, s.Policy.MaxToolCalls = true, "fake", pseudo, 3
	s.Connectors = []settings.Connector{{ID: "fake", Name: "Test", Kind: provider.Fake, Model: "fake"}}
	if _, err := ss.Set(s); err != nil {
		t.Fatal(err)
	}
	script := &provider.Script{Steps: steps}
	a := New(ss, conversations.Open(dir+"/conv", sealer{}), docs, OpenBudget(dir+"/budget.json"))
	a.NewProvider = func(c provider.Config) (provider.Provider, error) { c.Script = script; return provider.New(c) }
	conv, err := a.Create("alice", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	return a, script, conv
}

func wait(t *testing.T, r *Run) []Event {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		evs, wake, done := r.Since(0)
		if done {
			return evs
		}
		select {
		case <-wake:
		case <-deadline:
			t.Fatal("the run never ended")
		}
	}
}

func turn(q string) Turn {
	return Turn{Account: "alice", Question: q, Context: "Role: admin.", Env: env{}, Names: map[string][]string{"host": {nodeName}}, Check: func() error { return nil }}
}

func TestNothingSecretLeaves(t *testing.T) {
	for _, pseudo := range []bool{false, true} {
		a, script, conv := setup(t, pseudo,
			provider.Step{Text: "Listing nodes.", Calls: []provider.Call{provider.CallOf("c1", "fleet_nodes", map[string]any{})}},
			provider.Step{Text: "host1 has a VIP 240.0.0.1."},
		)
		var audited []string
		tr := turn("What about " + nodeName + " at " + realIP + "? my key is sk-ant-api03-abcdefghijklmnopqrstuvwxyz")
		tr.Audit = func(tool, node string, err error) { audited = append(audited, tool+"@"+node) }
		r, err := a.Ask(conv.ID, tr)
		if err != nil {
			t.Fatal(err)
		}
		evs := wait(t, r)
		if last := evs[len(evs)-1]; last.Type != "done" {
			t.Fatalf("pseudo=%v: %+v", pseudo, last)
		}
		sent, _ := json.Marshal(script.Got)
		for _, secret := range []string{apiToken, "sk-ant-api03"} {
			if bytes.Contains(sent, []byte(secret)) {
				t.Errorf("pseudo=%v: %q reached the provider", pseudo, secret)
			}
		}
		for _, real := range []string{realIP, nodeName} {
			if bytes.Contains(sent, []byte(real)) == pseudo {
				t.Errorf("pseudo=%v: %q sent = %v", pseudo, real, !pseudo)
			}
		}
		got, err := a.Store.Get("alice", conv.ID)
		if err != nil {
			t.Fatal(err)
		}
		var kinds []string
		for _, e := range got.Entries {
			kinds = append(kinds, e.Kind)
		}
		if strings.Join(kinds, ",") != "user,identity,assistant,tool,assistant" {
			t.Errorf("entries %v", kinds)
		}
		if id := got.Entries[1]; id.Model != "fake" || !strings.Contains(id.Text, "connector Test") {
			t.Errorf("the identity: %+v", id)
		}
		if tool := got.Entries[3]; strings.Contains(tool.Sent, apiToken) || tool.Removed == 0 {
			t.Errorf("the tool's entry: %+v", tool)
		}
		if pseudo {
			// what the provider got for the node came back as its name
			alias := got.Pseudonyms.Alias[strings.ToLower(nodeName)]
			if alias == "" || !strings.Contains(string(sent), alias) {
				t.Errorf("alias %q not in what was sent", alias)
			}
		}
		if len(got.Messages) != 4 || got.Usage.Input != 200 {
			t.Errorf("messages %d usage %+v", len(got.Messages), got.Usage)
		}
		_ = audited // fleet_nodes names no node: nothing to audit
	}
}

// The model is told what it is, and the conversation says it once: a
// second turn adds no identity.
func TestIdentity(t *testing.T) {
	a, script, conv := setup(t, false, provider.Step{Text: "One."}, provider.Step{Text: "Two."})
	for _, q := range []string{"Which model are you?", "And now?"} {
		r, err := a.Ask(conv.ID, turn(q))
		if err != nil {
			t.Fatal(err)
		}
		wait(t, r)
	}
	if sys := script.Got[0].System; !strings.Contains(sys, "You are the language model `fake`") || !strings.Contains(sys, `connector "Test"`) {
		t.Errorf("the prompt doesn't say who it is:\n%s", sys[max(0, len(sys)-400):])
	}
	got, _ := a.Store.Get("alice", conv.ID)
	n := 0
	for _, e := range got.Entries {
		if e.Kind == "identity" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d identity entries, want 1", n)
	}
}

// The same call twice in a turn runs once: the second gets a refusal
// that points at the first result.
func TestSameCallRunsOnce(t *testing.T) {
	call := func(id string) provider.Step {
		return provider.Step{Calls: []provider.Call{provider.CallOf(id, "fleet_nodes", map[string]any{})}}
	}
	a, script, conv := setup(t, false, call("c1"), call("c2"), provider.Step{Text: "Done."})
	r, err := a.Ask(conv.ID, turn("nodes?"))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r)
	got, _ := a.Store.Get("alice", conv.ID)
	var tools []conversations.Entry
	for _, e := range got.Entries {
		if e.Kind == "tool" {
			tools = append(tools, e)
		}
	}
	if len(tools) != 2 || tools[0].IsError || !tools[1].IsError || !strings.Contains(tools[1].Sent, "already called fleet_nodes") {
		t.Errorf("tool entries %+v", tools)
	}
	if len(script.Got) != 3 {
		t.Errorf("%d rounds", len(script.Got))
	}
}

func TestAnswerShownWithTheRealValues(t *testing.T) {
	a, _, conv := setup(t, true)
	// learn the aliases the way a turn would
	r, err := a.Ask(conv.ID, turn("Is "+nodeName+" at "+realIP+" healthy?"))
	if err == nil {
		wait(t, r) // the script has no step: a failure, the question kept
	}
	got, _ := a.Store.Get("alice", conv.ID)
	ipAlias := got.Pseudonyms.Alias[realIP]
	nodeAlias := got.Pseudonyms.Alias[strings.ToLower(nodeName)]
	if ipAlias == "" || nodeAlias == "" {
		t.Fatalf("aliases %v", got.Pseudonyms.Alias)
	}
	script := &provider.Script{Steps: []provider.Step{{Text: nodeAlias + " answers on " + ipAlias + " fine."}}}
	a.NewProvider = func(c provider.Config) (provider.Provider, error) { c.Script = script; return provider.New(c) }
	// Naming the node: a round free to answer, whose text streams (a
	// round made to call a tool streams none).
	r, err = a.Ask(conv.ID, turn("and "+nodeName+" now?"))
	if err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	for _, e := range wait(t, r) {
		if e.Type == "text" {
			streamed.WriteString(e.Text)
		}
	}
	got, _ = a.Store.Get("alice", conv.ID)
	last := got.Entries[len(got.Entries)-1]
	want := nodeName + " answers on " + realIP + " fine."
	if last.Text != want {
		t.Errorf("shown %q, want %q", last.Text, want)
	}
	if !strings.HasPrefix(want, streamed.String()) || !strings.Contains(streamed.String(), realIP) {
		t.Errorf("streamed %q", streamed.String())
	}
}

func TestStopsWhenTheAskerMayNoLonger(t *testing.T) {
	a, script, conv := setup(t, false,
		provider.Step{Calls: []provider.Call{provider.CallOf("c1", "fleet_nodes", map[string]any{})}},
		provider.Step{Text: "never"},
	)
	var n atomic.Int32
	tr := turn("hi")
	tr.Check = func() error {
		if n.Add(1) > 1 {
			return errors.New("your session ended")
		}
		return nil
	}
	r, _ := a.Ask(conv.ID, tr)
	evs := wait(t, r)
	if last := evs[len(evs)-1]; last.Type != "failure" || last.Text != "your session ended" {
		t.Fatalf("%+v", last)
	}
	if len(script.Got) != 1 {
		t.Errorf("the provider was asked %d times", len(script.Got))
	}
}

func TestToolCallLimit(t *testing.T) {
	call := provider.Call{ID: "c", Name: "fleet_nodes", Input: json.RawMessage(`{}`)}
	a, script, conv := setup(t, false,
		provider.Step{Calls: []provider.Call{call, call}},
		provider.Step{Calls: []provider.Call{call, call}}, // the 4th is over 3
		provider.Step{Text: "with what I have"},
	)
	r, _ := a.Ask(conv.ID, turn("hi"))
	evs := wait(t, r)
	if evs[len(evs)-1].Type != "done" {
		t.Fatalf("%+v", evs[len(evs)-1])
	}
	last := script.Got[2].Messages
	res := last[len(last)-1].Results
	if !res[1].IsError || !strings.Contains(res[1].Content, "limit of 3") {
		t.Errorf("results %+v", res)
	}
}

func TestBusyAndBudget(t *testing.T) {
	block := make(chan struct{})
	a, _, conv := setup(t, false)
	a.NewProvider = func(provider.Config) (provider.Provider, error) { return blocking{block}, nil }
	r, err := a.Ask(conv.ID, turn("one"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Ask(conv.ID, turn("two")); !errors.Is(err, ErrBusy) {
		t.Errorf("busy: %v", err)
	}
	r.Stop()
	close(block)
	wait(t, r)
	if _, err := a.Store.Get("bob", conv.ID); err == nil {
		t.Error("bob opened alice's")
	}
	s := a.Settings.Get()
	s.Policy.DailyTokens = 10
	_, _ = a.Settings.Set(s)
	a.Budget.Add("alice", 10, time.Now())
	if _, err := a.Ask(conv.ID, turn("three")); !errors.Is(err, ErrBudget) {
		t.Errorf("budget: %v", err)
	}
}

type blocking struct{ c chan struct{} }

func (b blocking) Stream(ctx context.Context, _ provider.Request, _ func(provider.Event)) (provider.Answer, error) {
	select {
	case <-ctx.Done():
		return provider.Answer{}, ctx.Err()
	case <-b.c:
		return provider.Answer{}, errors.New("unblocked")
	}
}
func (blocking) Models(context.Context) ([]string, error) { return nil, nil }

// A server's own failure mid-answer is asked once more, once a turn; a
// refusal (4xx) never.
func TestServerFailureAskedOnceMore(t *testing.T) {
	broke := &provider.Error{Message: `{"code":500,"message":"The model produced output that does not match the expected format"}`}
	call := provider.Call{ID: "c", Name: "fleet_nodes", Input: json.RawMessage(`{}`)}
	a, script, conv := setup(t, false,
		provider.Step{Err: broke},
		provider.Step{Calls: []provider.Call{call}},
		provider.Step{Err: broke}, // the turn's second: it fails
	)
	r, _ := a.Ask(conv.ID, turn("hi"))
	evs := wait(t, r)
	if last := evs[len(evs)-1]; last.Type != "failure" || len(script.Got) != 3 {
		t.Fatalf("%d calls, last %+v", len(script.Got), last)
	}

	a, script, conv = setup(t, false, provider.Step{Err: &provider.Error{Status: 429, Message: "rate limited"}}, provider.Step{Text: "no"})
	r, _ = a.Ask(conv.ID, turn("hi"))
	if evs := wait(t, r); evs[len(evs)-1].Type != "failure" || len(script.Got) != 1 {
		t.Fatalf("a 429 asked again: %d calls", len(script.Got))
	}

	a, script, conv = setup(t, false, provider.Step{Err: &provider.Error{Status: 503, Message: "busy"}}, provider.Step{Text: "fine"})
	r, _ = a.Ask(conv.ID, turn("hi"))
	if evs := wait(t, r); evs[len(evs)-1].Type != "done" || len(script.Got) != 2 {
		t.Fatalf("a 503: %d calls, %+v", len(script.Got), evs[len(evs)-1])
	}
}
