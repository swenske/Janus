package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/nodecall"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
)

// SysctlTrial is how long a proposed kernel parameter change stays on
// trial before the node puts the previous values back by itself.
const SysctlTrial = 10 * time.Minute

// SysctlFollower is the Env of a Controller whose auto-scaling may make a
// node's kernel parameters follow its memory: those are its, never
// proposed.
type SysctlFollower interface {
	SysctlFollowed(nodeID string) bool
}

// confirmSysctl confirms node's trial over a connection opened now (a
// fake node's in tests); freshNode checks the user first.
var (
	confirmSysctl = nodeproxy.SysctlConfirm
	freshNode     = nodecall.Fresh
)

func init() {
	register(&Tool{
		Name: "propose_sysctl",
		Description: "Propose changing tunable kernel parameters on a node - node_sysctl lists them, their bounds, what they do to HAProxy and the values janusd suggests. " +
			"The user approves, then they're applied on trial: they stay only if the user confirms them on the proposal's card within 10 minutes, " +
			"otherwise the node puts the previous values back by itself. HAProxy reloads, without dropping connections, when a parameter it reads at its listeners' opening changes. " +
			"Admins only; not while another trial runs on the node.",
		Effect: Action,
		RPCs: []string{pb.SystemService_SysctlList_FullMethodName, pb.SystemService_SysctlApply_FullMethodName,
			pb.SystemService_SysctlConfirm_FullMethodName, pb.SystemService_SysctlCancel_FullMethodName},
		Schema: schema(nodeProp+`,"changes":{"type":"array","minItems":1,"maxItems":10,"items":{"type":"object","additionalProperties":false,"required":["name"],`+
			`"properties":{"name":{"type":"string","description":"As node_sysctl names it: net.core.somaxconn."},`+
			`"value":{"type":"string","description":"The new value, written as node_sysctl shows values."},`+
			`"to_default":{"type":"boolean","description":"Back to Janus's default; value ignored."}}}},`+reasonProp, "node", "changes", "reason"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node    string
				Changes []struct {
					Name      string
					Value     string
					ToDefault bool `json:"to_default"`
				}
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
			for _, m := range []string{pb.SystemService_SysctlApply_FullMethodName, pb.SystemService_SysctlConfirm_FullMethodName} {
				if !u.Allows(m) {
					return "", fmt.Errorf("the user may not change %s's kernel parameters (an admin's, in the system domain): say what to change instead", n.Name)
				}
			}
			var list *pb.SysctlListResponse
			sctx, cancel := nodeStep(ctx)
			err = doNode(sctx, n, u, pb.SystemService_SysctlList_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				var err error
				list, err = sys(cc).SysctlList(ctx, empty)
				return err
			})
			cancel()
			if err != nil {
				return "", err
			}
			if !list.GetManaged() {
				return "", fmt.Errorf("%s doesn't manage its kernel parameters (not a Janus node)", n.Name)
			}
			if tr := list.GetTrial(); tr != nil {
				return "", fmt.Errorf("a trial already runs on %s (by %s, until %s UTC): it must be confirmed or undone first, on System › Sysctl",
					n.Name, tr.GetActor().GetName(), time.Unix(tr.GetRevertAtUnix(), 0).UTC().Format("15:04"))
			}
			params := map[string]*pb.SysctlParameter{}
			for _, p := range list.GetParameters() {
				params[p.GetName()] = p
			}
			f, _ := env.(SysctlFollower)
			followed := f != nil && f.SysctlFollowed(n.ID)
			req := &pb.SysctlApplyRequest{ReloadHaproxy: true}
			var change, written strings.Builder
			seen := map[string]bool{}
			for _, c := range a.Changes {
				p := params[c.Name]
				switch {
				case p == nil:
					return "", fmt.Errorf("%w: %s isn't one of %s's parameters (node_sysctl lists them)", ErrInput, c.Name, n.Name)
				case seen[c.Name]:
					return "", fmt.Errorf("%w: %s given twice", ErrInput, c.Name)
				case !c.ToDefault && strings.TrimSpace(c.Value) == "":
					return "", fmt.Errorf("%w: %s: a value, or to_default", ErrInput, c.Name)
				case followed && strings.HasSuffix(p.GetRecommendation().GetRuleId(), ".follow_memory"):
					return "", fmt.Errorf("%s follows %s's memory through auto-scaling: leave it to it, or turn that off on the machine first", c.Name, n.Name)
				}
				seen[c.Name] = true
				to := strings.TrimSpace(c.Value)
				if c.ToDefault {
					to = p.GetDefaultValue() + " (Janus's default)"
				}
				req.Changes = append(req.Changes, &pb.SysctlChangeRequest{Name: c.Name, Value: strings.TrimSpace(c.Value), ToDefault: c.ToDefault})
				fmt.Fprintf(&change, "- %s = %s\n+ %s = %s\n", c.Name, p.GetValue(), c.Name, to)
				written.WriteString(c.Value + "\n")
			}
			// Checked by the node - bounds, its state - before anyone sees it.
			check := &pb.SysctlApplyRequest{Changes: req.Changes, ReloadHaproxy: true, ValidateOnly: true}
			var vr *pb.SysctlApplyResponse
			sctx, cancel = nodeStep(ctx)
			err = doNode(sctx, n, u, pb.SystemService_SysctlApply_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				var err error
				vr, err = sys(cc).SysctlApply(ctx, check)
				return err
			})
			cancel()
			if err != nil {
				return "", err
			}
			if !vr.GetAccepted() {
				return "", fmt.Errorf("%s refuses it: %s", n.Name, fieldErrors(vr.GetErrors()))
			}
			if len(vr.GetChanges()) == 0 {
				return "", errors.New("these values are the ones in place: nothing would change")
			}
			p := proposals.Proposal{
				Kind: "sysctl", Node: n.ID, NodeName: n.Name,
				Title:  fmt.Sprintf("Change %s on %s", plural(len(req.Changes), "kernel parameter"), n.Name),
				Change: change.String(), Why: a.Reason,
				Notes: []string{
					"Checked by the node: the parameters' bounds and its state.",
					fmt.Sprintf("Applied on trial for %d minutes: it stays only if you confirm it on this card (or System › Sysctl), otherwise the node puts the previous values back by itself.", int(SysctlTrial.Minutes())),
					"HAProxy reloads without dropping connections when a parameter it reads at its listeners' opening changes - and again if they go back.",
					"Once confirmed, every boot applies them; System › Sysctl › History says who changed what.",
				},
			}
			apply := func(ctx context.Context, u nodeproxy.User) (string, error) {
				return applySysctl(ctx, n, u, req)
			}
			out, err := pr.Propose(ctx, p, apply, written.String())
			if err != nil {
				return "", err
			}
			return Outcome(out), nil
		},
	})
}

// applySysctl puts req on trial on n as u, and tells the board how to
// confirm or undo it - only the trial it started.
func applySysctl(ctx context.Context, n *store.Node, u nodeproxy.User, req *pb.SysctlApplyRequest) (string, error) {
	req.ConfirmTimeoutSeconds = uint32(SysctlTrial.Seconds())
	var r *pb.SysctlApplyResponse
	err := doNode(ctx, n, u, pb.SystemService_SysctlApply_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
		var err error
		r, err = sys(cc).SysctlApply(ctx, req)
		return err
	})
	if err != nil {
		return "", err
	}
	if !r.GetAccepted() || r.GetTrial() == nil {
		return "", fmt.Errorf("%s refused it: %s", n.Name, fieldErrors(r.GetErrors()))
	}
	started := r.GetTrial().GetStartedUnix()
	revert := time.Unix(r.GetTrial().GetRevertAtUnix(), 0).UTC()
	proposals.OnTrial(ctx, revert, func(ctx context.Context, u nodeproxy.User, confirm bool) (string, error) {
		return settleSysctl(ctx, n, u, started, confirm)
	})
	msg := fmt.Sprintf("on trial on %s until %s UTC", n.Name, revert.Format("15:04"))
	if r.GetTrial().GetHaproxyReloaded() {
		msg += ", HAProxy reloaded"
	}
	return msg, nil
}

// settleSysctl confirms or undoes n's trial as u, if it's still the one
// started at started: confirming someone else's would save their values.
func settleSysctl(ctx context.Context, n *store.Node, u nodeproxy.User, started int64, confirm bool) (string, error) {
	var list *pb.SysctlListResponse
	sctx, cancel := nodeStep(ctx)
	err := doNode(sctx, n, u, pb.SystemService_SysctlList_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
		var err error
		list, err = sys(cc).SysctlList(ctx, empty)
		return err
	})
	cancel()
	if err != nil {
		return "", err
	}
	switch tr := list.GetTrial(); {
	case tr == nil:
		return "", fmt.Errorf("no trial runs on %s any more: confirmed or undone elsewhere, or its time ran out (System › Sysctl › History)", n.Name)
	case tr.GetStartedUnix() != started:
		return "", fmt.Errorf("the trial on %s changed since (another change joined it): confirm or undo it on System › Sysctl", n.Name)
	}
	sctx, cancel = nodeStep(ctx)
	defer cancel()
	if confirm {
		err = freshNode(sctx, u, pb.SystemService_SysctlConfirm_FullMethodName, func(ctx context.Context) error {
			return confirmSysctl(ctx, n)
		})
		if err != nil {
			return "", err
		}
		return "confirmed on " + n.Name + ": saved, every boot applies them", nil
	}
	err = doNode(sctx, n, u, pb.SystemService_SysctlCancel_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
		_, err := sys(cc).SysctlCancel(ctx, empty)
		return err
	})
	if err != nil {
		return "", err
	}
	return "undone on " + n.Name + ": the previous values are back", nil
}

func fieldErrors(errs []*pb.SysctlFieldError) string {
	var out []string
	for _, e := range errs {
		if e.GetName() != "" {
			out = append(out, e.GetName()+": "+e.GetMessage())
		} else {
			out = append(out, e.GetMessage())
		}
	}
	if len(out) == 0 {
		return "no reason given"
	}
	return strings.Join(out, "; ")
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
