package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/waf"
)

// janusctl haproxy waf: the waf extension (docs/guide/waf-extension.md).
func runWAF(conn *grpc.ClientConn, args []string) {
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	client := janusv1beta1.NewHAProxyServiceClient(conn)
	c, cancel := ctx()
	defer cancel()
	switch args[0] {
	case "status":
		st, err := client.WAFStatus(c, &emptypb.Empty{})
		check("WAFStatus", err)
		fmt.Println("State:      ", strings.ToLower(strings.TrimPrefix(st.GetState().String(), "MODULE_STATE_")))
		if st.GetState() == janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED {
			return
		}
		fmt.Println("Mode:       ", st.GetMode())
		fmt.Println("Saved:      ", map[bool]string{true: "yes", false: "no - nothing is inspected"}[st.GetConfigured()])
		if st.GetError() != "" {
			fmt.Println("Error:      ", st.GetError())
		}
		if v := st.GetEngineVersion(); v != "" {
			fmt.Printf("Engine:      coraza-spoa %s, OWASP Core Rule Set %s\n", v, or(st.GetRulesVersion(), "?"))
		}
		if st.GetMode() != "off" {
			fmt.Println("Inspected:  ", st.GetInspected())
			fmt.Println("On error:   ", map[string]string{"pass": "pass - a request the engine doesn't judge goes on", "deny": "deny - a request the engine doesn't judge is refused (503)"}[st.GetOnError()])
			fmt.Println("Reached:    ", map[string]string{"up": "yes - HAProxy reaches the engine", "down": "no - HAProxy doesn't reach the engine", "": "HAProxy doesn't say"}[st.GetReached()])
		}
		if st.GetRuleMatches()+st.GetRefusedRequests()+st.GetDetectedRequests() > 0 {
			fmt.Printf("Matched:     %d rule matches, %d requests refused, %d over the threshold in detect mode - since the node's daemon started (janusctl haproxy waf matches)\n",
				st.GetRuleMatches(), st.GetRefusedRequests(), st.GetDetectedRequests())
		}
		if n := st.GetUnjudgedRequests(); n > 0 {
			fmt.Printf("Not judged:  %d inspected requests since the node's daemon started - %s\n", n, wafUnjudged(st.GetOnError()))
		}
		if p := st.GetProtectedFrontends(); len(p) > 0 {
			fmt.Println("Frontends:   with the waf's lines:", strings.Join(p, ", "))
		}
		if u := st.GetUnprotectedFrontends(); len(u) > 0 {
			fmt.Println("             without them (nothing they serve is inspected):", strings.Join(u, ", "))
		}
		if o := st.GetOutdatedFrontends(); len(o) > 0 {
			fmt.Println("             with an earlier release's lines - what happens there is in no count, take them again (janusctl haproxy waf lines):", strings.Join(o, ", "))
		}
	case "lines":
		st, err := client.WAFStatus(c, &emptypb.Empty{})
		check("WAFStatus", err)
		if st.GetState() == janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED {
			log.Fatal("janusctl haproxy waf: the waf extension isn't in this node's image")
		}
		fmt.Println(st.GetFrontendLines())
	case "get":
		resp, err := client.WAFGetPolicy(c, &emptypb.Empty{})
		check("WAFGetPolicy", err)
		if resp.GetIsDefault() {
			fmt.Fprintln(os.Stderr, "no policy is saved: nothing is inspected")
			return
		}
		os.Stdout.Write(resp.GetPolicy())
	case "check", "apply":
		if len(args) != 2 {
			fmt.Fprintf(os.Stderr, "usage: janusctl haproxy waf %s FILE\n", args[0])
			os.Exit(2)
		}
		doc, err := os.ReadFile(args[1])
		check(args[1], err)
		if len(strings.TrimSpace(string(doc))) == 0 {
			log.Fatalf("janusctl haproxy waf: %s is empty - janusctl haproxy waf remove takes the policy away", args[1])
		}
		resp, err := client.WAFApplyPolicy(c, &janusv1beta1.WAFApplyPolicyRequest{Policy: doc, ValidateOnly: args[0] == "check"})
		check("WAFApplyPolicy", err)
		wafAnswer(resp, map[string]string{"check": "the policy is valid", "apply": "the policy is applied"}[args[0]])
	case "remove":
		resp, err := client.WAFApplyPolicy(c, &janusv1beta1.WAFApplyPolicyRequest{})
		check("WAFApplyPolicy", err)
		wafAnswer(resp, "no policy any more: nothing is inspected")
	case "matches":
		fs := flag.NewFlagSet("haproxy waf matches", flag.ExitOnError)
		rules := fs.Bool("rules", false, "the rules that found something, the one that matched most first")
		rule := fs.Int("rule", 0, "only the requests this rule matched")
		limit := fs.Uint("limit", 0, "how many matches to ask the node for (default 200)")
		_ = fs.Parse(args[1:])
		resp, err := client.WAFMatches(c, &janusv1beta1.WAFMatchesRequest{Limit: uint32(min(*limit, 1<<20))}) //nolint:gosec // G115: capped just before
		check("WAFMatches", err)
		st, err := client.WAFStatus(c, &emptypb.Empty{})
		check("WAFStatus", err)
		wafMatches(os.Stdout, resp, st, *rules, *rule)
	default:
		usage()
		os.Exit(2)
	}
}

// wafMatches prints what the engine matched: by request, the newest
// first - who asked, what became of it, what, then the rules that found
// something - or, with rules, the rules ranked by how often they
// matched. A line says where the policy last changed: what is under it
// was judged by the one before.
func wafMatches(w io.Writer, resp *janusv1beta1.WAFMatchesResponse, st *janusv1beta1.WAFStatusResponse, rules bool, only int) {
	matches := make([]waf.Match, 0, len(resp.GetMatches()))
	for _, m := range resp.GetMatches() {
		x := waf.Match{
			Client: m.GetClient(), URI: m.GetUri(), Rule: int(m.GetRule()), Message: m.GetMessage(), Data: m.GetData(),
			Severity: m.GetSeverity(), From: m.GetFrom(), Request: m.GetRequest(), Blocking: m.GetBlocking(),
		}
		if at := m.GetAtUnix(); at > 0 {
			x.At = time.Unix(at, 0)
		}
		matches = append(matches, x)
	}
	requests := waf.Requests(matches)
	if only != 0 {
		kept := requests[:0]
		for _, r := range requests {
			if slices.ContainsFunc(r.Rules, func(x waf.Match) bool { return x.Rule == only }) {
				kept = append(kept, r)
			}
		}
		requests = kept
	}
	if len(requests) == 0 {
		switch {
		case only != 0:
			fmt.Fprintf(os.Stderr, "rule %d matched nothing among the engine's last matches\n", only)
		case !st.GetConfigured() || st.GetMode() == "off":
			fmt.Fprintln(os.Stderr, "nothing matched: no policy inspects anything (janusctl haproxy waf status)")
		default:
			fmt.Fprintln(os.Stderr, "nothing matched since the node's daemon started")
		}
		return
	}
	if rules {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "RULE\tMATCHES\tREQUESTS\tOVER THE THRESHOLD\tADDS\tWHAT IT FOUND")
		for _, r := range waf.RankRules(requests) {
			adds := "-"
			switch r.Kind {
			case waf.KindOwn:
				adds = "the policy's own"
			case waf.KindEngine:
				adds = "the engine's own"
			default:
				if n := wafSeverityScore[r.Severity]; n > 0 {
					adds = fmt.Sprintf("%d (%s)", n, r.Severity)
				}
			}
			fmt.Fprintf(tw, "%d\t%d\t%d\t%d\t%s\t%s\n", r.Rule, r.Matches, r.Requests, r.Over, adds, r.Message)
		}
		_ = tw.Flush()
	} else {
		changed := st.GetPolicyChangedUnix()
		said := false
		for _, r := range requests {
			if changed > 0 && !said && r.At.Unix() < changed {
				said = true
				fmt.Fprintf(w, "--- the policy changed here (%s): what follows was judged by the one before ---\n", time.Unix(changed, 0).Format("2006-01-02 15:04:05"))
			}
			verdict := r.Verdict
			if r.Score >= 0 {
				verdict += fmt.Sprintf(" · score %d", r.Score)
				if r.Verdict == waf.VerdictUnder && r.Threshold >= 0 {
					verdict += fmt.Sprintf(" of %d", r.Threshold)
				}
			}
			fmt.Fprintf(w, "%s  %s  %s  %s\n", r.At.Format("2006-01-02 15:04:05"), r.Client, verdict, r.URI)
			for _, x := range r.Rules {
				what := x.Message
				if x.Severity != "" {
					what += " (" + x.Severity + ")"
				}
				fmt.Fprintf(w, "    %d  %s\n", x.Rule, what)
				if x.Data != "" {
					fmt.Fprintf(w, "            %s\n", x.Data)
				}
			}
		}
	}
	if n := st.GetUnjudgedRequests(); n > 0 {
		// The engine logs its verdict whether HAProxy still waited for it
		// or not: only HAProxy knows what a request got.
		fmt.Fprintf(os.Stderr, "note: %d inspected requests weren't judged in time since the node's daemon started - %s. A request marked refused was refused by the engine: it got a 403 only where the verdict came in time\n", n, wafUnjudged(st.GetOnError()))
	}
	if resp.GetMore() {
		fmt.Fprintln(os.Stderr, "older matches aren't shown: -limit asks for more, and the node keeps its last "+strconv.Itoa(waf.MatchesKept))
	}
}

// wafUnjudged says what became of the requests the engine didn't judge.
func wafUnjudged(onError string) string {
	if onError == "deny" {
		return "the engine was down or answered too late: they got a 503 (on_error deny)"
	}
	return "the engine was down or answered too late: they went on, uninspected (on_error pass)"
}

// What a rule's severity adds to a request's score (the rule set's
// anomaly scoring): the threshold's default, 5, is one critical match.
var wafSeverityScore = map[string]int{"critical": 5, "error": 4, "warning": 3, "notice": 2}

// wafAnswer prints what the node said of a policy: its complaints and
// exit 1, or done and what is worth a look.
func wafAnswer(resp *janusv1beta1.WAFApplyPolicyResponse, done string) {
	if !resp.GetAccepted() {
		for _, e := range resp.GetErrors() {
			fmt.Fprintln(os.Stderr, "  "+e)
		}
		log.Fatal("janusctl haproxy waf: the policy is refused")
	}
	fmt.Println(done)
	for _, w := range resp.GetWarnings() {
		fmt.Fprintln(os.Stderr, "warning: "+w)
	}
}
