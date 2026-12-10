package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Script is the fake connector: each call answers with the next step,
// and records the request it got - what a test checks was sent.
type Script struct {
	mu    sync.Mutex
	Steps []Step
	Got   []Request
}

// Step is one scripted answer: text, then tool calls (Stop tools) or
// none (Stop end).
type Step struct {
	Text  string
	Calls []Call
	Err   error
}

// Stream answers with the next step.
func (s *Script) Stream(ctx context.Context, r Request, on func(Event)) (Answer, error) {
	s.mu.Lock()
	b, _ := json.Marshal(r)
	var cp Request
	_ = json.Unmarshal(b, &cp)
	s.Got = append(s.Got, cp)
	if len(s.Steps) == 0 {
		s.mu.Unlock()
		return Answer{}, errors.New("fake: no step left")
	}
	st := s.Steps[0]
	s.Steps = s.Steps[1:]
	s.mu.Unlock()
	if st.Err != nil {
		return Answer{}, st.Err
	}
	if err := ctx.Err(); err != nil {
		return Answer{}, err
	}
	if st.Text != "" {
		on(Event{Kind: EventText, Text: st.Text})
	}
	m := Message{Role: Assistant, Text: st.Text, Calls: st.Calls}
	for _, c := range st.Calls {
		on(Event{Kind: EventCall, Text: c.Name})
	}
	m.Raw, _ = json.Marshal(map[string]any{"text": st.Text, "calls": st.Calls})
	stop := StopEnd
	if len(st.Calls) > 0 {
		stop = StopTools
	}
	return Answer{Message: m, Stop: stop, Usage: Usage{Input: 100, Output: 10}, Model: "fake"}, nil
}

// Models lists the fake model.
func (s *Script) Models(context.Context) ([]string, error) { return []string{"fake"}, nil }

// Calls is a helper for scripts: one call.
func CallOf(id, name string, input any) Call {
	b, err := json.Marshal(input)
	if err != nil {
		panic(fmt.Sprint(err))
	}
	return Call{ID: id, Name: name, Input: b}
}

// demo is the test connector without a script (the UI preview): it
// lists the fleet, then answers with what it got - every part of a turn,
// no model.
type demo struct{}

func (demo) Stream(ctx context.Context, r Request, on func(Event)) (Answer, error) {
	if err := ctx.Err(); err != nil {
		return Answer{}, err
	}
	last := r.Messages[len(r.Messages)-1]
	s := &Script{}
	offered := func(name string) bool {
		for _, t := range r.Tools {
			if t.Name == name {
				return true
			}
		}
		return false
	}
	switch {
	case len(last.Results) > 0 && strings.HasPrefix(last.Results[0].Name, "propose_"):
		s.Steps = []Step{{Text: "The proposal's outcome: " + last.Results[0].Content}}
	case len(last.Results) == 0 && demoDrain.MatchString(last.Text) && offered("propose_server_state"):
		m := demoDrain.FindStringSubmatch(last.Text)
		s.Steps = []Step{{Text: "I'll propose it.\n\n", Calls: []Call{CallOf("demo-p", "propose_server_state", map[string]any{
			"node": m[3], "backend": m[1], "server": m[2], "state": "drain", "reason": "You asked for it (test connector)."})}}}
	case len(last.Results) == 0 && demoReplace.MatchString(last.Text) && offered("propose_haproxy_config"):
		m := demoReplace.FindStringSubmatch(last.Text)
		s.Steps = []Step{{Text: "I'll propose it.\n\n", Calls: []Call{CallOf("demo-p", "propose_haproxy_config", map[string]any{
			"node": m[3], "edits": []map[string]string{{"old": m[1], "new": m[2]}}, "reason": "You asked for it (test connector)."})}}}
	case len(last.Results) == 0 && demoCapture.MatchString(last.Text) && offered("propose_capture"):
		m := demoCapture.FindStringSubmatch(last.Text)
		content := "packets"
		if m[3] != "" {
			content = "application"
		}
		s.Steps = []Step{{Text: "I'll propose a capture.\n\n", Calls: []Call{CallOf("demo-p", "propose_capture", map[string]any{
			"node": m[2], "interface": m[1], "seconds": 3, "filter": "", "max_packets": 200, "content": content, "reason": "You asked for it (test connector)."})}}}
	case len(last.Results) == 0 && demoFetch.MatchString(last.Text) && offered("propose_probe"):
		m := demoFetch.FindStringSubmatch(last.Text)
		s.Steps = []Step{{Text: "I'll propose a test.\n\n", Calls: []Call{CallOf("demo-p", "propose_probe", map[string]any{
			"node": m[2], "kind": "http", "target": m[1], "alpn": []string{"http/1.1"},
			"headers": []map[string]string{{"name": "Host", "value": m[3]}, {"name": "User-Agent", "value": "janus-test-connector"}},
			"reason":  "You asked for it (test connector)."})}}}
	case len(last.Results) == 0:
		s.Steps = []Step{{Text: "Let me look at the fleet first.\n\n", Calls: []Call{CallOf("demo-1", "fleet_nodes", map[string]any{})}}}
	default:
		var nodes []struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal([]byte(last.Results[0].Content), &nodes)
		text := "This is the **test connector**: no model answered. The fleet tool sent:\n\n| Node |\n| --- |\n"
		for _, n := range nodes {
			text += "| " + n.Name + " |\n"
		}
		text += "\nSee [the assistant's guide](https://janus.sw-servers.net/docs/guide/ai-assistant.md)."
		s.Steps = []Step{{Text: text}}
	}
	return s.Stream(ctx, r, on)
}

// What the test connector proposes when asked (the UI preview):
// "drain BACKEND/SERVER on NODE", `replace "OLD" with "NEW" on NODE`,
// "capture IFACE on NODE [with http]".
var (
	demoDrain   = regexp.MustCompile(`(?i)\bdrain (\S+)/(\S+) on (\S+?)[.?!]?$`)
	demoReplace = regexp.MustCompile(`(?i)\breplace "([^"]+)" with "([^"]*)" on (\S+?)[.?!]?$`)
	demoCapture = regexp.MustCompile(`(?i)\bcapture (\S+) on (\S+?)( with http)?[.?!]?$`)
	demoFetch   = regexp.MustCompile(`(?i)\bfetch (\S+) from (\S+?) as (\S+?)[.?!]?$`)
)

func (demo) Models(context.Context) ([]string, error) { return []string{"test"}, nil }
