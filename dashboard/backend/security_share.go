package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"

	"github.com/swenske/Janus/dashboard/backend/internal/auth"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/secshare"
)

// Sharing the security extension's blocks across the fleet
// (docs/guide/security-extension.md "Across a fleet", internal/secshare):
// every few seconds the Controller reads what each node blocks and lends
// each node's own blocks to the others - an address refused by one node
// is refused by all before it tries the next. Off until an admin turns
// it on (PUT /api/security-sharing).

// secShareEvery is how often the fleet is looked at. A var: tests.
var secShareEvery = 15 * time.Second

type securitySharing struct {
	dir    string
	engine *secshare.Engine

	mu       sync.Mutex
	settings secshare.Settings
	kick     chan struct{}
}

// startSecuritySharing reads the settings and starts the loop.
func (a *app) startSecuritySharing() error {
	dir := filepath.Join(a.dataDir, "security")
	set, err := secshare.Load(dir)
	if err != nil {
		return err
	}
	s := &securitySharing{dir: dir, settings: set, kick: make(chan struct{}, 1)}
	s.engine = secshare.New(shareNodes{a})
	s.engine.Log = log.Printf
	a.secshare = s
	go a.securityShareLoop(context.Background())
	return nil
}

func (a *app) securityShareLoop(ctx context.Context) {
	for {
		a.secshare.mu.Lock()
		set := a.secshare.settings
		a.secshare.mu.Unlock()
		rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		a.secshare.engine.Round(rctx, set)
		cancel()
		t := time.NewTimer(secShareEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-a.secshare.kick:
			t.Stop()
		}
	}
}

// shareNodes is the fleet as the sharing engine reaches it.
type shareNodes struct{ a *app }

func (s shareNodes) List() []secshare.Node {
	clusters := map[string][]string{}
	if s.a.clusters != nil {
		for _, c := range s.a.clusters.Store.List() {
			for _, m := range c.Members {
				clusters[m.NodeID] = append(clusters[m.NodeID], c.ID)
			}
		}
	}
	var out []secshare.Node
	for _, n := range s.a.store.List() {
		out = append(out, secshare.Node{ID: n.ID, Name: n.Name, Clusters: clusters[n.ID]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// shareTimeout bounds one call to one node: a node that is off must not
// hold the round.
const shareTimeout = 10 * time.Second

func (s shareNodes) client(ctx context.Context, n secshare.Node) (janusv1beta1.SecurityServiceClient, context.Context, context.CancelFunc, error) {
	node, ok := s.a.store.Get(n.ID)
	if !ok {
		return nil, nil, nil, errors.New("the node is gone")
	}
	conn, err := nodeproxy.Conn(node)
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(nodeproxy.WithUser(ctx, nodeproxy.SecuritySharing), shareTimeout)
	return janusv1beta1.NewSecurityServiceClient(conn), ctx, cancel, nil
}

func (s shareNodes) Blocks(ctx context.Context, n secshare.Node) ([]secshare.Block, error) {
	c, ctx, cancel, err := s.client(ctx, n)
	if err != nil {
		return nil, err
	}
	defer cancel()
	st, err := c.SecurityStatus(ctx, &emptypb.Empty{})
	if status.Code(err) == codes.Unimplemented {
		return nil, secshare.ErrNoExtension // a release from before the extension
	}
	if err != nil {
		return nil, errors.New(status.Convert(err).Message())
	}
	if st.GetState() == janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED {
		return nil, secshare.ErrNoExtension
	}
	// A node that only observes blocks nothing: it has nothing to give.
	// What it receives it records, and refuses once it blocks.
	resp, err := c.SecurityDecisions(ctx, &janusv1beta1.SecurityDecisionsRequest{Action: janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK, Limit: 5000})
	if err != nil {
		return nil, errors.New(status.Convert(err).Message())
	}
	out := make([]secshare.Block, 0, len(resp.GetDecisions()))
	for _, d := range resp.GetDecisions() {
		b := secshare.Block{Target: d.GetTarget(), Cause: d.GetCause(), Note: d.GetNote(), Origin: d.GetOrigin()}
		if u := d.GetUntilUnix(); u != 0 {
			b.Until = time.Unix(u, 0)
		}
		if st.GetMode() != janusv1beta1.SecurityMode_SECURITY_MODE_BLOCK && b.Origin != "fleet" {
			continue
		}
		out = append(out, b)
	}
	return out, nil
}

func (s shareNodes) Lend(ctx context.Context, n secshare.Node, origin string, b secshare.Block, d time.Duration) error {
	c, ctx, cancel, err := s.client(ctx, n)
	if err != nil {
		return err
	}
	defer cancel()
	note := "blocked by " + origin
	if b.Note != "" {
		note += ": " + b.Note
	}
	if len(note) > 500 {
		note = note[:500]
	}
	_, err = c.SecurityDecide(ctx, &janusv1beta1.SecurityDecideRequest{
		Targets: []string{b.Target}, Action: janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK,
		DurationSeconds: uint32(d.Seconds()), Cause: b.Cause, Note: note, SharedBy: origin,
	})
	if err != nil {
		return errors.New(status.Convert(err).Message())
	}
	return nil
}

// --- API ---

func (a *app) registerSecuritySharingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/security-sharing", a.gate(auth.Reader, auth.Reader, a.handleSecuritySharing))
	mux.HandleFunc("PUT /api/security-sharing", a.gate(auth.Admin, auth.Admin, a.handleSecuritySharingSet))
}

// securitySharingView is the settings and what the last round saw.
type securitySharingView struct {
	Settings secshare.Settings   `json:"settings"`
	Nodes    []securityShareNode `json:"nodes"`
}

type securityShareNode struct {
	ID string `json:"id"`
	secshare.NodeStatus
}

func (a *app) securitySharingView() securitySharingView {
	a.secshare.mu.Lock()
	v := securitySharingView{Settings: a.secshare.settings, Nodes: []securityShareNode{}}
	a.secshare.mu.Unlock()
	st := a.secshare.engine.Status()
	for _, n := range a.store.List() {
		ns, ok := st[n.ID]
		if !ok {
			ns = secshare.NodeStatus{Name: n.Name}
		}
		v.Nodes = append(v.Nodes, securityShareNode{ID: n.ID, NodeStatus: ns})
	}
	sort.Slice(v.Nodes, func(i, j int) bool { return v.Nodes[i].Name < v.Nodes[j].Name })
	return v
}

func (a *app) handleSecuritySharing(w http.ResponseWriter, _ *http.Request) {
	if a.secshare == nil {
		writeError(w, http.StatusServiceUnavailable, "the sharing of security blocks isn't started")
		return
	}
	writeJSON(w, http.StatusOK, a.securitySharingView())
}

func (a *app) handleSecuritySharingSet(w http.ResponseWriter, r *http.Request) {
	if a.secshare == nil {
		writeError(w, http.StatusServiceUnavailable, "the sharing of security blocks isn't started")
		return
	}
	var set secshare.Settings
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&set); err != nil {
		writeError(w, http.StatusBadRequest, "not the sharing's settings: "+err.Error())
		return
	}
	if errs := set.Check(); len(errs) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": errs[0], "errors": errs})
		return
	}
	if err := secshare.Save(a.secshare.dir, set); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.secshare.mu.Lock()
	a.secshare.settings = set
	a.secshare.mu.Unlock()
	select {
	case a.secshare.kick <- struct{}{}:
	default:
	}
	writeJSON(w, http.StatusOK, a.securitySharingView())
}
