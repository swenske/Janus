package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/internal/schematic"
	"github.com/swenske/Janus/internal/settingscompat/stored"
	"github.com/swenske/Janus/internal/slotimage"
)

func TestCheckSettings(t *testing.T) {
	used := map[string][]string{
		"network": {"interfaces", "interfaces.dummy", "interfaces.name"},
		"metrics": {"address", "port"},
	}
	defer func(f func() (map[string][]string, error)) { settingsUsed = f }(settingsUsed)
	settingsUsed = func() (map[string][]string, error) { return used, nil }

	// A release that says what it reads, and knows it all.
	if note, err := checkSettings(nodeSettings(), &schematic.ImageInfo{Version: "v2026.12.09", Settings: stored.Self()}, nil, false); err != nil || note != "" {
		t.Errorf("a release that knows everything: %q, %v", note, err)
	}
	// One that says and doesn't know the metrics' address: refused,
	// naming it - lenient, nothing else lost.
	declared := stored.Self()
	declared["metrics"] = []string{"enabled", "port"}
	_, err := checkSettings(nodeSettings(), &schematic.ImageInfo{Version: "v2026.12.09", Settings: declared}, nil, false)
	if err == nil || !strings.Contains(err.Error(), "Janus v2026.12.09, which doesn't know settings this node uses (the Janus exporter's settings: address): it would boot without them;") {
		t.Errorf("a release that doesn't know the metrics' address: %v", err)
	}
	// One from the history, before dummy interfaces: it reads the network
	// configuration strictly - all of it lost.
	_, err = checkSettings(nodeSettings(), &schematic.ImageInfo{Version: "v2026.12.02"}, nil, false)
	want := "Janus v2026.12.02, which doesn't know settings this node uses (the network configuration: interfaces.dummy): it would boot without them, and without the rest of the network configuration - it reads it whole or not at all; remove them first, or go back all the same with allow_settings_loss (janusctl -allow-settings-loss)"
	if err == nil || err.Error() != want {
		t.Errorf("v2026.12.02:\n got %v\nwant %s", err, want)
	}
	note, err := checkSettings(nodeSettings(), &schematic.ImageInfo{Version: "v2026.12.02"}, nil, true)
	if err != nil || !strings.HasSuffix(note, "going back all the same (allow_settings_loss)") {
		t.Errorf("v2026.12.02, allowed: %q, %v", note, err)
	}
	if note, err := checkSettings(nodeSettings(), &schematic.ImageInfo{Version: "v2026.12.02-2"}, nil, false); err != nil || note != "" {
		t.Errorf("v2026.12.02-2 knows dummy interfaces: %q, %v", note, err)
	}
	// An image without image.json: the oldest release's - no network
	// configuration at all.
	if _, err := checkSettings(nodeSettings(), nil, slotimage.ErrNoImageInfo, false); err == nil || !strings.Contains(err.Error(), "an image from before v2026.10.06-3") {
		t.Errorf("an image without image.json: %v", err)
	}
	// Can't be told: not refused, said.
	if note, err := checkSettings(nodeSettings(), nil, errors.New("read the squashfs: boom"), false); err != nil || !strings.Contains(note, "not checked") {
		t.Errorf("an unreadable image: %q, %v", note, err)
	}
	if note, err := checkSettings(nodeSettings(), &schematic.ImageInfo{}, nil, false); err != nil || !strings.Contains(note, "not checked") {
		t.Errorf("an image that says nothing: %q, %v", note, err)
	}
	// Install: the network configuration it writes, said so.
	install := settingsUse{used: map[string][]string{"network": {"interfaces", "interfaces.dummy"}}, whose: "network_config sets", act: "install it", acting: "installing it"}
	_, err = checkSettings(install, &schematic.ImageInfo{Version: "v2026.12.01-3"}, nil, false)
	if err == nil || !strings.Contains(err.Error(), "Janus v2026.12.01-3, which doesn't know settings network_config sets (the network configuration: interfaces.dummy)") || !strings.HasSuffix(err.Error(), "or install it all the same with allow_settings_loss (janusctl -allow-settings-loss)") {
		t.Errorf("install: %v", err)
	}
	// A node that uses nothing new goes anywhere.
	used = map[string][]string{"network": {"interfaces", "interfaces.name"}}
	if note, err := checkSettings(nodeSettings(), &schematic.ImageInfo{Version: "v2026.10.01"}, nil, false); err != nil || note != "" {
		t.Errorf("nothing new: %q, %v", note, err)
	}
}

// Version says what the node's settings use (#782): what a client checks
// a release against before asking for an update.
func TestVersionReportsTheSettingsUsed(t *testing.T) {
	defer func(f func() (map[string][]string, error)) { settingsUsed = f }(settingsUsed)
	settingsUsed = func() (map[string][]string, error) {
		return map[string][]string{"network": {"interfaces", "interfaces.dummy"}, "metrics": {"address"}}, errors.New("console.json: unreadable")
	}
	resp, err := (&System{}).Version(context.Background(), &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := resp.GetSettingsUsed(), []string{"metrics:address", "network:interfaces", "network:interfaces.dummy"}; !slices.Equal(got, want) {
		t.Errorf("settings_used = %v, want %v", got, want)
	}
	settingsUsed = func() (map[string][]string, error) { return map[string][]string{}, nil }
	if resp, _ := (&System{}).Version(context.Background(), &emptypb.Empty{}); len(resp.GetSettingsUsed()) != 0 {
		t.Errorf("none used: %v", resp.GetSettingsUsed())
	}
}
