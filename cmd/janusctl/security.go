package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/security"
)

// The security extension (docs/guide/security-extension.md): who the node refuses,
// why, and the policy that says what it finds hostile by itself.
func runSecurity(conn *grpc.ClientConn, endpoint string, redial redialer, args []string) {
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	client := janusv1beta1.NewSecurityServiceClient(conn)
	switch args[0] {
	case "status":
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityStatus(c, &emptypb.Empty{})
		check("SecurityStatus", err)
		printSecurityStatus(resp)
	case "lists":
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityStatus(c, &emptypb.Empty{})
		check("SecurityStatus", err)
		printSecurityLists(resp.GetLists())
	case "countries":
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityStatus(c, &emptypb.Empty{})
		check("SecurityStatus", err)
		printSecurityCountries(resp.GetCountries())
	case "refresh":
		if len(args) > 2 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security refresh [LIST]")
			os.Exit(2)
		}
		name := ""
		if len(args) == 2 {
			name = args[1]
		}
		c, cancel := ctx()
		defer cancel()
		_, err := client.SecurityListRefresh(c, &janusv1beta1.SecurityListRefreshRequest{Name: name})
		check("SecurityListRefresh", err)
		fmt.Println("asked - `janusctl security lists` shows it once fetched")
	case "list-put":
		if len(args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security list-put LIST FILE|-")
			os.Exit(2)
		}
		putSecurityList(client, args[1], args[2])
	case "policy":
		runSecurityPolicy(client, endpoint, redial, args[1:])
	case "decisions":
		fs := flag.NewFlagSet("security decisions", flag.ExitOnError)
		contains := fs.String("contains", "", "only the decisions that hold this address")
		action := fs.String("action", "", "only these: block, allow or observe")
		limit := fs.Uint("limit", 0, "how many at most (1000)")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 0 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security decisions [-contains ADDRESS] [-action block|allow|observe] [-limit N]")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityDecisions(c, &janusv1beta1.SecurityDecisionsRequest{Contains: *contains, Action: securityActionFlag(*action), Limit: uint32(*limit)})
		check("SecurityDecisions", err)
		printSecurityDecisions(resp.GetDecisions(), true)
		if int(resp.GetTotal()) > len(resp.GetDecisions()) {
			fmt.Fprintf(os.Stderr, "%d of %d decisions shown (-limit)\n", len(resp.GetDecisions()), resp.GetTotal())
		}
	case "block", "allow":
		fs := flag.NewFlagSet("security "+args[0], flag.ExitOnError)
		forD := fs.String("for", "", "how long: 30m, 12h, 7d (default: until unblocked)")
		note := fs.String("note", "", "why, kept with the decision")
		cause := fs.String("cause", "", "what it is about, one word (default: manual)")
		force := fs.Bool("force", false, "block: also your own address, or a prefix wider than a /16 (IPv6: /32)")
		_ = fs.Parse(args[1:])
		if fs.NArg() == 0 {
			fmt.Fprintf(os.Stderr, "usage: janusctl security %s [-for DURATION] [-note TEXT] [-cause WORD] [-force] ADDRESS|PREFIX...\n", args[0])
			os.Exit(2)
		}
		req := &janusv1beta1.SecurityDecideRequest{Targets: fs.Args(), Note: *note, Cause: *cause, Force: *force, Action: janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK}
		if args[0] == "allow" {
			req.Action = janusv1beta1.SecurityAction_SECURITY_ACTION_ALLOW
		}
		if *forD != "" {
			d, err := security.ParseDuration(*forD)
			check("-for", err)
			req.DurationSeconds = uint32(d.Seconds())
		}
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityDecide(c, req)
		check("SecurityDecide", err)
		printSecurityDecisions(resp.GetDecisions(), false)
		if args[0] == "block" {
			st, err := client.SecurityStatus(c, &emptypb.Empty{})
			if err == nil && st.GetMode() != janusv1beta1.SecurityMode_SECURITY_MODE_BLOCK {
				fmt.Fprintf(os.Stderr, "recorded, but nothing is refused: the module's mode is %s (janusctl security policy apply)\n", securityModeName(st.GetMode()))
			}
		}
	case "unblock":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security unblock ADDRESS|PREFIX...")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityRevoke(c, &janusv1beta1.SecurityRevokeRequest{Targets: args[1:]})
		check("SecurityRevoke", err)
		fmt.Printf("%d decision(s) ended\n", resp.GetRevoked())
		if resp.GetRevoked() == 0 {
			fmt.Fprintln(os.Stderr, "no decision names exactly that: `janusctl security explain ADDRESS` says what holds an address")
		}
	case "explain":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security explain ADDRESS")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityExplain(c, &janusv1beta1.SecurityExplainRequest{Address: args[1]})
		check("SecurityExplain", err)
		printSecurityExplain(resp)
	case "fingerprints":
		fs := flag.NewFlagSet("security fingerprints", flag.ExitOnError)
		limit := fs.Uint("limit", 0, "how many at most (100)")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 0 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security fingerprints [-limit N]")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityFingerprints(c, &janusv1beta1.SecurityFingerprintsRequest{Limit: uint32(*limit)})
		check("SecurityFingerprints", err)
		printSecurityFingerprints(resp)
	case "fingerprint-block", "fingerprint-unblock":
		fs := flag.NewFlagSet("security "+args[0], flag.ExitOnError)
		forD := fs.String("for", "", "fingerprint-block: how long - 30m, 12h, 7d (default: until unblocked)")
		note := fs.String("note", "", "fingerprint-block: why, kept with the decision")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			fmt.Fprintf(os.Stderr, "usage: janusctl security %s [-for DURATION] [-note TEXT] FINGERPRINT\n", args[0])
			os.Exit(2)
		}
		req := &janusv1beta1.SecurityFingerprintDecideRequest{Fingerprint: fs.Arg(0), Refuse: args[0] == "fingerprint-block", Note: *note}
		if *forD != "" {
			d, err := security.ParseDuration(*forD)
			check("-for", err)
			req.DurationSeconds = uint32(d.Seconds())
		}
		c, cancel := ctx()
		defer cancel()
		_, err := client.SecurityFingerprintDecide(c, req)
		check("SecurityFingerprintDecide", err)
		if req.GetRefuse() {
			fmt.Println("refused on the frontends that track fingerprints")
		} else {
			fmt.Println("let in again")
		}
	case "report":
		fs := flag.NewFlagSet("security report", flag.ExitOnError)
		cause := fs.String("cause", "", "what was seen, one word: auth, probe, abuse (default: report)")
		weight := fs.Uint("weight", 1, "how much it counts")
		note := fs.String("note", "", "what was seen, kept with the decision it leads to")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security report [-cause WORD] [-weight N] [-note TEXT] ADDRESS")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityReport(c, &janusv1beta1.SecurityReportRequest{Address: fs.Arg(0), Cause: *cause, Weight: uint32(*weight), Note: *note})
		check("SecurityReport", err)
		fmt.Printf("reported: weight %d within 10 minutes", resp.GetScore())
		if resp.GetBlocked() {
			fmt.Print(" - blocked")
		}
		fmt.Println()
	default:
		fmt.Fprintf(os.Stderr, "janusctl security: unknown subcommand %q\n", args[0])
		usage()
		os.Exit(2)
	}
}

func runSecurityPolicy(client janusv1beta1.SecurityServiceClient, endpoint string, redial redialer, args []string) {
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	switch args[0] {
	case "get":
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityGetPolicy(c, &emptypb.Empty{})
		check("SecurityGetPolicy", err)
		if resp.GetIsDefault() {
			fmt.Fprintln(os.Stderr, "# no policy saved - the module is off")
		}
		os.Stdout.Write(resp.GetPolicy())
	case "check":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security policy check FILE")
			os.Exit(2)
		}
		doc, err := os.ReadFile(args[1])
		check("read", err)
		c, cancel := ctx()
		defer cancel()
		resp, err := client.SecurityApplyPolicy(c, &janusv1beta1.SecurityApplyPolicyRequest{Policy: doc, ValidateOnly: true})
		check("SecurityApplyPolicy", err)
		if !resp.GetAccepted() {
			printErrors(resp.GetErrors())
			os.Exit(1)
		}
		printSecurityWarnings(resp.GetWarnings())
		fmt.Println("valid")
	case "apply":
		fs := flag.NewFlagSet("security policy apply", flag.ExitOnError)
		timeout := fs.Duration("timeout", 60*time.Second, "how long the node waits for the confirmation before reverting (10s-600s)")
		noConfirm := fs.Bool("no-confirm", false, "leave the policy on trial: confirm it with `security policy confirm` before the timeout")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security policy apply [-timeout 60s] [-no-confirm] FILE")
			os.Exit(2)
		}
		doc, err := os.ReadFile(fs.Arg(0))
		check("read", err)
		securityApply(client, endpoint, redial, doc, *timeout, *noConfirm)
	case "remove":
		fs := flag.NewFlagSet("security policy remove", flag.ExitOnError)
		timeout := fs.Duration("timeout", 60*time.Second, "how long the node waits for the confirmation before reverting (10s-600s)")
		noConfirm := fs.Bool("no-confirm", false, "leave the removal on trial: confirm it with `security policy confirm` before the timeout")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 0 {
			fmt.Fprintln(os.Stderr, "usage: janusctl security policy remove [-timeout 60s] [-no-confirm]")
			os.Exit(2)
		}
		securityApply(client, endpoint, redial, nil, *timeout, *noConfirm)
	case "confirm":
		c, cancel := ctx()
		defer cancel()
		_, err := client.SecurityConfirm(c, &emptypb.Empty{})
		check("SecurityConfirm", err)
		fmt.Println("confirmed - the policy is saved")
	default:
		fmt.Fprintf(os.Stderr, "janusctl security policy: unknown subcommand %q\n", args[0])
		usage()
		os.Exit(2)
	}
}

// securityApply applies a policy on trial and confirms it over a new
// connection: one that the policy let through.
func securityApply(client janusv1beta1.SecurityServiceClient, endpoint string, redial redialer, doc []byte, timeout time.Duration, noConfirm bool) {
	c, cancel := ctx()
	defer cancel()
	resp, err := client.SecurityApplyPolicy(c, &janusv1beta1.SecurityApplyPolicyRequest{Policy: doc, ConfirmTimeoutSeconds: uint32(timeout.Seconds())})
	check("SecurityApplyPolicy", err)
	if !resp.GetAccepted() {
		printErrors(resp.GetErrors())
		os.Exit(1)
	}
	printSecurityWarnings(resp.GetWarnings())
	revertAt := time.Unix(resp.GetRevertAtUnix(), 0)
	fmt.Printf("applied on trial - reverts at %s unless confirmed\n", revertAt.Format(time.RFC3339))
	if noConfirm {
		return
	}
	for time.Now().Before(revertAt) {
		if err := securityConfirmOver(endpoint, redial); err == nil {
			fmt.Println("confirmed over a new connection - the policy is saved")
			return
		} else {
			fmt.Fprintf(os.Stderr, "confirm: %v - retrying\n", err)
		}
		time.Sleep(2 * time.Second)
	}
	fmt.Fprintln(os.Stderr, "couldn't confirm before the timeout: the node reverts to the previous policy by itself")
	os.Exit(1)
}

func securityConfirmOver(endpoint string, redial redialer) error {
	conn, err := redial(endpoint)
	if err != nil {
		return err
	}
	defer conn.Close()
	c, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if _, err := janusv1beta1.NewSecurityServiceClient(conn).SecurityConfirm(c, &emptypb.Empty{}); err != nil {
		return errors.New(status.Convert(err).Message())
	}
	return nil
}

func printSecurityWarnings(warnings []string) {
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "note: "+w)
	}
}

func securityModeName(m janusv1beta1.SecurityMode) string {
	return strings.ToLower(strings.TrimPrefix(m.String(), "SECURITY_MODE_"))
}

func securityActionName(a janusv1beta1.SecurityAction) string {
	if a == janusv1beta1.SecurityAction_SECURITY_ACTION_UNSPECIFIED {
		return "-"
	}
	return strings.ToLower(strings.TrimPrefix(a.String(), "SECURITY_ACTION_"))
}

func securityActionFlag(s string) janusv1beta1.SecurityAction {
	switch s {
	case "":
		return janusv1beta1.SecurityAction_SECURITY_ACTION_UNSPECIFIED
	case "block":
		return janusv1beta1.SecurityAction_SECURITY_ACTION_BLOCK
	case "allow":
		return janusv1beta1.SecurityAction_SECURITY_ACTION_ALLOW
	case "observe":
		return janusv1beta1.SecurityAction_SECURITY_ACTION_OBSERVE
	}
	fmt.Fprintf(os.Stderr, "-action %q: block, allow or observe\n", s)
	os.Exit(2)
	return 0
}

func securityWhen(unix int64) string {
	if unix == 0 {
		return "-"
	}
	return time.Unix(unix, 0).Format(time.RFC3339)
}

func printSecurityStatus(st *janusv1beta1.SecurityStatusResponse) {
	fmt.Println("State:     ", strings.ToLower(strings.TrimPrefix(st.GetState().String(), "MODULE_STATE_")))
	if st.GetState() == janusv1beta1.ModuleState_MODULE_STATE_NOT_ENABLED {
		return
	}
	fmt.Println("Mode:      ", securityModeName(st.GetMode()))
	fmt.Println("Saved:     ", map[bool]string{true: "yes", false: "no - the module is off"}[st.GetConfigured()])
	if st.GetTrialPending() {
		fmt.Printf("On trial:   reverts at %s unless confirmed\n", securityWhen(st.GetTrialRevertAtUnix()))
	}
	if st.GetError() != "" {
		fmt.Println("Error:     ", st.GetError())
	}
	if v := st.GetEngineVersion(); v != "" {
		fmt.Println("Daemon:     janus-guard", v)
	}
	fmt.Printf("Decisions:  %d in force, %d prefix(es) allowed by the policy\n", st.GetDecisions(), st.GetAllowed())
	byCountry := ""
	if st.GetCountries() != nil {
		byCountry = fmt.Sprintf(", %d by country", st.GetRefusedByCountries())
	}
	fmt.Printf("Refused:    %d by decisions, %d by lists%s; %d observed without refusing\n", st.GetRefusedByDecisions(), st.GetRefusedByLists(), byCountry, st.GetObserved())
	if p := st.GetProtectedFrontends(); len(p) > 0 {
		fmt.Println("Frontends:  tracked in HAProxy:", strings.Join(p, ", "))
	}
	if u := st.GetUnprotectedFrontends(); len(u) > 0 {
		fmt.Println("            not tracked (nothing they see is detected):", strings.Join(u, ", "))
	}
	if len(st.GetLists()) > 0 {
		fmt.Println("Lists:")
		printSecurityLists(st.GetLists())
	}
	if c := st.GetCountries(); c != nil {
		fmt.Println("Countries:")
		printSecurityCountries(c)
	}
	if sl := st.GetSyslog(); sl != nil {
		state := "listening on " + sl.GetListen() + ", UDP and TCP"
		if sl.GetError() != "" {
			state = "not listening: " + sl.GetError()
		}
		fmt.Printf("Syslog:     %s; %d line(s) of senders no source names\n", state, sl.GetStrangers())
		rows := [][]string{{"SOURCE", "LINES", "MATCHED", "HELD AGAINST A CLIENT", "SEVERAL CLIENTS", "NO CLIENT", "DROPPED", "LAST LINE", "LAST MATCH"}}
		for _, src := range sl.GetSources() {
			rows = append(rows, []string{src.GetName(), fmt.Sprint(src.GetLines()), fmt.Sprint(src.GetMatched()), fmt.Sprint(src.GetAttributed()), fmt.Sprint(src.GetAmbiguous()), fmt.Sprint(src.GetUnattributed()), fmt.Sprint(src.GetDropped()), securityWhen(src.GetLastLineUnix()), securityWhen(src.GetLastMatchUnix())})
		}
		printColumns(rows)
	}
	if len(st.GetRecent()) > 0 {
		fmt.Println("Last matches:")
		printSecurityHits(st.GetRecent())
	}
}

func printSecurityLists(lists []*janusv1beta1.SecurityList) {
	rows := [][]string{{"NAME", "ACTION", "PREFIXES", "LEFT OUT", "MATCHES", "FETCHED", "NEXT", "STATE"}}
	for _, l := range lists {
		state := "ok"
		switch {
		case !l.GetEnabled():
			state = "disabled"
		case l.GetError() != "":
			state = l.GetError()
		case l.GetWanted():
			state = "waiting to be given it"
		case l.GetFetchedAtUnix() == 0:
			state = "not fetched yet"
		}
		rows = append(rows, []string{l.GetName(), securityActionName(l.GetAction()), fmt.Sprint(l.GetEntries()), fmt.Sprint(l.GetSkipped()), fmt.Sprint(l.GetHits()), securityWhen(l.GetFetchedAtUnix()), securityWhen(l.GetNextFetchUnix()), state})
	}
	printColumns(rows)
}

// printSecurityCountries prints the rules by country, then what the node
// has of each country they name.
func printSecurityCountries(c *janusv1beta1.SecurityCountries) {
	if len(c.GetRules()) == 0 {
		fmt.Println("no rule by country")
		return
	}
	rows := [][]string{{"RULE", "WHERE", "COUNTRIES", "ACTION", "MATCHES", "STATE"}}
	for _, r := range c.GetRules() {
		where, what, action, state := "every service of the node", "refuses ", "observe", "ok"
		if ports := r.GetPorts(); len(ports) > 0 {
			where = "ports " + strings.Trim(fmt.Sprint(ports), "[]")
		}
		if r.GetScope() == security.ScopeFrontend {
			where = "frontends " + strings.Join(r.GetFrontends(), ", ")
			if len(r.GetFrontends()) == 0 {
				where, state = "frontends", "no frontend of haproxy.cfg asks it"
			}
		}
		if r.GetOnly() {
			what = "only "
		}
		if r.GetBlocks() {
			action = "block"
		}
		if r.GetWaiting() {
			state = "lets everyone in until the countries' addresses come"
		}
		rows = append(rows, []string{r.GetName(), where, what + strings.Join(r.GetCountries(), ", "), action, fmt.Sprint(r.GetMatches()), state})
	}
	printColumns(rows)
	rows = [][]string{{"COUNTRY", "LIST", "PREFIXES", "FETCHED", "NEXT", "STATE"}}
	for _, d := range c.GetData() {
		state := "ok"
		switch {
		case d.GetError() != "":
			state = d.GetError()
		case d.GetWanted():
			state = "waiting to be given it"
		case d.GetEntries() == 0:
			state = "not fetched yet"
		}
		rows = append(rows, []string{d.GetCountry(), d.GetList(), fmt.Sprint(d.GetEntries()), securityWhen(d.GetFetchedAtUnix()), securityWhen(d.GetNextFetchUnix()), state})
	}
	printColumns(rows)
}

func printSecurityHits(hits []*janusv1beta1.SecurityHit) {
	rows := [][]string{{"WHEN", "ADDRESS", "PORT", "BY", ""}}
	for _, h := range hits {
		what := "refused"
		if !h.GetRefused() {
			what = "observed"
		}
		rows = append(rows, []string{securityWhen(h.GetAtUnix()), h.GetAddress(), fmt.Sprint(h.GetPort()), h.GetBy(), what})
	}
	printColumns(rows)
}

func printSecurityDecisions(ds []*janusv1beta1.SecurityDecision, hits bool) {
	if len(ds) == 0 {
		fmt.Println("no decision")
		return
	}
	head := []string{"TARGET", "ACTION", "CAUSE", "BY", "SINCE", "UNTIL", "NOTE"}
	if hits {
		head = []string{"TARGET", "ACTION", "CAUSE", "BY", "SINCE", "UNTIL", "MATCHES", "NOTE"}
	}
	rows := [][]string{head}
	for _, d := range ds {
		by := d.GetBy()
		if by == "" {
			by = d.GetOrigin()
		}
		until := securityWhen(d.GetUntilUnix())
		if d.GetUntilUnix() == 0 {
			until = "until unblocked"
		}
		row := []string{d.GetTarget(), securityActionName(d.GetAction()), d.GetCause(), by, securityWhen(d.GetSinceUnix()), until}
		if hits {
			row = append(row, fmt.Sprint(d.GetHits()))
		}
		rows = append(rows, append(row, d.GetNote()))
	}
	printColumns(rows)
}

func printSecurityExplain(e *janusv1beta1.SecurityExplainResponse) {
	fmt.Println("Address:  ", e.GetAddress())
	fmt.Println("Verdict:  ", map[string]string{"-": "none"}[securityActionName(e.GetVerdict())]+strings.TrimPrefix(securityActionName(e.GetVerdict()), "-"))
	fmt.Println("Why:      ", e.GetReason())
	if len(e.GetLists()) > 0 {
		fmt.Println("Lists:    ", strings.Join(e.GetLists(), ", "))
	}
	if len(e.GetCountries()) > 0 {
		fmt.Println("Country:  ", strings.Join(e.GetCountries(), ", "))
	}
	if len(e.GetScore()) > 0 {
		var parts []string
		for cause, v := range e.GetScore() {
			parts = append(parts, fmt.Sprintf("%s %d", cause, v))
		}
		sort.Strings(parts)
		fmt.Println("Counted:  ", strings.Join(parts, ", "))
	}
	if len(e.GetDecisions()) > 0 {
		fmt.Println("Decisions:")
		printSecurityDecisions(e.GetDecisions(), false)
	}
	if len(e.GetRecent()) > 0 {
		fmt.Println("Last matches:")
		printSecurityHits(e.GetRecent())
	}
}

func printSecurityFingerprints(resp *janusv1beta1.SecurityFingerprintsResponse) {
	if !resp.GetTracked() {
		fmt.Fprintln(os.Stderr, "no frontend of haproxy.cfg tracks fingerprints: docs/guide/security-extension.md has the lines")
	}
	if len(resp.GetFingerprints()) == 0 {
		fmt.Println("no fingerprint")
		return
	}
	rows := [][]string{{"FINGERPRINT", "SEEN", "LAST MINUTE", "STATE", "UNTIL", "BY", "NOTE"}}
	for _, f := range resp.GetFingerprints() {
		state, until := "-", "-"
		if f.GetRefused() {
			state, until = "refused", "until unblocked"
			if f.GetUntilUnix() != 0 {
				until = securityWhen(f.GetUntilUnix())
			}
		}
		by := f.GetBy()
		if by == "" {
			by = "-"
		}
		rows = append(rows, []string{f.GetFingerprint(), fmt.Sprint(f.GetSeen()), fmt.Sprint(f.GetRate()), state, until, by, f.GetNote()})
	}
	printColumns(rows)
}

// printColumns prints rows as a table (ui.go), the first one its header.
func printColumns(rows [][]string) {
	if len(rows) == 0 {
		return
	}
	t := table(rows[0]...)
	for _, r := range rows[1:] {
		fmt.Fprintln(t, strings.Join(r, "\t"))
	}
	_ = t.Flush()
}

// putSecurityList gives the node a pushed list from a file, or the
// standard input.
func putSecurityList(client janusv1beta1.SecurityServiceClient, name, file string) {
	in := io.Reader(os.Stdin)
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		in = f
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	resp, err := security.PutList(ctx, client, name, "", in)
	if err != nil {
		cancel()
		log.Fatalf("SecurityListPut: %s", status.Convert(err).Message()) //nolint:gocritic // exitAfterDefer: the file is only read
	}
	fmt.Printf("%s: %d prefix(es), %d left out\n", name, resp.GetEntries(), resp.GetSkipped())
}
