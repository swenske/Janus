// Operations/config REST relay - tranche 4 of the rebranding/dashboard/
// client-native plan. Same relay principle as nodeproxy.go's own
// /api/info handler: every handler here dials the real node with its
// stored service
// credential (never the browser's client certificate - see this
// package's own doc comment) and translates one HAProxyService RPC into
// one plain REST/JSON request, for the per-node page (static/index.html)
// to call.
package nodeproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

func registerOpsRoutes(mux *http.ServeMux, node *store.Node) {
	mux.HandleFunc("/api/haproxy/info", func(w http.ResponseWriter, r *http.Request) {
		withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			return c.ShowInfo(ctx, &emptypb.Empty{})
		})
	})

	mux.HandleFunc("/api/haproxy/config", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
				resp, err := c.GetConfig(ctx, &emptypb.Empty{})
				if err != nil {
					return nil, err
				}
				return struct {
					Config   string `json:"config"`
					SHA256   string `json:"sha256"`
					Redacted bool   `json:"redacted,omitempty"` // secrets masked: the user may read, not apply
				}{Config: string(resp.GetConfig()), SHA256: resp.GetSha256(), Redacted: resp.GetRedacted()}, nil
			})
		case http.MethodPost:
			handleApplyConfig(w, r, node)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	// The configuration's history: the versions, and one's text - masked
	// by the node for whoever may not apply one. Going back to a version
	// is a POST to /api/haproxy/config naming it.
	mux.HandleFunc("GET /api/haproxy/config/history", func(w http.ResponseWriter, r *http.Request) {
		withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			return c.ConfigHistory(ctx, &janusv1beta1.ConfigHistoryRequest{})
		})
	})
	mux.HandleFunc("GET /api/haproxy/config/history/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
		if err != nil || id == 0 {
			http.Error(w, "a version's ID", http.StatusBadRequest)
			return
		}
		withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			resp, err := c.ConfigVersion(ctx, &janusv1beta1.ConfigVersionRequest{Id: id})
			if err != nil {
				return nil, err
			}
			return struct {
				Version  *janusv1beta1.ConfigVersionInfo `json:"version"`
				Config   string                          `json:"config"`
				Redacted bool                            `json:"redacted,omitempty"`
			}{Version: resp.GetVersion(), Config: string(resp.GetConfig()), Redacted: resp.GetRedacted()}, nil
		})
	})

	mux.HandleFunc("/api/haproxy/backends", func(w http.ResponseWriter, r *http.Request) {
		withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			return c.BackendList(ctx, &emptypb.Empty{})
		})
	})

	mux.HandleFunc("/api/haproxy/backends/state", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Backend string `json:"backend"`
			Server  string `json:"server"`
			State   string `json:"state"` // "ready", "drain", "maint"
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		state, ok := serverStateFromString(req.State)
		if !ok {
			http.Error(w, fmt.Sprintf("unknown state %q (want ready, drain, or maint)", req.State), http.StatusBadRequest)
			return
		}
		withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			_, err := c.ServerSetState(ctx, &janusv1beta1.ServerSetStateRequest{Backend: req.Backend, Server: req.Server, State: state})
			return struct{}{}, err
		})
	})

	mux.HandleFunc("/api/haproxy/maps", func(w http.ResponseWriter, r *http.Request) {
		withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			return c.MapList(ctx, &emptypb.Empty{})
		})
	})

	mux.HandleFunc("/api/haproxy/maps/", func(w http.ResponseWriter, r *http.Request) {
		mapName := strings.TrimPrefix(r.URL.Path, "/api/haproxy/maps/")
		if mapName == "" {
			http.Error(w, "missing map name", http.StatusBadRequest)
			return
		}
		switch r.Method {
		case http.MethodGet:
			withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
				return c.MapGet(ctx, &janusv1beta1.MapGetRequest{Map: mapName})
			})
		case http.MethodPost:
			var req struct {
				Key    string `json:"key"`
				Value  string `json:"value"`
				Delete bool   `json:"delete"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
				_, err := c.MapUpdate(ctx, &janusv1beta1.MapUpdateRequest{Map: mapName, Key: req.Key, Value: req.Value, Delete: req.Delete})
				return struct{}{}, err
			})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/haproxy/acls/", func(w http.ResponseWriter, r *http.Request) {
		aclName := strings.TrimPrefix(r.URL.Path, "/api/haproxy/acls/")
		if aclName == "" || r.Method != http.MethodPost {
			http.Error(w, "usage: POST /api/haproxy/acls/{acl}", http.StatusBadRequest)
			return
		}
		var req struct {
			Value  string `json:"value"`
			Delete bool   `json:"delete"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			_, err := c.ACLUpdate(ctx, &janusv1beta1.ACLUpdateRequest{Acl: aclName, Value: req.Value, Delete: req.Delete})
			return struct{}{}, err
		})
	})

	mux.HandleFunc("/api/haproxy/certs", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
				return c.CertificateList(ctx, &emptypb.Empty{})
			})
		case http.MethodPost:
			var req struct {
				Name      string   `json:"name"`
				PEMBundle string   `json:"pem_bundle"`
				CrtList   string   `json:"crt_list"`
				SNI       []string `json:"sni"`
			}
			if !decodeJSON(w, r, &req) {
				return
			}
			withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
				_, err := c.CertificateUpload(ctx, &janusv1beta1.CertificateUploadRequest{
					Name: req.Name, PemBundle: []byte(req.PEMBundle), CrtList: req.CrtList, Sni: req.SNI,
				})
				return struct{}{}, err
			})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/haproxy/certs/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/api/haproxy/certs/")
		if name == "" || r.Method != http.MethodDelete {
			http.Error(w, "usage: DELETE /api/haproxy/certs/{name}[?crt_list=...]", http.StatusBadRequest)
			return
		}
		withHAProxyClient(w, r, node, func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			_, err := c.CertificateDelete(ctx, &janusv1beta1.CertificateDeleteRequest{Name: name, CrtList: r.URL.Query().Get("crt_list")})
			return struct{}{}, err
		})
	})
}

// handleApplyConfig consumes ApplyConfig's whole progress stream
// server-side and returns just the final message as plain JSON - a
// browser polling one REST endpoint doesn't need the intermediate
// "validating"/"reloading" stages, only whether it was accepted and
// why not if it wasn't.
func handleApplyConfig(w http.ResponseWriter, r *http.Request, node *store.Node) {
	var req struct {
		Config string `json:"config"`
		// A version of the history to apply again instead.
		Version uint64 `json:"version"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	conn, err := dialNode(node)
	if err != nil {
		http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	stream, err := janusv1beta1.NewHAProxyServiceClient(conn).ApplyConfig(ctx, &janusv1beta1.ApplyConfigRequest{Config: []byte(req.Config), Version: req.Version})
	if err != nil {
		http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
		return
	}
	writeApplyResult(w, stream)
}

// writeApplyResult answers with ApplyConfig's last progress message. A
// refusal from the node is answered as the unary calls answer theirs:
// its words, the status its gRPC code maps to - a cluster's lock is a
// 400 saying so, as a refused file is, not a 502 "ApplyConfig stream:
// rpc error: code = FailedPrecondition desc = ..." (v2026.10.26's lab).
func writeApplyResult(w http.ResponseWriter, stream interface {
	Recv() (*janusv1beta1.ApplyConfigResponse, error)
}) {
	var last *janusv1beta1.ApplyConfigResponse
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
			return
		}
		last = msg
	}
	if last == nil {
		http.Error(w, "ApplyConfig returned no progress messages", http.StatusBadGateway)
		return
	}

	writeJSONBody(w, http.StatusOK, struct {
		Stage    string `json:"stage"`
		Message  string `json:"message"`
		Accepted bool   `json:"accepted"`
		// Applied all the same: what may keep HAProxy from starting.
		Warnings []string `json:"warnings,omitempty"`
	}{Stage: last.GetStage(), Message: last.GetMessage(), Accepted: last.GetAccepted(), Warnings: last.GetWarnings()})
}

func serverStateFromString(s string) (janusv1beta1.ServerSetStateRequest_State, bool) {
	switch s {
	case "ready":
		return janusv1beta1.ServerSetStateRequest_STATE_READY, true
	case "drain":
		return janusv1beta1.ServerSetStateRequest_STATE_DRAIN, true
	case "maint":
		return janusv1beta1.ServerSetStateRequest_STATE_MAINT, true
	default:
		return 0, false
	}
}

// withHAProxyClient dials node, runs call, and writes the result (or
// error) as JSON - the shared plumbing every handler above uses so the
// dial/error-handling logic isn't repeated a dozen times.
func withHAProxyClient(w http.ResponseWriter, r *http.Request, node *store.Node, call func(context.Context, janusv1beta1.HAProxyServiceClient) (any, error)) {
	conn, err := dialNode(node)
	if err != nil {
		http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	resp, err := call(ctx, janusv1beta1.NewHAProxyServiceClient(conn))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSONBody(w, http.StatusOK, resp)
}

// maxJSONBody bounds what a relayed request may carry: an HAProxy
// configuration with its files (1 MiB each on the node) fits with room
// to spare; nothing else comes close.
const maxJSONBody = 4 << 20

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(v); err != nil {
		http.Error(w, fmt.Sprintf("decode request: %v", err), http.StatusBadRequest)
		return false
	}
	return true
}

// decodeProto reads a request body as m's JSON (protojson: field names
// as in the .proto or in lowerCamelCase).
func decodeProto(w http.ResponseWriter, r *http.Request, m proto.Message) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONBody))
	if err == nil {
		err = protojson.Unmarshal(data, m)
	}
	if err != nil {
		http.Error(w, fmt.Sprintf("decode request: %v", err), http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSONBody(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
