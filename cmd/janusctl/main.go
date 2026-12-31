// Command janusctl is the Janus admin CLI, a thin client over the
// gRPC API served by janusd (api/proto/janus/v1beta1), always
// over mTLS (internal/pki) - there is no insecure fallback. Command
// surface grows alongside its corresponding service implementation (see
// docs/architecture.md's roadmap).
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/apicompat"
	"github.com/swenske/Janus/internal/cpufeatures"
	"github.com/swenske/Janus/internal/diskseed"
	"github.com/swenske/Janus/internal/netconfig"
	"github.com/swenske/Janus/internal/pki"
)

var version = "dev"

// actingFor is the metadata through which a Controller certificate says
// whom it acts for (-as-user, -as-roles; internal/api/authz.go).
var actingFor metadata.MD

func main() {
	applyNoProxy()
	endpoint := flag.String("endpoint", "127.0.0.1:9505", "janusd gRPC endpoint")
	// -ca defaults to janusd's own default -pki-dir - convenient when
	// janusctl runs on the same filesystem as the daemon (local/dev
	// use). No client certificate has a default: a node makes none for
	// itself - a context (login, fleet init) gives one, or -cert/-key a
	// certificate the node trusts (a fleet's, GenerateClientConfiguration's,
	// access rescue's, an older node's first-boot admin.crt).
	caFile := flag.String("ca", "/etc/janus/pki/ca.crt", "path to the CA certificate")
	certFile := flag.String("cert", "", "path to the client certificate")
	keyFile := flag.String("key", "", "path to the client private key")
	asUser := flag.String("as-user", "", "with a Controller certificate (role janus:controller): the user the calls are made for")
	asRoles := flag.String("as-roles", "", "with -as-user: that user's roles, comma-separated (os:admin, os:operator, os:reader)")
	ctxFlag := flag.String("context", "", "the context to use (janusctl login; default: the current one)")
	nodesFlag := flag.String("n", "", "with a context: the node(s) to run the command on, by name or ID, comma-separated")
	allFlag := flag.Bool("all", false, "with a context: run the command on every node of the fleet")
	setupLog()
	flag.Usage = usage
	flag.Parse()
	if *asUser != "" || *asRoles != "" {
		actingFor = metadata.Pairs(pki.AsUserKey, *asUser, pki.AsRolesKey, *asRoles)
	}

	// In a terminal, what's left out is asked (pickers.go): the command,
	// the node, an argument janusctl can list - then the command line
	// that would have done it is shown.
	args := slices.Clone(flag.Args())
	picked := false
	if len(args) > 0 && args[0] == "__complete" {
		runComplete(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "__effect" { // Claude Code's hook: never a picker, never a node
		runEffect(args[1:])
		return
	}
	if len(args) == 0 {
		if !canPick() {
			usage()
			os.Exit(2)
		}
		args, picked = pickCommand(commands, nil), true
	}
	if c, rest := commands.find(args); len(c.subs) > 0 && len(rest) == 0 && c != commands && canPick() {
		args, picked = pickCommand(c, args), true
	}
	globalWords := slices.Clone(os.Args[1 : len(os.Args)-flag.NArg()])
	echo := func() {
		if picked {
			echoCommand(globalWords, args)
		}
	}
	if c := commands.sub(args[0]); c != nil && c.offline && canPick() {
		var asked bool
		args, asked = fillMissing(args, nil)
		picked = picked || asked
	}

	// A command's help asked for: shown, nothing run (before any node is
	// reached - some commands take no flag at all).
	if c, path, ok := helpAsked(args); ok {
		printHelp(os.Stdout, c, path)
		return
	}

	// "image" subcommands operate directly on a disk file offline -
	// unlike every other command here, they need no running janusd/gRPC
	// connection at all (that's the entire point, see internal/diskseed's
	// own package doc) - dispatched before dial() so a missing/
	// unreachable -endpoint never gets in the way.
	switch args[0] {
	case "help":
		runHelp(args[1:])
		return
	case "completion":
		echo()
		runCompletion(args[1:])
		return
	case "__complete":
		runComplete(args[1:])
		return
	case "__effect":
		runEffect(args[1:])
		return
	case "image":
		echo()
		runImage(*ctxFlag, args[1:])
		return
	case "login":
		echo()
		runLogin(args[1:])
		return
	case "context":
		echo()
		runContext(args[1:])
		return
	case "nodes":
		echo()
		runNodes(*ctxFlag)
		return
	case "mcp":
		// stdout is the MCP client's: nothing else is written there.
		runMCP(*ctxFlag, args[1:])
		return
	case "fleet":
		echo()
		runFleet(*ctxFlag, args[1:])
		return
	case "access":
		// A rescue window takes no certificate: nothing to dial with.
		if len(args) > 1 && args[1] == "rescue" {
			echo()
			accessRescue(args[2:])
			return
		}
	case "cluster":
		// The orchestrator's commands reach the fleet's nodes themselves.
		if len(args) > 1 && clusterCtlVerbs[args[1]] {
			echo()
			runClusterCtl(*ctxFlag, args[1:])
			return
		}
	case "tui":
		if tuiThemesOnly(args[1:], os.Stdout) { // -theme list needs no node
			return
		}
	}

	// Known before reaching any node: a group without one of its
	// commands gets its help.
	if c := commands.sub(args[0]); c == nil || c.hidden {
		fmt.Fprintf(os.Stderr, "janusctl: unknown command %q\n", args[0])
		printHelp(os.Stderr, commands, nil)
		os.Exit(2)
	}
	if c, rest := commands.find(args); len(c.subs) > 0 {
		if len(rest) > 0 {
			fmt.Fprintf(os.Stderr, "janusctl: unknown command %q\n", strings.Join(args[:len(args)-len(rest)+1], " "))
		}
		printHelp(os.Stderr, c, args[:len(args)-len(rest)])
		os.Exit(2)
	}

	// A context (janusctl login) unless the node's own certificate is
	// given: -endpoint/-ca/-cert/-key.
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	redial := func(ep string) (*grpc.ClientConn, error) { return dial(ep, *caFile, *certFile, *keyFile) }
	stateFrom.ca, stateFrom.cert, stateFrom.key = *caFile, *certFile, *keyFile
	tuiOpts := tuiOptions{role: roleFromAsRoles(*asRoles)}
	if !explicit["endpoint"] && !explicit["ca"] && !explicit["cert"] && !explicit["key"] {
		cfg, err := loadConfig()
		if err != nil {
			log.Fatal(err)
		}
		if name, ctx := currentContext(cfg, *ctxFlag); ctx != nil {
			if *nodesFlag == "?" {
				if !canPick() {
					log.Fatal("janusctl: -n ? picks the nodes in a terminal")
				}
				*nodesFlag, picked = pickNodes(ctx), true
				globalWords = slices.DeleteFunc(slices.Clone(globalWords), func(w string) bool { return w == "?" || w == "-n" || w == "-n=?" })
				globalWords = append(globalWords, "-n", *nodesFlag)
			}
			if args[0] == "tui" && *nodesFlag == "" {
				*allFlag = true // the dashboard shows the whole fleet unless told a node
			}
			nodes, err := selectNodes(ctx, *nodesFlag, *allFlag)
			if err != nil && *nodesFlag == "" && !*allFlag && canPick() {
				*nodesFlag, picked = pickNodes(ctx), true
				globalWords = append(slices.Clone(globalWords), "-n", *nodesFlag)
				nodes, err = selectNodes(ctx, *nodesFlag, false)
			}
			if err != nil {
				log.Fatalf("janusctl: %v", err)
			}
			if err := fresh(cfg, name, ctx); err != nil {
				log.Fatalf("janusctl: %v", err)
			}
			tuiOpts.context, tuiOpts.user, tuiOpts.expires, tuiOpts.prereleases = name, ctx.User, ctx.Expires, ctx.Prereleases
			if args[0] == "tui" && len(nodes) > 1 {
				echo()
				targets, role, err := fleetTargets(name, ctx, nodes)
				if err != nil {
					log.Fatalf("janusctl: %v", err)
				}
				tuiOpts.role = firstOr(tuiOpts.role, role)
				runTUI(args[1:], targets, tuiOpts)
				return
			}
			if len(nodes) > 1 {
				echo()
				runOnEach(name, ctx, nodes, args)
				return
			}
			node := nodes[0]
			stateFrom.ctxName, stateFrom.ctx, stateFrom.node = name, ctx, &node
			tlsConfig, err := nodeTLS(name, ctx, node)
			if err != nil {
				log.Fatalf("janusctl: %v", err)
			}
			*endpoint = node.Address
			tuiOpts.role = firstOr(tuiOpts.role, roleFromTLS(tlsConfig))
			redial = func(ep string) (*grpc.ClientConn, error) { return dialTLS(ep, tlsConfig) }
		} else if *ctxFlag != "" || *nodesFlag != "" || *allFlag {
			log.Fatal("janusctl: no context - janusctl login -controller HOST")
		}
	}

	// janusctl's own version first: shown even when no node is
	// reachable (checking an installed package).
	if args[0] == "version" {
		fmt.Println("Client:", version)
	}

	stateFrom.endpoint = *endpoint
	conn, err := redial(*endpoint)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	if canPick() && args[0] != "lifecycle" { // never a guess at what to install
		var asked bool
		args, asked = fillMissing(args, conn)
		picked = picked || asked
	}
	echo()

	certRole = firstOr(tuiOpts.role, roleFromCertFile(*certFile))
	switch cmd := args[0]; cmd {
	case "version":
		runVersion(conn)
	case "tui":
		if tuiOpts.context == "" {
			tuiOpts.role = firstOr(tuiOpts.role, roleFromCertFile(*certFile))
		}
		host, _, _ := strings.Cut(*endpoint, ":")
		runTUI(args[1:], []tuiTarget{{name: firstOr(host, *endpoint), address: *endpoint, dial: func() (*grpc.ClientConn, error) { return conn, nil }}}, tuiOpts)
	case "system":
		runSystem(conn, *endpoint, redial, args[1:])
	case "haproxy":
		runHAProxy(conn, args[1:])
	case "pki":
		runPKI(conn, args[1:])
	case "access":
		runAccess(conn, args[1:])
	case "cluster":
		runCluster(conn, args[1:])
	case "lifecycle":
		runLifecycle(conn, args[1:])
	case "network":
		runNetwork(conn, *endpoint, redial, args[1:])
	case "security":
		runSecurity(conn, *endpoint, redial, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "janusctl: unknown command %q\n", cmd)
		usage()
		os.Exit(2)
	}
}

func dial(endpoint, caFile, certFile, keyFile string) (*grpc.ClientConn, error) {
	if certFile == "" || keyFile == "" {
		return nil, errors.New("no client certificate: use a context (janusctl login, or janusctl fleet init and fleet adopt), or give -cert and -key")
	}
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read CA certificate %s: %w", caFile, err)
	}
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return nil, fmt.Errorf("read client certificate %s: %w", certFile, err)
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("read client key %s: %w", keyFile, err)
	}

	tlsConfig, err := pki.ClientTLSConfig(caPEM, certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("build TLS config: %w", err)
	}
	return dialTLS(endpoint, tlsConfig)
}

// dialTLS connects to a node with tlsConfig.
func dialTLS(endpoint string, tlsConfig *tls.Config) (*grpc.ClientConn, error) {
	opts := []grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig.Clone()))}
	if actingFor != nil {
		opts = append(opts,
			grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, o ...grpc.CallOption) error {
				return invoker(metadata.NewOutgoingContext(ctx, actingFor), method, req, reply, cc, o...)
			}),
			grpc.WithChainStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, o ...grpc.CallOption) (grpc.ClientStream, error) {
				return streamer(metadata.NewOutgoingContext(ctx, actingFor), desc, cc, method, o...)
			}))
	}
	conn, err := apicompat.NewClient(endpoint, opts...)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", endpoint, err)
	}
	return conn, nil
}

// runPcap streams SystemService.PacketCapture's pcap bytes to a file or
// stdout until -duration elapses or the user interrupts.
func runPcap(conn *grpc.ClientConn, args []string) {
	fs := flag.NewFlagSet("system pcap", flag.ExitOnError)
	iface := fs.String("i", "", "interface to capture on (required, e.g. eth0)")
	filter := fs.String("f", "", "tcpdump-style filter expression (see docs/packet-capture.md for the supported subset)")
	promisc := fs.Bool("promisc", false, "put the interface in promiscuous mode for the capture's duration")
	includeOwn := fs.Bool("include-own-stream", false, "also capture this capture's own gRPC connection (left out by default; it feeds back on itself and grows very fast)")
	snapLen := fs.Uint("snaplen", 0, "bytes kept per packet (0 = 65535)")
	duration := fs.Duration("duration", 0, "stop after this long, rounded up to whole seconds (0 = until interrupted)")
	out := fs.String("o", "-", "output pcap file, - for stdout")
	_ = fs.Parse(args)
	if *iface == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: janusctl system pcap -i IFACE [-f FILTER] [-promisc] [-include-own-stream] [-snaplen N] [-duration D] [-o FILE]")
		os.Exit(2)
	}

	var w io.Writer = os.Stdout
	if *out != "-" {
		f, err := os.Create(*out)
		if err != nil {
			log.Fatalf("create %s: %v", *out, err)
		}
		defer f.Close()
		w = f
	}

	// -duration is enforced by the node itself (duration_seconds), so it
	// flushes its last packets and ends the stream cleanly; Ctrl-C is the
	// only client-side stop.
	c, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	seconds := uint32((*duration + time.Second - 1) / time.Second)

	stream, err := janusv1beta1.NewSystemServiceClient(conn).PacketCapture(c, &janusv1beta1.PacketCaptureRequest{
		Interface:        *iface,
		BpfFilter:        *filter,
		Promiscuous:      *promisc,
		SnapLen:          uint32(*snapLen),
		DurationSeconds:  seconds,
		IncludeOwnStream: *includeOwn,
	})
	if err != nil {
		log.Fatalf("PacketCapture: %v", err)
	}
	var total int
	for {
		msg, err := stream.Recv()
		if err != nil {
			// Our own deadline or Ctrl-C ending the stream is the normal
			// way a capture stops, not a failure.
			if err == io.EOF || c.Err() != nil {
				break
			}
			log.Fatalf("PacketCapture: %v", err)
		}
		if _, err := w.Write(msg.GetBytes()); err != nil {
			log.Fatalf("write: %v", err)
		}
		total += len(msg.GetBytes())
	}
	if *out != "-" {
		fmt.Fprintf(os.Stderr, "wrote %d bytes to %s\n", total, *out)
	}
}

func ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func runVersion(conn *grpc.ClientConn) {
	c, cancel := ctx()
	defer cancel()

	resp, err := janusv1beta1.NewSystemServiceClient(conn).Version(c, &emptypb.Empty{})
	if err != nil {
		log.Fatalf("Version: %v", err)
	}
	fmt.Println("Node:", resp.GetVersion())
	if resp.GetArch() != "" {
		fmt.Println("Architecture:", resp.GetArch())
	}
	if resp.GetSchematicId() != "" {
		fmt.Println("Image schematic:", resp.GetSchematicId())
	}
	for _, e := range resp.GetExtensions() {
		fmt.Printf("Extension: %s %s\n", e.GetName(), e.GetVersion())
	}
	if h := resp.GetHaproxy(); h.GetVersion() != "" {
		fmt.Printf("HAProxy: %s%s\n", h.GetVersion(), variantNote("branch", h))
	}
	if k := resp.GetKernel(); k.GetVariant() != "" {
		fmt.Printf("Kernel track: %s%s\n", k.GetVariant(), variantNote("version", k))
	}
	if resp.GetActiveSlot() != "" {
		fmt.Println("Active slot:", resp.GetActiveSlot())
	}
	if o := resp.GetInactiveSlot(); o != nil {
		fmt.Printf("Other slot: %s - %s\n", o.GetSlot(), slotImageNote(o))
	}
	if n := resp.GetSlotBytes(); n > 0 {
		fmt.Printf("Slot size: %d MiB\n", n>>20)
	}
	if sb := secureBootNote(resp.GetSecureBoot()); sb != "" {
		fmt.Println("Secure Boot:", sb)
	}
}

// secureBootNote says what the node's firmware does with Secure Boot;
// empty for a node too old to say.
func secureBootNote(sb janusv1beta1.SecureBoot) string {
	switch sb {
	case janusv1beta1.SecureBoot_SECURE_BOOT_ON:
		return "on"
	case janusv1beta1.SecureBoot_SECURE_BOOT_OFF:
		return "off"
	case janusv1beta1.SecureBoot_SECURE_BOOT_NO_UEFI:
		return "none - not a UEFI boot"
	}
	return ""
}

// slotImageNote says what the slot a node didn't boot holds: what an
// update writes over, what a rollback boots.
func slotImageNote(o *janusv1beta1.SlotImage) string {
	if o.GetVersion() == "" {
		if o.GetError() != "" {
			return o.GetError()
		}
		return "its image doesn't say what it is"
	}
	s := o.GetVersion()
	if id := o.GetSchematicId(); len(id) >= 8 {
		s += ", schematic " + id[:8]
	}
	if h := o.GetHaproxy().GetVersion(); h != "" {
		s += ", HAProxy " + h
	}
	if k := o.GetKernel(); k.GetVariant() != "" {
		s += ", kernel " + k.GetVariant() + " " + k.GetVersion()
	}
	return s
}

// variantNote says what an image component is: its branch (or version),
// and whether the image's schematic pins it.
func variantNote(what string, c *janusv1beta1.ImageComponent) string {
	detail := c.GetVariant()
	if what == "version" {
		detail = c.GetVersion()
	}
	if detail == "" {
		return ""
	}
	switch {
	case c.GetPinned():
		return " (" + what + " " + detail + ", pinned by the schematic)"
	case c.GetReleaseDefault():
		return " (" + what + " " + detail + ", the release's default)"
	}
	return " (" + what + " " + detail + ")"
}

// runSystem is the dashboard's own planned single-node fetch, bundled
// into one CLI command for now - see docs/architecture.md's dashboard
// design (Point 2 in the rebranding plan): one HTTP request per node
// view will call the same set of RPCs this prints.
// cpuTopology is "C cores, S sockets" when the node knows, else "".
func cpuTopology(cpu *janusv1beta1.CPUInfoResponse) string {
	if cpu.GetCores() == 0 {
		return ""
	}
	plural := func(n uint32, what string) string {
		if n == 1 {
			return fmt.Sprintf("1 %s", what)
		}
		return fmt.Sprintf("%d %ss", n, what)
	}
	return plural(cpu.GetCores(), "core") + ", " + plural(cpu.GetSockets(), "socket")
}

// printCPUFeatures says what the processor gives the node's code
// (internal/cpufeatures): each instruction set it looks for, present
// or missing, then what HAProxy's TLS gets. Nothing from a node that
// doesn't report its flags.
func printCPUFeatures(w io.Writer, arch string, flags []string) {
	feats := cpufeatures.Check(arch, flags)
	if feats == nil {
		return
	}
	st := styleFor(w)
	have := 0
	for _, f := range feats {
		if f.Present {
			have++
		}
	}
	fmt.Fprintf(w, "cpu features Janus uses: %d of %d\n", have, len(feats))
	for _, f := range feats {
		if f.Present {
			fmt.Fprintf(w, "  %s  %s (%s)\n", st.green("yes"), f.Name, strings.Join(f.Flags, " "))
		} else {
			fmt.Fprintf(w, "  %s   %s: missing %s\n", st.yellow("no"), f.Name, strings.Join(f.Missing, " "))
		}
	}
	tls := "AES-GCM in hardware"
	if !cpufeatures.Present(feats, cpufeatures.AESGCM) {
		tls = st.yellow("no AES-GCM in hardware - HAProxy prefers ChaCha20-Poly1305")
	}
	fmt.Fprintf(w, "tls: %s\n", tls)
}

// printCPUMitigations says whether the node's kernel mitigates the
// processor's speculative-execution vulnerabilities, and lists those the
// processor is affected by with what the kernel says of each. Nothing
// from a node before CPUInfoResponse.mitigations.
func printCPUMitigations(w io.Writer, cpu *janusv1beta1.CPUInfoResponse) {
	var choice string
	switch cpu.GetMitigations() {
	case janusv1beta1.CPUMitigations_CPU_MITIGATIONS_ON:
		choice = "on"
	case janusv1beta1.CPUMitigations_CPU_MITIGATIONS_OFF:
		choice = "off (the image's schematic)"
	default:
		return
	}
	st := styleFor(w)
	counts := map[string]int{}
	for _, v := range cpu.GetVulnerabilities() {
		counts[cpufeatures.VulnerabilityState(v.GetState())]++
	}
	var parts []string
	for _, s := range []struct{ state, words string }{
		{"vulnerable", "vulnerable"}, {"mitigated", "mitigated"}, {"not_affected", "not affected"}, {"unknown", "unknown"},
	} {
		if n := counts[s.state]; n > 0 {
			text := fmt.Sprintf("%d %s", n, s.words)
			if s.state == "vulnerable" {
				text = st.yellow(text)
			}
			parts = append(parts, text)
		}
	}
	summary := ""
	if len(parts) > 0 {
		summary = " - " + strings.Join(parts, ", ")
	}
	fmt.Fprintf(w, "cpu mitigations: %s%s\n", choice, summary)
	for _, v := range cpu.GetVulnerabilities() {
		state := cpufeatures.VulnerabilityState(v.GetState())
		if state == "not_affected" {
			continue
		}
		words := v.GetState()
		if state == "vulnerable" {
			words = st.yellow(words)
		}
		fmt.Fprintf(w, "  %s: %s\n", v.GetName(), words)
	}
}

func runSystem(conn *grpc.ClientConn, endpoint string, redial redialer, args []string) {
	if len(args) > 0 && args[0] == "pcap" {
		runPcap(conn, args[1:])
		return
	}
	if len(args) > 0 && args[0] == "support" {
		runSupport(conn, args[1:])
		return
	}
	if len(args) > 0 && args[0] == "probe" {
		runProbe(conn, args[1:])
		return
	}
	if len(args) > 0 && args[0] == "sysctl" {
		runSysctl(conn, endpoint, redial, args[1:])
		return
	}
	if len(args) > 0 && args[0] == "state" {
		runState(conn, args[1:])
		return
	}
	if len(args) > 0 && args[0] == "log-forwarding" {
		runLogForwarding(conn, args[1:])
		return
	}
	if len(args) > 0 && args[0] != "info" && runSystemCommand(conn, args[0], args[1:]) {
		return
	}
	if len(args) == 0 || args[0] != "info" {
		usage()
		os.Exit(2)
	}
	client := janusv1beta1.NewSystemServiceClient(conn)

	c, cancel := ctx()
	defer cancel()
	ver, err := client.Version(c, &emptypb.Empty{})
	if err != nil {
		log.Fatalf("Version: %v", err)
	}
	fmt.Printf("version: %s\n", ver.GetVersion())
	fmt.Printf("go version: %s\n", ver.GetGoVersion())
	fmt.Printf("kernel version: %s\n", ver.GetKernelVersion())
	fmt.Printf("active slot: %s\n", ver.GetActiveSlot())
	if o := ver.GetInactiveSlot(); o != nil {
		fmt.Printf("other slot: %s - %s\n", o.GetSlot(), slotImageNote(o))
	}

	c, cancel = ctx()
	defer cancel()
	mem, err := client.Memory(c, &emptypb.Empty{})
	if err != nil {
		log.Fatalf("Memory: %v", err)
	}
	fmt.Printf("memory: total=%d available=%d cached=%d bytes\n", mem.GetTotalBytes(), mem.GetAvailableBytes(), mem.GetCachedBytes())
	fmt.Printf("oom kills since boot: %d\n", mem.GetOomKills())

	c, cancel = ctx()
	defer cancel()
	cpu, err := client.CPUInfo(c, &emptypb.Empty{})
	if err != nil {
		log.Fatalf("CPUInfo: %v", err)
	}
	fmt.Printf("cpus: %d\n", len(cpu.GetCpus()))
	for _, info := range cpu.GetCpus() {
		mhz := ""
		if info.GetMhz() > 0 {
			mhz = fmt.Sprintf(" (%.0f MHz)", info.GetMhz())
		}
		fmt.Printf("  cpu%d: %s%s\n", info.GetProcessor(), info.GetModelName(), mhz)
	}
	if t := cpuTopology(cpu); t != "" {
		fmt.Printf("cpu topology: %s\n", t)
	}
	printCPUFeatures(os.Stdout, ver.GetArch(), cpu.GetFlags())
	printCPUMitigations(os.Stdout, cpu)

	c, cancel = ctx()
	defer cancel()
	load, err := client.LoadAvg(c, &emptypb.Empty{})
	if err != nil {
		log.Fatalf("LoadAvg: %v", err)
	}
	fmt.Printf("load average: %.2f %.2f %.2f\n", load.GetLoad1(), load.GetLoad5(), load.GetLoad15())

	c, cancel = ctx()
	defer cancel()
	disks, err := client.DiskStats(c, &emptypb.Empty{})
	if err != nil {
		log.Fatalf("DiskStats: %v", err)
	}
	fmt.Printf("disks: %d\n", len(disks.GetDisks()))
	for _, d := range disks.GetDisks() {
		fmt.Printf("  %s: reads=%d writes=%d\n", d.GetDeviceName(), d.GetReadCompleted(), d.GetWriteCompleted())
	}
}

func runPKI(conn *grpc.ClientConn, args []string) {
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}

	switch sub := args[0]; sub {
	case "generate-client-config":
		fs := flag.NewFlagSet("pki generate-client-config", flag.ExitOnError)
		role := fs.String("role", "os:admin", "role to request (os:admin, os:operator or os:reader - see internal/rbac)")
		name := fs.String("name", "", "who or what the certificate is for, its common name (e.g. alice-laptop) - default: client")
		ttl := fs.Duration("ttl", 0, "how long the certificate is valid, e.g. 12h or 720h - default and most: one year")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: janusctl pki generate-client-config [-role os:admin|os:operator|os:reader] [-name NAME] [-ttl DURATION] DIR")
			os.Exit(2)
		}
		if *ttl < 0 || *ttl%time.Second != 0 || *ttl > math.MaxUint32*time.Second {
			log.Fatalf("-ttl %s: a whole number of seconds, one year at most", *ttl)
		}
		dir := fs.Arg(0)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			log.Fatalf("mkdir %s: %v", dir, err)
		}

		c, cancel := ctx()
		defer cancel()
		resp, err := janusv1beta1.NewSystemServiceClient(conn).GenerateClientConfiguration(c, &janusv1beta1.GenerateClientConfigurationRequest{
			Roles:      []string{*role},
			Name:       *name,
			TtlSeconds: uint32(*ttl / time.Second),
		})
		if err != nil {
			log.Fatalf("GenerateClientConfiguration: %v", err)
		}
		if err := pki.CheckIssued(resp.GetCrt(), *name, *ttl); err != nil {
			log.Fatalf("GenerateClientConfiguration: %v (nothing written)", err)
		}

		for name, data := range map[string][]byte{"ca.crt": resp.GetCa(), "client.crt": resp.GetCrt(), "client.key": resp.GetKey()} {
			mode := os.FileMode(0o644)
			if name == "client.key" {
				mode = 0o600
			}
			if err := os.WriteFile(dir+"/"+name, data, mode); err != nil {
				log.Fatalf("write %s: %v", name, err)
			}
		}
		fmt.Printf("Wrote %s/{ca.crt,client.crt,client.key}\n", dir)

	default:
		fmt.Fprintf(os.Stderr, "janusctl pki: unknown subcommand %q\n", sub)
		usage()
		os.Exit(2)
	}
}

// allowSettingsLossHelp is -allow-settings-loss's help, rollback's and
// upgrade's.
const allowSettingsLossHelp = "go back to a release that doesn't know a setting the node uses all the same - it boots without it, and without the whole document when it reads that one strictly (the network configuration, up to v2026.12.02-2: the defaults - the first interface to get a DHCP lease keeps it, the others go down). Without it, the node refuses and names the settings to remove first"

func runLifecycle(conn *grpc.ClientConn, args []string) {
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}

	switch sub := args[0]; sub {
	case "install":
		fs := flag.NewFlagSet("lifecycle install", flag.ExitOnError)
		sha256Flag := fs.String("sha256", "", "expected sha256 of BUNDLE_DIR/rootfs.squashfs (defaults to reading BUNDLE_DIR/rootfs.squashfs.sha256, if present - see image/release/assemble.sh)")
		controllerAddress := fs.String("controller-address", "", "address of a Controller (Janus Controller's node self-registration port, see dashboard/backend/register.go) for the installed node to announce itself to on first boot - if unset, the node never self-registers. Requires -controller-ca.")
		controllerCA := fs.String("controller-ca", "", "path to the Controller's CA certificate (PEM) - the installed node uses this to verify it's talking to the real Controller before ever sending it a credential; required whenever -controller-address is set")
		controllerFleetRoot := fs.String("controller-fleet-root", "", "path to the Controller's fleet root (PEM, its Provision panel) - optional: the node then checks the Controller through its fleet first, and takes only that fleet's trust")
		networkConfig := fs.String("network-config", "", "path to a network configuration (JSON, as `janusctl network get` prints it) the installed node applies from its first boot - default: kernel boot DHCP")
		fleetRootFile := fs.String("fleet-root", "", "with -fleet-bundle: a fleet for the installed node to trust from its first boot (janusctl fleet export)")
		regToken := fs.String("registration-token", "", "with -controller-address: a token the node presents - the Controller's enrollment token admits it without approval, with the token's labels")
		fleetBundleFile := fs.String("fleet-bundle", "", "with -fleet-root: the bundle the fleet's root signed")
		logsSizeMB := fs.Int("logs-size-mb", 0, "the LOGS partition's size in MiB - the node's logs kept across reboots; 0: 5 % of the disk, between 512 MiB and 8 GiB, none under 4 GiB; -1: none")
		insecureSkip := fs.Bool("insecure-skip-signature-check", false, "accept UKIs not signed by a Janus release key - development bundles only: without the check, whoever can alter the bundle on its way to the node controls what it boots")
		allowHardware := fs.Bool("allow-unsupported-hardware", false, "accept a bundle whose kernel has no driver for the node's boot disk (install: the target disk) or one of its network interfaces - without it, it's refused: the node would never find its disk, or lose that network. Only for a machine whose devices change before it boots the release")
		allowLoss := fs.Bool("allow-settings-loss", false, "install a release that doesn't know a setting -network-config uses all the same - it boots without it, and without the whole network configuration when it reads it strictly (up to v2026.12.02-2: the defaults - the first interface to get a DHCP lease keeps it, the others go down). Without it, the node refuses and names the settings")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 2 {
			fmt.Fprintln(os.Stderr, "usage: janusctl lifecycle install [-sha256 HEX] [-controller-address HOST:PORT -controller-ca FILE [-controller-fleet-root FILE] [-registration-token TOKEN]] [-network-config FILE] [-fleet-root FILE -fleet-bundle FILE] [-logs-size-mb MIB] [-insecure-skip-signature-check] [-allow-unsupported-hardware] [-allow-settings-loss] DISK BUNDLE_DIR")
			os.Exit(2)
		}
		disk, bundleDir := fs.Arg(0), fs.Arg(1)
		sum := *sha256Flag
		if sum == "" {
			if data, err := os.ReadFile(filepath.Join(bundleDir, "rootfs.squashfs.sha256")); err == nil {
				sum = strings.TrimSpace(string(data))
			}
		}
		var controllerCACert []byte
		if *controllerAddress != "" {
			if *controllerCA == "" {
				log.Fatalf("Install: -controller-ca is required whenever -controller-address is set")
			}
			data, err := os.ReadFile(*controllerCA)
			if err != nil {
				log.Fatalf("Install: read -controller-ca %s: %v", *controllerCA, err)
			}
			controllerCACert = data
		}
		var fleetRoot []byte
		if *controllerFleetRoot != "" {
			data, err := os.ReadFile(*controllerFleetRoot)
			if err != nil {
				log.Fatalf("Install: read -controller-fleet-root %s: %v", *controllerFleetRoot, err)
			}
			fleetRoot = data
		}
		var fleetRootPEM, fleetBundle []byte
		if (*fleetRootFile == "") != (*fleetBundleFile == "") {
			log.Fatal("Install: -fleet-root and -fleet-bundle go together")
		}
		if *fleetRootFile != "" {
			fleetRootPEM, fleetBundle = fleetFiles("", *fleetRootFile, *fleetBundleFile)
		}
		var netCfg *janusv1beta1.NetworkConfig
		if *networkConfig != "" {
			data, err := os.ReadFile(*networkConfig)
			if err != nil {
				log.Fatalf("Install: read -network-config: %v", err)
			}
			if netCfg, err = netconfig.Parse(data); err != nil {
				log.Fatalf("Install: -network-config %s: %v", *networkConfig, err)
			}
		}

		// Longer than Upgrade's own 60s - Install writes the full
		// rootfs to *both* A/B slots plus builds the ESP and STATE
		// filesystems from scratch, more work than Upgrade's single-
		// slot raw writes.
		c, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		stream, err := janusv1beta1.NewLifecycleServiceClient(conn).Install(c, &janusv1beta1.InstallRequest{
			Source:                  &janusv1beta1.ImageSource{Reference: bundleDir, Sha256: sum, InsecureSkipSignatureCheck: *insecureSkip, AllowUnsupportedHardware: *allowHardware, AllowSettingsLoss: *allowLoss},
			Disk:                    disk,
			ControllerAddress:       *controllerAddress,
			ControllerCaCert:        controllerCACert,
			ControllerFleetRootCert: fleetRoot,
			NetworkConfig:           netCfg,
			FleetRootCert:           fleetRootPEM,
			FleetBundle:             fleetBundle,
			RegistrationToken:       *regToken,
			LogsSizeMb:              int32(*logsSizeMB),
		})
		if err != nil {
			log.Fatalf("Install: %v", err)
		}
		for {
			resp, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				log.Fatalf("Install: %v", err)
			}
			fmt.Println(progressLine(os.Stdout, resp.GetStage(), resp.GetProgress(), true, resp.GetMessage()))
		}

	case "rollback":
		fs := flag.NewFlagSet("lifecycle rollback", flag.ExitOnError)
		allowLoss := fs.Bool("allow-settings-loss", false, allowSettingsLossHelp)
		_ = fs.Parse(args[1:])
		if fs.NArg() != 0 {
			fmt.Fprintln(os.Stderr, "usage: janusctl lifecycle rollback [-allow-settings-loss]")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		resp, err := janusv1beta1.NewLifecycleServiceClient(conn).Rollback(c, &janusv1beta1.RollbackRequest{AllowSettingsLoss: *allowLoss})
		if err != nil {
			log.Fatalf("Rollback: %v", err)
		}
		fmt.Printf("Rolling back to slot %s, node is rebooting\n", resp.GetActiveSlot())

	case "upgrade":
		fs := flag.NewFlagSet("lifecycle upgrade", flag.ExitOnError)
		sha256Flag := fs.String("sha256", "", "expected sha256 of BUNDLE_DIR/rootfs.squashfs (defaults to reading BUNDLE_DIR/rootfs.squashfs.sha256, if present - see image/release/assemble.sh)")
		waitForHealth := fs.Bool("wait-for-health", false, "revert and reboot back to the current slot automatically if the new slot doesn't stay up long enough to confirm healthy (see -health-timeout) - the revert itself happens on the node, not over this call, which still returns as soon as it reboots")
		healthTimeout := fs.Uint("health-timeout", 0, "seconds the new slot's janusd has to keep running before it's considered healthy and the upgrade is confirmed; 0 uses the node's own default (60s) - only meaningful with -wait-for-health")
		insecureSkip := fs.Bool("insecure-skip-signature-check", false, "accept UKIs not signed by a Janus release key - development bundles only: without the check, whoever can alter the bundle on its way to the node controls what it boots")
		allowSchematic := fs.Bool("allow-schematic-change", false, "accept a bundle built from another image schematic than the node's own - without it, an update that would drop the node's extensions is refused")
		allowHardware := fs.Bool("allow-unsupported-hardware", false, "accept a bundle whose kernel has no driver for the node's boot disk (install: the target disk) or one of its network interfaces - without it, it's refused: the node would never find its disk, or lose that network. Only for a machine whose devices change before it boots the release")
		kexecMode := fs.Bool("kexec", false, "reboot into the new slot by jumping into its kernel, without going through the firmware - seconds instead of a server's POST; when the node can't (Secure Boot and an unsigned bundle), it reboots through the firmware and says so")
		allowLoss := fs.Bool("allow-settings-loss", false, allowSettingsLossHelp)
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: janusctl lifecycle upgrade [-sha256 HEX] [-wait-for-health] [-health-timeout SECONDS] [-insecure-skip-signature-check] [-allow-schematic-change] [-allow-unsupported-hardware] [-allow-settings-loss] [-kexec] BUNDLE_DIR")
			os.Exit(2)
		}
		bundleDir := fs.Arg(0)
		sum := *sha256Flag
		if sum == "" {
			if data, err := os.ReadFile(filepath.Join(bundleDir, "rootfs.squashfs.sha256")); err == nil {
				sum = strings.TrimSpace(string(data))
			}
		}

		// Longer than ctx()'s default 10s - Upgrade writes the new
		// rootfs.squashfs/rootfs.verity to a partition device directly,
		// still fast for this project's image sizes, but no reason to
		// cut it close. Not related to -health-timeout at all: this
		// call returns once the node reboots, well before any health
		// confirmation (or possible revert) happens on a later boot.
		c, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		stream, err := janusv1beta1.NewLifecycleServiceClient(conn).Upgrade(c, &janusv1beta1.UpgradeRequest{
			Source:               &janusv1beta1.ImageSource{Reference: bundleDir, Sha256: sum, InsecureSkipSignatureCheck: *insecureSkip, AllowSchematicChange: *allowSchematic, AllowUnsupportedHardware: *allowHardware, AllowSettingsLoss: *allowLoss},
			WaitForHealth:        *waitForHealth,
			HealthTimeoutSeconds: uint32(*healthTimeout),
			RebootMode:           rebootMode(*kexecMode),
		})
		if err != nil {
			log.Fatalf("Upgrade: %v", err)
		}
		for {
			resp, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				log.Fatalf("Upgrade: %v", err)
			}
			fmt.Println(progressLine(os.Stdout, resp.GetStage(), resp.GetProgress(), true, resp.GetMessage()))
		}

	case "upload-release":
		fs := flag.NewFlagSet("lifecycle upload-release", flag.ExitOnError)
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: janusctl lifecycle upload-release BUNDLE_DIR")
			os.Exit(2)
		}
		bundleDir := fs.Arg(0)

		client := janusv1beta1.NewLifecycleServiceClient(conn)
		const chunkSize = 512 * 1024
		var stagingDir string
		for _, name := range []string{"rootfs.squashfs", "rootfs.verity", "uki-a.efi", "uki-b.efi"} {
			path := filepath.Join(bundleDir, name)
			data, err := os.ReadFile(path)
			if err != nil {
				log.Fatalf("UploadReleaseFile: read %s: %v", path, err)
			}

			c, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			stream, err := client.UploadReleaseFile(c)
			if err != nil {
				cancel()
				log.Fatalf("UploadReleaseFile: %s: %v", name, err)
			}

			// A Send() failure mid-stream (e.g. the server rejecting an
			// oversized file and closing its own end early) only ever
			// surfaces as a generic io.EOF here - the real status error
			// is only retrievable via CloseAndRecv(), never from Send()
			// itself (a real, easy-to-miss gRPC client-streaming
			// gotcha, confirmed by a real oversized-file test producing
			// exactly this: Send returned a bare "EOF" while the
			// server's own actual FailedPrecondition message was only
			// visible via CloseAndRecv). So a Send() error here just
			// stops sending further chunks and falls through to the
			// same CloseAndRecv() call below, rather than reporting the
			// meaningless EOF directly.
			sentFilename := false
			for offset := 0; offset < len(data); offset += chunkSize {
				req := &janusv1beta1.UploadReleaseFileRequest{Chunk: data[offset:min(offset+chunkSize, len(data))]}
				if !sentFilename {
					req.Filename, req.Size = name, uint64(len(data))
					sentFilename = true
				}
				if err := stream.Send(req); err != nil {
					break
				}
			}
			if !sentFilename {
				_ = stream.Send(&janusv1beta1.UploadReleaseFileRequest{Filename: name, Size: uint64(len(data))})
			}

			resp, err := stream.CloseAndRecv()
			cancel()
			if err != nil {
				log.Fatalf("UploadReleaseFile: %s: %v", name, err)
			}
			stagingDir = resp.GetStagingDir()
			fmt.Printf("Uploaded %s (%d bytes)\n", name, resp.GetBytesWritten())
		}
		fmt.Printf("Release bundle staged at %s - pass this as the source to 'janusctl lifecycle upgrade'\n", stagingDir)

	default:
		fmt.Fprintf(os.Stderr, "janusctl lifecycle: unknown subcommand %q\n", sub)
		usage()
		os.Exit(2)
	}
}

// runImage handles "image" subcommands - unlike every other command in
// this file, these never take a *grpc.ClientConn: they operate directly
// on a disk file offline, no janusd involved at all (see
// internal/diskseed's own package doc for why this exists).
func runImage(ctxName string, args []string) {
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}

	switch sub := args[0]; sub {
	case "rescue-volume":
		imageRescueVolume(args[1:])
	case "seed-controller":
		fs := flag.NewFlagSet("image seed-controller", flag.ExitOnError)
		controllerAddress := fs.String("controller-address", "", "address of a Controller (Janus Controller's node self-registration port, see dashboard/backend/register.go) for the node to announce itself to on first boot - required")
		controllerCA := fs.String("controller-ca", "", "path to the Controller's CA certificate (PEM) - the node uses this to verify it's talking to the real Controller before ever sending it a credential; required")
		controllerFleetRoot := fs.String("controller-fleet-root", "", "path to the Controller's fleet root (PEM) - optional: the node checks the Controller through its fleet first")
		token := fs.String("registration-token", "", "a token the node presents - the Controller's enrollment token admits it without approval, with the token's labels (optional)")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 || *controllerAddress == "" || *controllerCA == "" {
			fmt.Fprintln(os.Stderr, "usage: janusctl image seed-controller -controller-address HOST:PORT -controller-ca FILE [-controller-fleet-root FILE] [-registration-token TOKEN] DISK")
			os.Exit(2)
		}
		disk := fs.Arg(0)
		caCert, err := os.ReadFile(*controllerCA)
		if err != nil {
			log.Fatalf("seed-controller: read -controller-ca %s: %v", *controllerCA, err)
		}
		var fleetRoot []byte
		if *controllerFleetRoot != "" {
			if fleetRoot, err = os.ReadFile(*controllerFleetRoot); err != nil {
				log.Fatalf("seed-controller: read -controller-fleet-root %s: %v", *controllerFleetRoot, err)
			}
		}
		if err := diskseed.SeedController(disk, *controllerAddress, caCert, fleetRoot, *token); err != nil {
			log.Fatalf("seed-controller: %v", err)
		}
		fmt.Printf("wrote controller self-registration config to %s's STATE partition\n", disk)

	case "seed-fleet":
		fs := flag.NewFlagSet("image seed-fleet", flag.ExitOnError)
		rootFile := fs.String("fleet-root", "", "the fleet's root (PEM; janusctl fleet export) - default: the current fleet context's")
		bundleFile := fs.String("fleet-bundle", "", "the bundle the root signed (janusctl fleet export) - default: the current fleet context's")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: janusctl [-context NAME] image seed-fleet [-fleet-root FILE -fleet-bundle FILE] DISK")
			os.Exit(2)
		}
		root, bundle := fleetFiles(ctxName, *rootFile, *bundleFile)
		if err := diskseed.SeedFleet(fs.Arg(0), root, bundle); err != nil {
			log.Fatalf("seed-fleet: %v", err)
		}
		fmt.Printf("wrote the fleet to %s's STATE partition: the node lets its certificates in from its first boot\n", fs.Arg(0))

	case "seed-network":
		fs := flag.NewFlagSet("image seed-network", flag.ExitOnError)
		config := fs.String("config", "", "path to the network configuration (JSON, as `janusctl network get` prints it) - required")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 || *config == "" {
			fmt.Fprintln(os.Stderr, "usage: janusctl image seed-network -config FILE DISK")
			os.Exit(2)
		}
		data, err := os.ReadFile(*config)
		if err != nil {
			log.Fatalf("seed-network: read -config: %v", err)
		}
		cfg, err := netconfig.Parse(data)
		if err != nil {
			log.Fatalf("seed-network: %s: %v", *config, err)
		}
		if err := diskseed.SeedNetwork(fs.Arg(0), cfg); err != nil {
			log.Fatalf("seed-network: %v", err)
		}
		fmt.Printf("wrote the network configuration to %s's STATE partition\n", fs.Arg(0))

	default:
		fmt.Fprintf(os.Stderr, "janusctl image: unknown subcommand %q\n", sub)
		usage()
		os.Exit(2)
	}
}

func runHAProxy(conn *grpc.ClientConn, args []string) {
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	client := janusv1beta1.NewHAProxyServiceClient(conn)

	if runHAProxyFiles(client, args[0], args[1:]) || runHAProxyRuntime(client, args[0], args[1:]) {
		return
	}
	switch sub := args[0]; sub {
	case "acme":
		runACME(conn, args[1:])

	case "waf":
		runWAF(conn, args[1:])

	case "show-info":
		c, cancel := ctx()
		defer cancel()
		info, err := client.ShowInfo(c, &emptypb.Empty{})
		if err != nil {
			log.Fatalf("ShowInfo: %v", err)
		}
		fmt.Printf("Version:      %s\n", info.GetVersion())
		fmt.Printf("Uptime:       %ds\n", info.GetUptimeSeconds())
		fmt.Printf("Connections:  %d / %d\n", info.GetCurrentConnections(), info.GetMaxConnections())
		fmt.Printf("Dropped logs: %d\n", info.GetDroppedLogs())

	case "stats":
		c, cancel := ctx()
		defer cancel()
		resp, err := client.Stats(c, &emptypb.Empty{})
		if err != nil {
			log.Fatalf("Stats: %v", err)
		}
		os.Stdout.Write(resp.GetRawCsv())

	case "backends":
		c, cancel := ctx()
		defer cancel()
		resp, err := client.BackendList(c, &emptypb.Empty{})
		check("BackendList", err)
		tw := table("BACKEND", "SERVER", "ADDRESS", "STATE")
		for _, b := range resp.GetBackends() {
			if len(b.GetServers()) == 0 {
				fmt.Fprintf(tw, "%s	-	-	-\n", b.GetName())
			}
			for _, sv := range b.GetServers() {
				fmt.Fprintf(tw, "%s	%s	%s	%s\n", b.GetName(), sv.GetName(), sv.GetAddress(), sv.GetState())
			}
		}
		tw.Flush()

	case "server-state":
		var state janusv1beta1.ServerSetStateRequest_State
		ok := len(args) == 4
		if ok {
			state, ok = serverStateNames[args[3]]
		}
		if !ok {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy server-state BACKEND SERVER ready|drain|maint")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		_, err := client.ServerSetState(c, &janusv1beta1.ServerSetStateRequest{Backend: args[1], Server: args[2], State: state})
		check("ServerSetState", err)
		// What HAProxy reports now, as haproxy backends shows it.
		now := args[3]
		if resp, err := client.BackendList(c, &emptypb.Empty{}); err == nil {
			for _, b := range resp.GetBackends() {
				for _, sv := range b.GetServers() {
					if b.GetName() == args[1] && sv.GetName() == args[2] {
						now = sv.GetState()
					}
				}
			}
		}
		fmt.Printf("%s/%s: %s - until HAProxy's next reload, which takes haproxy.cfg's state again\n", args[1], args[2], now)

	case "reload":
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy reload")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		resp, err := client.Reload(c, &emptypb.Empty{})
		check("Reload", err)
		if !resp.GetSuccess() {
			log.Fatalf("HAProxy didn't reload: %s", firstOr(resp.GetMessage(), "no reason given"))
		}
		fmt.Println("HAProxy reloaded: a new process serves haproxy.cfg and its files as saved - server-state, map-set and acl-add changes are gone")

	case "get-config":
		fs := flag.NewFlagSet("haproxy get-config", flag.ExitOnError)
		version := fs.Uint64("version", 0, "this version of config-history instead")
		parseAnywhere(fs, args[1:])
		c, cancel := ctx()
		defer cancel()
		var cfg []byte
		var redacted bool
		if *version != 0 {
			resp, err := client.ConfigVersion(c, &janusv1beta1.ConfigVersionRequest{Id: *version})
			check("ConfigVersion", err)
			cfg, redacted = resp.GetConfig(), resp.GetRedacted()
		} else {
			resp, err := client.GetConfig(c, &emptypb.Empty{})
			if err != nil {
				log.Fatalf("GetConfig: %v", err)
			}
			cfg, redacted = resp.GetConfig(), resp.GetRedacted()
		}
		os.Stdout.Write(cfg)
		if redacted {
			fmt.Fprintln(os.Stderr, "janusctl: secrets masked (<redacted>): this certificate may read the configuration, not apply one")
		}

	case "config-history":
		runConfigHistory(client, args[1:])

	case "config-revert":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy config-revert ID")
			os.Exit(2)
		}
		id, err := strconv.ParseUint(args[1], 10, 64)
		if err != nil || id == 0 {
			fmt.Fprintf(os.Stderr, "janusctl: %q isn't a version ID (config-history lists them)\n", args[1])
			os.Exit(2)
		}
		applyConfig(client, &janusv1beta1.ApplyConfigRequest{Version: id})

	case "apply-config":
		fs := flag.NewFlagSet("haproxy apply-config", flag.ExitOnError)
		ifSHA := fs.String("if-sha256", "", "apply only if the node's configuration still has this SHA-256 (get-config's, through sha256sum)")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy apply-config FILE [-if-sha256 HEX]")
			os.Exit(2)
		}
		data, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			log.Fatalf("read %s: %v", fs.Arg(0), err)
		}
		if *ifSHA != "" {
			// A node from before the field would apply anyway: read
			// first. A newer one compares again under its apply lock.
			c, cancel := ctx()
			resp, err := client.GetConfig(c, &emptypb.Empty{})
			cancel()
			check("GetConfig", err)
			if !strings.EqualFold(resp.GetSha256(), *ifSHA) {
				log.Fatalf("janusctl: the node's configuration has SHA-256 %s, not %s: it changed since it was read", resp.GetSha256(), *ifSHA)
			}
		}
		applyConfig(client, &janusv1beta1.ApplyConfigRequest{Config: data, ExpectedSha256: *ifSHA})

	case "map-list":
		c, cancel := ctx()
		defer cancel()
		resp, err := client.MapList(c, &emptypb.Empty{})
		if err != nil {
			log.Fatalf("MapList: %v", err)
		}
		for _, name := range resp.GetMaps() {
			fmt.Println(name)
		}

	case "map-get":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy map-get MAP")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		resp, err := client.MapGet(c, &janusv1beta1.MapGetRequest{Map: args[1]})
		if err != nil {
			log.Fatalf("MapGet: %v", err)
		}
		for k, v := range resp.GetEntries() {
			fmt.Printf("%s %s\n", k, v)
		}

	case "map-set":
		if len(args) != 4 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy map-set MAP KEY VALUE")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		_, err := client.MapUpdate(c, &janusv1beta1.MapUpdateRequest{Map: args[1], Key: args[2], Value: args[3]})
		if err != nil {
			log.Fatalf("MapUpdate: %v", err)
		}

	case "map-delete":
		if len(args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy map-delete MAP KEY")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		_, err := client.MapUpdate(c, &janusv1beta1.MapUpdateRequest{Map: args[1], Key: args[2], Delete: true})
		if err != nil {
			log.Fatalf("MapUpdate: %v", err)
		}

	case "acl-add":
		if len(args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy acl-add ACL VALUE")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		_, err := client.ACLUpdate(c, &janusv1beta1.ACLUpdateRequest{Acl: args[1], Value: args[2]})
		if err != nil {
			log.Fatalf("ACLUpdate: %v", err)
		}

	case "acl-delete":
		if len(args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy acl-delete ACL VALUE")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		_, err := client.ACLUpdate(c, &janusv1beta1.ACLUpdateRequest{Acl: args[1], Value: args[2], Delete: true})
		if err != nil {
			log.Fatalf("ACLUpdate: %v", err)
		}

	case "cert-list":
		c, cancel := ctx()
		defer cancel()
		resp, err := client.CertificateList(c, &emptypb.Empty{})
		if err != nil {
			log.Fatalf("CertificateList: %v", err)
		}
		for _, cert := range resp.GetCertificates() {
			fmt.Printf("%s\tnotAfter=%s\tstatus=%s\n", cert.GetName(), cert.GetNotAfter(), cert.GetStatus())
		}

	case "cert-upload":
		fs := flag.NewFlagSet("haproxy cert-upload", flag.ExitOnError)
		crtList := fs.String("crt-list", "", "bind into this crt-list (a 'bind ... ssl crt-list <path>' already in the running config) - leave empty to only upload, not bind")
		sni := fs.String("sni", "", "comma-separated SNI names to scope the binding to (only meaningful with -crt-list)")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 2 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy cert-upload [-crt-list PATH] [-sni host1,host2] NAME FILE")
			os.Exit(2)
		}
		name, file := fs.Arg(0), fs.Arg(1)
		data, err := os.ReadFile(file)
		if err != nil {
			log.Fatalf("read %s: %v", file, err)
		}
		var sniList []string
		if *sni != "" {
			sniList = strings.Split(*sni, ",")
		}
		c, cancel := ctx()
		defer cancel()
		_, err = client.CertificateUpload(c, &janusv1beta1.CertificateUploadRequest{
			Name: name, PemBundle: data, CrtList: *crtList, Sni: sniList,
		})
		if err != nil {
			log.Fatalf("CertificateUpload: %v", err)
		}

	case "cert-delete":
		fs := flag.NewFlagSet("haproxy cert-delete", flag.ExitOnError)
		crtList := fs.String("crt-list", "", "unbind from this crt-list before deleting - required if the certificate is still bound anywhere")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: janusctl haproxy cert-delete [-crt-list PATH] NAME")
			os.Exit(2)
		}
		c, cancel := ctx()
		defer cancel()
		_, err := client.CertificateDelete(c, &janusv1beta1.CertificateDeleteRequest{Name: fs.Arg(0), CrtList: *crtList})
		if err != nil {
			log.Fatalf("CertificateDelete: %v", err)
		}

	default:
		fmt.Fprintf(os.Stderr, "janusctl haproxy: unknown subcommand %q\n", sub)
		usage()
		os.Exit(2)
	}
}

// rebootMode is the Upgrade's RebootMode for -kexec.
func rebootMode(kexec bool) janusv1beta1.RebootMode {
	if kexec {
		return janusv1beta1.RebootMode_REBOOT_MODE_KEXEC
	}
	return janusv1beta1.RebootMode_REBOOT_MODE_DEFAULT
}
