package nodeproxy

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/store"
	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
)

// The waf extension's relay (docs/guide/waf-extension.md): the page of a
// node whose image has it - Apps > WAF. The policy is one JSON document,
// as janusctl takes it; what the engine matched is the node's own account
// of it (WAFMatches).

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
	// When the policy last changed since the node's daemon started (0:
	// it didn't), and what the engine matched since then.
	PolicyChangedUnix int64  `json:"policy_changed_unix"`
	RuleMatches       uint64 `json:"rule_matches"`
	RefusedRequests   uint64 `json:"refused_requests"`
	DetectedRequests  uint64 `json:"detected_requests"`
	// Inspected requests the engine didn't judge - down, or too late:
	// HAProxy's own count, as RefusedRequests is.
	UnjudgedRequests uint64 `json:"unjudged_requests"`
	// The frontends whose lines are an earlier release's: protected, and
	// in no count.
	OutdatedFrontends []string `json:"outdated_frontends"`
}

func wafStatusOf(resp *janusv1beta1.WAFStatusResponse) wafStatusJSON {
	return wafStatusJSON{
		State: strings.ToLower(strings.TrimPrefix(resp.GetState().String(), "MODULE_STATE_")),
		Mode:  resp.GetMode(), Configured: resp.GetConfigured(),
		EngineVersion: resp.GetEngineVersion(), RulesVersion: resp.GetRulesVersion(),
		Reached: resp.GetReached(), Inspected: resp.GetInspected(), OnError: resp.GetOnError(),
		ProtectedFrontends: nonNilStrings(resp.GetProtectedFrontends()), UnprotectedFrontends: nonNilStrings(resp.GetUnprotectedFrontends()),
		Error: resp.GetError(), FrontendLines: resp.GetFrontendLines(),
		PolicyChangedUnix: resp.GetPolicyChangedUnix(), RuleMatches: resp.GetRuleMatches(),
		RefusedRequests: resp.GetRefusedRequests(), DetectedRequests: resp.GetDetectedRequests(),
		UnjudgedRequests: resp.GetUnjudgedRequests(), OutdatedFrontends: nonNilStrings(resp.GetOutdatedFrontends()),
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

// wafMatch is one rule the engine matched on one request, as the node
// gives it (WAFMatch). Request is the engine's identifier for the
// request: its matches share it - the rules that found something, then,
// when its score reaches the policy's threshold, the rule set's
// evaluation ("Inbound Anomaly Score Exceeded (Total Score: 20)") and
// its report of the scores.
type wafMatch struct {
	AtUnix  int64  `json:"at_unix"`
	Client  string `json:"client"`
	URI     string `json:"uri"`
	Rule    int    `json:"rule"`
	Message string `json:"message"`
	Data    string `json:"data"`
	Request string `json:"request"`
	// Severity is the rule's, in the engine's word - "critical", "error",
	// "warning", "notice": what a match adds to its request's score; ""
	// for a rule that has none.
	Severity string `json:"severity"`
	// From says whose rule it is: "rule_set" - the Core Rule Set's, the
	// ones that score -, "engine" - a check of the engine's own settings
	// - or "policy" - one of the policy's directives, which its exclude
	// doesn't take out.
	From string `json:"from"`
	// Blocking: the engine was refusing when the rule matched (block
	// mode). Every match of a request has it then - the engine says it
	// of each rule, not of the one that refused - and none in detect
	// mode: a request was refused when its score's evaluation matched
	// while blocking.
	Blocking bool `json:"blocking"`
}

// wafMatchLimit is the most matches one look asks a node for.
const wafMatchLimit = 500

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

	// What the engine matched lately, the newest first: ?limit= (200)
	// matches at most, a request whole or not at all, and "more" when
	// there were older ones. The node's own account, since its daemon
	// started: an operator's call there - what clients sent is in it.
	mux.HandleFunc("GET /api/haproxy/waf/matches", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 200
		}
		limit = min(limit, wafMatchLimit)
		waf(func(ctx context.Context, c janusv1beta1.HAProxyServiceClient) (any, error) {
			resp, err := c.WAFMatches(ctx, &janusv1beta1.WAFMatchesRequest{Limit: uint32(limit)}) //nolint:gosec // G115: 1 to wafMatchLimit
			switch status.Code(err) {
			case codes.FailedPrecondition, codes.Unimplemented:
				// The image has no waf extension: nothing was matched.
				return map[string]any{"matches": []wafMatch{}, "more": false}, nil
			}
			if err != nil {
				return nil, err
			}
			matches := make([]wafMatch, 0, len(resp.GetMatches()))
			for _, m := range resp.GetMatches() {
				matches = append(matches, wafMatch{
					AtUnix: m.GetAtUnix(), Client: m.GetClient(), URI: m.GetUri(), Rule: int(m.GetRule()), Message: m.GetMessage(),
					Data: m.GetData(), Request: m.GetRequest(), Severity: m.GetSeverity(), From: m.GetFrom(), Blocking: m.GetBlocking(),
				})
			}
			return map[string]any{"matches": matches, "more": resp.GetMore()}, nil
		})(w, r)
	})
}
