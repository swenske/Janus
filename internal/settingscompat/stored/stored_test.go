package stored

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/swenske/Janus/internal/cluster"
	"github.com/swenske/Janus/internal/logship"
	"github.com/swenske/Janus/internal/netconfig"
	"github.com/swenske/Janus/internal/settingscompat"
)

func TestSelf(t *testing.T) {
	self := Self()
	for _, d := range Documents {
		if len(self[d.Name]) == 0 {
			t.Errorf("%s: no key", d.Name)
		}
		if settingscompat.What(d.Name) == d.Name || d.Path == "" {
			t.Errorf("%s: what (settingscompat.What) or path missing", d.Name)
		}
		n := 0
		for _, set := range []bool{d.Proto != nil, d.Go != nil, d.Lines} {
			if set {
				n++
			}
		}
		if n != 1 || (d.Lines && d.LinesKnown == nil) {
			t.Errorf("%s: not one kind of document", d.Name)
		}
	}
	if known, _ := self.Knows("network", "interfaces.dummy"); !known {
		t.Error("this build doesn't know dummy interfaces")
	}
	if known, _ := self.Knows("sysctl", "net.core.somaxconn"); !known {
		t.Error("this build doesn't know net.core.somaxconn")
	}
	// Never less than the newest release of the history knew: a key
	// gone is an option a node set that this build would drop.
	h := settingscompat.TheHistory()
	newest, _ := h.At(h.Releases[len(h.Releases)-1])
	if missing := settingscompat.Missing(newest, self); len(missing) > 0 {
		t.Errorf("this build doesn't know what %s did: %v", h.Releases[len(h.Releases)-1], missing)
	}
	// The files the owning packages read.
	for name, file := range map[string]string{"network": netconfig.FileName, "log-forwarding": logship.ConfigFile, "cluster": cluster.MembershipFile} {
		if d, _ := Find(name); filepath.Base(d.Path) != file {
			t.Errorf("%s: %s, its package reads %s", name, d.Path, file)
		}
	}
}

func TestUsed(t *testing.T) {
	root := t.TempDir()
	write := func(path, data string) {
		t.Helper()
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("network/config.json", `{"interfaces": [{"name": "eth0"}, {"name": "vip0", "dummy": true, "mode": "ADDRESSING_MODE_STATIC", "addresses": ["192.0.2.7/32"]}], "newer": true}`)
	write("config/metrics.json", `{"enabled": true, "port": 10056, "address": ""}`)
	write("config/sysctl.d/90-haproxy-tuning.conf", "# tuned\nnet.core.somaxconn = 8192\n\nnet.ipv4.tcp_fin_timeout=15\n")
	write("config/console.json", `{"rate_bytes_per_second": 0, "burst_bytes": 0}`)

	used, err := Used(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		// A field the proto doesn't have is left out by protojson.
		"network": {"interfaces", "interfaces.addresses", "interfaces.dummy", "interfaces.mode", "interfaces.mode=ADDRESSING_MODE_STATIC", "interfaces.name"},
		"metrics": {"enabled", "port"},
		"sysctl":  {"net.core.somaxconn", "net.ipv4.tcp_fin_timeout"},
		// console.json at zero: nothing used.
	}
	if !reflect.DeepEqual(used, want) {
		t.Errorf("Used = %v\nwant   %v", used, want)
	}

	// What v2026.12.02 would miss: the dummy, nothing else it can tell.
	h := settingscompat.TheHistory()
	before, _ := h.At("v2026.12.02")
	if got := settingscompat.Missing(used, before); !reflect.DeepEqual(got, map[string][]string{"network": {"interfaces.dummy"}}) {
		t.Errorf("missing at v2026.12.02 = %v", got)
	}
	if got := settingscompat.Missing(used, Self()); len(got) > 0 {
		t.Errorf("this build misses %v", got)
	}

	write("config/node-exporter.json", "{")
	if _, err := Used(root); err == nil {
		t.Error("a broken document read without an error")
	}
}

func TestNames(t *testing.T) {
	names := []string{}
	for _, d := range Documents {
		names = append(names, d.Name)
	}
	if len(slices.Compact(slices.Sorted(slices.Values(names)))) != len(Documents) {
		t.Errorf("two documents share a name: %v", names)
	}
}
