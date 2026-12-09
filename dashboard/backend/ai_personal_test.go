package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestAIPersonalConnectors: an account's own connectors - offered by
// an admin, kept to their author, no shared budget spent.
func TestAIPersonalConnectors(t *testing.T) {
	a := newAIApp(t)
	root, olga, rita := a.login(t, "root", "root-password"), a.login(t, "olga", "olga-password"), a.login(t, "rita", "rita-password")
	policy := map[string]any{"enabled": true, "min_role": "reader", "retention_days": 30, "max_tool_calls": 10, "daily_tokens": 1}
	if code, body := a.req(t, "PUT", "/api/ai/settings", root, map[string]any{"policy": policy, "connectors": []any{}}); code != http.StatusBadRequest || !strings.Contains(body, "default_connector") {
		t.Fatalf("on with no connector at all: %d %s", code, body)
	}
	mine := map[string]any{"connectors": []map[string]any{{"id": "own", "name": "Mine", "kind": "fake", "model": "test", "api_key": "sk-own-thekeythekeythekey"}}}
	if code, body := a.req(t, "PUT", "/api/ai/my-connectors", olga, mine); code != http.StatusForbidden || !strings.Contains(body, "turned off") {
		t.Fatalf("assistant off: %d %s", code, body)
	}

	// Personal connectors only: on, no shared connector needed.
	policy["personal_connectors"] = true
	if code, body := a.req(t, "PUT", "/api/ai/settings", root, map[string]any{"policy": policy, "connectors": []any{}}); code != http.StatusOK {
		t.Fatalf("personal only: %d %s", code, body)
	}
	if code, body := a.req(t, "GET", "/api/ai/my-connectors", olga, nil); code != http.StatusOK || !strings.Contains(body, `"allowed":true`) || !strings.Contains(body, `"connectors":[]`) {
		t.Fatalf("none yet: %d %s", code, body)
	}
	lan := map[string]any{"connectors": []map[string]any{{"id": "lan", "name": "LAN", "kind": "openai", "base_url": "http://10.9.9.9:1234/v1", "allow_http": true, "model": "m"}}}
	if code, body := a.req(t, "PUT", "/api/ai/my-connectors", olga, lan); code != http.StatusBadRequest || !strings.Contains(body, "an admin must list it") {
		t.Fatalf("an unlisted private address: %d %s", code, body)
	}
	if code, body := a.req(t, "POST", "/api/ai/my-connectors/test", olga, lan["connectors"].([]map[string]any)[0]); code != http.StatusBadRequest || !strings.Contains(body, "an admin must list it") {
		t.Fatalf("testing an unlisted private address: %d %s", code, body)
	}
	if code, body := a.req(t, "PUT", "/api/ai/my-connectors", olga, mine); code != http.StatusOK || strings.Contains(body, "thekey") || !strings.Contains(body, `"has_key":{"own":true}`) {
		t.Fatalf("olga's: %d %s", code, body)
	}
	// Status: olga sees hers as me/own, the default; rita doesn't.
	if _, body := a.req(t, "GET", "/api/ai/status", olga, nil); !strings.Contains(body, `"id":"me/own"`) || !strings.Contains(body, `"personal":true`) || !strings.Contains(body, `"default_connector":"me/own"`) {
		t.Fatalf("olga's status: %s", body)
	}
	if _, body := a.req(t, "GET", "/api/ai/status", rita, nil); strings.Contains(body, "me/own") {
		t.Fatalf("rita sees olga's: %s", body)
	}
	if _, body := a.req(t, "GET", "/api/ai/my-connectors", rita, nil); !strings.Contains(body, `"connectors":[]`) {
		t.Fatalf("rita's list: %s", body)
	}
	if code, _ := a.req(t, "POST", "/api/ai/conversations", rita, map[string]string{"connector": "me/own"}); code < 400 {
		t.Fatal("rita uses olga's connector")
	}

	// olga asks on hers: the shared budget (1 token) is no limit to it.
	code, out := a.req(t, "POST", "/api/ai/conversations", olga, map[string]string{"connector": "me/own"})
	var conv struct{ ID, Connector string }
	if err := json.Unmarshal([]byte(out), &conv); code != http.StatusCreated || err != nil || conv.Connector != "me/own" {
		t.Fatalf("create: %d %s", code, out)
	}
	path := "/api/ai/conversations/" + conv.ID
	for range 2 {
		if code, body := a.req(t, "POST", path+"/messages", olga, map[string]string{"text": "What runs here?"}); code != http.StatusAccepted {
			t.Fatalf("ask: %d %s", code, body)
		}
		if _, events := a.req(t, "GET", path+"/events?since=0", olga, nil); !strings.Contains(events, `"type":"done"`) {
			t.Fatalf("events:\n%s", events)
		}
	}
	if used := a.ai.agent.Budget.UsedToday("olga", time.Now()); used != 0 {
		t.Errorf("the shared budget spent %d on olga's own connector", used)
	}

	// Turned off: hers stay saved, unusable.
	policy["personal_connectors"] = false
	policy["enabled"] = false
	if code, body := a.req(t, "PUT", "/api/ai/settings", root, map[string]any{"policy": policy, "connectors": []any{}}); code != http.StatusOK {
		t.Fatalf("off: %d %s", code, body)
	}
	if l, _ := a.ai.settings.PersonalSaved("olga"); len(l) != 1 {
		t.Fatalf("saved: %d", len(l))
	}
	// An account deleted takes them.
	if code, _ := a.req(t, "DELETE", "/api/users/olga", root, nil); code != http.StatusNoContent {
		t.Fatalf("delete olga: %d", code)
	}
	if l, _ := a.ai.settings.PersonalSaved("olga"); len(l) != 0 {
		t.Errorf("olga's connectors stayed: %d", len(l))
	}
}
