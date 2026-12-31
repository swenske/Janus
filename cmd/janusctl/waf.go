package main

import (
	"fmt"
	"log"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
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
		if p := st.GetProtectedFrontends(); len(p) > 0 {
			fmt.Println("Frontends:   with the waf's lines:", strings.Join(p, ", "))
		}
		if u := st.GetUnprotectedFrontends(); len(u) > 0 {
			fmt.Println("             without them (nothing they serve is inspected):", strings.Join(u, ", "))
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
	default:
		usage()
		os.Exit(2)
	}
}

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
