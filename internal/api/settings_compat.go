package api

import (
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/swenske/Janus/internal/schematic"
	"github.com/swenske/Janus/internal/settingscompat"
	"github.com/swenske/Janus/internal/settingscompat/stored"
	"github.com/swenske/Janus/internal/slotimage"
)

// selfSettings is what this janusd reads of the settings a node keeps,
// flattened (VersionResponse.settings).
var selfSettings = sync.OnceValue(func() []string { return stored.Self().Flatten() })

// settingsUsed is what the node's settings use - a variable for tests.
var settingsUsed = func() (map[string][]string, error) { return stored.Used(stored.Root) }

// settingsUse is what a release is checked against: the settings used,
// by whom, and what refusing stops.
type settingsUse struct {
	used   map[string][]string
	whose  string // "this node uses"
	act    string // "go back"
	acting string // "going back"
}

// nodeSettings is the settings the node uses, for Rollback and Upgrade.
func nodeSettings() settingsUse {
	used, err := settingsUsed()
	if err != nil {
		// What could be read is checked; what couldn't is no setting a
		// release reads either.
		log.Printf("lifecycle: the node's settings: %v", err)
	}
	return settingsUse{used: used, whose: "this node uses", act: "go back", acting: "going back"}
}

// checkSettings refuses a release that doesn't know a setting u uses:
// image is what its image.json says, imageErr why it doesn't. allow
// takes it all the same, saying what's lost in note. An image that can't
// be placed - an image.json without a version nor settings, a root
// filesystem that couldn't be read - isn't refused: note says so.
func checkSettings(u settingsUse, image *schematic.ImageInfo, imageErr error, allow bool) (note string, err error) {
	used := u.used
	h := settingscompat.TheHistory()
	var known settingscompat.Schema
	var what, version string
	strict := func(string) bool { return false } // a release that says: every document lenient
	switch {
	case errors.Is(imageErr, slotimage.ErrNoImageInfo):
		known, what = h.Oldest(), "an image from before v2026.10.06-3"
		strict = func(doc string) bool { return h.Strict(doc, h.Releases[0]) }
	case imageErr != nil:
		return fmt.Sprintf("the settings it reads can't be told (%v): not checked", imageErr), nil
	case len(image.Settings) > 0:
		known, what = image.Settings, "Janus "+image.Version
		if image.Version == "" {
			what = "an image that doesn't say its version"
		}
	default:
		var ok bool
		if known, ok = h.At(image.Version); !ok {
			return "an image that says neither its version nor the settings it reads: not checked", nil
		}
		what, version = "Janus "+image.Version, image.Version
		strict = func(doc string) bool { return h.Strict(doc, version) }
	}
	loss := settingscompat.Loss(used, known, strict, u.whose)
	if loss == "" {
		return "", nil
	}
	msg := fmt.Sprintf("%s, which doesn't know %s", what, loss)
	if allow {
		return msg + " - " + u.acting + " all the same (allow_settings_loss)", nil
	}
	return "", fmt.Errorf("%s; remove them first, or %s all the same with allow_settings_loss (janusctl -allow-settings-loss)", msg, u.act)
}
