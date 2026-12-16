package provider

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// taggedCall is a call a model wrote in its answer's text between tags:
// what a local server takes for a call only when the model wrote its
// template's own tag - LM Studio with qwen3-30b got
// <function-call>{...}</function-call> as text, the model waited for a
// result, and the turn ended without an answer.
var taggedCall = regexp.MustCompile(`(?s)<(tool[_-]?call|function[_-]?call)>\s*(.*?)\s*</(?:tool[_-]?call|function[_-]?call)>`)

// fence is a Markdown code block around JSON.
var fence = regexp.MustCompile("(?s)^```[a-z]*\\s*(.*?)\\s*```$")

// TextCalls finds the tool calls written out in an answer's text: a
// tagged call (<tool_call>, <function-call>...), or an answer that is
// nothing but one call's JSON. Only a call of an offered tool counts,
// with its arguments as an object; the rest of the text is returned.
func TextCalls(text string, offered []Tool) ([]Call, string) {
	if len(offered) == 0 || !strings.ContainsAny(text, "<{") {
		return nil, text
	}
	names := map[string]bool{}
	for _, t := range offered {
		names[t.Name] = true
	}
	var calls []Call
	rest := taggedCall.ReplaceAllStringFunc(text, func(m string) string {
		c, ok := parseCall(taggedCall.FindStringSubmatch(m)[2], names)
		if !ok {
			return m
		}
		calls = append(calls, c)
		return ""
	})
	if len(calls) > 0 {
		return calls, strings.TrimSpace(rest)
	}
	if c, ok := parseCall(strings.TrimSpace(text), names); ok {
		return []Call{c}, ""
	}
	return nil, text
}

// parseCall reads {"name": ..., "arguments": {...}} - or "parameters",
// "input", the arguments as a JSON string - in a code block or not.
func parseCall(s string, names map[string]bool) (Call, bool) {
	if m := fence.FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	var v struct {
		Name       string          `json:"name"`
		Arguments  json.RawMessage `json:"arguments"`
		Parameters json.RawMessage `json:"parameters"`
		Input      json.RawMessage `json:"input"`
	}
	d := json.NewDecoder(strings.NewReader(s))
	if d.Decode(&v) != nil || d.More() || !names[v.Name] {
		return Call{}, false
	}
	args := v.Arguments
	for _, a := range []json.RawMessage{v.Parameters, v.Input} {
		if len(args) == 0 {
			args = a
		}
	}
	var str string
	if json.Unmarshal(args, &str) == nil {
		args = json.RawMessage(str)
	}
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(args, &obj) != nil {
		return Call{}, false
	}
	return Call{Name: v.Name, Input: args}, true
}
