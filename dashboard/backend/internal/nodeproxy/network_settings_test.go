package nodeproxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
)

// A network configuration with an option the node's release doesn't know
// is refused before it leaves (#771): gRPC would drop the option, and the
// node apply the rest without it - a dummy interface read as a physical
// one it can't find.
func TestNetworkApplyRefusesWhatTheNodeDoesntKnow(t *testing.T) {
	const dummy = `{"config":{"interfaces":[{"name":"eth0"},{"name":"vip0","dummy":true,"mode":"ADDRESSING_MODE_STATIC","addresses":["192.0.2.7/32"]}]}}`
	apply := func(v *janusv1alpha1.VersionResponse, body string) (int, string) {
		t.Helper()
		h, err := newHandler(versionNode(t, v), nil)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/api/network/apply", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}

	// A release before dummy interfaces, which doesn't say what it reads:
	// its version tells.
	code, body := apply(&janusv1alpha1.VersionResponse{Version: "v2026.12.01-3"}, dummy)
	if code != http.StatusConflict || !strings.Contains(body, "this node runs Janus v2026.12.01-3, which doesn't know the network configuration: interfaces.dummy - update it first") {
		t.Errorf("v2026.12.01-3: %d %s", code, body)
	}
	// What the node says wins over its version.
	code, body = apply(&janusv1alpha1.VersionResponse{Version: "v2026.12.20", Settings: []string{"network:interfaces", "network:interfaces.name"}}, dummy)
	if code != http.StatusConflict || !strings.Contains(body, "interfaces.dummy") {
		t.Errorf("a node that says it doesn't: %d %s", code, body)
	}
	// Not refused - the fake node then can't apply it (no NetworkService),
	// anything but the refusal: a release that knows, a configuration
	// without it, a node that can't tell.
	for _, c := range []struct {
		v    *janusv1alpha1.VersionResponse
		body string
	}{
		{&janusv1alpha1.VersionResponse{Version: "v2026.12.02-2"}, dummy},
		{&janusv1alpha1.VersionResponse{Version: "v2026.12.01-3"}, `{"config":{"interfaces":[{"name":"eth0"}]}}`},
		{&janusv1alpha1.VersionResponse{Version: "dev"}, dummy},
	} {
		if code, body := apply(c.v, c.body); code == http.StatusConflict {
			t.Errorf("%s, %s: refused: %s", c.v.GetVersion(), c.body, body)
		}
	}
}
