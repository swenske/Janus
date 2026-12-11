package shutdown

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRunsOnceInOrder(t *testing.T) {
	var ran []int
	Before(func() { ran = append(ran, 1) })
	Before(func() { ran = append(ran, 2) })
	Run()
	Run()
	if !slices.Equal(ran, []int{1, 2}) {
		t.Errorf("ran %v, want [1 2] once", ran)
	}
}

func TestRequestRoundTrip(t *testing.T) {
	RequestFile = filepath.Join(t.TempDir(), "janus", "power-request")
	if got, err := ReadRequest(); got != "" || err != nil {
		t.Fatalf("no request yet: %q, %v", got, err)
	}
	for _, action := range []string{ActionPowerOff, ActionReboot, ActionHalt} {
		if err := WriteRequest(action); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadRequest(); got != action || err != nil {
			t.Errorf("ReadRequest = %q, %v; want %q", got, err, action)
		}
	}
	if err := os.WriteFile(RequestFile, []byte("explode\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadRequest(); got != "" || err == nil {
		t.Errorf("an unknown action: %q, %v; want an error", got, err)
	}
}

func TestRequestEvent(t *testing.T) {
	for _, c := range []struct {
		action, typ string
		payload     map[string]string
	}{
		{ActionPowerOff, "system.shutdown", map[string]string{"by": "guest agent"}},
		{ActionHalt, "system.shutdown", map[string]string{"by": "guest agent", "mode": "halt"}},
		{ActionReboot, "system.reboot", map[string]string{"by": "guest agent"}},
	} {
		typ, payload := RequestEvent(c.action)
		if typ != c.typ || !maps.Equal(payload, c.payload) {
			t.Errorf("RequestEvent(%s) = %s %v, want %s %v", c.action, typ, payload, c.typ, c.payload)
		}
	}
}
