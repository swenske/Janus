// Package external is the Controller's hypervisor.Driver for a platform of
// the operator's own, which serves the external hypervisor API
// (docs/guide/external-hypervisor.md): HTTPS, a bearer token, JSON. The
// platform makes the virtual machines; it knows each by the Controller's ID
// and the machine's, sent with every request, and acts on no other's.
package external

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/hypervisor"
)

// ControllerHeader carries this Controller's ID: with the machine's, in the
// path, what the platform's ownership tag holds.
const ControllerHeader = "Janus-Controller"

const (
	callTimeout = 30 * time.Second
	maxAnswer   = 1 << 20
)

// pollEvery is how often a machine being made is asked about - a variable
// so tests don't wait.
var pollEvery = 2 * time.Second

// Driver talks to one external hypervisor.
type Driver struct {
	cfg          *hypervisor.ExternalConfig
	controllerID string
	token        string
	http         *http.Client
}

// New returns a Driver for h, an external hypervisor whose API certificate
// is trusted.
func New(h *hypervisor.Hypervisor, controllerID string) (*Driver, error) {
	if h.External == nil {
		return nil, errors.New("not an external hypervisor")
	}
	if h.TokenSecret == "" {
		return nil, errors.New("no API token")
	}
	tc, err := hypervisor.APITLS(h.External.Host(), h.External.Fingerprint, h.External.CACert)
	if err != nil {
		return nil, err
	}
	return &Driver{cfg: h.External, controllerID: controllerID, token: h.TokenSecret, http: &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     tc,
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			// Never through a proxy: the API's certificate is checked end
			// to end.
			Proxy: nil,
		},
		// The token goes to the address the operator trusted, no further.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Close ends the driver's connections.
func (d *Driver) Close() error {
	d.http.CloseIdleConnections()
	return nil
}

// apiError is the platform's refusal: {"error", "code"}.
type apiError struct {
	Status  int    `json:"-"`
	Message string `json:"error"`
	Code    string `json:"code"`
}

func (e *apiError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	return fmt.Sprintf("the hypervisor answered %d: %s", e.Status, msg)
}

// Unwrap makes its codes the errors every driver answers with.
func (e *apiError) Unwrap() error {
	switch e.Code {
	case "not_found":
		return hypervisor.ErrNotFound
	case "not_owned":
		return hypervisor.ErrNotOwned
	}
	return nil
}

func (d *Driver) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, d.cfg.Base()+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	req.Header.Set(ControllerHeader, d.controllerID)
	req.Header.Set("Accept", "application/json")
	return req, nil
}

// refusal reads an answer that isn't a success.
func refusal(resp *http.Response) error {
	e := &apiError{Status: resp.StatusCode}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	_ = json.Unmarshal(raw, e) // whatever a proxy in front of it answers: its status says enough
	return e
}

// do sends in as JSON, when it isn't nil, and reads the answer into out,
// when it isn't.
func (d *Driver) do(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := d.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return refusal(resp)
	}
	if out == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return err
	}
	if len(raw) > maxAnswer {
		return errors.New("the hypervisor's answer is too long")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("the hypervisor's answer: %w", err)
	}
	return nil
}

// --- the host ---

// HostInfo describes where the platform would make a machine. cpu_usage is
// the share of its CPU busy now, 0 to 1.
func (d *Driver) HostInfo(ctx context.Context) (*hypervisor.HostInfo, error) {
	var got struct {
		hypervisor.HostInfo
		CPUUsage *float64 `json:"cpu_usage"`
	}
	got.RunningMachines = -1
	if err := d.do(ctx, http.MethodGet, "/host", nil, &got); err != nil {
		return nil, err
	}
	info := got.HostInfo
	info.CPUUsage = got.CPUUsage
	if info.HostID != "" {
		info.HostID = "external:" + info.HostID
	}
	// Those this hypervisor allows, as the platform sees them.
	theirs := map[string]hypervisor.NetworkInfo{}
	for _, n := range got.Networks {
		theirs[n.Name] = n
	}
	info.Networks = nil
	for _, name := range d.cfg.Networks {
		n, ok := theirs[name]
		if !ok {
			n = hypervisor.NetworkInfo{Name: name, Error: "the hypervisor has no such network"}
		}
		info.Networks = append(info.Networks, n)
	}
	return &info, nil
}

// --- images ---

func imagePath(name string) string { return "/images/" + url.PathEscape(name) }

func (d *Driver) HasImage(ctx context.Context, img hypervisor.Image) (bool, error) {
	err := d.do(ctx, http.MethodGet, imagePath(img.Name), nil, nil)
	if errors.Is(err, hypervisor.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (d *Driver) UploadImage(ctx context.Context, img hypervisor.Image, r io.Reader) error {
	req, err := d.request(ctx, http.MethodPut, imagePath(img.Name), io.NopCloser(io.LimitReader(r, img.Size)))
	if err != nil {
		return err
	}
	// The platform keeps nothing of an upload cut short of it.
	req.ContentLength = img.Size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return refusal(resp)
	}
	return nil
}

// --- machines ---

// machine is one as the platform describes it. Phase is creating, ready,
// deleting or failed, with Error.
type machine struct {
	UUID  string `json:"uuid"`
	Name  string `json:"name"`
	Phase string `json:"phase"`
	Error string `json:"error"`
	hypervisor.MachineStatus
}

// size is a machine's, and what it may grow to while it runs.
type size struct {
	VCPUs        int `json:"vcpus"`
	MemoryMiB    int `json:"memory_mib"`
	MaxVCPUs     int `json:"max_vcpus,omitempty"`
	MaxMemoryMiB int `json:"max_memory_mib,omitempty"`
}

func sizeOf(hw hypervisor.Hardware) size { return size(hw) }

func machinePath(ref hypervisor.MachineRef) string {
	return "/machines/" + url.PathEscape(ref.MachineID)
}

// CheckHardware says why a machine can't be made of hw, as far as the
// Controller knows: the platform refuses the rest.
func CheckHardware(hw hypervisor.Hardware) error {
	if hw.VCPUs < 1 || hw.MemoryMiB < 1 {
		return errors.New("a machine needs at least one vCPU and some memory")
	}
	return nil
}

func (d *Driver) checkNetworks(nics []hypervisor.NIC) error {
	for _, n := range nics {
		found := false
		for _, a := range d.cfg.Networks {
			found = found || a == n.Network
		}
		if !found {
			return fmt.Errorf("network %s isn't one this hypervisor allows", n.Network)
		}
	}
	return nil
}

// Plan is what CreateMachine answers, its UUID aside: the platform finds a
// machine by its ID.
func (d *Driver) Plan(spec hypervisor.MachineSpec) hypervisor.MachineRef {
	return hypervisor.MachineRef{MachineID: spec.MachineID, Name: spec.Name}
}

// CreateMachine asks for the machine, then waits for the platform to have
// it running.
func (d *Driver) CreateMachine(ctx context.Context, spec hypervisor.MachineSpec) (*hypervisor.MachineRef, error) {
	if err := CheckHardware(spec.Hardware); err != nil {
		return nil, err
	}
	if err := d.checkNetworks(spec.NICs); err != nil {
		return nil, err
	}
	ref := d.Plan(spec)
	in := struct {
		Name string `json:"name"`
		size
		Image          string           `json:"image"`
		CIData         []byte           `json:"cidata"`
		NICs           []hypervisor.NIC `json:"nics"`
		GuestAgent     bool             `json:"guest_agent"`
		SecureBootVars []byte           `json:"secure_boot_vars,omitempty"`
	}{spec.Name, sizeOf(spec.Hardware), spec.Image.Name, spec.CIData, spec.NICs, spec.GuestAgent, spec.SecureBootVars}
	if err := d.do(ctx, http.MethodPut, machinePath(ref), in, nil); err != nil {
		return nil, err
	}
	for {
		m, err := d.get(ctx, ref)
		if err != nil {
			return nil, err
		}
		switch m.Phase {
		case "ready":
			if m.UUID == "" {
				return nil, errors.New("the hypervisor gives the virtual machine no uuid")
			}
			ref.UUID = m.UUID
			return &ref, nil
		case "failed":
			return nil, fmt.Errorf("the hypervisor didn't make it: %s", m.Error)
		case "creating":
		default:
			return nil, fmt.Errorf("the hypervisor's answer: unknown phase %q", m.Phase)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// get reads the machine: the one ref names, or none.
func (d *Driver) get(ctx context.Context, ref hypervisor.MachineRef) (*machine, error) {
	var m machine
	if err := d.do(ctx, http.MethodGet, machinePath(ref), nil, &m); err != nil {
		return nil, err
	}
	// The platform checks the owner; a record pointing at another machine
	// is refused here too.
	if ref.UUID != "" && m.UUID != "" && !strings.EqualFold(ref.UUID, m.UUID) {
		return nil, hypervisor.ErrNotOwned
	}
	return &m, nil
}

func (d *Driver) MachineStatus(ctx context.Context, ref hypervisor.MachineRef) (*hypervisor.MachineStatus, error) {
	m, err := d.get(ctx, ref)
	if err != nil {
		return nil, err
	}
	st := m.MachineStatus
	switch st.Power {
	case hypervisor.PowerRunning, hypervisor.PowerOff, hypervisor.PowerPaused, hypervisor.PowerCrashed, hypervisor.PowerStarting, hypervisor.PowerStopping:
	default:
		st.Power = hypervisor.PowerUnknown
	}
	// A fixed machine's maxima are its size.
	st.MaxVCPUs, st.MaxMemoryMiB = max(st.MaxVCPUs, st.VCPUs), max(st.MaxMemoryMiB, st.MemoryMiB)
	if st.HostID != "" {
		st.HostID = "external:" + st.HostID
	}
	return &st, nil
}

// on checks the machine is the one ref names, then calls its action.
func (d *Driver) on(ctx context.Context, ref hypervisor.MachineRef, method, action string, in any) error {
	if _, err := d.get(ctx, ref); err != nil {
		return err
	}
	return d.do(ctx, method, machinePath(ref)+action, in, nil)
}

func (d *Driver) Power(ctx context.Context, ref hypervisor.MachineRef, action hypervisor.PowerAction) error {
	if !action.Valid() {
		return fmt.Errorf("unknown power action %q", action)
	}
	return d.on(ctx, ref, http.MethodPost, "/power", map[string]hypervisor.PowerAction{"action": action})
}

func (d *Driver) Reconfigure(ctx context.Context, ref hypervisor.MachineRef, hw hypervisor.Hardware, nics []hypervisor.NIC, s hypervisor.Settings) error {
	if err := CheckHardware(hw); err != nil {
		return err
	}
	if err := d.checkNetworks(nics); err != nil {
		return err
	}
	return d.on(ctx, ref, http.MethodPut, "/hardware", struct {
		size
		NICs       []hypervisor.NIC `json:"nics"`
		GuestAgent bool             `json:"guest_agent"`
	}{sizeOf(hw), nics, s.GuestAgent})
}

func (d *Driver) SetSecureBoot(ctx context.Context, ref hypervisor.MachineRef, vars []byte) error {
	return d.on(ctx, ref, http.MethodPut, "/secure-boot", struct {
		Vars []byte `json:"vars"`
	}{vars})
}

func (d *Driver) Resize(ctx context.Context, ref hypervisor.MachineRef, vcpus, memoryMiB int) error {
	return d.on(ctx, ref, http.MethodPost, "/resize", size{VCPUs: vcpus, MemoryMiB: memoryMiB})
}

// Console copies the machine's serial console, a plain text answer that goes
// on while the machine runs.
func (d *Driver) Console(ctx context.Context, ref hypervisor.MachineRef, w io.Writer) error {
	if _, err := d.get(ctx, ref); err != nil {
		return err
	}
	req, err := d.request(ctx, http.MethodGet, machinePath(ref)+"/console", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/plain")
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return refusal(resp)
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

func (d *Driver) DestroyMachine(ctx context.Context, ref hypervisor.MachineRef) error {
	err := d.on(ctx, ref, http.MethodDelete, "", nil)
	if errors.Is(err, hypervisor.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// 202: it goes on. The machine is destroyed once the platform has it no
	// more.
	for {
		m, err := d.get(ctx, ref)
		if err != nil {
			if errors.Is(err, hypervisor.ErrNotFound) {
				return nil
			}
			return err
		}
		if m.Phase == "failed" {
			return fmt.Errorf("the hypervisor didn't remove it: %s", m.Error)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}
