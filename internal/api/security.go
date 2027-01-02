package api

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/security"
)

// Security is SecurityService: the security extension (internal/security,
// docs/guide/security-extension.md).
type Security struct {
	janusv1beta1.UnimplementedSecurityServiceServer
	// Manager is nil on a janusd that doesn't manage its host.
	Manager *security.Manager
}

// ReportHostile, when set, is told of an address that misbehaved towards
// the node itself - a wrong pairing code: on a node with the security
// extension it adds to what the extension holds against the address
// (cmd/janusd). addr is the address alone, without a port.
var ReportHostile func(addr, cause, note string)

func (s *Security) manager() (*security.Manager, error) {
	if !security.Available() {
		return nil, status.Error(codes.FailedPrecondition, security.ErrNotAvailable.Error())
	}
	if s.Manager == nil {
		return nil, status.Error(codes.Unavailable, "the security extension isn't managed by this janusd")
	}
	return s.Manager, nil
}

// securityError is a Manager's error as a status.
func securityError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, security.ErrNotAvailable), errors.Is(err, security.ErrNoTrial), errors.Is(err, security.ErrOldConnection):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, security.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return status.Error(codes.Internal, err.Error())
}

var (
	securityModes = map[string]janusv1beta1.SecurityMode{
		security.ModeOff:     janusv1beta1.SecurityMode_SECURITY_MODE_OFF,
		security.ModeObserve: janusv1beta1.SecurityMode_SECURITY_MODE_OBSERVE,
		security.ModeBlock:   janusv1beta1.SecurityMode_SECURITY_MODE_BLOCK,
	}
	securityActions = map[string]janusv1beta1.SecurityAction{
		security.ActionBlock:   janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK,
		security.ActionAllow:   janusv1beta1.SecurityAction_SECURITY_ACTION_ALLOW,
		security.ActionObserve: janusv1beta1.SecurityAction_SECURITY_ACTION_OBSERVE,
	}
)

// securityAction is an action as the Manager names it; "" for none.
func securityAction(a janusv1beta1.SecurityAction) string {
	for name, v := range securityActions {
		if v == a {
			return name
		}
	}
	return ""
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func securityHits(hits []security.Hit) []*janusv1beta1.SecurityHit {
	out := make([]*janusv1beta1.SecurityHit, 0, len(hits))
	for _, h := range hits {
		out = append(out, &janusv1beta1.SecurityHit{AtUnix: unixOrZero(h.At), Address: h.Addr.String(), Port: uint32(h.Port), By: h.By, Refused: h.Refused})
	}
	return out
}

func securityDecision(d security.Decision, hits uint64) *janusv1beta1.SecurityDecision {
	return &janusv1beta1.SecurityDecision{
		Target: d.Key, Action: securityActions[d.Action], Cause: d.Cause, Origin: d.Origin, By: d.By, Note: d.Note,
		SinceUnix: unixOrZero(d.Since), UntilUnix: unixOrZero(d.Until), Hits: hits, Strikes: uint32(d.Strikes),
	}
}

func (s *Security) SecurityStatus(_ context.Context, _ *emptypb.Empty) (*janusv1beta1.SecurityStatusResponse, error) {
	if !security.Available() {
		return &janusv1beta1.SecurityStatusResponse{State: janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED}, nil
	}
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	st := m.Status()
	resp := &janusv1beta1.SecurityStatusResponse{
		State:                janusv1beta1.ModuleState_MODULE_STATE_STOPPED,
		Mode:                 securityModes[st.Mode],
		Configured:           st.Configured,
		TrialPending:         st.TrialPending,
		RefusedByDecisions:   st.RefusedByDecisions,
		RefusedByLists:       st.RefusedByLists,
		RefusedByCountries:   st.RefusedByCountries,
		Observed:             st.Counters.Observed,
		Decisions:            uint32(st.Decisions),
		EngineVersion:        st.EngineVersion,
		Error:                st.Error,
		ProtectedFrontends:   st.Protected,
		UnprotectedFrontends: st.Unprotected,
		Allowed:              uint32(st.Allowed),
		Recent:               securityHits(st.Recent),
	}
	if st.Mode != security.ModeOff {
		resp.State = janusv1beta1.ModuleState_MODULE_STATE_RUNNING
	}
	if st.Error != "" {
		resp.State = janusv1beta1.ModuleState_MODULE_STATE_ERROR
	}
	if st.TrialPending {
		resp.TrialRevertAtUnix = st.TrialRevertAt.Unix()
	}
	for _, l := range st.Lists {
		resp.Lists = append(resp.Lists, &janusv1beta1.SecurityList{
			Name: l.List.Name, Action: securityActions[l.List.ActionOr()], Cause: l.List.Cause, Enabled: l.List.On(),
			Entries: uint32(l.Guard.Entries), Skipped: uint32(l.Guard.Skipped),
			FetchedAtUnix: unixOrZero(l.Guard.FetchedAt), NextFetchUnix: unixOrZero(l.Guard.NextFetch),
			Error: l.Guard.Error, Hits: l.Hits, Source: l.List.Source(), Via: l.Guard.Via, Wanted: l.Guard.Wanted,
		})
	}
	if len(st.Countries) > 0 {
		resp.Countries = &janusv1beta1.SecurityCountries{Source: st.CountrySource}
	}
	for _, c := range st.Countries {
		r := &janusv1beta1.SecurityCountryRule{
			Name: c.Rule.Name, Scope: c.Rule.Scope, Only: len(c.Rule.Only) > 0, Countries: c.Rule.Codes(),
			Blocks: c.Refuses, Matches: c.Matches, Waiting: c.Waiting, Frontends: c.Frontends,
		}
		for _, p := range c.Rule.Ports {
			r.Ports = append(r.Ports, uint32(p))
		}
		resp.Countries.Rules = append(resp.Countries.Rules, r)
	}
	for _, d := range st.CountryData {
		family := uint32(6)
		if d.Family == "4" {
			family = 4
		}
		resp.Countries.Data = append(resp.Countries.Data, &janusv1beta1.SecurityCountryData{
			List: d.List, Country: d.Country, Family: family, Entries: uint32(d.Entries),
			FetchedAtUnix: unixOrZero(d.FetchedAt), NextFetchUnix: unixOrZero(d.NextFetch), Error: d.Error, Via: d.Via, Wanted: d.Wanted,
		})
	}
	if sl := st.Syslog; sl != nil {
		resp.Syslog = &janusv1beta1.SecuritySyslog{Listen: sl.Listen, Error: sl.Error, Strangers: sl.Strangers}
		for _, src := range sl.Sources {
			resp.Syslog.Sources = append(resp.Syslog.Sources, &janusv1beta1.SecuritySyslogSource{
				Name: src.Name, Lines: src.Guard.Lines, Matched: src.Guard.Matched, Dropped: src.Guard.Dropped,
				Attributed: src.Attributed, Ambiguous: src.Ambiguous, Unattributed: src.Unattributed,
				LastLineUnix: unixOrZero(src.Guard.LastLine), LastMatchUnix: unixOrZero(src.Guard.LastMatch),
			})
		}
	}
	return resp, nil
}

func (s *Security) SecurityGetPolicy(_ context.Context, _ *emptypb.Empty) (*janusv1beta1.SecurityGetPolicyResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	doc, isDefault := m.Policy()
	return &janusv1beta1.SecurityGetPolicyResponse{Policy: doc, IsDefault: isDefault}, nil
}

func (s *Security) SecurityApplyPolicy(_ context.Context, req *janusv1beta1.SecurityApplyPolicyRequest) (*janusv1beta1.SecurityApplyPolicyResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	if req.GetValidateOnly() {
		errs, warnings := m.Check(req.GetPolicy())
		return &janusv1beta1.SecurityApplyPolicyResponse{Accepted: len(errs) == 0, Errors: errs, Warnings: warnings}, nil
	}
	timeout := time.Duration(req.GetConfirmTimeoutSeconds()) * time.Second
	if timeout != 0 && (timeout < security.MinTrial || timeout > security.MaxTrial) {
		return nil, status.Errorf(codes.InvalidArgument, "confirm_timeout_seconds must be between %d and %d", int(security.MinTrial.Seconds()), int(security.MaxTrial.Seconds()))
	}
	revertAt, errs, warnings, err := m.ApplyTrial(req.GetPolicy(), timeout)
	if err != nil {
		if len(errs) > 0 {
			return &janusv1beta1.SecurityApplyPolicyResponse{Accepted: false, Errors: errs}, nil
		}
		return nil, securityError(err)
	}
	return &janusv1beta1.SecurityApplyPolicyResponse{Accepted: true, RevertAtUnix: revertAt.Unix(), Warnings: warnings}, nil
}

func (s *Security) SecurityConfirm(ctx context.Context, _ *emptypb.Empty) (*janusv1beta1.SecurityConfirmResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	if err := m.Confirm(ConnOpened(ctx)); err != nil {
		return nil, securityError(err)
	}
	return &janusv1beta1.SecurityConfirmResponse{}, nil
}

func (s *Security) SecurityDecisions(_ context.Context, req *janusv1beta1.SecurityDecisionsRequest) (*janusv1beta1.SecurityDecisionsResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	var addr netip.Addr
	if c := req.GetContains(); c != "" {
		if addr, err = netip.ParseAddr(c); err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "%q isn't an address", c)
		}
	}
	ds, total := m.Decisions(addr, securityAction(req.GetAction()), int(req.GetLimit()))
	hosts := m.Status().Counters.Hosts
	resp := &janusv1beta1.SecurityDecisionsResponse{Total: uint32(total)}
	for _, d := range ds {
		var hits uint64
		if d.Target.IsSingleIP() {
			hits = hosts[d.Target.Addr()]
		}
		resp.Decisions = append(resp.Decisions, securityDecision(d, hits))
	}
	return resp, nil
}

// peerNetAddr is the address the call came from - the Controller's when it
// relays an operator's.
func peerNetAddr(ctx context.Context) netip.Addr {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return netip.Addr{}
	}
	if tcp, ok := p.Addr.(*net.TCPAddr); ok {
		a, _ := netip.AddrFromSlice(tcp.IP)
		return a.Unmap()
	}
	return netip.Addr{}
}

func (s *Security) SecurityDecide(ctx context.Context, req *janusv1beta1.SecurityDecideRequest) (*janusv1beta1.SecurityDecideResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	action := securityAction(req.GetAction())
	if action != security.ActionBlock && action != security.ActionAllow {
		return nil, status.Error(codes.InvalidArgument, "action: SECURITY_ACTION_BLOCK or SECURITY_ACTION_ALLOW")
	}
	origin, by := security.OriginOperator, callerName(ctx)
	if from := req.GetSharedBy(); from != "" {
		// Another node's decision, passed on: said so, and by whom.
		origin, by = security.OriginFleet, from
	}
	ds, err := m.Decide(security.DecideRequest{
		Targets: req.GetTargets(), Action: action, Duration: time.Duration(req.GetDurationSeconds()) * time.Second,
		Cause: req.GetCause(), Note: req.GetNote(), Force: req.GetForce(),
		Origin: origin, By: by, Caller: peerNetAddr(ctx),
	})
	if err != nil {
		return nil, securityError(err)
	}
	resp := &janusv1beta1.SecurityDecideResponse{}
	for _, d := range ds {
		resp.Decisions = append(resp.Decisions, securityDecision(d, 0))
	}
	return resp, nil
}

func (s *Security) SecurityRevoke(ctx context.Context, req *janusv1beta1.SecurityRevokeRequest) (*janusv1beta1.SecurityRevokeResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	n, err := m.Revoke(req.GetTargets(), callerName(ctx))
	if err != nil {
		return nil, securityError(err)
	}
	return &janusv1beta1.SecurityRevokeResponse{Revoked: uint32(n)}, nil
}

func (s *Security) SecurityExplain(_ context.Context, req *janusv1beta1.SecurityExplainRequest) (*janusv1beta1.SecurityExplainResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddr(req.GetAddress())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%q isn't an address", req.GetAddress())
	}
	e, err := m.Explain(addr)
	if err != nil {
		return nil, securityError(err)
	}
	resp := &janusv1beta1.SecurityExplainResponse{
		Address: e.Addr.String(), Verdict: securityActions[e.Verdict], Reason: e.Reason,
		Lists: e.Lists, Countries: e.Countries, Score: e.Score, Recent: securityHits(e.Recent),
	}
	for _, d := range e.Decisions {
		resp.Decisions = append(resp.Decisions, securityDecision(d, 0))
	}
	return resp, nil
}

func (s *Security) SecurityReport(ctx context.Context, req *janusv1beta1.SecurityReportRequest) (*janusv1beta1.SecurityReportResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddr(req.GetAddress())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%q isn't an address", req.GetAddress())
	}
	score, blocked, err := m.Report(addr, req.GetCause(), int(req.GetWeight()), req.GetNote(), cmp.Or(callerName(ctx), "report"))
	if err != nil {
		return nil, securityError(err)
	}
	return &janusv1beta1.SecurityReportResponse{Score: uint32(score), Blocked: blocked}, nil
}

func (s *Security) SecurityFingerprints(_ context.Context, req *janusv1beta1.SecurityFingerprintsRequest) (*janusv1beta1.SecurityFingerprintsResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	fps, tracked, err := m.Fingerprints(int(req.GetLimit()))
	if err != nil {
		return nil, securityError(err)
	}
	resp := &janusv1beta1.SecurityFingerprintsResponse{Tracked: tracked}
	for _, f := range fps {
		p := &janusv1beta1.SecurityFingerprint{Fingerprint: f.Key, Seen: f.Seen, Rate: f.Rate, Refused: f.Refused}
		if d := f.Decision; d != nil {
			p.Note, p.By, p.SinceUnix, p.UntilUnix = d.Note, d.By, unixOrZero(d.Since), unixOrZero(d.Until)
		}
		resp.Fingerprints = append(resp.Fingerprints, p)
	}
	return resp, nil
}

func (s *Security) SecurityFingerprintDecide(ctx context.Context, req *janusv1beta1.SecurityFingerprintDecideRequest) (*janusv1beta1.SecurityFingerprintDecideResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	err = m.DecideFingerprint(req.GetFingerprint(), req.GetRefuse(), time.Duration(req.GetDurationSeconds())*time.Second, req.GetNote(), callerName(ctx))
	if err != nil {
		return nil, securityError(err)
	}
	return &janusv1beta1.SecurityFingerprintDecideResponse{}, nil
}

func (s *Security) SecurityListRefresh(_ context.Context, req *janusv1beta1.SecurityListRefreshRequest) (*janusv1beta1.SecurityListRefreshResponse, error) {
	m, err := s.manager()
	if err != nil {
		return nil, err
	}
	if err := m.RefreshList(req.GetName()); err != nil {
		return nil, securityError(err)
	}
	return &janusv1beta1.SecurityListRefreshResponse{}, nil
}

// SecurityListPut pipes the list to the daemon as it comes: janusd holds
// none of it, and reads none of it.
func (s *Security) SecurityListPut(stream janusv1beta1.SecurityService_SecurityListPutServer) error {
	m, err := s.manager()
	if err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return status.Error(codes.InvalidArgument, "no list named")
		}
		return err
	}
	if len(first.GetError()) > 1000 {
		return status.Error(codes.InvalidArgument, "error: 1000 bytes at most")
	}
	r, w := io.Pipe()
	go func() {
		msg, err := first, error(nil)
		for err == nil {
			if _, err = w.Write(msg.GetData()); err == nil {
				msg, err = stream.Recv()
			}
		}
		if errors.Is(err, io.EOF) {
			err = nil // the whole list came
		}
		_ = w.CloseWithError(err)
	}()
	l, err := m.PutList(first.GetName(), first.GetUrl(), first.GetError(), r)
	_ = r.Close() // whoever still writes stops
	if err != nil {
		return securityError(err)
	}
	return stream.SendAndClose(&janusv1beta1.SecurityListPutResponse{Entries: uint32(l.Entries), Skipped: uint32(l.Skipped)})
}
