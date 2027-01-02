package nodeproxy

import (
	"context"
	"errors"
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
	"github.com/swenske/Janus/internal/apicompat"
)

// The security extension (docs/guide/security-extension.md): whom the
// node refuses and why - its decisions, its lists, what it counted - and
// the policy that says so, applied on trial and confirmed over a
// connection opened after the apply, as the firewall's ruleset is: the
// shared one (dialNode) is established, and proves nothing. Modes and
// actions are words in JSON ("block"), the policy a plain string.

type securityDecisionJSON struct {
	Target    string `json:"target"`
	Action    string `json:"action"`
	Cause     string `json:"cause"`
	Origin    string `json:"origin"`
	By        string `json:"by"`
	Note      string `json:"note"`
	SinceUnix int64  `json:"since_unix"`
	UntilUnix int64  `json:"until_unix"` // 0: until unblocked
	Hits      uint64 `json:"hits"`
	Strikes   uint32 `json:"strikes"`
}

type securityHitJSON struct {
	AtUnix  int64  `json:"at_unix"`
	Address string `json:"address"`
	Port    uint32 `json:"port"`
	By      string `json:"by"`
	Refused bool   `json:"refused"`
}

// securityFingerprintJSON is one TLS fingerprint HAProxy counted: 32
// hexadecimal digits, how many requests or connections it made, and
// whether it is refused.
type securityFingerprintJSON struct {
	Fingerprint string `json:"fingerprint"`
	Seen        uint64 `json:"seen"`
	Rate        uint32 `json:"rate"` // within the last minute
	Refused     bool   `json:"refused"`
	Note        string `json:"note"`
	By          string `json:"by"`
	SinceUnix   int64  `json:"since_unix"`
	UntilUnix   int64  `json:"until_unix"` // 0: until let in again
}

type securityListJSON struct {
	Name          string `json:"name"`
	Action        string `json:"action"`
	Cause         string `json:"cause"`
	Enabled       bool   `json:"enabled"`
	Entries       uint32 `json:"entries"`
	Skipped       uint32 `json:"skipped"`
	FetchedAtUnix int64  `json:"fetched_at_unix"`
	NextFetchUnix int64  `json:"next_fetch_unix"`
	Error         string `json:"error"`
	Hits          uint64 `json:"hits"`
	Source        string `json:"source"`
	// Via is how it reaches the node; Wanted: it waits to be given it.
	Via    string `json:"via"`
	Wanted bool   `json:"wanted"`
}

type securityStatusJSON struct {
	State                string             `json:"state"`
	Mode                 string             `json:"mode"`
	Configured           bool               `json:"configured"`
	TrialPending         bool               `json:"trial_pending"`
	TrialRevertAtUnix    int64              `json:"trial_revert_at_unix"`
	RefusedByDecisions   uint64             `json:"refused_by_decisions"`
	RefusedByLists       uint64             `json:"refused_by_lists"`
	Observed             uint64             `json:"observed"`
	Decisions            uint32             `json:"decisions"`
	Allowed              uint32             `json:"allowed"`
	EngineVersion        string             `json:"engine_version"`
	Error                string             `json:"error"`
	ProtectedFrontends   []string           `json:"protected_frontends"`
	UnprotectedFrontends []string           `json:"unprotected_frontends"`
	Lists                []securityListJSON `json:"lists"`
	Recent               []securityHitJSON  `json:"recent"`
	// Countries are the policy's rules by country; absent when it has
	// none.
	Countries          *securityCountriesJSON `json:"countries,omitempty"`
	RefusedByCountries uint64                 `json:"refused_by_countries"`
	// Syslog is what the node hears from the applications behind it;
	// absent when its policy names none.
	Syslog *securitySyslogJSON `json:"syslog,omitempty"`
}

// securityCountriesJSON is the rules by country, and what the node has of
// each country they name, a family each.
type securityCountriesJSON struct {
	Source string                    `json:"source"`
	Rules  []securityCountryRuleJSON `json:"rules"`
	Data   []securityCountryDataJSON `json:"data"`
}

type securityCountryRuleJSON struct {
	Name      string   `json:"name"`
	Scope     string   `json:"scope"` // "node" or "frontend"
	Only      bool     `json:"only"`  // its countries are the only ones let in
	Countries []string `json:"countries"`
	Ports     []uint32 `json:"ports"` // none: every one
	Blocks    bool     `json:"blocks"`
	Matches   uint64   `json:"matches"`
	Waiting   bool     `json:"waiting"`
	Frontends []string `json:"frontends"`
}

type securityCountryDataJSON struct {
	List          string `json:"list"`
	Country       string `json:"country"`
	Family        uint32 `json:"family"`
	Entries       uint32 `json:"entries"`
	FetchedAtUnix int64  `json:"fetched_at_unix"`
	NextFetchUnix int64  `json:"next_fetch_unix"`
	Error         string `json:"error"`
	Via           string `json:"via"`
	Wanted        bool   `json:"wanted"`
}

// securitySyslogJSON is the node's hearing: where it listens, and each
// application's lines - read, matched as a refused sign-in, and what
// became of those.
type securitySyslogJSON struct {
	Listen    string                     `json:"listen"`
	Error     string                     `json:"error"`
	Strangers uint64                     `json:"strangers"`
	Sources   []securitySyslogSourceJSON `json:"sources"`
}

type securitySyslogSourceJSON struct {
	Name          string `json:"name"`
	Lines         uint64 `json:"lines"`
	Matched       uint64 `json:"matched"`
	Dropped       uint64 `json:"dropped"`
	Attributed    uint64 `json:"attributed"`
	Ambiguous     uint64 `json:"ambiguous"`
	Unattributed  uint64 `json:"unattributed"`
	LastLineUnix  int64  `json:"last_line_unix"`
	LastMatchUnix int64  `json:"last_match_unix"`
}

// securityApplyResult is a policy's check, or its apply: accepted by the
// node, then confirmed by the Controller - or why it couldn't be.
type securityApplyResult struct {
	Accepted     bool     `json:"accepted"`
	Errors       []string `json:"errors,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
	RevertAtUnix int64    `json:"revert_at_unix,omitempty"`
	Confirmed    bool     `json:"confirmed"`
	Error        string   `json:"error,omitempty"`
}

func securityModeWord(m janusv1beta1.SecurityMode) string {
	return strings.ToLower(strings.TrimPrefix(m.String(), "SECURITY_MODE_"))
}

// securityActionWord is "block", "allow" or "observe"; "" for none.
func securityActionWord(a janusv1beta1.SecurityAction) string {
	if a == janusv1beta1.SecurityAction_SECURITY_ACTION_UNSPECIFIED {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(a.String(), "SECURITY_ACTION_"))
}

// securityActionOf reads an action's word; ok is false for any other.
func securityActionOf(word string) (janusv1beta1.SecurityAction, bool) {
	switch word {
	case "":
		return janusv1beta1.SecurityAction_SECURITY_ACTION_UNSPECIFIED, true
	case "block":
		return janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK, true
	case "allow":
		return janusv1beta1.SecurityAction_SECURITY_ACTION_ALLOW, true
	case "observe":
		return janusv1beta1.SecurityAction_SECURITY_ACTION_OBSERVE, true
	}
	return janusv1beta1.SecurityAction_SECURITY_ACTION_UNSPECIFIED, false
}

func securityDecisionsJSON(in []*janusv1beta1.SecurityDecision) []securityDecisionJSON {
	out := make([]securityDecisionJSON, 0, len(in))
	for _, d := range in {
		out = append(out, securityDecisionJSON{
			Target: d.GetTarget(), Action: securityActionWord(d.GetAction()), Cause: d.GetCause(), Origin: d.GetOrigin(),
			By: d.GetBy(), Note: d.GetNote(), SinceUnix: d.GetSinceUnix(), UntilUnix: d.GetUntilUnix(),
			Hits: d.GetHits(), Strikes: d.GetStrikes(),
		})
	}
	return out
}

func securityHitsJSON(in []*janusv1beta1.SecurityHit) []securityHitJSON {
	out := make([]securityHitJSON, 0, len(in))
	for _, h := range in {
		out = append(out, securityHitJSON{AtUnix: h.GetAtUnix(), Address: h.GetAddress(), Port: h.GetPort(), By: h.GetBy(), Refused: h.GetRefused()})
	}
	return out
}

func securityStatusOf(resp *janusv1beta1.SecurityStatusResponse) securityStatusJSON {
	out := securityStatusJSON{
		State:              strings.ToLower(strings.TrimPrefix(resp.GetState().String(), "MODULE_STATE_")),
		Mode:               securityModeWord(resp.GetMode()),
		Configured:         resp.GetConfigured(),
		TrialPending:       resp.GetTrialPending(),
		TrialRevertAtUnix:  resp.GetTrialRevertAtUnix(),
		RefusedByDecisions: resp.GetRefusedByDecisions(), RefusedByLists: resp.GetRefusedByLists(), Observed: resp.GetObserved(),
		Decisions: resp.GetDecisions(), Allowed: resp.GetAllowed(),
		EngineVersion: resp.GetEngineVersion(), Error: resp.GetError(),
		ProtectedFrontends: nonNilStrings(resp.GetProtectedFrontends()), UnprotectedFrontends: nonNilStrings(resp.GetUnprotectedFrontends()),
		Lists:  make([]securityListJSON, 0, len(resp.GetLists())),
		Recent: securityHitsJSON(resp.GetRecent()),
	}
	for _, l := range resp.GetLists() {
		out.Lists = append(out.Lists, securityListJSON{
			Name: l.GetName(), Action: securityActionWord(l.GetAction()), Cause: l.GetCause(), Enabled: l.GetEnabled(),
			Entries: l.GetEntries(), Skipped: l.GetSkipped(), FetchedAtUnix: l.GetFetchedAtUnix(), NextFetchUnix: l.GetNextFetchUnix(),
			Error: l.GetError(), Hits: l.GetHits(), Source: l.GetSource(), Via: l.GetVia(), Wanted: l.GetWanted(),
		})
	}
	out.RefusedByCountries = resp.GetRefusedByCountries()
	if c := resp.GetCountries(); c != nil {
		out.Countries = &securityCountriesJSON{Source: c.GetSource(), Rules: make([]securityCountryRuleJSON, 0, len(c.GetRules())), Data: make([]securityCountryDataJSON, 0, len(c.GetData()))}
		for _, r := range c.GetRules() {
			out.Countries.Rules = append(out.Countries.Rules, securityCountryRuleJSON{
				Name: r.GetName(), Scope: r.GetScope(), Only: r.GetOnly(), Countries: nonNilStrings(r.GetCountries()),
				Ports: append([]uint32{}, r.GetPorts()...), Blocks: r.GetBlocks(), Matches: r.GetMatches(),
				Waiting: r.GetWaiting(), Frontends: nonNilStrings(r.GetFrontends()),
			})
		}
		for _, d := range c.GetData() {
			out.Countries.Data = append(out.Countries.Data, securityCountryDataJSON{
				List: d.GetList(), Country: d.GetCountry(), Family: d.GetFamily(), Entries: d.GetEntries(),
				FetchedAtUnix: d.GetFetchedAtUnix(), NextFetchUnix: d.GetNextFetchUnix(), Error: d.GetError(), Via: d.GetVia(), Wanted: d.GetWanted(),
			})
		}
	}
	if sl := resp.GetSyslog(); sl != nil {
		out.Syslog = &securitySyslogJSON{Listen: sl.GetListen(), Error: sl.GetError(), Strangers: sl.GetStrangers(), Sources: make([]securitySyslogSourceJSON, 0, len(sl.GetSources()))}
		for _, src := range sl.GetSources() {
			out.Syslog.Sources = append(out.Syslog.Sources, securitySyslogSourceJSON{
				Name: src.GetName(), Lines: src.GetLines(), Matched: src.GetMatched(), Dropped: src.GetDropped(),
				Attributed: src.GetAttributed(), Ambiguous: src.GetAmbiguous(), Unattributed: src.GetUnattributed(),
				LastLineUnix: src.GetLastLineUnix(), LastMatchUnix: src.GetLastMatchUnix(),
			})
		}
	}
	return out
}

// securityNeedsForce reports whether the node refused a block that force
// would let through - the caller's own address, a prefix wider than it
// blocks by default: its sentence ends by saying so. The page then
// offers to block anyway (409), where any other refusal is final (400).
func securityNeedsForce(err error) bool {
	return status.Code(err) == codes.InvalidArgument && strings.Contains(status.Convert(err).Message(), ": say force")
}

func registerSecurityRoutes(mux *http.ServeMux, node *store.Node) {
	empty := &emptypb.Empty{}
	sec := func(fn func(context.Context, janusv1beta1.SecurityServiceClient) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			unary(w, r, node, unaryTimeout, func(ctx context.Context, c *grpc.ClientConn) (any, error) {
				return fn(ctx, janusv1beta1.NewSecurityServiceClient(c))
			})
		}
	}

	mux.HandleFunc("GET /api/security/status", sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
		resp, err := c.SecurityStatus(ctx, empty)
		if status.Code(err) == codes.Unimplemented {
			// A release from before the extension: its image has none. The
			// page doesn't ask such a node - its entry shows by the image's
			// extensions - unless its route is opened by hand.
			return securityStatusOf(&janusv1beta1.SecurityStatusResponse{State: janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED}), nil
		}
		if err != nil {
			return nil, err
		}
		return securityStatusOf(resp), nil
	}))

	// The policy: read (its sources' credentials masked by the node),
	// checked, applied.
	mux.HandleFunc("GET /api/security/policy", sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
		resp, err := c.SecurityGetPolicy(ctx, empty)
		if err != nil {
			return nil, err
		}
		return map[string]any{"policy": string(resp.GetPolicy()), "is_default": resp.GetIsDefault()}, nil
	}))
	mux.HandleFunc("POST /api/security/policy/check", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Policy string `json:"policy"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
			resp, err := c.SecurityApplyPolicy(ctx, &janusv1beta1.SecurityApplyPolicyRequest{Policy: []byte(req.Policy), ValidateOnly: true})
			if err != nil {
				return nil, err
			}
			return securityApplyResult{Accepted: resp.GetAccepted(), Errors: resp.GetErrors(), Warnings: resp.GetWarnings()}, nil
		})(w, r)
	})
	// An empty policy is none: the module off.
	mux.HandleFunc("PUT /api/security/policy", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Policy                string `json:"policy"`
			ConfirmTimeoutSeconds uint32 `json:"confirm_timeout_seconds"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		conn, err := dialNode(node)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), unaryTimeout)
		resp, err := janusv1beta1.NewSecurityServiceClient(conn).SecurityApplyPolicy(ctx, &janusv1beta1.SecurityApplyPolicyRequest{
			Policy: []byte(req.Policy), ConfirmTimeoutSeconds: req.ConfirmTimeoutSeconds,
		})
		cancel()
		if err != nil {
			http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
			return
		}
		res := securityApplyResult{Accepted: resp.GetAccepted(), Errors: resp.GetErrors(), Warnings: resp.GetWarnings(), RevertAtUnix: resp.GetRevertAtUnix()}
		if res.Accepted {
			res.Confirmed, res.Error = confirmSecurity(userOf(r.Context()), node, time.Unix(res.RevertAtUnix, 0))
		}
		writeJSONBody(w, http.StatusOK, res)
	})
	// A policy left on trial - janusctl's -no-confirm, a confirmation
	// that didn't get through: confirmed now, over a new connection.
	mux.HandleFunc("POST /api/security/policy/confirm", func(w http.ResponseWriter, r *http.Request) {
		if err := securityConfirmFresh(userOf(r.Context()), node); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSONBody(w, http.StatusOK, map[string]bool{"confirmed": true})
	})

	// The decisions in force: ?contains=<address>&action=block|allow|observe&limit=
	mux.HandleFunc("GET /api/security/decisions", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		action, ok := securityActionOf(q.Get("action"))
		if !ok {
			http.Error(w, "action: block, allow or observe", http.StatusBadRequest)
			return
		}
		limit, _ := strconv.ParseUint(q.Get("limit"), 10, 32)
		req := &janusv1beta1.SecurityDecisionsRequest{Contains: q.Get("contains"), Action: action, Limit: uint32(limit)}
		sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
			resp, err := c.SecurityDecisions(ctx, req)
			if err != nil {
				return nil, err
			}
			return map[string]any{"decisions": securityDecisionsJSON(resp.GetDecisions()), "total": resp.GetTotal()}, nil
		})(w, r)
	})
	// Block or allow addresses and prefixes. A block the node refuses
	// unless forced answers 409 with its sentence: sent again with force,
	// it goes through.
	mux.HandleFunc("POST /api/security/decisions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Targets         []string `json:"targets"`
			Action          string   `json:"action"`
			DurationSeconds uint32   `json:"duration_seconds"`
			Note            string   `json:"note"`
			Cause           string   `json:"cause"`
			Force           bool     `json:"force"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		action, _ := securityActionOf(req.Action)
		if action != janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK && action != janusv1beta1.SecurityAction_SECURITY_ACTION_ALLOW {
			http.Error(w, "action: block or allow", http.StatusBadRequest)
			return
		}
		conn, err := dialNode(node)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), unaryTimeout)
		defer cancel()
		resp, err := janusv1beta1.NewSecurityServiceClient(conn).SecurityDecide(ctx, &janusv1beta1.SecurityDecideRequest{
			Targets: req.Targets, Action: action, DurationSeconds: req.DurationSeconds, Note: req.Note, Cause: req.Cause, Force: req.Force,
		})
		switch {
		case securityNeedsForce(err):
			http.Error(w, status.Convert(err).Message(), http.StatusConflict)
		case err != nil:
			http.Error(w, status.Convert(err).Message(), grpcHTTPStatus(err))
		default:
			writeJSONBody(w, http.StatusOK, map[string]any{"decisions": securityDecisionsJSON(resp.GetDecisions())})
		}
	})
	// End decisions before their time: ?target=<address or prefix>, once
	// per decision, each as the decision names it.
	mux.HandleFunc("DELETE /api/security/decisions", func(w http.ResponseWriter, r *http.Request) {
		targets := r.URL.Query()["target"]
		if len(targets) == 0 {
			http.Error(w, "target: the address or prefix of the decision to end", http.StatusBadRequest)
			return
		}
		sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
			resp, err := c.SecurityRevoke(ctx, &janusv1beta1.SecurityRevokeRequest{Targets: targets})
			if err != nil {
				return nil, err
			}
			return map[string]uint32{"revoked": resp.GetRevoked()}, nil
		})(w, r)
	})

	mux.HandleFunc("GET /api/security/explain", func(w http.ResponseWriter, r *http.Request) {
		req := &janusv1beta1.SecurityExplainRequest{Address: strings.TrimSpace(r.URL.Query().Get("address"))}
		sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
			resp, err := c.SecurityExplain(ctx, req)
			if err != nil {
				return nil, err
			}
			score := resp.GetScore()
			if score == nil {
				score = map[string]uint32{}
			}
			return map[string]any{
				"address": resp.GetAddress(), "verdict": securityActionWord(resp.GetVerdict()), "reason": resp.GetReason(),
				"decisions": securityDecisionsJSON(resp.GetDecisions()), "lists": nonNilStrings(resp.GetLists()),
				"countries": nonNilStrings(resp.GetCountries()),
				"score":     score, "recent": securityHitsJSON(resp.GetRecent()),
			}, nil
		})(w, r)
	})
	mux.HandleFunc("POST /api/security/report", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Address string `json:"address"`
			Cause   string `json:"cause"`
			Weight  uint32 `json:"weight"`
			Note    string `json:"note"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
			resp, err := c.SecurityReport(ctx, &janusv1beta1.SecurityReportRequest{Address: req.Address, Cause: req.Cause, Weight: req.Weight, Note: req.Note})
			if err != nil {
				return nil, err
			}
			return map[string]any{"score": resp.GetScore(), "blocked": resp.GetBlocked()}, nil
		})(w, r)
	})
	// The TLS fingerprints HAProxy counted on the frontends that track
	// them, the busiest first, and those refused: ?limit=
	mux.HandleFunc("GET /api/security/fingerprints", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.ParseUint(r.URL.Query().Get("limit"), 10, 32)
		sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
			resp, err := c.SecurityFingerprints(ctx, &janusv1beta1.SecurityFingerprintsRequest{Limit: uint32(limit)})
			if err != nil {
				return nil, err
			}
			out := make([]securityFingerprintJSON, 0, len(resp.GetFingerprints()))
			for _, f := range resp.GetFingerprints() {
				out = append(out, securityFingerprintJSON{
					Fingerprint: f.GetFingerprint(), Seen: f.GetSeen(), Rate: f.GetRate(), Refused: f.GetRefused(),
					Note: f.GetNote(), By: f.GetBy(), SinceUnix: f.GetSinceUnix(), UntilUnix: f.GetUntilUnix(),
				})
			}
			// tracked: a frontend has the lines that count fingerprints.
			return map[string]any{"fingerprints": out, "tracked": resp.GetTracked()}, nil
		})(w, r)
	})
	// Refuse a fingerprint, for a time or until it is let in again.
	mux.HandleFunc("POST /api/security/fingerprints", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Fingerprint     string `json:"fingerprint"`
			DurationSeconds uint32 `json:"duration_seconds"`
			Note            string `json:"note"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
			if _, err := c.SecurityFingerprintDecide(ctx, &janusv1beta1.SecurityFingerprintDecideRequest{
				Fingerprint: strings.TrimSpace(req.Fingerprint), Refuse: true, DurationSeconds: req.DurationSeconds, Note: req.Note,
			}); err != nil {
				return nil, err
			}
			return struct{}{}, nil
		})(w, r)
	})
	// Let a refused fingerprint in again: ?fingerprint=
	mux.HandleFunc("DELETE /api/security/fingerprints", func(w http.ResponseWriter, r *http.Request) {
		fp := strings.TrimSpace(r.URL.Query().Get("fingerprint"))
		if fp == "" {
			http.Error(w, "fingerprint: the one to let in again", http.StatusBadRequest)
			return
		}
		sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
			if _, err := c.SecurityFingerprintDecide(ctx, &janusv1beta1.SecurityFingerprintDecideRequest{Fingerprint: fp}); err != nil {
				return nil, err
			}
			return struct{}{}, nil
		})(w, r)
	})

	// Fetch a list now ("name"), or every list (none).
	mux.HandleFunc("POST /api/security/lists/refresh", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name string `json:"name"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		sec(func(ctx context.Context, c janusv1beta1.SecurityServiceClient) (any, error) {
			if _, err := c.SecurityListRefresh(ctx, &janusv1beta1.SecurityListRefreshRequest{Name: req.Name}); err != nil {
				return nil, err
			}
			return struct{}{}, nil
		})(w, r)
	})
}

// confirmSecurity confirms the policy on trial over fresh connections,
// for the user who applied it, retrying until shortly before it reverts.
// A policy the Controller can't reach the node under can't be confirmed,
// and reverts by itself.
func confirmSecurity(u User, node *store.Node, revertAt time.Time) (bool, string) {
	var last error
	for time.Until(revertAt) > 2*time.Second {
		if last = securityConfirmFresh(u, node); last == nil {
			return true, ""
		}
		time.Sleep(time.Second)
	}
	msg := "couldn't confirm over a new connection - the policy reverts by itself"
	if last != nil {
		msg += ": " + last.Error()
	}
	return false, msg
}

// securityConfirmFresh calls SecurityConfirm over a connection of its
// own, for u - whatever became of the request that asked: a policy the
// Controller reaches the node under is confirmed even when the page that
// applied it has gone.
func securityConfirmFresh(u User, node *store.Node) error {
	opts, err := dialOptions(node)
	if err != nil {
		return err
	}
	conn, err := apicompat.NewClient(node.Addr(), opts...)
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(WithUser(context.Background(), u), 4*time.Second)
	defer cancel()
	if _, err := janusv1beta1.NewSecurityServiceClient(conn).SecurityConfirm(ctx, &emptypb.Empty{}, grpc.WaitForReady(true)); err != nil {
		return errors.New(status.Convert(err).Message())
	}
	return nil
}
