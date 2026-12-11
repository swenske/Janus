package shutdown

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// A power action someone asked init for (rootfs/init's power.go), left
// for janusd before init sends it SIGTERM: janusd only sees that
// signal, and its event log says why the node went down whichever way
// that was asked (#866). The only way to ask init is /sbin/shutdown
// (rootfs/shutdown), which the QEMU guest agent runs when the
// hypervisor asks for a clean shutdown or reboot through it - and only
// it: under the SELinux policy, the domain /sbin/shutdown runs in
// (shutdown_t), the only one that may signal PID 1, is entered from
// qemu-ga's alone.

// Power actions init is asked for: busybox init's signals, SIGUSR2,
// SIGTERM and SIGUSR1.
const (
	ActionPowerOff = "power-off"
	ActionReboot   = "reboot"
	ActionHalt     = "halt"
)

// RequestFile is where init leaves the action - on /run's tmpfs: this
// boot only.
var RequestFile = "/run/janus/power-request"

// WriteRequest leaves action for janusd.
func WriteRequest(action string) error {
	if err := os.MkdirAll(filepath.Dir(RequestFile), 0o755); err != nil {
		return err
	}
	return os.WriteFile(RequestFile, []byte(action+"\n"), 0o644)
}

// ReadRequest is the action init was asked for this boot - "" when
// none was (a SIGTERM from elsewhere: janusd run by hand on a host, a
// container's stop).
func ReadRequest() (string, error) {
	raw, err := os.ReadFile(RequestFile)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	switch action := strings.TrimSpace(string(raw)); action {
	case ActionPowerOff, ActionReboot, ActionHalt:
		return action, nil
	default:
		return "", fmt.Errorf("%s: unknown power action %q", RequestFile, action)
	}
}

// RequestEvent is the event janusd publishes for action, as its own
// Shutdown and Reboot calls and the power button do: its type and
// payload.
func RequestEvent(action string) (string, map[string]string) {
	by := map[string]string{"by": "guest agent"}
	switch action {
	case ActionReboot:
		return "system.reboot", by
	case ActionHalt:
		by["mode"] = "halt"
	}
	return "system.shutdown", by
}
