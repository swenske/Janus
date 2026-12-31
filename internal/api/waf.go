package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/waf"
)

// The waf extension's calls (docs/guide/waf-extension.md), part of
// HAProxyService as Let's Encrypt's are: what they change is how HAProxy
// treats requests.

func (h *HAProxy) waf() (*waf.Manager, error) {
	if h.WAF == nil || !h.WAF.Available() {
		return nil, status.Error(codes.FailedPrecondition, waf.ErrNotAvailable.Error())
	}
	return h.WAF, nil
}

func (h *HAProxy) WAFStatus(_ context.Context, _ *emptypb.Empty) (*janusv1beta1.WAFStatusResponse, error) {
	if h.WAF == nil || !h.WAF.Available() {
		return &janusv1beta1.WAFStatusResponse{State: janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED}, nil
	}
	st, err := h.WAF.Status()
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	resp := &janusv1beta1.WAFStatusResponse{
		State: janusv1beta1.ModuleState_MODULE_STATE_STOPPED, Mode: st.Mode, Configured: st.Configured,
		EngineVersion: st.EngineVersion, RulesVersion: st.RulesVersion, Reached: st.Reached,
		Inspected: st.Inspected, OnError: st.OnError,
		ProtectedFrontends: st.Protected, UnprotectedFrontends: st.Unprotected,
		FrontendLines: waf.FrontendLines(h.WAF.HAProxyDir),
	}
	if st.Mode != waf.ModeOff {
		if st.Service.State == "running" {
			resp.State = janusv1beta1.ModuleState_MODULE_STATE_RUNNING
		} else {
			// A policy that inspects, and no engine to do it.
			resp.State = janusv1beta1.ModuleState_MODULE_STATE_ERROR
			resp.Error = "the engine is " + st.Service.State
			if st.Service.LastError != "" {
				resp.Error += ": " + st.Service.LastError
			}
		}
	}
	return resp, nil
}

func (h *HAProxy) WAFGetPolicy(_ context.Context, _ *emptypb.Empty) (*janusv1beta1.WAFGetPolicyResponse, error) {
	m, err := h.waf()
	if err != nil {
		return nil, err
	}
	doc, isDefault, err := m.Policy()
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &janusv1beta1.WAFGetPolicyResponse{Policy: doc, IsDefault: isDefault}, nil
}

func (h *HAProxy) WAFApplyPolicy(ctx context.Context, req *janusv1beta1.WAFApplyPolicyRequest) (*janusv1beta1.WAFApplyPolicyResponse, error) {
	m, err := h.waf()
	if err != nil {
		return nil, err
	}
	var errs, warnings []string
	if req.GetValidateOnly() {
		errs, warnings, err = m.Check(req.GetPolicy())
	} else {
		errs, warnings, err = m.Apply(req.GetPolicy(), callerName(ctx))
	}
	switch {
	case errors.Is(err, waf.ErrInvalid):
		return &janusv1beta1.WAFApplyPolicyResponse{Errors: errs}, nil
	case err != nil:
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &janusv1beta1.WAFApplyPolicyResponse{Accepted: true, Warnings: warnings}, nil
}
