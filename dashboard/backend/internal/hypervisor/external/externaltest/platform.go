// Package externaltest is an external hypervisor that makes no machine: the
// API of docs/guide/external-hypervisor.md, in memory, for the driver's
// tests - and the contract, as code, for whoever writes a real one.
package externaltest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sync"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
)

// Machine is one of the platform's.
type Machine struct {
	Controller string `json:"-"`
	UUID       string `json:"uuid"`
	Name       string `json:"name"`
	Phase      string `json:"phase"`
	Error      string `json:"error,omitempty"`
	Power      string `json:"power"`
	VCPUs      int    `json:"vcpus"`
	MemoryMiB  int    `json:"memory_mib"`
	MaxVCPUs   int    `json:"max_vcpus"`
	MaxMemory  int    `json:"max_memory_mib"`

	Image      string           `json:"-"`
	CIData     []byte           `json:"-"`
	NICs       []hypervisor.NIC `json:"-"`
	GuestAgent bool             `json:"-"`
	Vars       []byte           `json:"-"`
	// Creating is how many times more it says that it is being made.
	Creating int `json:"-"`
}

// Platform is the hypervisor. Its zero value, with a Token, is ready.
type Platform struct {
	Token string
	// Console is what every machine writes; Fail, why none is made; Stuck,
	// why none is removed;
	// NoSecureBoot, that it can't do it.
	Console      string
	Fail         string
	Stuck        string
	NoSecureBoot bool

	mu       sync.Mutex
	Images   map[string][]byte
	Machines map[string]*Machine
}

// With runs f on the platform's state.
func (p *Platform) With(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,200}$`)

func refuse(w http.ResponseWriter, status int, code, msg string) {
	answer(w, status, map[string]string{"error": msg, "code": code})
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Handler serves the API, under /janus/v1.
func (p *Platform) Handler() http.Handler {
	mux := http.NewServeMux()
	const base = "/janus/v1"
	mux.HandleFunc("GET "+base+"/host", p.host)
	mux.HandleFunc("GET "+base+"/images/{name}", p.image)
	mux.HandleFunc("PUT "+base+"/images/{name}", p.upload)
	mux.HandleFunc("PUT "+base+"/machines/{id}", p.create)
	for pattern, f := range map[string]func(http.ResponseWriter, *http.Request, *Machine){
		"GET ": func(w http.ResponseWriter, r *http.Request, m *Machine) {
			p.describe(w, m)
			if m.Phase == "deleting" {
				if p.Stuck != "" {
					m.Phase, m.Error = "failed", p.Stuck
					return
				}
				delete(p.Machines, r.PathValue("id"))
			}
		},
		"DELETE ": p.destroy,
	} {
		mux.HandleFunc(pattern+base+"/machines/{id}", p.owned(f))
	}
	mux.HandleFunc("POST "+base+"/machines/{id}/power", p.owned(p.power))
	mux.HandleFunc("PUT "+base+"/machines/{id}/hardware", p.owned(p.hardware))
	mux.HandleFunc("PUT "+base+"/machines/{id}/secure-boot", p.owned(p.secureBoot))
	mux.HandleFunc("POST "+base+"/machines/{id}/resize", p.owned(p.resize))
	mux.HandleFunc("GET "+base+"/machines/{id}/console", p.owned(p.console))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer "+p.Token:
			refuse(w, http.StatusUnauthorized, "unauthorized", "unknown token")
		case !idRe.MatchString(r.Header.Get("Janus-Controller")):
			refuse(w, http.StatusBadRequest, "invalid", "no Janus-Controller header")
		default:
			p.mu.Lock()
			defer p.mu.Unlock()
			mux.ServeHTTP(w, r)
		}
	})
}

func (p *Platform) host(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, map[string]any{
		"hostname": "platform", "host_id": "rack-1", "hypervisor_version": "Test 1", "library_version": "API 1", "cpu_model": "Test", "cpus": 8, "cpu_mhz": 3000,
		"cpu_usage": 0.25, "memory_total": 64 << 30, "memory_free": 32 << 30, "running_machines": len(p.Machines),
		"storage":  map[string]any{"name": "disks", "active": true, "capacity": 1 << 40, "allocated": 1 << 39, "available": 1 << 39},
		"networks": []map[string]any{{"name": "front", "active": true}, {"name": "other", "active": true}},
	})
}

func (p *Platform) image(w http.ResponseWriter, r *http.Request) {
	if _, ok := p.Images[r.PathValue("name")]; !ok {
		refuse(w, http.StatusNotFound, "not_found", "no such image")
		return
	}
	answer(w, http.StatusOK, map[string]string{"name": r.PathValue("name")})
}

func (p *Platform) upload(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(r.Body)
	if err != nil || int64(len(b)) != r.ContentLength {
		refuse(w, http.StatusBadRequest, "invalid", "the upload was cut")
		return
	}
	if p.Images == nil {
		p.Images = map[string][]byte{}
	}
	p.Images[r.PathValue("name")] = b
	w.WriteHeader(http.StatusNoContent)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		refuse(w, http.StatusBadRequest, "invalid", err.Error())
		return false
	}
	return true
}

// Size is a machine's in a request.
type Size struct {
	VCPUs     int `json:"vcpus"`
	MemoryMiB int `json:"memory_mib"`
	MaxVCPUs  int `json:"max_vcpus"`
	MaxMemory int `json:"max_memory_mib"`
}

func (m *Machine) size(s Size) {
	m.VCPUs, m.MemoryMiB, m.MaxVCPUs, m.MaxMemory = s.VCPUs, s.MemoryMiB, max(s.MaxVCPUs, s.VCPUs), max(s.MaxMemory, s.MemoryMiB)
}

// create is asked again after a cut: the same machine is the same answer.
func (p *Platform) create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		Size
		Image      string           `json:"image"`
		CIData     []byte           `json:"cidata"`
		NICs       []hypervisor.NIC `json:"nics"`
		GuestAgent bool             `json:"guest_agent"`
		Vars       []byte           `json:"secure_boot_vars"`
	}
	if !decode(w, r, &req) {
		return
	}
	id, controller := r.PathValue("id"), r.Header.Get("Janus-Controller")
	if m, ok := p.Machines[id]; ok {
		if m.Controller != controller {
			refuse(w, http.StatusForbidden, "not_owned", "another Controller's")
			return
		}
		p.describe(w, m)
		return
	}
	switch {
	case p.Images[req.Image] == nil:
		refuse(w, http.StatusConflict, "invalid", "no image "+req.Image)
		return
	case req.Vars != nil && p.NoSecureBoot:
		refuse(w, http.StatusNotImplemented, "unsupported", "this platform has no Secure Boot")
		return
	}
	m := &Machine{Controller: controller, UUID: fmt.Sprintf("00000000-0000-4000-8000-%012d", len(p.Machines)+1), Name: req.Name, Phase: "creating", Power: "running",
		Image: req.Image, CIData: req.CIData, NICs: req.NICs, GuestAgent: req.GuestAgent, Vars: req.Vars, Creating: 1}
	m.size(req.Size)
	if p.Machines == nil {
		p.Machines = map[string]*Machine{}
	}
	p.Machines[id] = m
	answer(w, http.StatusAccepted, m)
}

func (p *Platform) describe(w http.ResponseWriter, m *Machine) {
	if m.Phase == "creating" {
		if m.Creating--; m.Creating < 0 {
			if m.Phase = "ready"; p.Fail != "" {
				m.Phase, m.Error, m.Power = "failed", p.Fail, "off"
			}
		}
	}
	answer(w, http.StatusOK, m)
}

// owned finds the machine, for its own Controller only.
func (p *Platform) owned(f func(http.ResponseWriter, *http.Request, *Machine)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m, ok := p.Machines[r.PathValue("id")]
		switch {
		case !ok:
			refuse(w, http.StatusNotFound, "not_found", "no such machine")
		case m.Controller != r.Header.Get("Janus-Controller"):
			refuse(w, http.StatusForbidden, "not_owned", "another Controller's")
		default:
			f(w, r, m)
		}
	}
}

// destroy takes a while: the machine is there, deleting, until it is asked
// about.
func (p *Platform) destroy(w http.ResponseWriter, _ *http.Request, m *Machine) {
	m.Phase, m.Error = "deleting", ""
	w.WriteHeader(http.StatusAccepted)
}

func (p *Platform) power(w http.ResponseWriter, r *http.Request, m *Machine) {
	var req struct {
		Action string `json:"action"`
	}
	if !decode(w, r, &req) {
		return
	}
	power, ok := map[string]string{"start": "running", "reset": "running", "shutdown": "off", "force-off": "off"}[req.Action]
	if !ok {
		refuse(w, http.StatusBadRequest, "invalid", "unknown action")
		return
	}
	m.Power = power
	w.WriteHeader(http.StatusNoContent)
}

func off(w http.ResponseWriter, m *Machine) bool {
	if m.Power != "off" {
		refuse(w, http.StatusConflict, "invalid", "the machine must be off")
		return false
	}
	return true
}

func (p *Platform) hardware(w http.ResponseWriter, r *http.Request, m *Machine) {
	var req struct {
		Size
		NICs       []hypervisor.NIC `json:"nics"`
		GuestAgent bool             `json:"guest_agent"`
	}
	if !off(w, m) || !decode(w, r, &req) {
		return
	}
	m.size(req.Size)
	m.NICs, m.GuestAgent = req.NICs, req.GuestAgent
	w.WriteHeader(http.StatusNoContent)
}

func (p *Platform) secureBoot(w http.ResponseWriter, r *http.Request, m *Machine) {
	if p.NoSecureBoot {
		refuse(w, http.StatusNotImplemented, "unsupported", "this platform has no Secure Boot")
		return
	}
	var req struct {
		Vars []byte `json:"vars"`
	}
	if !off(w, m) || !decode(w, r, &req) {
		return
	}
	m.Vars = req.Vars
	w.WriteHeader(http.StatusNoContent)
}

func (p *Platform) resize(w http.ResponseWriter, r *http.Request, m *Machine) {
	var req Size
	if !decode(w, r, &req) {
		return
	}
	if req.VCPUs > m.MaxVCPUs || req.MemoryMiB > m.MaxMemory {
		refuse(w, http.StatusConflict, "invalid", "beyond its maxima")
		return
	}
	m.VCPUs, m.MemoryMiB = req.VCPUs, req.MemoryMiB
	w.WriteHeader(http.StatusNoContent)
}

func (p *Platform) console(w http.ResponseWriter, _ *http.Request, _ *Machine) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, p.Console)
}
