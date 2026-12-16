package agent

import (
	"strings"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/provider"
)

func TestNamesNode(t *testing.T) {
	nodes := []string{"edge-1", "edge-12", "lb.paris"}
	for q, want := range map[string]bool{
		"Quelle version tourne sur edge-1 ?":       true,
		"Redémarre edge-1.":                        true,
		"EDGE-1 est-il à jour ?":                   true,
		"Et edge‑1 ?":                              true,
		"Et sur `edge-12` ?":                       true,
		"lb.paris va bien ?":                       true,
		"Sur quel port écoute l'API d'un nœud ?":   false,
		"edge-123 ne répond plus":                  false,
		"Combien de nœuds edge-x dans la flotte ?": false,
		"": false,
	} {
		if got := namesNode(q, nodes); got != want {
			t.Errorf("%q: %v", q, got)
		}
	}
}

func TestChoice(t *testing.T) {
	nodes := []string{"edge-1"}
	const lm, claude = provider.OpenAI, provider.Anthropic
	for _, c := range []struct {
		round, refused int
		over           bool
		kind           provider.Kind
		q, page        string
		want           provider.Choice
	}{
		{0, 0, false, lm, "Comment ajouter un nœud ?", "", provider.ChoiceTool},
		{0, 0, false, provider.Gemini, "Comment ajouter un nœud ?", "#/nodes", provider.ChoiceTool},
		{0, 0, false, lm, "Version de edge-1 ?", "", provider.ChoiceAuto},
		{0, 0, false, lm, "Quels serveurs sont DOWN sur ce nœud ?", "/nodes/8edaa3f84e1b4aaf/haproxy", provider.ChoiceAuto},
		{0, 0, false, claude, "Comment ajouter un nœud ?", "", provider.ChoiceAuto},
		{1, 0, false, lm, "Comment ajouter un nœud ?", "", provider.ChoiceAuto},
		{3, 2, false, lm, "Version de edge-1 ?", "", provider.ChoiceNone},
		{3, 2, false, claude, "Version de edge-1 ?", "", provider.ChoiceNone},
		{3, 1, false, lm, "Version de edge-1 ?", "", provider.ChoiceAuto},
		{5, 0, true, lm, "Version de edge-1 ?", "", provider.ChoiceNone},
	} {
		if got := choice(c.round, c.refused, c.over, c.kind, Turn{Question: c.q, Page: c.page}, nodes); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
	defs := []provider.Tool{{Name: "fleet_nodes"}, {Name: "docs_search"}, {Name: "node_version"}, {Name: "janus_releases"}}
	if got := roundTools(provider.ChoiceTool, defs); len(got) != 3 || got[0].Name != "docs_search" || got[1].Name != "janus_releases" || got[2].Name != skipLookup {
		t.Errorf("lookups %+v", got)
	}
	if got := roundTools(provider.ChoiceAuto, defs); len(got) != 4 {
		t.Errorf("auto %+v", got)
	}
	if got := roundTools(provider.ChoiceTool, defs[:1]); len(got) != 1 {
		t.Errorf("no lookup tool: %+v", got)
	}
}

// The turn's rounds: a question naming no node must start with a call;
// two refused repeats and the next round must answer.
func TestTurnChoices(t *testing.T) {
	call := func(id string) provider.Step {
		return provider.Step{Calls: []provider.Call{provider.CallOf(id, "fleet_nodes", map[string]any{})}}
	}
	a, script, conv := setup(t, false, call("c1"), call("c2"), call("c3"), provider.Step{Text: "Done."})
	r, err := a.Ask(conv.ID, turn("Combien de nœuds ?"))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r)
	var got []provider.Choice
	for _, req := range script.Got {
		got = append(got, req.Choice)
	}
	if len(script.Got) > 1 {
		first := script.Got[0].Tools
		if len(first) >= len(script.Got[1].Tools) || first[0].Name != "docs_read" || first[len(first)-1].Name != skipLookup {
			t.Errorf("first round's tools %+v", first)
		}
		for _, tl := range script.Got[1].Tools {
			if tl.Name == skipLookup {
				t.Errorf("%s offered past the first round", skipLookup)
			}
		}
	}
	want := []provider.Choice{provider.ChoiceTool, provider.ChoiceAuto, provider.ChoiceAuto, provider.ChoiceNone}
	if len(got) != len(want) {
		t.Fatalf("choices %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("choices %q, want %q", got, want)
			break
		}
	}
	// A question naming the node: the model's choice from the start.
	a, script, conv = setup(t, false, provider.Step{Text: "Fine."})
	r, err = a.Ask(conv.ID, turn("Is "+nodeName+" fine?"))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r)
	if len(script.Got) != 1 || script.Got[0].Choice != provider.ChoiceAuto {
		t.Errorf("choices %+v", script.Got)
	}
}

// An empty answer is asked once more, told to answer; what the user sees
// is the second.
func TestEmptyAnswerAskedAgain(t *testing.T) {
	a, script, conv := setup(t, false, provider.Step{}, provider.Step{Text: "edge-1 is fine."})
	r, err := a.Ask(conv.ID, turn("Is "+nodeName+" fine?"))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r)
	if len(script.Got) != 2 || script.Got[1].Choice != provider.ChoiceNone {
		t.Fatalf("rounds %+v", script.Got)
	}
	got, _ := a.Store.Get("alice", conv.ID)
	var answers []string
	for _, e := range got.Entries {
		if e.Kind == "assistant" {
			answers = append(answers, e.Text)
		}
	}
	if len(answers) != 1 || answers[0] != "edge-1 is fine." {
		t.Errorf("answers %q", answers)
	}
	if got.Usage.Input != 200 {
		t.Errorf("usage %+v: both answers count", got.Usage)
	}
}

func TestNothingToLookUp(t *testing.T) {
	// The question is about the assistant: it calls skipLookup, and the
	// round leaves nothing behind - the next offers every tool.
	a, script, conv := setup(t, false,
		provider.Step{Text: "(thinking out loud)", Calls: []provider.Call{provider.CallOf("s1", skipLookup, map[string]any{})}},
		provider.Step{Text: "Je suis fake."})
	r, err := a.Ask(conv.ID, turn("Quel modèle es-tu ?"))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r)
	if len(script.Got) != 2 || script.Got[0].Choice != provider.ChoiceTool || script.Got[1].Choice != provider.ChoiceAuto {
		t.Fatalf("rounds %+v", script.Got)
	}
	if n := len(script.Got[1].Tools); n <= len(script.Got[0].Tools)-1 {
		t.Errorf("second round offers %d tools: not every one", n)
	}
	for _, m := range script.Got[1].Messages {
		for _, c := range m.Calls {
			if c.Name == skipLookup {
				t.Errorf("the skipped round is still in the conversation: %+v", m)
			}
		}
		if len(m.Results) > 0 {
			t.Errorf("a result for the skipped round: %+v", m)
		}
	}
	got, _ := a.Store.Get("alice", conv.ID)
	var answers []string
	for _, e := range got.Entries {
		switch e.Kind {
		case "assistant":
			answers = append(answers, e.Text)
		case "tool":
			t.Errorf("tool entry %+v", e)
		}
	}
	if len(answers) != 1 || answers[0] != "Je suis fake." {
		t.Errorf("answers %q", answers)
	}

	// Beside a search: the search runs, the skip is dropped.
	a, script, conv = setup(t, false,
		provider.Step{Calls: []provider.Call{
			provider.CallOf("d1", "docs_search", map[string]any{"query": "ports"}),
			provider.CallOf("s1", skipLookup, map[string]any{}),
		}},
		provider.Step{Text: "9505."})
	r, err = a.Ask(conv.ID, turn("Quel port ?"))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r)
	if len(script.Got) != 2 {
		t.Fatalf("rounds %+v", script.Got)
	}
	var calls, results int
	for _, m := range script.Got[1].Messages {
		calls += len(m.Calls)
		results += len(m.Results)
	}
	if calls != 1 || results != 1 {
		t.Errorf("%d calls, %d results in the conversation, want the search alone", calls, results)
	}
}

func TestForcedRoundThatTalks(t *testing.T) {
	// Made to call a tool, the model answers in text and can't stop (a
	// grammar-held server): cut, the round is asked again freely.
	long := strings.Repeat("qwen.assistant <think> again </think> ", 80)
	a, script, conv := setup(t, false, provider.Step{Text: long}, provider.Step{Text: "Je suis fake."})
	r, err := a.Ask(conv.ID, turn("Quel modèle es-tu ?"))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, r)
	if len(script.Got) != 2 || script.Got[0].Choice != provider.ChoiceTool || script.Got[1].Choice != provider.ChoiceAuto {
		t.Fatalf("rounds %+v", script.Got)
	}
	if len(script.Got[1].Tools) <= len(script.Got[0].Tools) {
		t.Errorf("the round asked again offers %d tools: not every one", len(script.Got[1].Tools))
	}
	got, _ := a.Store.Get("alice", conv.ID)
	var answers []string
	for _, e := range got.Entries {
		if e.Kind == "assistant" {
			answers = append(answers, e.Text)
		}
	}
	if len(answers) != 1 || answers[0] != "Je suis fake." {
		t.Errorf("answers %q", answers)
	}
}
