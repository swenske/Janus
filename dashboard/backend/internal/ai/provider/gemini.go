package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// DefaultGeminiURL is the Gemini API's.
const DefaultGeminiURL = "https://generativelanguage.googleapis.com"

type gemini struct{ c Config }

func newGemini(c Config) (Provider, error) {
	if c.APIKey == "" {
		return nil, errors.New("gemini: an API key (Google AI Studio)")
	}
	if c.BaseURL == "" {
		c.BaseURL = DefaultGeminiURL
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	return &gemini{c: c}, nil
}

func (g *gemini) headers() map[string]string { return map[string]string{"x-goog-api-key": g.c.APIKey} }

func (g *gemini) Models(ctx context.Context) ([]string, error) {
	var ids []string
	token := ""
	for range 20 {
		var out struct {
			Models []struct {
				Name    string   `json:"name"`
				Methods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			Next string `json:"nextPageToken"`
		}
		u := g.c.BaseURL + "/v1beta/models?pageSize=1000"
		if token != "" {
			u += "&pageToken=" + url.QueryEscape(token)
		}
		if err := get(ctx, g.c.HTTP, u, g.headers(), &out); err != nil {
			return nil, err
		}
		for _, m := range out.Models {
			for _, meth := range m.Methods {
				if meth == "generateContent" {
					ids = append(ids, strings.TrimPrefix(m.Name, "models/"))
					break
				}
			}
		}
		if token = out.Next; token == "" {
			break
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// gPart is a part of a Gemini message: kept as JSON so a model's own
// (its thought signatures) goes back as it came.
type gContent struct {
	Role  string            `json:"role"`
	Parts []json.RawMessage `json:"parts"`
}

func part(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func (g *gemini) Stream(ctx context.Context, r Request, on func(Event)) (Answer, error) {
	if g.c.Model == "" {
		return Answer{}, errors.New("gemini: no model chosen")
	}
	var contents []gContent
	for _, m := range r.Messages {
		switch m.Role {
		case User:
			c := gContent{Role: "user"}
			for _, res := range m.Results {
				resp := map[string]any{"content": or(res.Content, "(empty)")}
				if res.IsError {
					resp = map[string]any{"error": res.Content}
				}
				fr := map[string]any{"name": res.Name, "response": resp}
				if !strings.HasPrefix(res.CallID, "call_") {
					fr["id"] = res.CallID
				}
				c.Parts = append(c.Parts, part(map[string]any{"functionResponse": fr}))
			}
			if m.Text != "" || m.Context != "" {
				c.Parts = append(c.Parts, part(map[string]string{"text": withContext(m)}))
			}
			contents = append(contents, c)
		case Assistant:
			var c gContent
			if err := json.Unmarshal(m.Raw, &c); err != nil {
				return Answer{}, fmt.Errorf("a stored answer: %w", err)
			}
			contents = append(contents, c)
		}
	}
	var decls []map[string]any
	for _, t := range r.Tools {
		decls = append(decls, map[string]any{"name": t.Name, "description": t.Description, "parametersJsonSchema": t.Schema})
	}
	body := map[string]any{
		"systemInstruction": map[string]any{"parts": []map[string]string{{"text": r.System}}},
		"contents":          contents,
		"generationConfig": map[string]any{
			"maxOutputTokens": g.c.MaxTokens,
			"thinkingConfig":  map[string]any{"includeThoughts": true},
		},
	}
	if len(decls) > 0 {
		body["tools"] = []map[string]any{{"functionDeclarations": decls}}
		switch r.Choice {
		case ChoiceTool:
			body["toolConfig"] = map[string]any{"functionCallingConfig": map[string]string{"mode": "ANY"}}
		case ChoiceNone:
			body["toolConfig"] = map[string]any{"functionCallingConfig": map[string]string{"mode": "NONE"}}
		}
	}
	u := g.c.BaseURL + "/v1beta/models/" + url.PathEscape(g.c.Model) + ":streamGenerateContent?alt=sse"
	resp, err := post(ctx, g.c.HTTP, u, g.headers(), body)
	if err != nil {
		return Answer{}, err
	}
	defer resp.Body.Close()

	var (
		parts          []json.RawMessage
		text, thinking strings.Builder
		calls          []Call
		finish         string
		usage          Usage
		model          string
	)
	err = events(resp.Body, func(data []byte) error {
		var ch struct {
			Candidates []struct {
				Content struct {
					Parts []json.RawMessage `json:"parts"`
				} `json:"content"`
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
			Usage struct {
				Prompt   int64 `json:"promptTokenCount"`
				Output   int64 `json:"candidatesTokenCount"`
				Thoughts int64 `json:"thoughtsTokenCount"`
				Cached   int64 `json:"cachedContentTokenCount"`
			} `json:"usageMetadata"`
			Model string `json:"modelVersion"`
		}
		if err := json.Unmarshal(data, &ch); err != nil {
			return fmt.Errorf("a stream chunk: %w", err)
		}
		if ch.Model != "" {
			model = ch.Model
		}
		if ch.Usage.Prompt > 0 {
			usage = Usage{Input: ch.Usage.Prompt, Output: ch.Usage.Output + ch.Usage.Thoughts, CacheRead: ch.Usage.Cached}
		}
		for _, c := range ch.Candidates {
			for _, p := range c.Content.Parts {
				parts = append(parts, p)
				var pp struct {
					Text         string `json:"text"`
					Thought      bool   `json:"thought"`
					FunctionCall *struct {
						ID   string          `json:"id"`
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				}
				if json.Unmarshal(p, &pp) != nil {
					continue
				}
				switch {
				case pp.FunctionCall != nil:
					id := pp.FunctionCall.ID
					if id == "" {
						id = fmt.Sprintf("call_%d", len(calls))
					}
					args := pp.FunctionCall.Args
					if len(args) == 0 || string(args) == "null" {
						args = json.RawMessage("{}")
					}
					calls = append(calls, Call{ID: id, Name: pp.FunctionCall.Name, Input: args})
					on(Event{Kind: EventCall, Text: pp.FunctionCall.Name})
				case pp.Thought:
					thinking.WriteString(pp.Text)
					on(Event{Kind: EventThinking, Text: pp.Text})
				case pp.Text != "":
					text.WriteString(pp.Text)
					on(Event{Kind: EventText, Text: pp.Text})
				}
			}
			if c.FinishReason != "" {
				finish = c.FinishReason
			}
		}
		return nil
	})
	if err != nil {
		return Answer{}, err
	}
	raw, _ := json.Marshal(gContent{Role: "model", Parts: parts})
	ans := Answer{Model: or(model, g.c.Model), Usage: usage, Stop: StopEnd, Message: Message{
		Role: Assistant, Text: text.String(), Thinking: thinking.String(), Calls: calls, Raw: raw,
	}}
	switch {
	case len(calls) > 0:
		ans.Stop = StopTools
	case finish == "MAX_TOKENS":
		ans.Stop = StopMaxTokens
	case finish == "SAFETY" || finish == "PROHIBITED_CONTENT" || finish == "BLOCKLIST" || finish == "SPII":
		ans.Stop = StopRefusal
	}
	return ans, nil
}
