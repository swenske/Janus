package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/redact"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
	pb "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/haproxy"
)

// ProposeRPCs are every RPC a proposal may make: none critical
// (cmd/janusctl/effects.go) - no reboot, upgrade, trust, state or
// cluster call is ever proposed.
var ProposeRPCs = []string{
	pb.ClusterService_ClusterGet_FullMethodName,
	pb.HAProxyService_GetConfig_FullMethodName,
	pb.HAProxyService_ValidateConfig_FullMethodName,
	pb.HAProxyService_ApplyConfig_FullMethodName,
	pb.HAProxyService_ServerSetState_FullMethodName,
	pb.SystemService_SysctlList_FullMethodName,
	pb.SystemService_SysctlApply_FullMethodName,
	pb.SystemService_SysctlConfirm_FullMethodName,
	pb.SystemService_SysctlCancel_FullMethodName,
	pb.SystemService_Probe_FullMethodName,
	// propose_capture's: approved by an admin, its packets summarized.
	pb.SystemService_PacketCapture_FullMethodName,
}

// nodeStep is one node call within a proposal's tool: its own timeout,
// the tool's own being the decision's wait.
func nodeStep(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, Timeout)
}

const reasonProp = `"reason":{"type":"string","description":"Why, in a sentence or two the user reads on the proposal's card."}`

func proposer(env Env) (Proposer, error) {
	p, ok := env.(Proposer)
	if !ok {
		return nil, errors.New("proposals aren't available here")
	}
	return p, nil
}

// Outcome is what the assistant is told of a proposal it made.
func Outcome(p proposals.Proposal) string {
	switch p.State {
	case proposals.Applied:
		out := "Approved by the user and applied: " + p.Result
		if t := p.Trial; t != nil {
			switch t.Settled {
			case "confirmed":
				out += ". Then confirmed by the user: it stays."
			case "undone":
				out += ". Then undone by the user: the previous values are back."
			default:
				out += fmt.Sprintf(". It stays only if the user confirms it on its card before %s UTC; otherwise the node puts the previous values back by itself.", t.RevertAt.UTC().Format("15:04"))
			}
		}
		return out
	case proposals.Failed:
		return "Approved by the user, but not applied: " + p.Result
	case proposals.Rejected:
		return "The user rejected it: nothing was changed. Don't propose it again unless asked."
	case proposals.Pending:
		// An MCP client's: nobody waits in a turn.
		return fmt.Sprintf("Proposed as %s: it waits for the user's decision on the Controller (the Assistant panel) until %s UTC; nothing changes until then. "+
			"proposal_status with this ID says what became of it.", p.ID, p.Expires.UTC().Format("15:04"))
	default:
		return "No decision (" + p.Result + "): nothing was changed."
	}
}

func init() {
	register(&Tool{
		Name: "propose_haproxy_config",
		Description: "Propose a change to a node's haproxy.cfg; the user approves or rejects it, then you get the outcome. " +
			"Each edit replaces `old` - an exact quote of haproxy_config's text without its line numbers, unique in the file - with `new`. " +
			"Read haproxy_config first. Lines with [redacted]/<redacted> hold secrets: they can't be changed, nor can a new secret be written. " +
			"The node checks it (haproxy -c) before the user sees it; applied only if haproxy.cfg hasn't changed since, with a seamless reload.",
		Effect: Action, RPCs: []string{pb.ClusterService_ClusterGet_FullMethodName, pb.HAProxyService_GetConfig_FullMethodName, pb.HAProxyService_ValidateConfig_FullMethodName, pb.HAProxyService_ApplyConfig_FullMethodName},
		Schema: schema(nodeProp+`,"edits":{"type":"array","minItems":1,"maxItems":20,"items":{"type":"object","additionalProperties":false,"required":["old","new"],`+
			`"properties":{"old":{"type":"string"},"new":{"type":"string"}}}},`+reasonProp, "node", "edits", "reason"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node   string
				Edits  []proposals.Edit
				Reason string
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			pr, err := proposer(env)
			if err != nil {
				return "", err
			}
			n, u, err := env.Change(a.Node)
			if err != nil {
				return "", err
			}
			// A cluster that manages haproxy.cfg locks it: the node would
			// refuse it from anyone but the cluster's own calls.
			var info *pb.ClusterInfo
			sctx, cancel := nodeStep(ctx)
			err = doNode(sctx, n, u, pb.ClusterService_ClusterGet_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				var err error
				info, err = clu(cc).ClusterGet(ctx, empty)
				return err
			})
			cancel()
			if err != nil && status.Code(err) != codes.Unimplemented {
				return "", err
			}
			if info.GetMember() && slices.Contains(info.GetManaged(), "haproxy") {
				return "", fmt.Errorf("%s belongs to cluster %s, which manages its haproxy.cfg: say what to change in the cluster's version (Clusters page) instead", n.Name, info.GetName())
			}
			// The real file, read as the user: one who may change it gets
			// it whole.
			var real []byte
			var base string
			sctx, cancel = nodeStep(ctx)
			err = doNode(sctx, n, u, pb.HAProxyService_GetConfig_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				r, err := hap(cc).GetConfig(ctx, empty)
				if r.GetRedacted() {
					return errors.New("the node gave the configuration masked: the user may not change it")
				}
				real, base = r.GetConfig(), r.GetSha256()
				return err
			})
			cancel()
			if err != nil {
				return "", err
			}
			env.Learn(redact.ConfigSecrets(real, haproxy.RedactConfig(real))...)
			next, err := proposals.ApplyEdits(real, a.Edits)
			if err != nil {
				return "", err
			}
			// Checked by the node before anyone sees it: the assistant fixes
			// what HAProxy refuses.
			var check *pb.ValidateConfigResponse
			sctx, cancel = nodeStep(ctx)
			err = doNode(sctx, n, u, pb.HAProxyService_ValidateConfig_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				var err error
				check, err = hap(cc).ValidateConfig(ctx, &pb.ValidateConfigRequest{Config: next})
				return err
			})
			cancel()
			if err != nil {
				return "", err
			}
			if !check.GetValid() {
				return "", fmt.Errorf("HAProxy refuses the new configuration (haproxy -c on %s): %s", n.Name, strings.Join(check.GetErrors(), "; "))
			}
			diff := proposals.Diff(string(haproxy.RedactConfig(real)), string(haproxy.RedactConfig(next)), 3)
			if diff == "" {
				return "", errors.New("these edits change nothing")
			}
			added, removed := proposals.Counts(diff)
			var written strings.Builder
			for _, e := range a.Edits {
				written.WriteString(e.New + "\n")
			}
			p := proposals.Proposal{
				Kind: "haproxy_config", Node: n.ID, NodeName: n.Name,
				Title:  fmt.Sprintf("Change haproxy.cfg on %s (+%d -%d lines)", n.Name, added, removed),
				Change: diff, Why: a.Reason,
				Notes: []string{
					"Checked by haproxy -c on the node.",
					"Applied only if haproxy.cfg hasn't changed since it was read; HAProxy reloads without dropping connections.",
					"To undo: HAProxy › Configuration › History keeps the version before it.",
				},
			}
			for _, w := range check.GetWarnings() {
				p.Notes = append(p.Notes, "Warning: "+w+".")
			}
			apply := func(ctx context.Context, u nodeproxy.User) (string, error) {
				return applyConfig(ctx, n, u, next, base)
			}
			out, err := pr.Propose(ctx, p, apply, written.String())
			if err != nil {
				return "", err
			}
			return Outcome(out), nil
		},
	})

	register(&Tool{
		Name: "propose_server_state",
		Description: "Propose setting a backend server's state on a node - ready, drain (no new connections) or maint - at runtime; " +
			"the user approves or rejects it, then you get the outcome. It lasts until HAProxy's next reload: haproxy.cfg isn't changed.",
		Effect: Action, RPCs: []string{pb.HAProxyService_ServerSetState_FullMethodName},
		Schema: schema(nodeProp+`,"backend":{"type":"string"},"server":{"type":"string"},"state":{"type":"string","enum":["ready","drain","maint"]},`+reasonProp,
			"node", "backend", "server", "state", "reason"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct{ Node, Backend, Server, State, Reason string }
			if err := decode(in, &a); err != nil {
				return "", err
			}
			st, ok := map[string]pb.ServerSetStateRequest_State{
				"ready": pb.ServerSetStateRequest_STATE_READY,
				"drain": pb.ServerSetStateRequest_STATE_DRAIN,
				"maint": pb.ServerSetStateRequest_STATE_MAINT,
			}[a.State]
			if !ok || a.Backend == "" || a.Server == "" {
				return "", fmt.Errorf("%w: backend, server and a state among ready, drain, maint", ErrInput)
			}
			pr, err := proposer(env)
			if err != nil {
				return "", err
			}
			n, _, err := env.Change(a.Node)
			if err != nil {
				return "", err
			}
			p := proposals.Proposal{
				Kind: "server_state", Node: n.ID, NodeName: n.Name,
				Title:  fmt.Sprintf("Set %s/%s to %s on %s", a.Backend, a.Server, a.State, n.Name),
				Change: fmt.Sprintf("backend %s, server %s: %s", a.Backend, a.Server, a.State),
				Why:    a.Reason,
				Notes: []string{
					"At runtime: lasts until HAProxy's next reload or restart - haproxy.cfg isn't changed.",
					"To undo: set it back to ready (HAProxy › Backends).",
				},
			}
			apply := func(ctx context.Context, u nodeproxy.User) (string, error) {
				err := doNode(ctx, n, u, pb.HAProxyService_ServerSetState_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
					_, err := hap(cc).ServerSetState(ctx, &pb.ServerSetStateRequest{Backend: a.Backend, Server: a.Server, State: st})
					return err
				})
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("%s/%s is %s on %s", a.Backend, a.Server, a.State, n.Name), nil
			}
			out, err := pr.Propose(ctx, p, apply, a.Backend+" "+a.Server)
			if err != nil {
				return "", err
			}
			return Outcome(out), nil
		},
	})
}

// applyConfig applies cfg over base as u: compared just before (a node
// from before expected_sha256 would apply anyway), then by the node
// under its apply lock.
func applyConfig(ctx context.Context, n *store.Node, u nodeproxy.User, cfg []byte, base string) (string, error) {
	var now string
	err := doNode(ctx, n, u, pb.HAProxyService_GetConfig_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
		r, err := hap(cc).GetConfig(ctx, empty)
		now = r.GetSha256()
		return err
	})
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(now, base) {
		return "", errors.New("haproxy.cfg changed since the proposal: not applied - read it again")
	}
	var last *pb.ApplyConfigResponse
	err = doNode(ctx, n, u, pb.HAProxyService_ApplyConfig_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
		stream, err := hap(cc).ApplyConfig(ctx, &pb.ApplyConfigRequest{Config: cfg, ExpectedSha256: base})
		if err != nil {
			return err
		}
		for {
			r, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			last = r
		}
	})
	if err != nil {
		return "", err
	}
	if last == nil || !last.GetAccepted() {
		return "", fmt.Errorf("HAProxy didn't take it: %s", last.GetMessage())
	}
	msg := "haproxy.cfg applied on " + n.Name + ", HAProxy reloaded"
	if !last.GetBaseChecked() {
		msg += " (this node doesn't compare the configuration itself: compared just before)"
	}
	return msg, nil
}
