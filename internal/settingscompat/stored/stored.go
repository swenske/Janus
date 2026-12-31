// Package stored lists the settings documents a node keeps on STATE -
// what internal/settingscompat checks a release against: their files,
// their types, what this build knows of them (Self, written into each
// image's image.json) and what a node's documents use (Used).
//
// A new settings document goes in Documents; a new option in one of
// them needs nothing here - its key comes from its type.
package stored

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/cluster"
	"github.com/swenske/Janus/internal/consolelimit"
	"github.com/swenske/Janus/internal/exporter"
	"github.com/swenske/Janus/internal/logship"
	"github.com/swenske/Janus/internal/nodeexporter"
	"github.com/swenske/Janus/internal/security"
	"github.com/swenske/Janus/internal/settingscompat"
	"github.com/swenske/Janus/internal/sysctl"
	"github.com/swenske/Janus/internal/waf"
)

// Root is where STATE is mounted on a node (rootfs/init) - a variable
// for tests.
var Root = "/etc/.state"

// Document is a settings document of STATE.
type Document struct {
	// Name is how settingscompat names it ("network") - and says what it
	// is (settingscompat.What).
	Name string
	// Path is its file, relative to STATE's root.
	Path string
	// One of: the proto message it holds (as protojson), the Go type
	// encoding/json reads it into, or Lines - sysctl.d(5) assignments,
	// whose keys are the names, known by LinesKnown.
	Proto      proto.Message
	Go         reflect.Type
	Lines      bool
	LinesKnown func() []string
}

// Documents are the settings documents a node keeps.
var Documents = []Document{
	{Name: "network", Path: "network/config.json", Proto: &janusv1beta1.NetworkConfig{}},
	{Name: "letsencrypt", Path: "config/letsencrypt.json", Proto: &janusv1beta1.ACMEConfig{}},
	{Name: "acme-path", Path: "config/acme/path.json", Proto: &janusv1beta1.ACMEPath{}},
	{Name: "metrics", Path: "config/metrics.json", Go: reflect.TypeFor[exporter.Config]()},
	{Name: "node-exporter", Path: "config/node-exporter.json", Go: reflect.TypeFor[nodeexporter.Config]()},
	{Name: "console", Path: "config/console.json", Go: reflect.TypeFor[consolelimit.Config]()},
	{Name: "log-forwarding", Path: "config/logforward/config.json", Go: reflect.TypeFor[logship.Config]()},
	{Name: "cluster", Path: "haproxy/cluster/cluster.json", Go: reflect.TypeFor[cluster.Membership]()},
	{Name: "sysctl", Path: "config/sysctl.d/90-haproxy-tuning.conf", Lines: true, LinesKnown: sysctl.EditableNames},
	{Name: "security", Path: "config/security.json", Go: reflect.TypeFor[security.Policy]()},
	{Name: "waf", Path: "config/waf.json", Go: reflect.TypeFor[waf.Policy]()},
}

// Find is the document named name.
func Find(name string) (Document, bool) {
	i := slices.IndexFunc(Documents, func(d Document) bool { return d.Name == name })
	if i < 0 {
		return Document{}, false
	}
	return Documents[i], true
}

// Self is what this build knows of every document.
func Self() settingscompat.Schema {
	s := settingscompat.Schema{}
	for _, d := range Documents {
		s[d.Name] = d.known()
	}
	return s
}

func (d Document) known() []string {
	switch {
	case d.Proto != nil:
		return settingscompat.ProtoKeys(d.Proto.ProtoReflect().Descriptor())
	case d.Go != nil:
		return settingscompat.GoKeys(d.Go)
	default:
		keys := slices.Clone(d.LinesKnown())
		slices.Sort(keys)
		return slices.Compact(keys)
	}
}

// Used is, by document, the keys the node's documents under root use -
// none for a document the node doesn't have.
func Used(root string) (map[string][]string, error) {
	out := map[string][]string{}
	var errs []error
	for _, d := range Documents {
		data, err := os.ReadFile(filepath.Join(root, d.Path))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		keys, err := d.used(data)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d.Path, err))
			continue
		}
		if len(keys) > 0 {
			out[d.Name] = keys
		}
	}
	return out, errors.Join(errs...)
}

func (d Document) used(data []byte) ([]string, error) {
	switch {
	case d.Proto != nil:
		m := d.Proto.ProtoReflect().New()
		if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(data, m.Interface()); err != nil {
			return nil, err
		}
		return settingscompat.ProtoUsed(m), nil
	case d.Go != nil:
		return settingscompat.GoUsed(data, d.Go)
	default:
		var keys []string
		s := bufio.NewScanner(bytes.NewReader(data))
		for s.Scan() {
			line := strings.TrimSpace(s.Text())
			if line == "" || line[0] == '#' || line[0] == ';' {
				continue
			}
			if name, _, ok := strings.Cut(line, "="); ok && strings.TrimSpace(name) != "" {
				keys = append(keys, strings.TrimSpace(name))
			}
		}
		slices.Sort(keys)
		return slices.Compact(keys), s.Err()
	}
}
