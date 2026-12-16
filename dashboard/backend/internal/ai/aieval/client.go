package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
)

// client is a signed-in session on the Controller.
type client struct {
	base string
	http *http.Client
}

func newClient(base string) (*client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &client{base: strings.TrimRight(base, "/"), http: &http.Client{
		Jar: jar,
		// The preview's Controller serves its own self-signed
		// certificate: the bench reads its answers, nothing secret.
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, //nolint:gosec // G402: a test bench against a local preview Controller
	}}, nil
}

// do sends body as JSON and decodes the answer into out (when not nil).
func (c *client) do(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(b)))
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (c *client) login(user, password string) error {
	return c.do("POST", "/api/auth/login", map[string]string{"name": user, "password": password}, nil)
}

// settings is the AI settings as the page holds them: kept as a map,
// so a field this bench doesn't know goes back as it came.
func (c *client) settings() (map[string]any, error) {
	var s map[string]any
	err := c.do("GET", "/api/ai/settings", nil, &s)
	// The view's own fields, not the settings'.
	delete(s, "has_key")
	delete(s, "locked")
	return s, err
}

// setConnector adds (or replaces) an OpenAI-compatible connector id at
// baseURL and makes it the default, the assistant on, proposals on.
func (c *client) setConnector(id, baseURL, model, effort string, compact bool) error {
	s, err := c.settings()
	if err != nil {
		return err
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return err
	}
	conn := map[string]any{
		"id": id, "name": id, "kind": "openai", "base_url": baseURL, "model": model,
		"allow_http": u.Scheme == "http", "compact": compact, "tls": map[string]any{},
	}
	if effort != "" {
		conn["effort"] = effort
	}
	var conns []any
	if l, ok := s["connectors"].([]any); ok {
		for _, x := range l {
			if m, ok := x.(map[string]any); ok && m["id"] == id {
				continue
			}
			conns = append(conns, x)
		}
	}
	s["connectors"] = append(conns, conn)
	pol, _ := s["policy"].(map[string]any)
	if pol == nil {
		pol = map[string]any{}
	}
	pol["enabled"] = true
	pol["default_connector"] = id
	pol["proposals"] = true
	if v, _ := pol["max_tool_calls"].(float64); v == 0 {
		pol["max_tool_calls"] = 30
	}
	if v, _ := pol["retention_days"].(float64); v == 0 {
		pol["retention_days"] = 30
	}
	pol["daily_tokens"] = 0
	if pol["min_role"] == nil || pol["min_role"] == "" {
		pol["min_role"] = "reader"
	}
	s["policy"] = pol
	return c.do("PUT", "/api/ai/settings", s, nil)
}

func (c *client) setPseudonymize(on bool) error {
	s, err := c.settings()
	if err != nil {
		return err
	}
	pol, _ := s["policy"].(map[string]any)
	if pol == nil {
		return fmt.Errorf("no policy in the settings")
	}
	pol["pseudonymize"] = on
	return c.do("PUT", "/api/ai/settings", s, nil)
}

// connectorModel is the model id's connector uses (its default's when
// id is empty).
func (c *client) connectorModel(id string) string {
	s, err := c.settings()
	if err != nil {
		return ""
	}
	if id == "" {
		pol, _ := s["policy"].(map[string]any)
		id, _ = pol["default_connector"].(string)
	}
	l, _ := s["connectors"].([]any)
	for _, x := range l {
		if m, ok := x.(map[string]any); ok && m["id"] == id {
			v, _ := m["model"].(string)
			return v
		}
	}
	return ""
}

// Entry is a conversation's step, as the panel gets it.
type Entry struct {
	Kind     string          `json:"kind"`
	At       time.Time       `json:"at"`
	Text     string          `json:"text"`
	Thinking string          `json:"thinking"`
	Tool     string          `json:"tool"`
	Input    json.RawMessage `json:"input"`
	Sent     string          `json:"sent"`
	IsError  bool            `json:"is_error"`
	Model    string          `json:"model"`
	Stop     string          `json:"stop"`
	Proposal map[string]any  `json:"proposal"`
	Usage    *struct {
		Input  int64 `json:"input"`
		Output int64 `json:"output"`
	} `json:"usage"`
}

// Conversation is the panel's view of one.
type Conversation struct {
	ID      string  `json:"id"`
	Model   string  `json:"model"`
	Entries []Entry `json:"entries"`
}

func (c *client) newConversation(connector, model string) (string, error) {
	var out Conversation
	err := c.do("POST", "/api/ai/conversations", map[string]string{"connector": connector, "model": model}, &out)
	return out.ID, err
}

func (c *client) conversation(id string) (*Conversation, error) {
	var out Conversation
	err := c.do("GET", "/api/ai/conversations/"+id, nil, &out)
	return &out, err
}

// ask sends a question and follows the events until the answer ends,
// rejecting every proposal the assistant makes. The error is the
// turn's failure, as the panel would show it.
func (c *client) ask(id, text, page string, limit time.Duration) error {
	if err := c.do("POST", "/api/ai/conversations/"+id+"/messages", map[string]string{"text": text, "page": page}, nil); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	since := 0
	for {
		end, failure, err := c.follow(ctx, id, &since)
		if err != nil && ctx.Err() != nil {
			_ = c.do("POST", "/api/ai/conversations/"+id+"/stop", nil, nil)
			return fmt.Errorf("no answer in %s", limit)
		}
		if end {
			if failure != "" {
				return fmt.Errorf("%s", failure)
			}
			return nil
		}
		// The stream closed (a ping lost, the run not started yet):
		// again from where it was.
		time.Sleep(500 * time.Millisecond)
	}
}

// follow reads the events stream once from *since.
func (c *client) follow(ctx context.Context, id string, since *int) (end bool, failure string, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/api/ai/conversations/%s/events?since=%d", c.base, id, *since), nil)
	if err != nil {
		return false, "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		return false, "", fmt.Errorf("events: %s: %s", resp.Status, b)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	var name string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var ev struct {
				Seq      int            `json:"seq"`
				Type     string         `json:"type"`
				Text     string         `json:"text"`
				Entry    *Entry         `json:"entry"`
				Proposal map[string]any `json:"proposal"`
			}
			_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev)
			if ev.Seq > *since {
				*since = ev.Seq
			}
			switch name {
			case "idle":
				return true, "", nil
			case "end":
				if ev.Type == "failure" {
					return true, ev.Text, nil
				}
				return true, "", nil
			case "proposal", "entry":
				p := ev.Proposal
				if p == nil && ev.Entry != nil {
					p = ev.Entry.Proposal
				}
				if p != nil && p["state"] == "pending" {
					if pid, _ := p["id"].(string); pid != "" {
						_ = c.do("POST", "/api/ai/proposals/"+pid+"/reject", map[string]string{}, nil)
					}
				}
			}
		}
	}
	return false, "", sc.Err()
}
