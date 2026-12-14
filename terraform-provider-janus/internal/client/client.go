// Package client calls the Janus Controller's API (docs/hypervisors.md):
// its hypervisors and the machines it creates on them. It authenticates
// with an API token and checks the Controller's certificate against the
// one given - the Controller's own, self-signed by default.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Client is one Controller.
type Client struct {
	endpoint string
	token    string
	http     *http.Client
}

// New returns a client for the Controller at endpoint ("https://host"),
// checking its certificate against caPEM (empty: the system's trust
// store), or not at all with insecure.
func New(endpoint, token, caPEM string, insecure bool) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(endpoint, "/"))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("endpoint %q isn't an https:// URL", endpoint)
	}
	if token == "" {
		return nil, errors.New("an API token is required (the Controller's API tokens tab)")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecure} //nolint:gosec // only when asked for
	if caPEM != "" && !insecure {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(caPEM)) {
			return nil, errors.New("ca_cert isn't a PEM certificate")
		}
		tlsConfig.RootCAs = pool
	}
	return &Client{
		endpoint: u.String(),
		token:    token,
		http:     &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{TLSClientConfig: tlsConfig}},
	}, nil
}

// Error is the Controller's answer to a refused request.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("Janus Controller: %s (HTTP %d)", e.Message, e.Status)
}

// IsNotFound reports a 404: the resource is gone.
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(data))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		if msg == "" {
			msg = resp.Status
		}
		return &Error{Status: resp.StatusCode, Message: msg}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// --- hypervisors ---

type LibvirtConfig struct {
	Host       string   `json:"host"`
	User       string   `json:"user"`
	Socket     string   `json:"socket,omitempty"`
	Pool       string   `json:"pool"`
	Networks   []string `json:"networks"`
	NamePrefix string   `json:"name_prefix,omitempty"`
}

// ProxmoxConfig is a Proxmox VE node's settings (docs/hypervisors.md);
// the token's secret travels apart, in HypervisorRequest.TokenSecret.
type ProxmoxConfig struct {
	URL          string   `json:"url"`
	Node         string   `json:"node"`
	TokenID      string   `json:"token_id"`
	Pool         string   `json:"pool"`
	Storage      string   `json:"storage"`
	ImageStorage string   `json:"image_storage"`
	Networks     []string `json:"networks"`
	NamePrefix   string   `json:"name_prefix,omitempty"`
	VMIDs        string   `json:"vmids,omitempty"`
	CACert       string   `json:"ca_cert,omitempty"`
	// CPUModel is the CPU model its machines get; empty: the
	// Controller's default (x86-64-v2-AES) on a new hypervisor, the
	// current one on a change. Always in the Controller's answers.
	CPUModel string `json:"cpu_model,omitempty"`
}

type HypervisorRequest struct {
	Name              string         `json:"name"`
	Kind              string         `json:"kind"`
	ControllerAddress string         `json:"controller_address"`
	Libvirt           *LibvirtConfig `json:"libvirt,omitempty"`
	Proxmox           *ProxmoxConfig `json:"proxmox,omitempty"`
	// TokenSecret is a Proxmox token's secret: written, never read back.
	TokenSecret string `json:"token_secret,omitempty"`
	// Labels, given, replace the hypervisor's ({} clears them); nil
	// leaves them as they are.
	Labels *map[string]string `json:"labels,omitempty"`
}

type Hypervisor struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	Kind              string         `json:"kind"`
	ControllerAddress string         `json:"controller_address"`
	Libvirt           *LibvirtConfig `json:"libvirt"`
	Proxmox           *ProxmoxConfig `json:"proxmox"`
	AuthorizedKey     string         `json:"authorized_key"`
	Trusted           bool           `json:"trusted"`
	// HostKeyFingerprint is the pinned SSH host key's (libvirt) or API
	// certificate's (Proxmox).
	HostKeyFingerprint string `json:"host_key_fingerprint"`
	HasTokenSecret     bool   `json:"has_token_secret"`
	Machines           int    `json:"machines"`
	// Labels are inherited by the nodes of its machines.
	Labels map[string]string `json:"labels"`
}

func (c *Client) Hypervisors(ctx context.Context) ([]Hypervisor, error) {
	var out []Hypervisor
	return out, c.do(ctx, http.MethodGet, "/api/hypervisors", nil, &out)
}

func (c *Client) Hypervisor(ctx context.Context, id string) (*Hypervisor, error) {
	var out Hypervisor
	return &out, c.do(ctx, http.MethodGet, "/api/hypervisors/"+url.PathEscape(id), nil, &out)
}

func (c *Client) CreateHypervisor(ctx context.Context, req HypervisorRequest) (*Hypervisor, error) {
	var out Hypervisor
	return &out, c.do(ctx, http.MethodPost, "/api/hypervisors", req, &out)
}

func (c *Client) UpdateHypervisor(ctx context.Context, id string, req HypervisorRequest) (*Hypervisor, error) {
	var out Hypervisor
	return &out, c.do(ctx, http.MethodPatch, "/api/hypervisors/"+url.PathEscape(id), req, &out)
}

func (c *Client) DeleteHypervisor(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/hypervisors/"+url.PathEscape(id), nil, nil)
}

// TrustHypervisor pins the host key the hypervisor presents, if its
// fingerprint is the given one - the Controller checks.
func (c *Client) TrustHypervisor(ctx context.Context, id, fingerprint string) (*Hypervisor, error) {
	var out Hypervisor
	return &out, c.do(ctx, http.MethodPost, "/api/hypervisors/"+url.PathEscape(id)+"/trust", map[string]string{"fingerprint": fingerprint}, &out)
}

// --- machines ---

type ImageSource struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type NIC struct {
	Network   string   `json:"network"`
	Name      string   `json:"name"`
	MAC       string   `json:"mac,omitempty"`
	Mode      string   `json:"mode"`
	Addresses []string `json:"addresses,omitempty"`
	Gateway   string   `json:"gateway,omitempty"`
}

type MachineSpec struct {
	Name         string   `json:"name"`
	HypervisorID string   `json:"hypervisor_id"`
	VCPUs        int      `json:"vcpus"`
	MemoryMiB    int      `json:"memory_mib"`
	Version      string   `json:"version,omitempty"`
	Extensions   []string `json:"extensions,omitempty"`
	HAProxy      string   `json:"haproxy,omitempty"`
	Kernel       string   `json:"kernel,omitempty"`
	// "off": the kernel's CPU mitigations off; empty: the release's
	// default, on.
	CPUMitigations string       `json:"cpu_mitigations,omitempty"`
	Image          *ImageSource `json:"image,omitempty"`
	NICs           []NIC        `json:"nics"`
	DNS            []string     `json:"dns,omitempty"`
	NTP            []string     `json:"ntp,omitempty"`
	ManagedBy      string       `json:"managed_by,omitempty"`
	Locked         bool         `json:"locked,omitempty"`
	// "kexec", or empty (or "firmware"): through the firmware.
	UpdateRebootMode string `json:"update_reboot_mode,omitempty"`
	// Autoscale: its auto-scaling policy; nil, none.
	Autoscale *Autoscale `json:"autoscale,omitempty"`
	// SecureBoot: UEFI Secure Boot on, trusting the Controller's
	// certificates.
	SecureBoot bool `json:"secure_boot,omitempty"`
}

// Autoscale is a machine's auto-scaling policy (docs/guide/auto-scaling.md):
// a threshold 0 is the Controller's default.
type Autoscale struct {
	Mode                       string `json:"mode"`
	MaxVCPUs                   int    `json:"max_vcpus"`
	MaxMemoryMiB               int    `json:"max_memory_mib"`
	CPUUpIdlePercent           int    `json:"cpu_up_idle_percent,omitempty"`
	CPUUpBusyPercent           int    `json:"cpu_up_busy_percent,omitempty"`
	CPUUpAfterSeconds          int    `json:"cpu_up_after_seconds,omitempty"`
	CPUDownIdlePercent         int    `json:"cpu_down_idle_percent,omitempty"`
	MemoryUpAvailablePercent   int    `json:"memory_up_available_percent,omitempty"`
	MemoryUpAfterSeconds       int    `json:"memory_up_after_seconds,omitempty"`
	MemoryDownAvailablePercent int    `json:"memory_down_available_percent,omitempty"`
	ReturnAfterSeconds         int    `json:"return_after_seconds,omitempty"`
	CooldownSeconds            int    `json:"cooldown_seconds,omitempty"`
	MaxStepsPerHour            int    `json:"max_steps_per_hour,omitempty"`
	Sysctl                     bool   `json:"sysctl,omitempty"`
}

// Size is what a machine has now, as its hypervisor says.
type Size struct {
	VCPUs     int `json:"vcpus"`
	MemoryMiB int `json:"memory_mib"`
}

type Event struct {
	Time    time.Time `json:"time"`
	Message string    `json:"message"`
}

type Machine struct {
	ID             string      `json:"id"`
	Spec           MachineSpec `json:"spec"`
	HypervisorName string      `json:"hypervisor_name"`
	Phase          string      `json:"phase"`
	Error          string      `json:"error"`
	Version        string      `json:"version"`
	Schematic      string      `json:"schematic"`
	VMName         string      `json:"vm_name"`
	VMUUID         string      `json:"vm_uuid"`
	NodeID         string      `json:"node_id"`
	NodeAddress    string      `json:"node_address"`
	// Size is what it has now - its spec's, or what auto-scaling gave it.
	Size   *Size   `json:"size,omitempty"`
	Events []Event `json:"events"`
}

// MachineUpdate is a PATCH: the fields given are the new values.
type MachineUpdate struct {
	VCPUs      *int      `json:"vcpus,omitempty"`
	MemoryMiB  *int      `json:"memory_mib,omitempty"`
	Version    *string   `json:"version,omitempty"`
	Extensions *[]string `json:"extensions,omitempty"`
	HAProxy    *string   `json:"haproxy,omitempty"`
	Kernel     *string   `json:"kernel,omitempty"`
	// "off", or "" for the release's default (on).
	CPUMitigations *string   `json:"cpu_mitigations,omitempty"`
	NICs           *[]NIC    `json:"nics,omitempty"`
	DNS            *[]string `json:"dns,omitempty"`
	NTP            *[]string `json:"ntp,omitempty"`
	ManagedBy      *string   `json:"managed_by,omitempty"`
	Locked         *bool     `json:"locked,omitempty"`
	// "kexec" or "firmware".
	UpdateRebootMode *string `json:"update_reboot_mode,omitempty"`
	// Autoscale: a policy's JSON, or null to remove it; unset, unchanged.
	Autoscale  json.RawMessage `json:"autoscale,omitempty"`
	SecureBoot *bool           `json:"secure_boot,omitempty"`
}

func (c *Client) Machine(ctx context.Context, id string) (*Machine, error) {
	var out Machine
	return &out, c.do(ctx, http.MethodGet, "/api/machines/"+url.PathEscape(id), nil, &out)
}

// RefreshMachine reads a machine after the Controller read it again from
// its node and hypervisor: what a plan compares the configuration with.
func (c *Client) RefreshMachine(ctx context.Context, id string) (*Machine, error) {
	var out Machine
	return &out, c.do(ctx, http.MethodGet, "/api/machines/"+url.PathEscape(id)+"?refresh=true", nil, &out)
}

func (c *Client) CreateMachine(ctx context.Context, spec MachineSpec) (*Machine, error) {
	var out Machine
	return &out, c.do(ctx, http.MethodPost, "/api/machines", spec, &out)
}

func (c *Client) UpdateMachine(ctx context.Context, id string, u MachineUpdate) (*Machine, error) {
	var out Machine
	return &out, c.do(ctx, http.MethodPatch, "/api/machines/"+url.PathEscape(id), u, &out)
}

func (c *Client) DeleteMachine(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/machines/"+url.PathEscape(id), nil, nil)
}

// PollInterval is how often WaitMachine asks - a variable for tests.
var PollInterval = 3 * time.Second

// WaitMachine polls a machine until done says so, ctx ends, or it's gone
// (nil, nil when gone is what was waited for).
func (c *Client) WaitMachine(ctx context.Context, id string, done func(*Machine) bool) (*Machine, error) {
	for {
		m, err := c.Machine(ctx, id)
		if IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if done(m) {
			return m, nil
		}
		select {
		case <-ctx.Done():
			return m, fmt.Errorf("still %s: %w", m.Phase, ctx.Err())
		case <-time.After(PollInterval):
		}
	}
}

// LastEvent is the machine's newest event, for an error message.
func (m *Machine) LastEvent() string {
	if len(m.Events) == 0 {
		return ""
	}
	return m.Events[len(m.Events)-1].Message
}

// --- nodes ---

// Node is a node of the Controller, as the token reaches it.
type Node struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Address   string `json:"address"`
	MachineID string `json:"machine_id"`
	// Labels are its own; InheritedLabels its hypervisor's
	// (InheritedFrom), under its own - a Controller from before them
	// gives none.
	Labels          map[string]string `json:"labels"`
	InheritedLabels map[string]string `json:"inherited_labels"`
	InheritedFrom   *LabelSource      `json:"inherited_from"`
}

// LabelSource is where a node's inherited labels come from.
type LabelSource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Nodes are the nodes the token reaches.
func (c *Client) Nodes(ctx context.Context) ([]Node, error) {
	var out []Node
	return out, c.do(ctx, http.MethodGet, "/api/nodes", nil, &out)
}

// FindNode is the node of that ID or name the token reaches.
func (c *Client) FindNode(ctx context.Context, idOrName string) (*Node, error) {
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	var found []Node
	for _, n := range nodes {
		if n.ID == idOrName || n.Name == idOrName {
			found = append(found, n)
		}
	}
	switch len(found) {
	case 0:
		return nil, &Error{Status: http.StatusNotFound, Message: fmt.Sprintf("no node %q that this token reaches", idOrName)}
	case 1:
		return &found[0], nil
	}
	return nil, fmt.Errorf("%d nodes are named %q: give its ID", len(found), idOrName)
}

// SetNodeLabels replaces a node's labels.
func (c *Client) SetNodeLabels(ctx context.Context, id string, labels map[string]string) (*Node, error) {
	if labels == nil {
		labels = map[string]string{}
	}
	var out Node
	return &out, c.do(ctx, http.MethodPatch, "/api/nodes/"+url.PathEscape(id), map[string]any{"labels": labels}, &out)
}

// HAProxyConfig is a node's haproxy.cfg.
type HAProxyConfig struct {
	Config string `json:"config"`
	SHA256 string `json:"sha256"`
}

// NodeHAProxyConfig reads the node's haproxy.cfg.
func (c *Client) NodeHAProxyConfig(ctx context.Context, nodeID string) (*HAProxyConfig, error) {
	var out HAProxyConfig
	return &out, c.do(ctx, http.MethodGet, "/nodes/"+url.PathEscape(nodeID)+"/api/haproxy/config", nil, &out)
}

// ApplyHAProxyConfig applies config on the node: HAProxy checks it first,
// then takes it over without dropping connections.
func (c *Client) ApplyHAProxyConfig(ctx context.Context, nodeID, config string) error {
	var out struct {
		Accepted bool   `json:"accepted"`
		Message  string `json:"message"`
	}
	if err := c.do(ctx, http.MethodPost, "/nodes/"+url.PathEscape(nodeID)+"/api/haproxy/config", map[string]string{"config": config}, &out); err != nil {
		return err
	}
	if !out.Accepted {
		return fmt.Errorf("the node refused the configuration: %s", out.Message)
	}
	return nil
}

// --- clusters (docs/guide/clusters.md) ---

// ClusterMember is one of a cluster's members, as the Controller shows it.
type ClusterMember struct {
	Name      string `json:"name"`
	NodeID    string `json:"node_id"`
	Address   string `json:"address"`
	MachineID string `json:"machine_id"`
	HostName  string `json:"host_name"`
}

// ClusterPlacement is where a cluster made on hypervisors puts its
// machines.
type ClusterPlacement struct {
	AntiAffinity string   `json:"anti_affinity"`
	Hypervisors  []string `json:"hypervisors"`
}

// ClusterAutoscale is a cluster's horizontal auto-scaling policy: a
// threshold 0 is the Controller's default.
type ClusterAutoscale struct {
	Mode               string `json:"mode"`
	MinMembers         int    `json:"min_members"`
	MaxMembers         int    `json:"max_members"`
	MaxVCPUs           int    `json:"max_vcpus,omitempty"`
	MaxMemoryMiB       int    `json:"max_memory_mib,omitempty"`
	OutIdlePercent     int    `json:"out_idle_percent,omitempty"`
	OutBusyPercent     int    `json:"out_busy_percent,omitempty"`
	OutConnPercent     int    `json:"out_conn_percent,omitempty"`
	OutAfterSeconds    int    `json:"out_after_seconds,omitempty"`
	InIdlePercent      int    `json:"in_idle_percent,omitempty"`
	InBusyPercent      int    `json:"in_busy_percent,omitempty"`
	InConnPercent      int    `json:"in_conn_percent,omitempty"`
	InAfterSeconds     int    `json:"in_after_seconds,omitempty"`
	OutCooldownSeconds int    `json:"out_cooldown_seconds,omitempty"`
	InCooldownSeconds  int    `json:"in_cooldown_seconds,omitempty"`
	MaxStepsPerHour    int    `json:"max_steps_per_hour,omitempty"`
	PausedBy           string `json:"paused_by,omitempty"`
}

type Cluster struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Busy      bool              `json:"busy"`
	Phase     string            `json:"phase"`
	Error     string            `json:"error"`
	Desired   int               `json:"desired"`
	Members   []ClusterMember   `json:"members"`
	Placement *ClusterPlacement `json:"placement"`
	Autoscale *ClusterAutoscale `json:"autoscale"`
	Balancer  *ClusterBalancer  `json:"balancer"`
	Problems  []string          `json:"problems"`
}

// ClusterBalancer is a cluster's balancer hook: who to tell which
// members take the traffic. The secret signing the calls is write-only.
type ClusterBalancer struct {
	Kind              string   `json:"kind,omitempty"` // webhook (""), routeros
	URL               string   `json:"url"`
	CACert            string   `json:"ca_cert,omitempty"`
	Fingerprint       string   `json:"fingerprint,omitempty"`
	User              string   `json:"user,omitempty"`
	Prefixes          []string `json:"prefixes,omitempty"`
	Distance          int      `json:"distance,omitempty"`
	RoutingTable      string   `json:"routing_table,omitempty"`
	AllowHTTP         bool     `json:"allow_http,omitempty"`
	CheckGateway      bool     `json:"check_gateway,omitempty"`
	ReadOnly          bool     `json:"read_only,omitempty"`
	DrainDelaySeconds int      `json:"drain_delay_seconds,omitempty"`
	HasSecret         bool     `json:"has_secret,omitempty"`
	Secret            *string  `json:"secret,omitempty"` // sent only: nil keeps it, "" removes it
}

// ClusterMachines makes a cluster of count new machines of spec (its
// name and hypervisor the Controller's), placed on hypervisors.
type ClusterMachines struct {
	Count        int         `json:"count"`
	Spec         MachineSpec `json:"spec"`
	Hypervisors  []string    `json:"hypervisors"`
	AntiAffinity string      `json:"anti_affinity"`
}

func (c *Client) Cluster(ctx context.Context, id string) (*Cluster, error) {
	var out Cluster
	return &out, c.do(ctx, http.MethodGet, "/api/clusters/"+url.PathEscape(id), nil, &out)
}

// CreateCluster starts making cluster name of new machines: it runs in
// the background (WaitCluster).
func (c *Client) CreateCluster(ctx context.Context, name string, m ClusterMachines) (*Cluster, error) {
	var out Cluster
	return &out, c.do(ctx, http.MethodPost, "/api/clusters", map[string]any{"name": name, "machines": m}, &out)
}

// ScaleCluster starts bringing cluster id to members (WaitCluster).
func (c *Client) ScaleCluster(ctx context.Context, id string, members int) error {
	return c.do(ctx, http.MethodPost, "/api/clusters/"+url.PathEscape(id)+"/scale", map[string]int{"members": members}, nil)
}

func (c *Client) SetClusterAutoscale(ctx context.Context, id string, p ClusterAutoscale) (*Cluster, error) {
	var out Cluster
	return &out, c.do(ctx, http.MethodPut, "/api/clusters/"+url.PathEscape(id)+"/autoscale", p, &out)
}

// SetClusterBalancer gives cluster id the hook b, called at once with
// the members; its failure doesn't refuse the settings - the answer's
// problems say it.
func (c *Client) SetClusterBalancer(ctx context.Context, id string, b ClusterBalancer) (*Cluster, error) {
	var out Cluster
	return &out, c.do(ctx, http.MethodPut, "/api/clusters/"+url.PathEscape(id)+"/balancer", b, &out)
}

// DeleteClusterBalancer removes cluster id's hook.
func (c *Client) DeleteClusterBalancer(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/clusters/"+url.PathEscape(id)+"/balancer", nil, nil)
}

// DeleteCluster starts ending cluster id - every member leaves it; their
// machines stay (DeleteMachine).
func (c *Client) DeleteCluster(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/clusters/"+url.PathEscape(id), nil, nil)
}

// WaitCluster polls a cluster until done says so, ctx ends, or it's gone
// (nil, nil when gone is what was waited for).
func (c *Client) WaitCluster(ctx context.Context, id string, done func(*Cluster) bool) (*Cluster, error) {
	for {
		cl, err := c.Cluster(ctx, id)
		if IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if done(cl) {
			return cl, nil
		}
		select {
		case <-ctx.Done():
			return cl, fmt.Errorf("still %s: %w", cl.Phase, ctx.Err())
		case <-time.After(PollInterval):
		}
	}
}

// Idle reports whether no operation runs on the cluster.
func (cl *Cluster) Idle() bool { return !cl.Busy && cl.Phase == "" }

// --- the image factory's catalog ---

// CatalogEntry is one extension the Controller's image factory builds.
type CatalogEntry struct {
	Name     string   `json:"name"`
	Replaces []string `json:"replaces,omitempty"`
	// Requires lists the extensions this one only works with.
	Requires []string `json:"requires,omitempty"`
}

// Catalog is what the Controller's "create a node" form offers (GET
// /api/catalog): the image factory's extensions, from its release
// CatalogVersion.
type Catalog struct {
	CatalogVersion string         `json:"catalog_version"`
	Extensions     []CatalogEntry `json:"extensions"`
	CatalogError   string         `json:"catalog_error"`
}

// Catalog asks the Controller what its image factory builds.
func (c *Client) Catalog(ctx context.Context) (*Catalog, error) {
	var out Catalog
	if err := c.do(ctx, http.MethodGet, "/api/catalog", nil, &out); err != nil {
		return nil, err
	}
	if out.CatalogError != "" {
		return nil, errors.New(out.CatalogError)
	}
	return &out, nil
}

// CheckRequirements says whether exts names every extension each of them
// requires - by its name, or one it had before - with the message the
// image factory and the Controller give (internal/schematic's
// RequirementError: this module doesn't import the Controller's).
func (c *Catalog) CheckRequirements(exts []string) error {
	lookup := func(name string, former bool) (CatalogEntry, bool) {
		for _, e := range c.Extensions {
			if e.Name == name || (former && slices.Contains(e.Replaces, name)) {
				return e, true
			}
		}
		return CatalogEntry{}, false
	}
	names := slices.Clone(exts)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		e, ok := lookup(name, false)
		if !ok {
			continue
		}
		for _, req := range e.Requires {
			want, ok := lookup(req, false)
			if !ok {
				want, ok = lookup(req, true)
			}
			if !ok {
				release := "this build (variants.mk)"
				if c.CatalogVersion != "" {
					release = "Janus " + c.CatalogVersion
				}
				return fmt.Errorf("extension %q requires the %q extension, which %s doesn't offer", name, req, release)
			}
			if !slices.ContainsFunc(names, func(x string) bool { return x == want.Name || slices.Contains(want.Replaces, x) }) {
				return fmt.Errorf("extension %q requires the %q extension: choose it too", name, want.Name)
			}
		}
	}
	return nil
}
