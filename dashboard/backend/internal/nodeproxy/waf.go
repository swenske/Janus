package nodeproxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
)

// The waf extension's relay (docs/guide/waf-extension.md): the page of a
// node whose image has it - Apps > WAF. The policy is one JSON document,
// as janusctl takes it; what the engine matched comes from its log, read
// here into rows.

type wafStatusJSON struct {
	State                string   `json:"state"`
	Mode                 string   `json:"mode"`
	Configured           bool     `json:"configured"`
	EngineVersion        string   `json:"engine_version"`
	RulesVersion         string   `json:"rules_version"`
	Reached              string   `json:"reached"`
	Inspected            string   `json:"inspected"`
	OnError              string   `json:"on_error"`
	ProtectedFrontends   []string `json:"protected_frontends"`
	UnprotectedFrontends []string `json:"unprotected_frontends"`
	Error                string   `json:"error"`
	FrontendLines        string   `json:"frontend_lines"`
}

func wafStatusOf(resp *janusv1beta1.WAFStatusResponse) wafStatusJSON {
	return wafStatusJSON{
		State: strings.ToLower(strings.TrimPrefix(resp.GetState().String(), "MODULE_STATE_")),
		Mode:  resp.GetMode(), Configured: resp.GetConfigured(),
		EngineVersion: resp.GetEngineVersion(), RulesVersion: resp.GetRulesVersion(),
		Reached: resp.GetReached(), Inspected: resp.GetInspected(), OnError: resp.GetOnError(),
		ProtectedFrontends: nonNilStrings(resp.GetProtectedFrontends()), UnprotectedFrontends: nonNilStrings(resp.GetUnprotectedFrontends()),
		Error: resp.GetError(), FrontendLines: resp.GetFrontendLines(),
	}
}

type wafApplyResult struct {
	Accepted bool     `json:"accepted"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
}

func wafApplyResultOf(resp *janusv1beta1.WAFApplyPolicyResponse) wafApplyResult {
	return wafApplyResult{Accepted: resp.GetAccepted(), Errors: nonNilStrings(resp.GetErrors()), Warnings: nonNilStrings(resp.GetWarnings())}
}

// wafMatch is one rule the engine matched on one request, as its log has
// it. Request is the engine's identifier for the request: several
// matches share it, the last of them the one that refused - or would
// have.
type wafMatch struct {
	AtUnix  int64  `json:"at_unix"`
	Client  string `json:"client"`
	URI     string `json:"uri"`
	Rule    int    `json:"rule"`
	Message string `json:"message"`
	Data    string `json:"data"`
	Request string `json:"request"`
	// Refuses: the match is the one that refuses the request in block
	// mode (the rule set's score evaluation).
	Refuses bool `json:"refuses"`
}

// Bounds on what one look at the engine's log reads.
const (
	wafLogLines   = 4000
	wafLogLimit   = 8 << 20
	wafMatchLimit = 500
)

// parseWAFLog reads the engine's log - JSON lines, a "match" in those
// that say a rule matched - into matches, the newest first, limit at
// most.
func parseWAFLog(log string, limit int) []wafMatch {
	var out []wafMatch
	sc := bufio.NewScanner(strings.NewReader(log))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		// A line of the node's log may carry a prefix before the JSON.
		i := strings.IndexByte(line, '{')
		if i < 0 || !strings.Contains(line, `"match"`) {
			continue
		}
		var rec struct {
			Time  string `json:"time"`
			Match *struct {
				Client     string `json:"client"`
				RuleID     int    `json:"rule_id"`
				Msg        string `json:"msg"`
				Data       string `json:"data"`
				URI        string `json:"uri"`
				UniqueID   string `json:"unique_id"`
				Disruptive bool   `json:"disruptive"`
			} `json:"match"`
		}
		if json.Unmarshal([]byte(line[i:]), &rec) != nil || rec.Match == nil {
			continue
		}
		m := wafMatch{
			Client: rec.Match.Client, URI: rec.Match.URI, Rule: rec.Match.RuleID, Message: rec.Match.Msg,
			Data: rec.Match.Data, Request: rec.Match.UniqueID, Refuses: rec.Match.Disruptive,
		}
		if t, err := time.Parse(time.RFC3339, rec.Time); err == nil {
			m.AtUnix = t.Unix()
		}
		out = append(out, m)
	}
	// Newest first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if len(out) > limit {
		out = out[:limit]
	}
	if out == nil {
		out = []wafMatch{}
	}
	return out
}

func registerWAFRoutes(mux *http.ServeMux, node *store.Node) {
	empty := &emptypb.Empty{}
	waf := func(fn func(context.Context, janusv1beta1.HAProxyServiceClient) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			unary(w, r, node, unaryTimeout, func(ctx context.Context, c *grpc.ClientConn) (any, error) {
				return fn(ctx, janusv1beta1.NewHAProxyServiceClient(c))
			})
		}
	}

	// The extension's state. A node without it - its image has none, or
	// its release is from before it - answers not_enabled.
	mux.HandleFunc("GET /api/haproxy/waf/status", waf(func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
		resp, err := c.WAFStatus(ctx, empty)
		if status.Code(err) == codes.Unimplemented {
			return wafStatusOf(&janusv1beta1.WAFStatusResponse{State: janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED}), nil
		}
		if err != nil {
			return nil, err
		}
		return wafStatusOf(resp), nil
	}))

	// The policy: read, checked, applied. It holds no secret.
	mux.HandleFunc("GET /api/haproxy/waf/policy", waf(func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
		resp, err := c.WAFGetPolicy(ctx, empty)
		if err != nil {
			return nil, err
		}
		return map[string]any{"policy": string(resp.GetPolicy()), "is_default": resp.GetIsDefault()}, nil
	}))
	mux.HandleFunc("POST /api/haproxy/waf/policy/check", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Policy string `json:"policy"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.Policy) == "" {
			http.Error(w, "policy: the document to check", http.StatusBadRequest)
			return
		}
		waf(func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			resp, err := c.WAFApplyPolicy(ctx, &janusv1beta1.WAFApplyPolicyRequest{Policy: []byte(req.Policy), ValidateOnly: true})
			if err != nil {
				return nil, err
			}
			return wafApplyResultOf(resp), nil
		})(w, r)
	})
	// An empty policy is none: nothing inspected.
	mux.HandleFunc("PUT /api/haproxy/waf/policy", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Policy string `json:"policy"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		waf(func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			resp, err := c.WAFApplyPolicy(ctx, &janusv1beta1.WAFApplyPolicyRequest{Policy: []byte(req.Policy)})
			if err != nil {
				return nil, err
			}
			return wafApplyResultOf(resp), nil
		})(w, r)
	})

	// What the engine matched lately, the newest first: ?limit= (200).
	// From its log, as the node keeps it since its last boot.
	mux.HandleFunc("GET /api/haproxy/waf/matches", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 200
		}
		limit = min(limit, wafMatchLimit)
		unary(w, r, node, unaryTimeout, func(ctx context.Context, c *grpc.ClientConn) (any, error) {
			stream, err := janusv1beta1.NewSystemServiceClient(c).Logs(ctx, &janusv1beta1.LogsRequest{Id: "waf", TailLines: wafLogLines})
			if err != nil {
				return nil, err
			}
			var b strings.Builder
			for b.Len() < wafLogLimit {
				msg, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					break
				}
				if status.Code(err) == codes.NotFound {
					// No such service: the image has no waf extension.
					break
				}
				if err != nil {
					return nil, err
				}
				b.Write(msg.GetBytes())
			}
			return map[string]any{"matches": parseWAFLog(b.String(), limit)}, nil
		})
	})
}
