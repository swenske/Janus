// Package provider is the AI assistant's connectors: Anthropic (its Go
// SDK), the OpenAI-compatible Chat Completions API (OpenAI, Azure,
// Mistral, OpenRouter, Groq, DeepSeek - and local models: Ollama, LM
// Studio, vLLM, llama.cpp) and Gemini, behind one interface: a
// conversation in, a stream of events and the assistant's message out.
//
// A conversation is append-only: an assistant message keeps its
// provider's own JSON (Raw) and goes back exactly as it came - Claude's
// thinking blocks are bound to the conversation that made them. A
// conversation is tied to one connector and model for good.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// Kind is a connector's type.
type Kind string

const (
	Anthropic Kind = "anthropic"
	OpenAI    Kind = "openai" // any Chat Completions API
	Gemini    Kind = "gemini"
	// Fake answers from a script: tests and the UI preview only.
	Fake Kind = "fake"
)

// Config is a connector's, as its settings give it.
type Config struct {
	Kind    Kind
	BaseURL string // empty: the provider's public API
	APIKey  string
	Model   string
	// Effort is Claude's (low, medium, high, xhigh, max); "" = medium.
	// An OpenAI-compatible connector sends it as reasoning_effort, xhigh
	// and max as high; "" sends none - the server's default.
	Effort string
	// Fallbacks lets Claude's API serve a refused request with another
	// model (server-side fallback).
	Fallbacks bool
	// MaxTokens is an answer's ceiling.
	MaxTokens int64
	// HTTP is the client (ai/egress); the providers never read the
	// environment.
	HTTP *http.Client
	// Script is the fake connector's.
	Script *Script
}

// Tool is a tool offered to the model.
type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// Role of a message.
const (
	User      = "user"
	Assistant = "assistant"
)

// Message is one turn of a conversation.
type Message struct {
	Role string `json:"role"`
	// Text is a user's question, or the assistant's answer as text.
	Text string `json:"text,omitempty"`
	// Context is the Controller's note for the turn (the user's role,
	// the page they look at): sent as the provider allows (a system
	// message after the user's for Claude, folded in the user's text
	// elsewhere).
	Context string `json:"context,omitempty"`
	// Calls are the tools the assistant called.
	Calls []Call `json:"calls,omitempty"`
	// Results answer the previous assistant message's calls.
	Results []Result `json:"results,omitempty"`
	// Thinking is the assistant's reasoning as shown (a summary), if any.
	Thinking string `json:"thinking,omitempty"`
	// Raw is the provider's own message: replayed as it is.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// Call is a tool call.
type Call struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// Result is a tool's answer.
type Result struct {
	CallID  string `json:"call_id"`
	Name    string `json:"name"`
	Content string `json:"content"`
	IsError bool   `json:"is_error,omitempty"`
	// Sources are documentation sections, for citations where the
	// provider has them (Claude's search_result blocks).
	Sources []Source `json:"sources,omitempty"`
}

// Source is a documentation section.
type Source struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Text  string `json:"text"`
}

// Request is one call to the model.
type Request struct {
	System   string
	Tools    []Tool
	Messages []Message
	// Choice says whether the model must call a tool: the model's
	// choice by default.
	Choice Choice `json:",omitempty"`
}

// Choice is whether an answer must call a tool.
type Choice string

const (
	// ChoiceAuto leaves it to the model.
	ChoiceAuto Choice = ""
	// ChoiceTool: the answer calls a tool, any of them. Claude's
	// thinking takes no forced choice: its connector leaves it out.
	ChoiceTool Choice = "required"
	// ChoiceNone: the answer is text, no call.
	ChoiceNone Choice = "none"
)

// EventKind of a streamed event.
type EventKind string

const (
	EventText     EventKind = "text"
	EventThinking EventKind = "thinking"
	EventCall     EventKind = "call" // a tool call is being written (its name)
)

// Event is a piece of the answer as it streams.
type Event struct {
	Kind EventKind
	Text string
}

// Stop is why an answer ended.
type Stop string

const (
	StopEnd       Stop = "end"
	StopTools     Stop = "tools"
	StopMaxTokens Stop = "max_tokens"
	StopRefusal   Stop = "refusal"
)

// Usage is an answer's tokens.
type Usage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read,omitempty"`
	CacheWrite int64 `json:"cache_write,omitempty"`
}

// Add adds u2 to u.
func (u *Usage) Add(u2 Usage) {
	u.Input += u2.Input
	u.Output += u2.Output
	u.CacheRead += u2.CacheRead
	u.CacheWrite += u2.CacheWrite
}

// Answer is the assistant's message, why it stopped, its usage.
type Answer struct {
	Message Message
	Stop    Stop
	Usage   Usage
	// Model is the one that answered (a fallback may have).
	Model string
}

// Provider is a connector.
type Provider interface {
	// Stream asks the model, sending each piece to on as it comes.
	Stream(ctx context.Context, r Request, on func(Event)) (Answer, error)
	// Models lists the models the account may use.
	Models(ctx context.Context) ([]string, error)
}

// New is c's connector.
func New(c Config) (Provider, error) {
	if c.MaxTokens <= 0 {
		c.MaxTokens = 32000
	}
	switch c.Kind {
	case Anthropic:
		return newAnthropic(c)
	case OpenAI:
		return newOpenAI(c)
	case Gemini:
		return newGemini(c)
	case Fake:
		if c.Script == nil {
			return demo{}, nil
		}
		return c.Script, nil
	}
	return nil, fmt.Errorf("unknown connector type %q", c.Kind)
}

// Error is a provider's refusal of a request, for the user: its status
// and message, never the request.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("provider: %d %s", e.Status, e.Message)
	}
	return "provider: " + e.Message
}
