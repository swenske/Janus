package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/audit"
	"github.com/swenske/Janus/dashboard/backend/internal/auth"
	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
	"github.com/swenske/Janus/dashboard/backend/internal/machines"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
)

// The machines API is resource-shaped on purpose - what a Terraform
// provider (docs/hypervisors.md) needs: POST answers 202 with the
// machine, whose phase is then polled with GET until "ready" or
// "failed"; GET gives back the spec as created (MAC addresses filled in)
// with the observed state; DELETE answers 202 and the machine
// disappears (404) once destroyed.

func (a *app) registerMachineRoutes(mux *http.ServeMux) {
	// Listing and reading a machine, its power and console: also for whom
	// a grant gives the node it became (the machines domain for power and
	// console) - the handlers check.
	mux.HandleFunc("GET /api/machines", a.gate(anyone, auth.Admin, a.handleMachineList))
	mux.HandleFunc("POST /api/machines", a.gate(auth.Reader, auth.Admin, a.handleMachineCreate))
	mux.HandleFunc("GET /api/machines/{id}", a.gate(anyone, auth.Admin, a.handleMachineGet))
	mux.HandleFunc("PATCH /api/machines/{id}", a.gate(auth.Reader, auth.Admin, a.handleMachineUpdate))
	mux.HandleFunc("DELETE /api/machines/{id}", a.gate(auth.Reader, auth.Admin, a.handleMachineDelete))
	mux.HandleFunc("POST /api/machines/{id}/retry", a.gate(auth.Reader, auth.Admin, a.handleMachineRetry))
	mux.HandleFunc("POST /api/machines/{id}/apply-settings", a.gate(auth.Reader, auth.Admin, a.handleMachineApplySettings))
	mux.HandleFunc("POST /api/machines/{id}/power", a.gate(anyone, anyone, a.handleMachinePower))
	mux.HandleFunc("GET /api/machines/{id}/console", a.gate(anyone, anyone, a.handleMachineConsole))
	mux.HandleFunc("GET /api/machines/{id}/autoscale", a.gate(anyone, auth.Admin, a.handleMachineAutoscale))
	mux.HandleFunc("GET /api/catalog", a.gate(auth.Reader, auth.Admin, a.handleCatalog))
}

type machineView struct {
	ID             string         `json:"id"`
	Spec           machines.Spec  `json:"spec"`
	HypervisorName string         `json:"hypervisor_name"`
	Phase          machines.Phase `json:"phase"`
	Error          string         `json:"error,omitempty"`
	Version        string         `json:"version,omitempty"`
	Schematic      string         `json:"schematic,omitempty"`
	VMName         string         `json:"vm_name,omitempty"`
	VMUUID         string         `json:"vm_uuid,omitempty"`
	NodeID         string         `json:"node_id,omitempty"`
	NodeAddress    string         `json:"node_address,omitempty"`
	NodeHostname   string         `json:"node_hostname,omitempty"`
	// HostID and HostName: the physical host it runs on, as its
	// hypervisor last said.
	HostID   string `json:"host_id,omitempty"`
	HostName string `json:"host_name,omitempty"`
	// SecureBoot: "on", "off", "none" or empty (machines.Machine's).
	SecureBoot string    `json:"secure_boot,omitempty"`
	SyncedAt   time.Time `json:"synced_at,omitzero"`
	SyncError  string    `json:"sync_error,omitempty"`
	Warning    string    `json:"warning,omitempty"`
	// Size is what the virtual machine has now; AutoscaleState what its
	// auto-scaling remembers and says.
	Size           *machines.Size           `json:"size,omitempty"`
	AutoscaleState *machines.AutoscaleState `json:"autoscale_state,omitempty"`
	// HardwareDrift: its hypervisor settings that aren't the ones the
	// Controller gives machines today - POST .../apply-settings.
	HardwareDrift []hypervisor.Drift `json:"hardware_drift,omitempty"`
	// CPU: the faster paths its node lacks (machines.Machine's).
	CPU       *machines.CPU    `json:"cpu,omitempty"`
	Events    []machines.Event `json:"events"`
	CreatedAt time.Time        `json:"created_at"`
	UpdatedAt time.Time        `json:"updated_at"`
}

func (a *app) machineView(m *machines.Machine) machineView {
	v := machineView{
		ID: m.ID, Spec: m.Spec, Phase: m.Phase, Error: m.Error, Version: m.Version, Schematic: m.Schematic,
		NodeID: m.NodeID, Events: m.Events, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
		NodeHostname: m.NodeHostname, SyncedAt: m.SyncedAt, SyncError: m.SyncError, Warning: m.Warning, HostID: m.HostID, HostName: m.HostName,
		Size: m.Size, AutoscaleState: m.AutoscaleState, HardwareDrift: m.HardwareDrift, SecureBoot: m.SecureBoot, CPU: m.CPU,
	}
	if h, ok := a.hypervisors.Get(m.Spec.HypervisorID); ok {
		v.HypervisorName = h.Name
	}
	if m.Ref != nil {
		v.VMName, v.VMUUID = m.Ref.Name, m.Ref.UUID
	}
	if n, ok := a.store.Get(m.NodeID); ok {
		v.NodeAddress = n.Addr()
	}
	return v
}

func (a *app) handleMachineList(w http.ResponseWriter, r *http.Request) {
	p := requestPrincipal(r)
	out := []machineView{}
	for _, m := range a.machines.List() {
		if a.seesMachine(p, m) {
			out = append(out, a.machineView(m))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// getMachine is the request's machine - one the account sees, else 404.
func (a *app) getMachine(w http.ResponseWriter, r *http.Request) (*machines.Machine, bool) {
	m, ok := a.machines.Get(r.PathValue("id"))
	if !ok || !a.seesMachine(requestPrincipal(r), m) {
		writeError(w, http.StatusNotFound, "no such machine")
		return nil, false
	}
	return m, true
}

// handleMachineGet answers a machine; ?refresh=true reads it from its
// node and hypervisor first, unless it was just read - what the
// Terraform provider asks before a plan, to see changes made elsewhere.
func (a *app) handleMachineGet(w http.ResponseWriter, r *http.Request) {
	m, ok := a.getMachine(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("refresh") == "true" && time.Since(m.SyncedAt) > syncFresh {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		_ = a.runner.sync(ctx, m.ID)
		cancel()
		m, _ = a.machines.Get(m.ID)
	}
	writeJSON(w, http.StatusOK, a.machineView(m))
}

func (a *app) handleMachineCreate(w http.ResponseWriter, r *http.Request) {
	var spec machines.Spec
	if !decodeBody(w, r, &spec) {
		return
	}
	a.createMu.Lock() // checkSpec's name check and Add, together
	defer a.createMu.Unlock()
	if err := a.checkSpec(&spec); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	m := &machines.Machine{Spec: spec, Phase: machines.PhasePending}
	m.Log("requested: %d vCPU, %d MiB on %s", spec.VCPUs, spec.MemoryMiB, spec.HypervisorID)
	if err := a.machines.Add(m); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.runner.start(m.ID, func(ctx context.Context) error { return a.runner.create(ctx, m.ID) })
	noteAuditSubject(r, audit.KindMachine, m.ID, spec.Name)
	writeJSON(w, http.StatusAccepted, a.machineView(m))
}

// handleMachineRetry starts a failed creation over: whatever the failed
// attempt left on the hypervisor is removed first, and the machine gets
// a fresh token and NoCloud volume.
func (a *app) handleMachineRetry(w http.ResponseWriter, r *http.Request) {
	m, ok := a.getMachine(w, r)
	if !ok {
		return
	}
	if m.Phase != machines.PhaseFailed || m.NodeID != "" {
		writeError(w, http.StatusConflict, "only a machine whose creation failed can be retried")
		return
	}
	id := m.ID
	if err := a.runner.phase(id, machines.PhasePending, "retrying"); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	started := a.runner.start(id, func(ctx context.Context) error {
		if m.Ref != nil {
			h, ok := a.hypervisors.Get(m.Spec.HypervisorID)
			if !ok {
				return errors.New("its hypervisor no longer exists")
			}
			drv, err := newDriver(h, a.controllerID)
			if err != nil {
				return err
			}
			err = drv.DestroyMachine(ctx, *m.Ref)
			drv.Close()
			if err != nil {
				return err
			}
			if _, err := a.machines.Update(id, func(m *machines.Machine) error { m.Ref = nil; return nil }); err != nil {
				return err
			}
		}
		return a.runner.create(ctx, id)
	})
	if !started {
		writeError(w, http.StatusConflict, "the machine is busy")
		return
	}
	m, _ = a.machines.Get(id)
	writeJSON(w, http.StatusAccepted, a.machineView(m))
}

// handleMachineDelete destroys a machine; ?forget=true only drops the
// Controller's records of it (a hypervisor gone for good).
func (a *app) handleMachineDelete(w http.ResponseWriter, r *http.Request) {
	m, ok := a.getMachine(w, r)
	if !ok {
		return
	}
	if lockedFromPage(w, r, m) {
		return
	}
	id := m.ID
	forget := r.URL.Query().Get("forget") == "true"
	// Whatever is under way (a creation) stops first.
	a.runner.stop(id)
	if forget {
		if err := a.runner.forget(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := a.runner.phase(id, machines.PhaseDestroying, "destroying"); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.runner.start(id, func(ctx context.Context) error { return a.runner.destroy(ctx, id) })
	m, _ = a.machines.Get(id)
	writeJSON(w, http.StatusAccepted, a.machineView(m))
}

func (a *app) handleMachinePower(w http.ResponseWriter, r *http.Request) {
	m, ok := a.getMachine(w, r)
	if !ok {
		return
	}
	if !a.mayMachine(requestPrincipal(r), m, auth.Operator) {
		writeError(w, http.StatusForbidden, "powering this machine needs the operator role on it, over the machines domain")
		return
	}
	var req struct {
		Action hypervisor.PowerAction `json:"action"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if !req.Action.Valid() {
		writeError(w, http.StatusBadRequest, "action: start, shutdown, force-off or reset")
		return
	}
	if m.Ref == nil || m.Ref.UUID == "" || m.Phase == machines.PhaseDestroying {
		writeError(w, http.StatusConflict, "the machine has no virtual machine to act on")
		return
	}
	// A clean shutdown takes a cluster member out of service: drained
	// first, as for its settings' restart (#868). Force off and reset
	// stay the hypervisor's last resort for a node that doesn't answer.
	if req.Action == hypervisor.PowerShutdown {
		if msg := a.undrainedMember(r.Context(), m); msg != "" {
			writeError(w, http.StatusConflict, strings.Replace(msg, "apply its settings", "shut it down", 1))
			return
		}
	}
	h, ok := a.hypervisors.Get(m.Spec.HypervisorID)
	if !ok {
		writeError(w, http.StatusConflict, "its hypervisor no longer exists")
		return
	}
	drv, err := newDriver(h, a.controllerID)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer drv.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := drv.Power(ctx, *m.Ref, req.Action); err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, hypervisor.ErrNotOwned) {
			code = http.StatusForbidden
		}
		writeError(w, code, err.Error())
		return
	}
	a.runner.logEvent(m.ID, "power: %s", req.Action)
	a.hvStatus.forget(h.ID)
	w.WriteHeader(http.StatusNoContent)
}

// handleMachineConsole streams the machine's serial console as SSE: one
// event per chunk, JSON-encoded (a console writes \r and escape
// sequences, which SSE's line format can't carry raw). Private keys are
// hidden - a node from before the pairing code prints its root admin
// credential there at its first boot, which the Controller must never
// hold -, and so are pairing and rescue codes (codeRedactor): the
// machine's operators read it. The console is shared with every
// other reader (consoleHub).
//
// A console closes with its machine - stopped, or started again - and
// the stream ends there with the event "failure". With ?follow=1 it goes
// on instead (#954): the event "closed" says why the console closed, or
// can't be opened, and it is opened again - at once after a restart,
// what a firmware says comes in its first seconds and only to who is
// reading - until the reader leaves or the machine is gone.
func (a *app) handleMachineConsole(w http.ResponseWriter, r *http.Request) {
	m, ok := a.getMachine(w, r)
	if !ok {
		return
	}
	if !a.mayMachine(requestPrincipal(r), m, auth.Operator) {
		writeError(w, http.StatusForbidden, "this machine's console needs the operator role on it, over the machines domain")
		return
	}
	open, err := a.machineConsole(m)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	follow, _ := strconv.ParseBool(r.URL.Query().Get("follow"))
	sse, ok := nodeproxy.NewSSE(w, r)
	if !ok {
		return
	}
	_ = sse.Comment("console")
	out := &utf8Chunks{send: func(text string) error {
		chunk, _ := json.Marshal(text)
		return sse.Send("", string(chunk))
	}}
	batch := newCoalescer(out, 100*time.Millisecond)
	defer func() {
		_ = batch.Close()
		_ = out.Flush()
	}()
	// told: the last "closed" sent, and when; closedAt: since when the
	// console has been closed.
	var told string
	var toldAt, closedAt time.Time
	for {
		opened := time.Now()
		got := &written{w: batch}
		sub := a.consoles.subscribe(m.ID, open, got)
		select {
		case <-r.Context().Done():
			a.consoles.unsubscribe(sub)
			return // the browser left
		case err = <-sub.done:
		}
		_ = batch.Flush()
		_ = out.Flush()
		msg := "the console closed"
		if err != nil {
			msg = err.Error()
		}
		if !follow {
			_ = sse.Send("failure", msg)
			return
		}
		now := time.Now()
		// It was open - it gave something, or lasted: this is a console
		// closing, said each time. Otherwise it is one that can't be
		// opened: said at once to a reader who has seen nothing yet,
		// else only once it lasts, and again when the reason changes -
		// a restart goes through two or three refusals in a second.
		wasOpen := got.any || now.Sub(opened) >= consoleStayedOpen
		switch {
		case wasOpen && (got.any || msg != told),
			told == "",
			msg != told && now.Sub(toldAt) >= consoleRetell:
			_ = sse.Send("closed", msg)
			told, toldAt = msg, now
		}
		if wasOpen || closedAt.IsZero() {
			closedAt = now
		}
		// Its machine may be gone meanwhile, or its virtual machine.
		cur, ok := a.machines.Get(m.ID)
		if !ok {
			_ = sse.Send("failure", "the machine no longer exists")
			return
		}
		if open, err = a.machineConsole(cur); err != nil {
			_ = sse.Send("failure", err.Error())
			return
		}
		// Until the next try - or until someone else has it open: the
		// Controller itself reads a machine's console while it starts it
		// again (hearFirmware), and joining that one costs its
		// hypervisor nothing.
		next := time.NewTimer(consoleRetry(now.Sub(closedAt)))
		join := time.NewTicker(consoleJoin)
		for waiting := true; waiting; {
			select {
			case <-r.Context().Done():
				next.Stop()
				join.Stop()
				return
			case <-next.C:
				waiting = false
			case <-join.C:
				waiting = !a.consoles.open(m.ID)
			}
		}
		next.Stop()
		join.Stop()
	}
}

// consoleStayedOpen: a console open this long was open, even silent - a
// refused one answers at once. consoleRetell: how long a console must
// have been closed before a reader who follows it is told why it can't
// be opened again.
const (
	consoleStayedOpen = time.Second
	consoleRetell     = 10 * time.Second
)

// consoleRetry is the wait before a followed console, closed for that
// long, is opened again: at once while its machine may be restarting,
// then less and less often - each try asks the hypervisor.
var consoleRetry = func(closed time.Duration) time.Duration {
	switch {
	case closed < 10*time.Second:
		return 250 * time.Millisecond
	case closed < 2*time.Minute:
		return 2 * time.Second
	}
	return 10 * time.Second
}

// consoleJoin is how often a followed console, closed, is looked for
// among those someone else has open meanwhile.
var consoleJoin = 100 * time.Millisecond

// written passes a console's output on, and says whether there was any.
type written struct {
	w   io.Writer
	any bool
}

func (c *written) Write(p []byte) (int, error) {
	if len(p) > 0 {
		c.any = true
	}
	return c.w.Write(p)
}

// handleCatalog is what the "create a node" form offers: the newest
// release (and the newest pre-release, when newer - for testing, never the
// default), and the extensions, HAProxy branches and kernel tracks the
// image factory builds that release with - or ?version='s, the
// pre-release typed in the form: what is offered is what is built.
func (a *app) handleCatalog(w http.ResponseWriter, r *http.Request) {
	version := r.URL.Query().Get("version")
	if version != "" && !versionRe.MatchString(version) {
		http.Error(w, fmt.Sprintf("version %q isn't a Janus release (vYYYY.MM.DD[-N])", version), http.StatusBadRequest)
		return
	}
	out := struct {
		Latest      string `json:"latest,omitempty"`
		Prerelease  string `json:"prerelease,omitempty"`
		LatestError string `json:"latest_error,omitempty"`
		Extensions  any    `json:"extensions"`
		HAProxy     any    `json:"haproxy"`
		Kernel      any    `json:"kernel"`
		// CPUMitigations: the CPU mitigations choices the release takes
		// ("on", "off"), none before the choice.
		CPUMitigations any    `json:"cpu_mitigations"`
		CatalogError   string `json:"catalog_error,omitempty"`
		// CatalogVersion is the release the extensions come from (their
		// requirements' messages name it).
		CatalogVersion string `json:"catalog_version,omitempty"`
	}{Extensions: []any{}, HAProxy: []any{}, Kernel: []any{}}
	if rel, err := nodeproxy.LatestRelease(r.Context()); err != nil {
		out.LatestError = err.Error()
	} else {
		out.Latest = rel.TagName
		if rel.Prerelease != nil {
			out.Prerelease = rel.Prerelease.TagName
		}
	}
	catalog := nodeproxy.FactoryCatalog
	if version != "" {
		catalog = func(ctx context.Context) (*nodeproxy.FactoryCatalogView, error) {
			return nodeproxy.FactoryCatalogFor(ctx, version)
		}
	}
	if c, err := catalog(r.Context()); err != nil {
		out.CatalogError = err.Error()
	} else {
		out.Extensions, out.HAProxy, out.Kernel, out.CatalogVersion = c.Extensions, c.HAProxy, c.Kernel, c.Version
		out.CPUMitigations = c.CPUMitigations
	}
	writeJSON(w, http.StatusOK, out)
}
