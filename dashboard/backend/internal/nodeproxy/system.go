package nodeproxy

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	pkcs12 "software.sslmate.com/src/go-pkcs12"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/cpufeatures"
	"github.com/swenske/Janus/internal/haproxystat"
	"github.com/swenske/Janus/internal/pki"
	"github.com/swenske/Janus/internal/settingscompat"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
)

const (
	unaryTimeout = 10 * time.Second
	// A soft stop waits up to 10s node-side for in-flight connections.
	serviceTimeout = 30 * time.Second
	// How much of a file the UI previews inline; downloads are whole.
	readPreviewBytes = 1 << 20
	sseHeartbeat     = 15 * time.Second
)

func registerSystemRoutes(mux *http.ServeMux, node *store.Node) {
	sys := func(fn func(context.Context, janusv1beta1.SystemServiceClient, *http.Request) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			unary(w, r, node, unaryTimeout, func(ctx context.Context, c *grpc.ClientConn) (any, error) {
				return fn(ctx, janusv1beta1.NewSystemServiceClient(c), r)
			})
		}
	}
	empty := &emptypb.Empty{}

	mux.HandleFunc("GET /api/metrics", func(w http.ResponseWriter, r *http.Request) { handleMetrics(w, r, node) })
	mux.HandleFunc("GET /api/system/overview", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		h, err := c.Hostname(ctx, empty)
		if err != nil {
			return nil, err
		}
		st, err := c.SystemStat(ctx, empty)
		if err != nil {
			return nil, err
		}
		v, err := c.Version(ctx, empty)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"hostname": h.GetHostname(), "version": v, "system": st}
		// What the node reads of the settings it keeps - what its pages
		// may offer: its own word, else its release's history; null
		// when neither tells (internal/settingscompat).
		out["settings"] = settingscompat.Known(v.GetVersion(), settingscompat.Unflatten(v.GetSettings()))
		// The CPU is a nice-to-have on this page: without it, the rest
		// is still worth showing.
		if cpu, err := c.CPUInfo(ctx, empty); err == nil {
			out["cpu"] = summarizeCPUs(cpu, v.GetArch())
		}
		return out, nil
	}))
	mux.HandleFunc("GET /api/system/processes", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.Processes(ctx, empty)
	}))
	mux.HandleFunc("GET /api/system/mounts", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.Mounts(ctx, empty)
	}))
	mux.HandleFunc("GET /api/system/disks", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.DiskStats(ctx, empty)
	}))
	mux.HandleFunc("GET /api/system/netdev", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.NetworkDeviceStats(ctx, empty)
	}))
	mux.HandleFunc("GET /api/system/netstat", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.Netstat(ctx, empty)
	}))
	mux.HandleFunc("GET /api/system/clients", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.ClientList(ctx, empty)
	}))
	mux.HandleFunc("GET /api/system/services", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.ServiceList(ctx, empty)
	}))
	mux.HandleFunc("POST /api/system/services/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		unary(w, r, node, serviceTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			c := janusv1beta1.NewSystemServiceClient(conn)
			req := &janusv1beta1.ServiceRequest{Id: r.PathValue("id")}
			switch r.PathValue("action") {
			case "start":
				return c.ServiceStart(ctx, req)
			case "stop":
				return c.ServiceStop(ctx, req)
			case "restart":
				return c.ServiceRestart(ctx, req)
			}
			return nil, status.Errorf(codes.InvalidArgument, "unknown action %q (want start, stop or restart)", r.PathValue("action"))
		})
	})
	mux.HandleFunc("GET /api/system/metrics-config", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.MetricsConfigGet(ctx, empty)
	}))
	mux.HandleFunc("POST /api/system/metrics-config", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enabled bool   `json:"enabled"`
			Port    uint32 `json:"port"`
			Address string `json:"address"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			return janusv1beta1.NewSystemServiceClient(conn).MetricsConfigSet(ctx, &janusv1beta1.MetricsConfig{Enabled: req.Enabled, Port: req.Port, Address: req.Address})
		})
	})
	mux.HandleFunc("GET /api/system/console-budget", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.ConsoleBudgetGet(ctx, empty)
	}))
	mux.HandleFunc("POST /api/system/console-budget", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			RateBytesPerSecond uint32 `json:"rate_bytes_per_second"`
			BurstBytes         uint32 `json:"burst_bytes"`
			UseDefault         bool   `json:"use_default"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			return janusv1beta1.NewSystemServiceClient(conn).ConsoleBudgetSet(ctx, &janusv1beta1.ConsoleBudget{RateBytesPerSecond: req.RateBytesPerSecond, BurstBytes: req.BurstBytes, UseDefault: req.UseDefault})
		})
	})
	mux.HandleFunc("GET /api/system/node-exporter", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.NodeExporterConfigGet(ctx, empty)
	}))
	mux.HandleFunc("POST /api/system/node-exporter", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enabled    bool     `json:"enabled"`
			Address    string   `json:"address"`
			Port       uint32   `json:"port"`
			Collectors []string `json:"collectors"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			return janusv1beta1.NewSystemServiceClient(conn).NodeExporterConfigSet(ctx, &janusv1beta1.NodeExporterConfig{Enabled: req.Enabled, Address: req.Address, Port: req.Port, Collectors: req.Collectors})
		})
	})
	mux.HandleFunc("POST /api/system/power", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action    string `json:"action"` // reboot, shutdown, restart, reset
			WipeState bool   `json:"wipe_state"`
			// A reboot's: "kexec" or "firmware" (the default). A node
			// that can't kexec refuses, nothing rebooted.
			Mode string `json:"mode"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		mode, err := rebootMode(req.Mode)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			c := janusv1beta1.NewSystemServiceClient(conn)
			var err error
			switch req.Action {
			case "reboot":
				_, err = c.Reboot(ctx, &janusv1beta1.RebootRequest{Mode: mode})
			case "shutdown":
				_, err = c.Shutdown(ctx, empty)
			case "restart":
				_, err = c.Restart(ctx, empty)
			case "reset":
				_, err = c.Reset(ctx, &janusv1beta1.ResetRequest{WipeState: req.WipeState, WipeEphemeral: true})
			default:
				err = status.Errorf(codes.InvalidArgument, "unknown action %q", req.Action)
			}
			return struct{}{}, err
		})
	})
	mux.HandleFunc("GET /api/network/modules", func(w http.ResponseWriter, r *http.Request) {
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			c := janusv1beta1.NewNetworkServiceClient(conn)
			state := func(st janusv1beta1.ModuleState, err error) map[string]string {
				if err != nil {
					return map[string]string{"state": "error", "message": status.Convert(err).Message()}
				}
				return map[string]string{"state": strings.ToLower(strings.TrimPrefix(st.String(), "MODULE_STATE_"))}
			}
			bgp, err := c.BGPStatus(ctx, empty)
			b := state(bgp.GetState(), err)
			vrrp, err := c.VRRPStatus(ctx, empty)
			v := state(vrrp.GetState(), err)
			fw, err := c.FirewallList(ctx, empty)
			f := state(fw.GetState(), err)
			// The security extension has its own service (security.go).
			s := state(securityModule(ctx, conn))
			return map[string]any{"bgp": b, "vrrp": v, "firewall": f, "security": s}, nil
		})
	})

	// --- files ---
	mux.HandleFunc("GET /api/files/list", func(w http.ResponseWriter, r *http.Request) {
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			stream, err := janusv1beta1.NewSystemServiceClient(conn).List(ctx, &janusv1beta1.ListRequest{Root: r.URL.Query().Get("path"), Recursive: r.URL.Query().Get("recursive") == "true"})
			if err != nil {
				return nil, err
			}
			entries := []*janusv1beta1.FileInfo{}
			for {
				f, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					return entries, nil
				}
				if err != nil {
					return nil, err
				}
				entries = append(entries, f)
			}
		})
	})
	mux.HandleFunc("GET /api/files/du", func(w http.ResponseWriter, r *http.Request) {
		unary(w, r, node, 60*time.Second, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			stream, err := janusv1beta1.NewSystemServiceClient(conn).DiskUsage(ctx, &janusv1beta1.DiskUsageRequest{Paths: r.URL.Query()["path"], Recursive: r.URL.Query().Get("recursive") == "true"})
			if err != nil {
				return nil, err
			}
			entries := []*janusv1beta1.DiskUsageInfo{}
			for {
				e, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					return entries, nil
				}
				if err != nil {
					return nil, err
				}
				entries = append(entries, e)
			}
		})
	})
	mux.HandleFunc("GET /api/files/read", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("path")
		download := r.URL.Query().Get("download") == "true"
		limit := int64(readPreviewBytes)
		if download {
			limit = -1
		}
		relayData(w, r, node, "application/octet-stream", attachmentName(download, path.Base(p)), limit, func(ctx context.Context, c janusv1beta1.SystemServiceClient) (dataStream, error) {
			return c.Read(ctx, &janusv1beta1.ReadRequest{Path: p})
		})
	})
	mux.HandleFunc("GET /api/files/copy", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("path")
		relayData(w, r, node, "application/x-tar", attachmentName(true, path.Base(p)+".tar"), -1, func(ctx context.Context, c janusv1beta1.SystemServiceClient) (dataStream, error) {
			return c.Copy(ctx, &janusv1beta1.CopyRequest{RootPath: p})
		})
	})
	mux.HandleFunc("GET /api/dmesg", func(w http.ResponseWriter, r *http.Request) {
		boot, _ := strconv.Atoi(r.URL.Query().Get("boot"))
		relayData(w, r, node, "text/plain; charset=utf-8", attachmentName(r.URL.Query().Get("download") == "true", "dmesg.txt"), -1, func(ctx context.Context, c janusv1beta1.SystemServiceClient) (dataStream, error) {
			return c.Dmesg(ctx, &janusv1beta1.DmesgRequest{Boot: int32(boot)}) //nolint:gosec // G109: a wrapped boot is a nonsense offset the node refuses
		})
	})
	// A previous boot's logs, from the node's LOGS partition: whole, not
	// followed.
	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		tail, _ := strconv.Atoi(q.Get("tail"))
		boot, _ := strconv.Atoi(q.Get("boot"))
		relayData(w, r, node, "text/plain; charset=utf-8", attachmentName(q.Get("download") == "true", q.Get("id")+".log"), -1, func(ctx context.Context, c janusv1beta1.SystemServiceClient) (dataStream, error) {
			return c.Logs(ctx, &janusv1beta1.LogsRequest{Id: q.Get("id"), TailLines: int32(tail), Boot: int32(boot)}) //nolint:gosec // G109: wrapped numbers are nonsense the node refuses or bounds
		})
	})
	mux.HandleFunc("GET /api/log-boots", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.LogBoots(ctx, empty)
	}))
	// Where the node's logs go (docs/guide/log-forwarding.md): read,
	// set - a body as SystemService.LogForwardingSet takes it - and test.
	mux.HandleFunc("GET /api/log-forwarding", sys(func(ctx context.Context, c janusv1beta1.SystemServiceClient, _ *http.Request) (any, error) {
		return c.LogForwardingGet(ctx, empty)
	}))
	mux.HandleFunc("POST /api/log-forwarding", func(w http.ResponseWriter, r *http.Request) {
		cfg := &janusv1beta1.LogForwardingConfig{}
		if !decodeProto(w, r, cfg) {
			return
		}
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			return janusv1beta1.NewSystemServiceClient(conn).LogForwardingSet(ctx, cfg)
		})
	})
	mux.HandleFunc("POST /api/log-forwarding/test", func(w http.ResponseWriter, r *http.Request) {
		t := &janusv1beta1.LogTarget{}
		if !decodeProto(w, r, t) {
			return
		}
		unary(w, r, node, 30*time.Second, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			return janusv1beta1.NewSystemServiceClient(conn).LogForwardingTest(ctx, t)
		})
	})

	// --- live streams (Server-Sent Events) ---
	mux.HandleFunc("GET /api/stream/logs", func(w http.ResponseWriter, r *http.Request) {
		tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
		streamLines(w, r, node, func(ctx context.Context, c janusv1beta1.SystemServiceClient) (dataStream, error) {
			return c.Logs(ctx, &janusv1beta1.LogsRequest{Id: r.URL.Query().Get("id"), Follow: true, TailLines: int32(tail)}) //nolint:gosec // G109: a wrapped tail is a nonsense count the node bounds, nothing more
		})
	})
	mux.HandleFunc("GET /api/stream/dmesg", func(w http.ResponseWriter, r *http.Request) {
		streamLines(w, r, node, func(ctx context.Context, c janusv1beta1.SystemServiceClient) (dataStream, error) {
			return c.Dmesg(ctx, &janusv1beta1.DmesgRequest{Follow: true})
		})
	})
	mux.HandleFunc("GET /api/stream/events", func(w http.ResponseWriter, r *http.Request) { streamEvents(w, r, node) })

	// --- HAProxy extras ---
	mux.HandleFunc("POST /api/haproxy/validate", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Config string `json:"config"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			return janusv1beta1.NewHAProxyServiceClient(conn).ValidateConfig(ctx, &janusv1beta1.ValidateConfigRequest{Config: []byte(req.Config)})
		})
	})
	mux.HandleFunc("POST /api/haproxy/reload", func(w http.ResponseWriter, r *http.Request) {
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			return janusv1beta1.NewHAProxyServiceClient(conn).Reload(ctx, empty)
		})
	})
	mux.HandleFunc("GET /api/haproxy/stats", func(w http.ResponseWriter, r *http.Request) {
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			resp, err := janusv1beta1.NewHAProxyServiceClient(conn).Stats(ctx, empty)
			if err != nil {
				return nil, err
			}
			return parseStatCSV(resp.GetRawCsv())
		})
	})

	// The TLS versions and ciphers in HAProxy's last log lines
	// (tlslog.go): SystemService.Logs, counted here.
	mux.HandleFunc("GET /api/haproxy/tls-log", func(w http.ResponseWriter, r *http.Request) {
		unary(w, r, node, unaryTimeout, func(ctx context.Context, conn *grpc.ClientConn) (any, error) {
			return readTLSLog(ctx, janusv1beta1.NewSystemServiceClient(conn))
		})
	})

	// --- access: issue a client certificate ---
	mux.HandleFunc("POST /api/pki/client", func(w http.ResponseWriter, r *http.Request) { handleIssueClient(w, r, node) })
}

// unary runs call on node's shared connection and writes the result as
// JSON, or the gRPC error with a matching HTTP status and just its
// message.
func unary(w http.ResponseWriter, r *http.Request, node *store.Node, timeout time.Duration, call func(context.Context, *grpc.ClientConn) (any, error)) {
	conn, err := dialNode(node)
	if err != nil {
		http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	resp, err := call(ctx, conn)
	if err != nil {
		http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
		return
	}
	writeJSONBody(w, http.StatusOK, resp)
}

func grpcHTTPStatus(err error) int {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition:
		return http.StatusBadRequest
	case codes.NotFound:
		return http.StatusNotFound
	case codes.PermissionDenied, codes.Unauthenticated:
		return http.StatusForbidden
	case codes.Unimplemented:
		return http.StatusNotImplemented
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests
	default:
		return http.StatusBadGateway
	}
}

type dataStream interface {
	Recv() (*janusv1beta1.Data, error)
}

func attachmentName(download bool, name string) string {
	if !download {
		return ""
	}
	return unsafeFilenameChars.ReplaceAllString(name, "_")
}

// relayData streams a Data-returning RPC as an HTTP body. The first
// message is awaited before any header goes out, so a node-side error
// becomes a real HTTP error. limit < 0 means no limit.
func relayData(w http.ResponseWriter, r *http.Request, node *store.Node, contentType, attachment string, limit int64, open func(context.Context, janusv1beta1.SystemServiceClient) (dataStream, error)) {
	conn, err := dialNode(node)
	if err != nil {
		http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stream, err := open(ctx, janusv1beta1.NewSystemServiceClient(conn))
	if err != nil {
		http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
		return
	}
	first, err := stream.Recv()
	if err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	if attachment != "" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, attachment))
	}
	flusher, _ := w.(http.Flusher)
	var written int64
	for msg := first; msg != nil; {
		b := msg.GetBytes()
		if limit >= 0 && written+int64(len(b)) > limit {
			b = b[:limit-written]
		}
		if _, err := w.Write(b); err != nil {
			return
		}
		written += int64(len(b))
		if flusher != nil {
			flusher.Flush()
		}
		if limit >= 0 && written >= limit {
			return // preview truncated; the stream is cancelled on return
		}
		if msg, err = stream.Recv(); err != nil {
			return
		}
	}
}

// sseWriter serializes writes to a Server-Sent Events response, so the
// heartbeat and the relayed stream never interleave.
type sseWriter struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	flusher http.Flusher
}

func newSSE(w http.ResponseWriter, r *http.Request) (*sseWriter, bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return nil, false
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	s := &sseWriter{w: w, flusher: flusher}
	go func() {
		t := time.NewTicker(sseHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-t.C:
				if s.write(": ping\n\n") != nil {
					return // the browser went away
				}
			}
		}
	}()
	return s, true
}

func (s *sseWriter) write(frame string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := io.WriteString(s.w, frame); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

// send writes one event; a multi-line payload becomes several data:
// lines, which the browser joins back with "\n".
func (s *sseWriter) send(event, payload string) error {
	var b strings.Builder
	if event != "" {
		b.WriteString("event: " + event + "\n")
	}
	for _, line := range strings.Split(payload, "\n") {
		b.WriteString("data: " + line + "\n")
	}
	b.WriteString("\n")
	return s.write(b.String())
}

// streamGone: the node went away - a reboot, a power cut - or the
// Controller replaced its dead connection to it (#873, the streams on
// the old one end Canceled): a stream worth opening again, unlike a
// refusal or a node-side error.
func streamGone(r *http.Request, err error) bool {
	if r.Context().Err() != nil {
		return false
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.Canceled:
		return true
	}
	return false
}

// streamOpenFailed answers a stream the node didn't open. A node gone
// gets a 200 carrying an "unavailable" event - EventSource takes any
// other status as final, and the page (shared/sse.js) opens the stream
// again a moment later; anything else the HTTP error it maps to.
func streamOpenFailed(w http.ResponseWriter, r *http.Request, err error) {
	if streamGone(r, err) {
		if sse, ok := newSSE(w, r); ok {
			_ = sse.send("unavailable", status.Convert(err).Message())
		}
		return
	}
	http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
}

// streamEnded tells the page why the node's stream ended: nothing when
// the page left or the node ended it; "unavailable" when the node went
// away (the page opens it again - before lab 101's O5 a reboot left
// Service logs "failed" for good); "failure" otherwise, final.
func streamEnded(sse *sseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil || errors.Is(err, io.EOF) {
		return
	}
	event := "failure"
	if streamGone(r, err) {
		event = "unavailable"
	}
	_ = sse.send(event, status.Convert(err).Message())
}

// streamLines relays a followed Data stream (Logs, Dmesg) as SSE, one
// event per received chunk. A node-side error is sent as a "failure"
// event, since the 200 has already gone out (not "error", which
// EventSource already uses for its own connection errors); a node gone
// as "unavailable" (streamEnded).
func streamLines(w http.ResponseWriter, r *http.Request, node *store.Node, open func(context.Context, janusv1beta1.SystemServiceClient) (dataStream, error)) {
	conn, err := dialNode(node)
	if err != nil {
		http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
		return
	}
	stream, err := open(r.Context(), janusv1beta1.NewSystemServiceClient(conn))
	if err != nil {
		streamOpenFailed(w, r, err)
		return
	}
	sse, ok := newSSE(w, r)
	if !ok {
		return
	}
	_ = sse.write(": connected\n\n")
	for {
		msg, err := stream.Recv()
		if err != nil {
			streamEnded(sse, r, err)
			return
		}
		if err := sse.send("", strings.TrimRight(string(msg.GetBytes()), "\n")); err != nil {
			return
		}
	}
}

func streamEvents(w http.ResponseWriter, r *http.Request, node *store.Node) {
	conn, err := dialNode(node)
	if err != nil {
		http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
		return
	}
	since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
	stream, err := janusv1beta1.NewSystemServiceClient(conn).Events(r.Context(), &janusv1beta1.EventsRequest{SinceId: since})
	if err != nil {
		streamOpenFailed(w, r, err)
		return
	}
	sse, ok := newSSE(w, r)
	if !ok {
		return
	}
	_ = sse.write(": connected\n\n")
	for {
		e, err := stream.Recv()
		if err != nil {
			streamEnded(sse, r, err)
			return
		}
		payload := json.RawMessage("null")
		if len(e.GetPayload()) > 0 && json.Valid(e.GetPayload()) {
			payload = e.GetPayload()
		}
		data, _ := json.Marshal(map[string]any{"id": e.GetId(), "time_ns": e.GetUnixTimeNs(), "type": e.GetType(), "payload": payload})
		if err := sse.send("", string(data)); err != nil {
			return
		}
	}
}

// metricsSample is one poll of everything the live charts plot; the
// browser keeps the history and turns counters into rates.
type metricsSample struct {
	TimeMs   int64                                    `json:"time_ms"`
	System   *janusv1beta1.SystemStatResponse         `json:"system,omitempty"`
	Memory   *janusv1beta1.MemoryResponse             `json:"memory,omitempty"`
	Load     *janusv1beta1.LoadAvgResponse            `json:"load,omitempty"`
	Network  *janusv1beta1.NetworkDeviceStatsResponse `json:"network,omitempty"`
	Services *janusv1beta1.StatsResponse              `json:"services,omitempty"`
	HAProxy  *janusv1beta1.ShowInfoResponse           `json:"haproxy,omitempty"`
	Errors   map[string]string                        `json:"errors,omitempty"`
}

func handleMetrics(w http.ResponseWriter, r *http.Request, node *store.Node) {
	conn, err := dialNode(node)
	if err != nil {
		http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	sys := janusv1beta1.NewSystemServiceClient(conn)
	hap := janusv1beta1.NewHAProxyServiceClient(conn)
	empty := &emptypb.Empty{}

	out := metricsSample{TimeMs: time.Now().UnixMilli(), Errors: map[string]string{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	fetches := 0 // "unreachable" means every fetch below failed, however many there are
	fetch := func(name string, call func() error) {
		fetches++
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := call(); err != nil {
				mu.Lock()
				out.Errors[name] = status.Convert(err).Message()
				mu.Unlock()
			}
		}()
	}
	fetch("system", func() (err error) { out.System, err = sys.SystemStat(ctx, empty); return })
	fetch("memory", func() (err error) { out.Memory, err = sys.Memory(ctx, empty); return })
	fetch("load", func() (err error) { out.Load, err = sys.LoadAvg(ctx, empty); return })
	fetch("network", func() (err error) { out.Network, err = sys.NetworkDeviceStats(ctx, empty); return })
	fetch("services", func() (err error) { out.Services, err = sys.Stats(ctx, empty); return })
	fetch("haproxy", func() (err error) { out.HAProxy, err = hap.ShowInfo(ctx, empty); return })
	wg.Wait()
	if len(out.Errors) == fetches {
		http.Error(w, "node unreachable: "+out.Errors["system"], http.StatusBadGateway)
		return
	}
	writeJSONBody(w, http.StatusOK, out)
}

// statTable is "show stat" as a header plus rows, for the UI to pick
// columns from by name.
type statTable = haproxystat.Table

func parseStatCSV(raw []byte) (*statTable, error) {
	table, err := haproxystat.Parse(raw)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return table, nil
}

// handleIssueClient issues a new client certificate for this node
// (SystemService.GenerateClientConfiguration) and hands it to the
// browser as a password-protected .pfx (the same format used to add a
// node or import into a browser) or as PEM files in JSON.
func handleIssueClient(w http.ResponseWriter, r *http.Request, node *store.Node) {
	var req struct {
		Role       string `json:"role"`        // os:admin, os:operator or os:reader
		Format     string `json:"format"`      // pfx or pem
		Password   string `json:"password"`    // pfx only
		Name       string `json:"name"`        // the certificate's common name, and in the download's file name
		TTLSeconds uint32 `json:"ttl_seconds"` // 0: one year
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Role != pki.RoleAdmin && req.Role != pki.RoleOperator && req.Role != pki.RoleReader {
		http.Error(w, "role must be os:admin, os:operator or os:reader", http.StatusBadRequest)
		return
	}
	if req.Format != "pfx" && req.Format != "pem" {
		http.Error(w, "format must be pfx or pem", http.StatusBadRequest)
		return
	}
	conn, err := dialNode(node)
	if err != nil {
		http.Error(w, fmt.Sprintf("dial node: %v", err), http.StatusBadGateway)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), unaryTimeout)
	defer cancel()
	resp, err := janusv1beta1.NewSystemServiceClient(conn).GenerateClientConfiguration(ctx, &janusv1beta1.GenerateClientConfigurationRequest{
		Roles:      []string{req.Role},
		Name:       req.Name,
		TtlSeconds: req.TTLSeconds,
	})
	if err != nil {
		http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
		return
	}
	// Nothing is handed out unless it's what was asked for: the key never
	// leaves this handler otherwise.
	if err := pki.CheckIssued(resp.GetCrt(), req.Name, time.Duration(req.TTLSeconds)*time.Second); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if req.Format == "pem" {
		writeJSONBody(w, http.StatusOK, map[string]string{"ca": string(resp.GetCa()), "crt": string(resp.GetCrt()), "key": string(resp.GetKey())})
		return
	}
	pfx, err := encodePFX(resp.GetCa(), resp.GetCrt(), resp.GetKey(), req.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	name := req.Name
	if name == "" {
		name = strings.TrimPrefix(req.Role, "os:")
	}
	w.Header().Set("Content-Type", "application/x-pkcs12")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, unsafeFilenameChars.ReplaceAllString("janus-"+node.Name+"-"+name, "_")+".pfx"))
	_, _ = w.Write(pfx)
}

func encodePFX(caPEM, certPEM, keyPEM []byte, password string) ([]byte, error) {
	parse := func(p []byte) (*x509.Certificate, error) {
		block, _ := pem.Decode(p)
		if block == nil {
			return nil, errors.New("no PEM block")
		}
		return x509.ParseCertificate(block.Bytes)
	}
	ca, err := parse(caPEM)
	if err != nil {
		return nil, fmt.Errorf("parse CA: %w", err)
	}
	cert, err := parse(certPEM)
	if err != nil {
		return nil, fmt.Errorf("parse certificate: %w", err)
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("parse key: no PEM block")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		if key, err = x509.ParseECPrivateKey(block.Bytes); err != nil {
			return nil, fmt.Errorf("parse key: %w", err)
		}
	}
	return pkcs12.Modern.Encode(key, cert, []*x509.Certificate{ca}, password)
}

// cpuSummary is what a page shows of a node's CPUs: how many, the
// physical topology when the node knows it (0 = unknown, left out),
// the models - several on a hybrid (big.LITTLE) chip -, and the
// instruction sets Janus's code looks for (internal/cpufeatures),
// present or missing: none from a node before CPUInfoResponse.flags.
// Virtual = a virtual machine's processor (x86's "hypervisor" flag):
// its CPU model decides those, not the host's processor. Mitigations:
// what its kernel does about the processor's vulnerabilities - none from
// a node before CPUInfoResponse.mitigations.
type cpuSummary struct {
	Count       int                  `json:"count"`
	Cores       uint32               `json:"cores,omitempty"`
	Sockets     uint32               `json:"sockets,omitempty"`
	Models      []cpuModel           `json:"models"`
	MaxMHz      float64              `json:"max_mhz,omitempty"`
	Features    []cpufeatures.Status `json:"features,omitempty"`
	Virtual     bool                 `json:"virtual,omitempty"`
	Mitigations *cpuMitigations      `json:"mitigations,omitempty"`
}

// cpuMitigations: Choice "on" or "off" (the image's schematic), Counts
// the vulnerabilities by state (cpufeatures.VulnerabilityState), and
// those the processor is affected by, with the kernel's words.
type cpuMitigations struct {
	Choice   string             `json:"choice"`
	Counts   map[string]int     `json:"counts"`
	Affected []cpuVulnerability `json:"affected"`
}

type cpuVulnerability struct {
	Name  string `json:"name"`
	State string `json:"state"`
	// Kind: "vulnerable", "mitigated" or "unknown".
	Kind string `json:"kind"`
}

func summarizeMitigations(r *janusv1beta1.CPUInfoResponse) *cpuMitigations {
	out := &cpuMitigations{Counts: map[string]int{}, Affected: []cpuVulnerability{}}
	switch r.GetMitigations() {
	case janusv1beta1.CPUMitigations_CPU_MITIGATIONS_ON:
		out.Choice = "on"
	case janusv1beta1.CPUMitigations_CPU_MITIGATIONS_OFF:
		out.Choice = "off"
	default:
		return nil
	}
	for _, v := range r.GetVulnerabilities() {
		kind := cpufeatures.VulnerabilityState(v.GetState())
		out.Counts[kind]++
		if kind != "not_affected" {
			out.Affected = append(out.Affected, cpuVulnerability{Name: v.GetName(), State: v.GetState(), Kind: kind})
		}
	}
	return out
}

type cpuModel struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func summarizeCPUs(r *janusv1beta1.CPUInfoResponse, arch string) cpuSummary {
	out := cpuSummary{Count: len(r.GetCpus()), Cores: r.GetCores(), Sockets: r.GetSockets(), Models: []cpuModel{},
		Features: cpufeatures.Check(arch, r.GetFlags()), Virtual: cpufeatures.Virtual(r.GetFlags()), Mitigations: summarizeMitigations(r)}
	at := map[string]int{}
	for _, c := range r.GetCpus() {
		name := c.GetModelName()
		if name == "" {
			name = "unknown"
		}
		if i, ok := at[name]; ok {
			out.Models[i].Count++
		} else {
			at[name] = len(out.Models)
			out.Models = append(out.Models, cpuModel{Name: name, Count: 1})
		}
		out.MaxMHz = max(out.MaxMHz, c.GetMhz())
	}
	return out
}
