package proxmox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
)

// efiPVE is the part of Proxmox VE's API a machine's EFI disk goes
// through: VM 101's configuration and state, the image storage's import
// content and uploads, configuration changes as tasks - a replaced
// drive kept as an unused disk, as Proxmox does -, and the tasks' state.
type efiPVE struct {
	mu       sync.Mutex
	status   string
	cfg      map[string]any
	imports  map[string][]byte // name -> content
	uploads  []string
	posts    []url.Values
	nextDisk int
	// shutdowns are the status/shutdown calls' parameters.
	shutdowns []url.Values
}

func (f *efiPVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var data any
	switch p := strings.TrimPrefix(r.URL.Path, "/api2/json"); {
	case r.Method == http.MethodGet && p == "/nodes/pve1/qemu/101/config":
		cfg := map[string]any{}
		for k, v := range f.cfg {
			cfg[k] = v
		}
		data = cfg
	case r.Method == http.MethodGet && p == "/nodes/pve1/qemu/101/status/current":
		data = map[string]any{"status": f.status}
	case r.Method == http.MethodGet && p == "/nodes/pve1/storage/janus-images/content":
		var vols []map[string]any
		for name := range f.imports {
			vols = append(vols, map[string]any{"volid": "janus-images:import/" + name})
		}
		data = vols
	case r.Method == http.MethodPost && p == "/nodes/pve1/storage/janus-images/upload":
		mr, err := r.MultipartReader()
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(part)
			if part.FormName() == "filename" {
				f.imports[part.FileName()] = b
				f.uploads = append(f.uploads, part.FileName())
			}
		}
		data = "UPID:pve1:upload"
	case r.Method == http.MethodPost && p == "/nodes/pve1/qemu/101/config":
		_ = r.ParseForm()
		f.posts = append(f.posts, r.PostForm)
		if e := r.PostForm.Get("efidisk0"); e != "" {
			if from := option(e, "file", "import-from"); from != "" {
				name := strings.TrimPrefix(from, "janus-images:import/")
				if _, ok := f.imports[name]; !ok {
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(map[string]any{"message": "no such volume " + from})
					return
				}
			}
			if old, ok := f.cfg["efidisk0"]; ok {
				f.cfg[fmt.Sprintf("unused%d", len(f.cfg))] = option(old, "file", "file")
			}
			f.nextDisk++
			f.cfg["efidisk0"] = fmt.Sprintf("local-lvm:vm-101-disk-%d,efitype=4m,pre-enrolled-keys=0,size=4M", f.nextDisk)
		}
		for _, k := range strings.Split(r.PostForm.Get("delete"), ",") {
			delete(f.cfg, k)
		}
		data = "UPID:pve1:config"
	case r.Method == http.MethodPost && p == "/nodes/pve1/qemu/101/status/shutdown":
		_ = r.ParseForm()
		f.shutdowns = append(f.shutdowns, r.PostForm)
		data = "UPID:pve1:shutdown"
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/nodes/pve1/tasks/"):
		data = map[string]any{"status": "stopped", "exitstatus": "OK"}
	default:
		w.WriteHeader(http.StatusNotImplemented)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": "not in the fake: " + r.Method + " " + p})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func efiDriver(t *testing.T, pve *efiPVE) *Driver {
	t.Helper()
	srv := httptest.NewTLSServer(pve)
	t.Cleanup(srv.Close)
	h := &hypervisor.Hypervisor{Kind: hypervisor.KindProxmox, Name: "pve1", TokenSecret: "s3cr3t", Proxmox: &hypervisor.ProxmoxConfig{
		URL: srv.URL, Node: "pve1", TokenID: "janus-ctl@pve!controller", Pool: "janus", Storage: "local-lvm", ImageStorage: "janus-images",
		Networks: []string{"vmbr0"}, Fingerprint: Fingerprint(srv.Certificate().Raw),
	}}
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	d, err := New(h, "ctl1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// Secure Boot on a machine of the Controller's: refused while it runs;
// stopped, its EFI disk is imported from the variable store - uploaded
// once, named by its content - and the one it had, which Proxmox keeps
// as an unused disk, removed; off, a blank EFI disk the same way.
func TestSecureBootThroughTheAPI(t *testing.T) {
	ctx := context.Background()
	pve := &efiPVE{status: "running", imports: map[string][]byte{}, cfg: map[string]any{
		"name": "janus-lb1", "efidisk0": "local-lvm:vm-101-disk-0,efitype=4m,pre-enrolled-keys=0,size=4M",
		"description": "Janus node lb1, created by a Janus Controller - change it there, not here.\n\njanus-controller=ctl1 janus-machine=m1"}}
	d := efiDriver(t, pve)
	ref := hypervisor.MachineRef{MachineID: "m1", UUID: "101", Name: "janus-lb1"}
	vars := bytes.Repeat([]byte{0xff}, 540672)
	vars[0] = 1

	if err := d.SetSecureBoot(ctx, ref, vars); err == nil || !strings.Contains(err.Error(), "must be stopped") {
		t.Fatalf("a running machine: %v", err)
	}
	pve.mu.Lock()
	pve.status = "stopped"
	pve.mu.Unlock()
	if err := d.SetSecureBoot(ctx, ref, vars); err != nil {
		t.Fatal(err)
	}
	pve.mu.Lock()
	if len(pve.uploads) != 1 || !bytes.Equal(pve.imports[pve.uploads[0]], vars) || !strings.HasPrefix(pve.uploads[0], "janus-secureboot-") || !strings.HasSuffix(pve.uploads[0], ".raw") {
		t.Fatalf("uploads %v", pve.uploads)
	}
	upload := pve.uploads[0]
	if got := pve.posts[0].Get("efidisk0"); got != "local-lvm:0,efitype=4m,pre-enrolled-keys=0,import-from=janus-images:import/"+upload {
		t.Errorf("efidisk0 = %q", got)
	}
	if got := pve.posts[1].Get("delete"); len(pve.posts) != 2 || got != "unused3" {
		t.Errorf("posts %v", pve.posts)
	}
	if pve.cfg["efidisk0"] != "local-lvm:vm-101-disk-1,efitype=4m,pre-enrolled-keys=0,size=4M" || len(pve.cfg) != 3 {
		t.Errorf("config %v", pve.cfg)
	}
	pve.mu.Unlock()

	// Again: the store is there already - nothing uploaded.
	if err := d.SetSecureBoot(ctx, ref, vars); err != nil {
		t.Fatal(err)
	}
	// Off: a blank EFI disk, the previous one removed.
	if err := d.SetSecureBoot(ctx, ref, nil); err != nil {
		t.Fatal(err)
	}
	pve.mu.Lock()
	defer pve.mu.Unlock()
	if len(pve.uploads) != 1 {
		t.Errorf("uploaded again: %v", pve.uploads)
	}
	if got := pve.posts[4].Get("efidisk0"); got != "local-lvm:1,efitype=4m,pre-enrolled-keys=0" {
		t.Errorf("off: efidisk0 = %q", got)
	}
	if pve.cfg["efidisk0"] != "local-lvm:vm-101-disk-3,efitype=4m,pre-enrolled-keys=0,size=4M" || len(pve.cfg) != 3 {
		t.Errorf("config %v", pve.cfg)
	}
}

// A new machine with Secure Boot: its EFI disk imported from the store,
// without one blank.
func TestEFIDiskParam(t *testing.T) {
	d := &Driver{cfg: &hypervisor.ProxmoxConfig{Pool: "janus", Storage: "local-lvm", ImageStorage: "local"}, controllerID: "ctl1"}
	spec := hypervisor.MachineSpec{Name: "janus-node1", MachineID: "m1", Image: hypervisor.Image{Name: "janus.qcow2"}, Hardware: hypervisor.Hardware{VCPUs: 2, MemoryMiB: 1024}}
	if got := d.createParams(spec, "janus-cidata-m1.iso", "").Get("efidisk0"); got != "local-lvm:1,efitype=4m,pre-enrolled-keys=0" {
		t.Errorf("without Secure Boot: %q", got)
	}
	if got := d.createParams(spec, "janus-cidata-m1.iso", "local:import/janus-secureboot-0123456789abcdef.raw").Get("efidisk0"); got != "local-lvm:0,efitype=4m,pre-enrolled-keys=0,import-from=local:import/janus-secureboot-0123456789abcdef.raw" {
		t.Errorf("with Secure Boot: %q", got)
	}
	if got := unusedKeys(map[string]any{"unused0": "local-lvm:vm-101-disk-0", "unused2": "local-lvm:vm-101-disk-5", "efidisk0": "local-lvm:vm-101-disk-0,efitype=4m"}, "local-lvm:vm-101-disk-0"); len(got) != 1 || got[0] != "unused0" {
		t.Errorf("unusedKeys %v", got)
	}
}
