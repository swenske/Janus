package nodeproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/netconfig"
	"github.com/swenske/Janus/internal/settingscompat"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	"github.com/swenske/Janus/internal/apicompat"
)

// The node's own network configuration (NetworkService.NetworkConfig*,
// NetworkStatus). Applying is a trial on the node's side: it reverts by
// itself unless confirmed in time over an address the new configuration
// keeps. The Controller reaching the node there *is* the proof the
// operator needs, so it confirms by itself (unless asked not to) - and,
// when the node moved, records its new address.

// pendingConfirm is where to reach a node whose configuration is on
// trial, by node ID.
var pendingConfirm sync.Map

type pendingTrial struct {
	candidates []string
	revertAt   time.Time
}

var protoOut = protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}

func writeProto(w http.ResponseWriter, m proto.Message) {
	data, err := protoOut.Marshal(m)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

type networkApplyResult struct {
	Stages       []string `json:"stages"`
	Addresses    []string `json:"addresses"`
	RevertAtUnix int64    `json:"revert_at_unix"`
	Confirmed    bool     `json:"confirmed"`
	ConfirmedVia string   `json:"confirmed_via,omitempty"`
	// The node's gRPC address after the change, as now stored.
	Address    string   `json:"address"`
	Candidates []string `json:"candidates,omitempty"`
	Error      string   `json:"error,omitempty"`
}

func registerNetworkRoutes(mux *http.ServeMux, node *store.Node, st *store.Store) {
	empty := &emptypb.Empty{}

	mux.HandleFunc("GET /api/network/status", func(w http.ResponseWriter, r *http.Request) {
		conn, err := dialNode(node)
		if err != nil {
			http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), unaryTimeout)
		defer cancel()
		resp, err := janusv1beta1.NewNetworkServiceClient(conn).NetworkStatus(ctx, empty)
		if err != nil {
			http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
			return
		}
		writeProto(w, resp)
	})

	// The neighbour table (ARP, NDP), of one interface with ?interface=.
	mux.HandleFunc("GET /api/network/neighbors", func(w http.ResponseWriter, r *http.Request) {
		conn, err := dialNode(node)
		if err != nil {
			http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), unaryTimeout)
		defer cancel()
		resp, err := janusv1beta1.NewNetworkServiceClient(conn).NeighborList(ctx, &janusv1beta1.NeighborListRequest{Interface: r.URL.Query().Get("interface")})
		if err != nil {
			http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
			return
		}
		writeProto(w, resp)
	})

	mux.HandleFunc("GET /api/network/config", func(w http.ResponseWriter, r *http.Request) {
		conn, err := dialNode(node)
		if err != nil {
			http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), unaryTimeout)
		defer cancel()
		resp, err := janusv1beta1.NewNetworkServiceClient(conn).NetworkConfigGet(ctx, empty)
		if err != nil {
			http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
			return
		}
		// The configuration in its compact form (as janusctl network get
		// prints it) - the UI diffs it against the edited one.
		cfg, err := netconfig.Marshal(resp.GetConfig())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSONBody(w, http.StatusOK, map[string]any{"config": json.RawMessage(cfg), "is_default": resp.GetIsDefault()})
	})

	mux.HandleFunc("POST /api/network/apply", func(w http.ResponseWriter, r *http.Request) {
		if refuseLocked(w, node) {
			return
		}
		defer NodeChanged(node)
		var req struct {
			Config                json.RawMessage `json:"config"`
			ConfirmTimeoutSeconds uint32          `json:"confirm_timeout_seconds"`
			NoConfirm             bool            `json:"no_confirm"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if len(req.Config) == 0 {
			req.Config = json.RawMessage("{}")
		}
		cfg, err := netconfig.Parse(req.Config)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// An option the node doesn't know: gRPC would drop it, and the
		// node apply the rest as something else (a dummy interface read
		// as a physical one it can't find).
		if msg := nodeMisses(r.Context(), node, "network", cfg); msg != "" {
			http.Error(w, msg, http.StatusConflict)
			return
		}
		res, httpStatus, err := applyNetwork(r.Context(), node, cfg, req.ConfirmTimeoutSeconds)
		if err != nil {
			http.Error(w, err.Error(), httpStatus)
			return
		}
		if !req.NoConfirm {
			confirmNetwork(node, st, res)
		}
		writeJSONBody(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/network/confirm", func(w http.ResponseWriter, r *http.Request) {
		res := &networkApplyResult{Address: node.Addr()}
		if p, ok := pendingConfirm.Load(node.ID); ok {
			res.Candidates = p.(pendingTrial).candidates
			res.RevertAtUnix = p.(pendingTrial).revertAt.Unix()
		} else {
			res.Candidates = []string{node.Addr()}
			res.RevertAtUnix = time.Now().Add(5 * time.Second).Unix()
		}
		confirmNetwork(node, st, res)
		if !res.Confirmed {
			http.Error(w, res.Error, http.StatusBadGateway)
			return
		}
		writeJSONBody(w, http.StatusOK, res)
	})
}

// nodeMisses says what of document doc in m the node doesn't know (its
// Version: the settings it reads, else its release's history), "" when
// it knows it all or can't be asked - the call that follows then says.
func nodeMisses(ctx context.Context, node *store.Node, doc string, m proto.Message) string {
	conn, err := dialNode(node)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, unaryTimeout)
	defer cancel()
	v, err := janusv1beta1.NewSystemServiceClient(conn).Version(ctx, &emptypb.Empty{})
	if err != nil {
		return ""
	}
	missing := settingscompat.NodeMisses(v.GetVersion(), v.GetSettings(), map[string][]string{doc: settingscompat.ProtoUsed(m.ProtoReflect())})
	if missing == nil {
		return ""
	}
	return settingscompat.NodeRefusal(v.GetVersion(), missing)
}

// applyNetwork puts cfg on trial on the node. The stream may break once
// the node drops the address this connection uses - after the
// "applying" stage, that's expected, not a failure.
func applyNetwork(ctx context.Context, node *store.Node, cfg *janusv1beta1.NetworkConfig, timeoutSeconds uint32) (*networkApplyResult, int, error) {
	conn, err := dialNode(node)
	if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("dial node: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	started := time.Now()
	stream, err := janusv1beta1.NewNetworkServiceClient(conn).NetworkConfigApply(ctx, &janusv1beta1.NetworkConfigApplyRequest{Config: cfg, ConfirmTimeoutSeconds: timeoutSeconds})
	if err != nil {
		return nil, grpcHTTPStatus(err), errors.New(status.Convert(err).Message())
	}
	res := &networkApplyResult{Address: node.Addr()}
	var giveUp time.Duration
	if netconfig.DropsEndpoint(cfg, node.Addr()) {
		giveUp = netconfig.ApplyGrace
	}
	lost, err := readApply(stream, cancel, giveUp, res)
	if err != nil {
		return nil, grpcHTTPStatus(err), errors.New(status.Convert(err).Message())
	}
	if res.RevertAtUnix == 0 { // the node's own deadline was lost with the connection
		if timeoutSeconds == 0 {
			timeoutSeconds = 30
		}
		res.RevertAtUnix = started.Add(time.Duration(timeoutSeconds) * time.Second).Unix()
	}
	res.Candidates = netconfig.ConfirmEndpoints(node.Addr(), cfg, res.Addresses, lost)
	pendingConfirm.Store(node.ID, pendingTrial{candidates: res.Candidates, revertAt: time.Unix(res.RevertAtUnix, 0)})
	return res, http.StatusOK, nil
}

// readApply reads NetworkConfigApply's stream into res until it ends,
// and reports whether the connection was lost on the way - then the
// node's messages, its addresses among them, are missing. giveUp (0:
// never): a change that takes the address the call came in on
// (netconfig.DropsEndpoint) - its stream can't outlive it, not even its
// first messages -, the call given up (cancel) that long after its
// start, as lost with its address, rather than at its deadline. err: the
// node refused.
func readApply(stream interface {
	Recv() (*janusv1beta1.NetworkConfigApplyResponse, error)
}, cancel func(), giveUp time.Duration, res *networkApplyResult) (lost bool, err error) {
	if giveUp > 0 {
		t := time.AfterFunc(giveUp, cancel)
		defer t.Stop()
	}
	applying := false
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			if !connectionLost(err) {
				return false, err
			}
			if applying {
				res.Stages = append(res.Stages, "connection lost while applying (expected if the node's address changed)")
			} else {
				// The node writes "applying" just before it drops the
				// address this connection uses: that message - its first
				// ones too - can be lost with it. Or the request never
				// reached the node (a connection from before it
				// rebooted). Confirming tells which - a node with nothing
				// on trial says so.
				res.Stages = append(res.Stages, "connection lost - checking whether the node applied it")
			}
			return true, nil
		}
		res.Stages = append(res.Stages, fmt.Sprintf("%s: %s", msg.GetStage(), msg.GetMessage()))
		if msg.GetStage() == "applying" {
			applying = true
		}
		if msg.GetRevertAtUnix() != 0 {
			res.RevertAtUnix = msg.GetRevertAtUnix()
		}
		if len(msg.GetAddresses()) > 0 {
			res.Addresses = msg.GetAddresses()
		}
	}
}

// confirmNetwork tries each candidate until the node accepts the
// confirmation or the trial is about to revert. When the node answered
// on a new address, that address is stored and the shared connection
// reset.
func confirmNetwork(node *store.Node, st *store.Store, res *networkApplyResult) {
	ep, ok := confirmLoop(res, func(ep string) (string, error) { return confirmAt(node, ep) })
	if ok || res.Error != "" {
		pendingConfirm.Delete(node.ID)
	}
	if ok {
		if ep != node.Addr() {
			if st == nil {
				res.Error = "confirmed, but the new address couldn't be recorded"
			} else if err := st.SetAddress(node.ID, ep); err != nil {
				res.Error = fmt.Sprintf("confirmed, but recording the new address failed: %v", err)
			} else {
				log.Printf("node %s (%s) moved to %s after a network reconfiguration", node.Name, node.ID, ep)
			}
			closeNodeConn(node.ID)
		}
		res.Address = node.Addr()
	}
}

// confirmLoop tries each candidate with confirm until one accepts (its
// endpoint, true) or the trial is about to revert. A node that answers
// it has nothing on trial ends it at once: the change never reached it,
// or it already went back.
func confirmLoop(res *networkApplyResult, confirm func(ep string) (string, error)) (string, bool) {
	deadline := time.Unix(res.RevertAtUnix, 0).Add(-time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		for _, ep := range res.Candidates {
			via, err := confirm(ep)
			if status.Code(err) == codes.FailedPrecondition {
				res.Error = netconfig.NothingOnTrial(time.Now(), time.Unix(res.RevertAtUnix, 0), status.Convert(err).Message())
				return "", false
			}
			if err != nil {
				lastErr = fmt.Errorf("%s: %s", ep, status.Convert(err).Message())
				continue
			}
			res.Confirmed, res.ConfirmedVia = true, via
			return ep, true
		}
		time.Sleep(time.Second)
	}
	if lastErr == nil {
		lastErr = errors.New("the trial already reverted")
	}
	res.Error = fmt.Sprintf("couldn't confirm before the node reverts (%v) - it goes back to its previous configuration by itself", lastErr)
	return "", false
}

// connectionLost reports an error that says nothing of what the node did:
// the connection broke, or this side gave up waiting.
func connectionLost(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		return true
	}
	return false
}

// confirmAt calls NetworkConfigConfirm over a fresh connection to
// endpoint, with the node's stored credential.
func confirmAt(node *store.Node, endpoint string) (string, error) {
	opts, err := dialOptions(node)
	if err != nil {
		return "", err
	}
	conn, err := apicompat.NewClient(endpoint, opts...)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	resp, err := janusv1beta1.NewNetworkServiceClient(conn).NetworkConfigConfirm(ctx, &emptypb.Empty{}, grpc.WaitForReady(true))
	if err != nil {
		return "", err // a status: FailedPrecondition is "nothing on trial"
	}
	return resp.GetConfirmedVia(), nil
}
