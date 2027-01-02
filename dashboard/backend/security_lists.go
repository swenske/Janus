package main

import (
	"bytes"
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

	"github.com/swenske/Janus/dashboard/backend/internal/auth"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/seclists"
	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/security"
)

// The security extension's lists given to the nodes that don't reach the
// Internet (docs/guide/security-extension.md "A node without Internet",
// internal/seclists). Off until an admin turns it on.

// secListsEvery is how often the nodes are asked what they wait for. A
// var: tests.
var secListsEvery = 30 * time.Second

type securityLists struct {
	dir    string
	engine *seclists.Engine

	mu       sync.Mutex
	settings seclists.Settings
	kick     chan struct{}
}

func (s *securityLists) get() seclists.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

func (a *app) startSecurityLists() error {
	dir := filepath.Join(a.dataDir, "security")
	set, err := seclists.Load(dir)
	if err != nil {
		return err
	}
	s := &securityLists{dir: dir, settings: set, kick: make(chan struct{}, 1), engine: seclists.New(listNodes{a})}
	s.engine.Log = log.Printf
	a.seclists = s
	go func() {
		t := time.NewTicker(secListsEvery)
		defer t.Stop()
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			s.engine.Round(ctx, s.get())
			cancel()
			select {
			case <-t.C:
			case <-s.kick:
			}
		}
	}()
	return nil
}

// listNodes is the fleet as the lists' engine reaches it.
type listNodes struct{ a *app }

func (l listNodes) List() []seclists.Node {
	var out []seclists.Node
	for _, n := range l.a.store.List() {
		out = append(out, seclists.Node{ID: n.ID, Name: n.Name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (l listNodes) client(ctx context.Context, n seclists.Node, timeout time.Duration) (janusv1beta1.SecurityServiceClient, context.Context, context.CancelFunc, error) {
	node, ok := l.a.store.Get(n.ID)
	if !ok {
		return nil, nil, nil, errors.New("the node is gone")
	}
	conn, err := nodeproxy.Conn(node)
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(nodeproxy.WithUser(ctx, nodeproxy.SecurityLists), timeout)
	return janusv1beta1.NewSecurityServiceClient(conn), ctx, cancel, nil
}

func (l listNodes) Wanted(ctx context.Context, n seclists.Node) ([]seclists.Want, error) {
	c, ctx, cancel, err := l.client(ctx, n, shareTimeout)
	if err != nil {
		return nil, err
	}
	defer cancel()
	st, err := c.SecurityStatus(ctx, &emptypb.Empty{})
	if status.Code(err) == codes.Unimplemented {
		return nil, seclists.ErrNothing
	}
	if err != nil {
		return nil, errors.New(status.Convert(err).Message())
	}
	wanted := map[string]bool{}
	for _, sl := range st.GetLists() {
		if sl.GetWanted() {
			wanted[sl.GetName()] = true
		}
	}
	for _, d := range st.GetCountries().GetData() {
		if d.GetWanted() {
			wanted[d.GetList()] = true
		}
	}
	if len(wanted) == 0 {
		return nil, seclists.ErrNothing
	}
	// Its URL whole, and its authority: the policy's.
	resp, err := c.SecurityGetPolicy(ctx, &emptypb.Empty{})
	if err != nil {
		return nil, errors.New(status.Convert(err).Message())
	}
	p, err := security.Load(resp.GetPolicy())
	if err != nil {
		return nil, err
	}
	var out []seclists.Want
	for _, list := range p.AllLists() {
		if wanted[list.Name] {
			out = append(out, seclists.Want{Name: list.Name, URL: list.URL, CACert: list.CACert, Source: list.Source(), Refresh: list.RefreshOr()})
		}
	}
	return out, nil
}

func (l listNodes) Put(ctx context.Context, n seclists.Node, w seclists.Want, content []byte) (uint32, error) {
	c, ctx, cancel, err := l.client(ctx, n, 5*time.Minute)
	if err != nil {
		return 0, err
	}
	defer cancel()
	resp, err := security.PutList(ctx, c, w.Name, w.URL, bytes.NewReader(content))
	if err != nil {
		return 0, errors.New(status.Convert(err).Message())
	}
	return resp.GetEntries(), nil
}

func (l listNodes) PutFailure(ctx context.Context, n seclists.Node, w seclists.Want, why string) error {
	c, ctx, cancel, err := l.client(ctx, n, shareTimeout)
	if err != nil {
		return err
	}
	defer cancel()
	if len(why) > 1000 {
		why = why[:1000]
	}
	if err := security.PutListFailure(ctx, c, w.Name, w.URL, why); err != nil {
		return errors.New(status.Convert(err).Message())
	}
	return nil
}

// --- API ---

func (a *app) registerSecurityListsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/security-lists", a.gate(auth.Admin, auth.Admin, a.handleSecurityLists))
	mux.HandleFunc("PUT /api/security-lists", a.gate(auth.Admin, auth.Admin, a.handleSecurityListsSet))
}

type securityListsView struct {
	seclists.Settings
	// Sources are the lists given since the Controller started.
	Sources []seclists.Source `json:"sources"`
}

func (a *app) handleSecurityLists(w http.ResponseWriter, _ *http.Request) {
	if a.seclists == nil {
		writeError(w, http.StatusServiceUnavailable, "the nodes' lists aren't started")
		return
	}
	writeJSON(w, http.StatusOK, securityListsView{a.seclists.get(), a.seclists.engine.Status()})
}

func (a *app) handleSecurityListsSet(w http.ResponseWriter, r *http.Request) {
	if a.seclists == nil {
		writeError(w, http.StatusServiceUnavailable, "the nodes' lists aren't started")
		return
	}
	var set seclists.Settings
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&set); err != nil {
		writeError(w, http.StatusBadRequest, "not the lists' settings: "+err.Error())
		return
	}
	if err := set.Check(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s := a.seclists
	s.mu.Lock()
	err := seclists.Save(s.dir, set)
	if err == nil {
		s.settings = set
	}
	s.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !set.Enabled {
		s.engine.Forget()
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
	a.handleSecurityLists(w, r)
}
