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
// it. Request is the engine's identifier for the request: its matches
// share it - the rules that found something, then, when its score
// reaches the policy's threshold, the rule set's evaluation ("Inbound
// Anomaly Score Exceeded (Total Score: 20)") and its report of the
// scores.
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

// Whose rule a match's is, by the file the engine read it from.
const (
	wafFromRuleSet = "rule_set"
	wafFromEngine  = "engine"
	wafFromPolicy  = "policy"
)

func wafRuleFrom(file string) string {
	switch {
	case strings.HasPrefix(file, "@owasp_crs/"):
		return wafFromRuleSet
	case strings.HasPrefix(file, "@"):
		return wafFromEngine
	}
	return wafFromPolicy
}

// Bounds on what one look at the engine's log reads.
const (
	wafLogLines   = 4000
	wafLogLimit   = 8 << 20
	wafMatchLimit = 500
)

// parseWAFLog reads the engine's log - JSON lines, a "match" in those
// that say a rule matched - into matches, the newest first, limit at
// most, and whether the log had older ones. A request comes whole or not
// at all: the matches of one the limit cuts through are left out.
func parseWAFLog(log string, limit int) (matches []wafMatch, more bool) {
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
				File       string `json:"file"`
				RuleID     int    `json:"rule_id"`
				Msg        string `json:"msg"`
				Data       string `json:"data"`
				Severity   string `json:"severity"`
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
			Data: rec.Match.Data, Request: rec.Match.UniqueID, Severity: rec.Match.Severity,
			From: wafRuleFrom(rec.Match.File), Blocking: rec.Match.Disruptive,
		}
		if m.Severity == "unknown" {
			m.Severity = ""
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
		more = true
		// The requests with a match beyond the limit: theirs are left out,
		// wherever they are - two requests judged at once mix their lines.
		cut := map[string]bool{}
		for _, m := range out[limit:] {
			if m.Request != "" {
				cut[m.Request] = true
			}
		}
		whole := make([]wafMatch, 0, limit)
		for _, m := range out[:limit] {
			if !cut[m.Request] {
				whole = append(whole, m)
			}
		}
		if len(whole) == 0 {
			// One request alone is over the limit: its newest matches.
			whole = out[:limit]
		}
		out = whole
	}
	if out == nil {
		out = []wafMatch{}
	}
	return out, more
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

	// What the engine matched lately, the newest first: ?limit= (200)
	// matches at most, and "more" when its log had older ones. From its
	// log, as the node keeps it since its last boot: reading it takes what
	// reading a service's log does.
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
			matches, more := parseWAFLog(b.String(), limit)
			return map[string]any{"matches": matches, "more": more}, nil
		})
	})
}
