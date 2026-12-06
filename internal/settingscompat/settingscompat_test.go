package settingscompat

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	janusv1alpha1 "github.com/swenske/Janus/gen/janus/v1alpha1"
)

func TestProtoKeys(t *testing.T) {
	keys := ProtoKeys((&janusv1alpha1.NetworkConfig{}).ProtoReflect().Descriptor())
	for _, want := range []string{"hostname", "interfaces", "interfaces.dummy", "interfaces.vlan.id", "interfaces.mode=ADDRESSING_MODE_STATIC", "dns.servers", "ntp.servers"} {
		if !slices.Contains(keys, want) {
			t.Errorf("no %q in %v", want, keys)
		}
	}
	// An enum's zero value is the field unset: never a key.
	if slices.Contains(keys, "interfaces.mode=ADDRESSING_MODE_DHCP") {
		t.Errorf("the enum's zero value is a key: %v", keys)
	}
	if !slices.IsSorted(keys) {
		t.Errorf("not sorted: %v", keys)
	}
}

func TestProtoUsed(t *testing.T) {
	cfg := &janusv1alpha1.NetworkConfig{
		Hostname: "lb1",
		Interfaces: []*janusv1alpha1.NetworkInterface{
			{Name: "eth0"}, // DHCP: the mode unset
			{Name: "vip0", Dummy: true, Mode: janusv1alpha1.AddressingMode_ADDRESSING_MODE_STATIC, Addresses: []string{"192.0.2.7/32"}},
			{Name: "eth0.20", Vlan: &janusv1alpha1.NetworkVLAN{Parent: "eth0", Id: 20}, Mode: janusv1alpha1.AddressingMode(42)},
		},
	}
	got := ProtoUsed(cfg.ProtoReflect())
	want := []string{"hostname", "interfaces", "interfaces.addresses", "interfaces.dummy", "interfaces.mode", "interfaces.mode=42", "interfaces.mode=ADDRESSING_MODE_STATIC", "interfaces.name", "interfaces.vlan", "interfaces.vlan.id", "interfaces.vlan.parent"}
	if !slices.Equal(got, want) {
		t.Errorf("used = %v\nwant   %v", got, want)
	}
}

func TestMissing(t *testing.T) {
	used := map[string][]string{
		"network": {"interfaces", "interfaces.dummy", "interfaces.name", "interfaces.vlan", "interfaces.vlan.id", "interfaces.mode", "interfaces.mode=ADDRESSING_MODE_ANYCAST"},
		"metrics": {"address"},
	}
	known := Schema{"network": {"interfaces", "interfaces.mode", "interfaces.name"}}
	got := Missing(used, known)
	// vlan says vlan.id; metrics isn't known at all: not checked.
	want := map[string][]string{"network": {"interfaces.dummy", "interfaces.mode=ADDRESSING_MODE_ANYCAST", "interfaces.vlan"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("missing = %v, want %v", got, want)
	}
	// A value whose field is new says the field.
	got = Missing(map[string][]string{"network": {"interfaces.kind", "interfaces.kind=BOND"}}, known)
	if !reflect.DeepEqual(got, map[string][]string{"network": {"interfaces.kind"}}) {
		t.Errorf("missing = %v", got)
	}
	if got := Missing(used, Schema{"network": ProtoKeys((&janusv1alpha1.NetworkConfig{}).ProtoReflect().Descriptor()), "metrics": {"address"}}); len(got["metrics"]) != 0 {
		t.Errorf("a known key is missing: %v", got)
	}
	if s := Describe(map[string][]string{"network": {"interfaces.dummy"}, "metrics": {"address", "port"}}, strings.ToUpper); s != "METRICS: address, port; NETWORK: interfaces.dummy" {
		t.Errorf("Describe = %q", s)
	}
}

func TestFlatten(t *testing.T) {
	s := Schema{"network": {"hostname", "interfaces.dummy"}, "metrics": {"address"}}
	flat := s.Flatten()
	if want := []string{"metrics:address", "network:hostname", "network:interfaces.dummy"}; !slices.Equal(flat, want) {
		t.Fatalf("Flatten = %v", flat)
	}
	if back := Unflatten(flat); !reflect.DeepEqual(back, s) {
		t.Errorf("Unflatten = %v", back)
	}
	if Unflatten(nil) != nil {
		t.Error("an empty list isn't nil: a node that doesn't say")
	}
	if known, ok := s.Knows("network", "interfaces.dummy"); !known || !ok {
		t.Error("Knows network:interfaces.dummy")
	}
	if known, ok := s.Knows("network", "interfaces.bond"); known || !ok {
		t.Error("Knows network:interfaces.bond")
	}
	if _, ok := s.Knows("console", "rate"); ok {
		t.Error("Knows a document it doesn't say")
	}
}

func TestHistory(t *testing.T) {
	h := TheHistory()
	before, ok := h.At("v2026.12.02")
	if !ok {
		t.Fatal("v2026.12.02 can't be placed")
	}
	if known, _ := before.Knows("network", "interfaces.dummy"); known {
		t.Error("v2026.12.02 knew dummy interfaces")
	}
	if known, _ := before.Knows("network", "interfaces.vlan.id"); !known {
		t.Error("v2026.12.02 didn't know VLANs")
	}
	for _, v := range []string{"v2026.12.02-2", "v2026.12.02-2-5-g2f1eaeb3", "v2026.12.02-2-5-g2f1eaeb3-dirty", "v2026.12.03"} {
		s, ok := h.At(v)
		if known, _ := s.Knows("network", "interfaces.dummy"); !ok || !known {
			t.Errorf("%s doesn't know dummy interfaces", v)
		}
	}
	if _, ok := h.At("dev"); ok {
		t.Error("dev was placed")
	}
	// Before Let's Encrypt, before its path: nothing of them known.
	old := h.Oldest()
	if len(old["letsencrypt"]) != 0 || len(old["acme-path"]) != 0 {
		t.Errorf("the oldest release knew Let's Encrypt: %v", old)
	}
	if s, _ := h.At("v2026.10.23"); len(s["acme-path"]) != 0 || len(s["letsencrypt"]) == 0 {
		t.Errorf("v2026.10.23: %v", s)
	}

	for _, c := range []struct {
		doc, v string
		strict bool
	}{
		{"network", "v2026.12.02-2", true},
		{"network", "v2026.09.30-3", true},
		{"letsencrypt", "v2026.10.23", true},
		{"letsencrypt", "v2026.10.23-2", false},
		{"metrics", "v2026.10.23", false}, // not a proto document: encoding/json
	} {
		if got := h.Strict(c.doc, c.v); got != c.strict {
			t.Errorf("Strict(%s, %s) = %v", c.doc, c.v, got)
		}
	}

	if got := Known("v2026.12.02", Schema{"network": {"x"}}); !reflect.DeepEqual(got, Schema{"network": {"x"}}) {
		t.Errorf("Known didn't take what was declared: %v", got)
	}
	if got := Known("dev", nil); got != nil {
		t.Errorf("Known(dev) = %v", got)
	}
}

// The history is the past of the protos this tree has: every key its
// newest release knew is still a key here, and a key it ended was known.
func TestHistoryAgainstTheProtos(t *testing.T) {
	h := TheHistory()
	messages := map[string][]string{
		"network":     ProtoKeys((&janusv1alpha1.NetworkConfig{}).ProtoReflect().Descriptor()),
		"letsencrypt": ProtoKeys((&janusv1alpha1.ACMEConfig{}).ProtoReflect().Descriptor()),
		"acme-path":   ProtoKeys((&janusv1alpha1.ACMEPath{}).ProtoReflect().Descriptor()),
	}
	if len(h.Documents) != len(messages) {
		t.Errorf("history documents %d, want %d", len(h.Documents), len(messages))
	}
	newest := h.Releases[len(h.Releases)-1]
	for doc, keys := range h.Documents {
		for key, span := range keys {
			if span.Until == "" && !slices.Contains(messages[doc], key) {
				t.Errorf("%s: %s, known by %s, isn't in this tree's proto", doc, key, newest)
			}
			if !slices.Contains(h.Releases, span.Since) || (span.Until != "" && !slices.Contains(h.Releases, span.Until)) {
				t.Errorf("%s: %s: span %v names a release the history doesn't list", doc, key, span)
			}
		}
	}
	for i := 1; i < len(h.Releases); i++ {
		if compare(h.Releases[i-1], h.Releases[i]) >= 0 {
			t.Errorf("releases out of order: %s, %s", h.Releases[i-1], h.Releases[i])
		}
	}
}

type testTarget struct {
	Name     string            `json:"name"`
	Port     int               `json:"port,omitempty"`
	Sources  []string          `json:"sources,omitempty"`
	TLS      *testTLS          `json:"tls,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	Raw      json.RawMessage   `json:"raw,omitempty"`
	Since    time.Time         `json:"since"`
	internal string            //nolint:unused // GoKeys must leave an unexported field out
	Skipped  string            `json:"-"`
}

type testTLS struct {
	CA string `json:"ca"`
}

type testEmbedded struct {
	Version int `json:"version"`
}

type testConfig struct {
	testEmbedded
	Targets []testTarget           `json:"targets"`
	ByName  map[string]*testTarget `json:"by_name"`
	Plain   bool
}

func TestGoKeys(t *testing.T) {
	got := GoKeys(reflect.TypeFor[testConfig]())
	want := []string{
		"Plain",
		"by_name", "by_name.labels", "by_name.name", "by_name.port", "by_name.raw", "by_name.since", "by_name.sources", "by_name.tls", "by_name.tls.ca",
		"targets", "targets.labels", "targets.name", "targets.port", "targets.raw", "targets.since", "targets.sources", "targets.tls", "targets.tls.ca",
		"version",
	}
	if !slices.Equal(got, want) {
		t.Errorf("GoKeys = %v\nwant     %v", got, want)
	}
}

func TestGoUsed(t *testing.T) {
	doc := `{
	  "version": 2,
	  "plain": true,
	  "targets": [
	    {"name": "a", "port": 0, "tls": {"ca": ""}, "labels": {"env": "prod"}, "raw": {"x": 1}, "since": "2026-12-03T00:00:00Z"},
	    {"name": "b", "sources": [], "tls": {"ca": "PEM"}, "newer": {"thing": 1}}
	  ],
	  "by_name": {"a": {"name": "a", "port": 514}},
	  "empty": {}
	}`
	got, err := GoUsed([]byte(doc), reflect.TypeFor[testConfig]())
	if err != nil {
		t.Fatal(err)
	}
	// Zero values aren't used (port 0, an empty list, an empty object);
	// "plain" is Plain (encoding/json's case-insensitive match); a key
	// the type doesn't have is kept as it is, below it too.
	want := []string{
		"Plain",
		"by_name", "by_name.name", "by_name.port",
		"targets", "targets.labels", "targets.name", "targets.newer", "targets.newer.thing", "targets.raw", "targets.since", "targets.tls", "targets.tls.ca",
		"version",
	}
	if !slices.Equal(got, want) {
		t.Errorf("GoUsed = %v\nwant     %v", got, want)
	}
	if _, err := GoUsed([]byte("{"), reflect.TypeFor[testConfig]()); err == nil {
		t.Error("a broken document read")
	}
}

func TestNodeMisses(t *testing.T) {
	used := map[string][]string{"network": {"interfaces", "interfaces.dummy"}}
	m := NodeMisses("v2026.12.02", nil, used)
	if !reflect.DeepEqual(m, map[string][]string{"network": {"interfaces.dummy"}}) {
		t.Errorf("v2026.12.02 = %v", m)
	}
	if got := NodeRefusal("v2026.12.02", m); got != "this node runs Janus v2026.12.02, which doesn't know the network configuration: interfaces.dummy - update it first" {
		t.Errorf("NodeRefusal = %q", got)
	}
	if m := NodeMisses("v2026.12.02-2", nil, used); m != nil {
		t.Errorf("v2026.12.02-2 = %v", m)
	}
	// What a node says wins over its version.
	if m := NodeMisses("v2026.12.02", []string{"network:interfaces", "network:interfaces.dummy"}, used); m != nil {
		t.Errorf("a node that says = %v", m)
	}
	if m := NodeMisses("dev", nil, used); m != nil {
		t.Errorf("a node that can't be told = %v", m)
	}
}

// Loss words what's lost; History.Loss tells it for a release the
// history covers, and only then (#782).
func TestLoss(t *testing.T) {
	used := map[string][]string{"network": {"interfaces", "interfaces.dummy"}, "metrics": {"address"}}
	known := Schema{"network": {"interfaces"}, "metrics": {"port"}}
	strict := func(doc string) bool { return doc == "network" }
	want := "settings this node uses (the Janus exporter's settings: address; the network configuration: interfaces.dummy): it would boot without them, and without the rest of the network configuration - it reads it whole or not at all"
	if got := Loss(used, known, strict, "this node uses"); got != want {
		t.Errorf("Loss:\n got %s\nwant %s", got, want)
	}
	if got := Loss(used, known, func(string) bool { return false }, "this node uses"); !strings.HasSuffix(got, "): it would boot without them") {
		t.Errorf("lenient: %s", got)
	}
	if got := Loss(used, Schema{"network": {"interfaces", "interfaces.dummy"}, "metrics": {"address"}}, strict, "this node uses"); got != "" {
		t.Errorf("nothing lost: %q", got)
	}

	h := TheHistory()
	loss, ok := h.Loss(used, "v2026.12.02", "this node uses")
	if !ok || loss != "settings this node uses (the network configuration: interfaces.dummy): it would boot without them, and without the rest of the network configuration - it reads it whole or not at all" {
		t.Errorf("v2026.12.02: %q %v", loss, ok)
	}
	if loss, ok := h.Loss(used, "v2026.12.02-2", "this node uses"); !ok || loss != "" {
		t.Errorf("v2026.12.02-2 knows dummy interfaces: %q %v", loss, ok)
	}
	// After the history, a build, not a release: can't be told here.
	for _, v := range []string{"v2026.12.03", "v2027.01.05", "v2026.12.02-2-5-g2f1eaeb3", "dev", ""} {
		if loss, ok := h.Loss(used, v, "this node uses"); ok || loss != "" {
			t.Errorf("%q told: %q", v, loss)
		}
	}
}
