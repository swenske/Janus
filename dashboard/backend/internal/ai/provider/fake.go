package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
