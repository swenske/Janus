package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/acme"
	"github.com/swenske/Janus/internal/apicompat"
	"github.com/swenske/Janus/internal/clusters"
	"github.com/swenske/Janus/internal/netconfig"
	"github.com/swenske/Janus/internal/pki"
)

// janusctl cluster as a cluster's orchestrator, for a fleet without a
// Controller (docs/cluster.md phase 3, docs/guide/clusters.md "Without a
// Controller"): the Controller's engine (internal/clusters) run from this
// machine, on the fleet context's nodes. The clusters live in the
// context's directory - versions, state, journal, and the cluster's CA,
// its key 0600 like the fleet's issuing key. The members' locks are
// advisory: an admin's certificate gets through with the cluster's id,
// which this orchestrator sends.

// clusterCtlVerbs are the cluster commands that orchestrate - no node to
// reach first; the others are one node's primitives (runCluster).
var clusterCtlVerbs = map[string]bool{
	"create": true, "apply": true, "check": true, "add": true, "remove": true, "replace": true, "upgrade": true, "delete": true,
	"vars": true, "certificate": true, "tickets": true, "list": true, "journal": true, "checkout": true,
	"balancer": true, "readdress": true, "letsencrypt": true, "security-secret": true,
}

// clusterCtl is the orchestrator for one fleet context.
type clusterCtl struct {
	*clusters.Engine
	ctxName string
	cfg     *cliConfig
	c       *cliContext
	cert    tls.Certificate

	mu    sync.Mutex
	conns map[string]*grpc.ClientConn
}

func openClusterCtl(globalCtx string) *clusterCtl {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	name, c := currentContext(cfg, globalCtx)
	if c == nil || c.Fleet == nil {
		log.Fatalf("janusctl cluster: %q isn't a fleet context - a cluster without a Controller is run from its fleet's (janusctl fleet init); a Controller's are on its Clusters page", name)
	}
	if c.Fleet.Pending {
		log.Fatalf("janusctl cluster: context %q waits for its issuing CA: janusctl fleet issuer accept GRANT", name)
	}
	if c.Role != pki.RoleAdmin {
		log.Fatalf("janusctl cluster: context %q signs as %s - a cluster's orchestrator acts as %s", name, c.Role, pki.RoleAdmin)
	}
	cert, err := fleetClientCert(name, c, nil)
	if err != nil {
		log.Fatal(err)
	}
	_ = cfg.save()
	store, err := clusters.Open(contextDir(name), nil)
	if err != nil {
		log.Fatal(err)
	}
	o := &clusterCtl{ctxName: name, cfg: cfg, c: c, cert: cert, conns: map[string]*grpc.ClientConn{}}
	o.Engine = &clusters.Engine{
		Store:       store,
		Nodes:       clusters.GRPC{Conn: o.conn, ConfirmFirewall: o.confirmFirewall, ConfirmSecurity: o.confirmSecurity},
		Ready:       o.ready,
		ManagedBy:   "janusctl fleet " + c.Fleet.Name,
		Advisory:    true,
		MoveNetwork: o.moveNetwork,
		Release:     o.release,
		Forget:      o.forget,
	}
	return o
}

func (o *clusterCtl) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range o.conns {
		c.Close()
	}
}

// node is the context's node named name.
func (o *clusterCtl) node(name string) (ctxNode, error) {
	for _, n := range o.c.Nodes {
		if n.Name == name {
			return n, nil
		}
	}
	return ctxNode{}, fmt.Errorf("no node %q in context %q (janusctl fleet adopt)", name, o.ctxName)
}

func (o *clusterCtl) dial(m clusters.Member) (*grpc.ClientConn, error) {
	n, err := o.node(m.NodeID)
	if err != nil {
		return nil, err
	}
	return o.dialAt(n, n.Address)
}

// dialAt is a connection to node n at endpoint.
func (o *clusterCtl) dialAt(n ctxNode, endpoint string) (*grpc.ClientConn, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(n.CAPEM)) {
		return nil, fmt.Errorf("%s: no CA in the context", n.Name)
	}
	return apicompat.NewClient(endpoint, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{o.cert}, RootCAs: pool, MinVersion: tls.VersionTLS13})))
}

// moveNetwork is the engine's MoveNetwork: cfg on trial on member m's
// node, confirmed over a new connection where it answers then, and the
// context's node following it there.
func (o *clusterCtl) moveNetwork(ctx context.Context, m clusters.Member, cfg *janusv1beta1.NetworkConfig) error {
	n, err := o.node(m.NodeID)
	if err != nil {
		return err
	}
	conn, err := o.conn(ctx, m)
	if err != nil {
		return err
	}
	actx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stream, err := janusv1beta1.NewNetworkServiceClient(conn).NetworkConfigApply(actx, &janusv1beta1.NetworkConfigApplyRequest{Config: cfg, ConfirmTimeoutSeconds: uint32(clusters.MoveWindow / time.Second)})
	if err != nil {
		return err
	}
	var addrs []string
	revertAt := time.Now().Add(clusters.MoveWindow)
	lost, got := false, 0
	// A change taking the address this call came in on: its stream can't
	// outlive it, its first messages included (netconfig.ApplyGrace).
	var grace *time.Timer
	dropping := netconfig.DropsEndpoint(cfg, n.Address)
	if dropping {
		grace = time.AfterFunc(netconfig.ApplyGrace, cancel)
	}
	defer func() {
		if grace != nil {
			grace.Stop()
		}
	}()
	for {
		resp, err := stream.Recv()
		if err != nil {
			code := status.Code(err)
			if errors.Is(err, io.EOF) {
				break
			}
			if (got > 0 || dropping) && (code == codes.Unavailable || code == codes.DeadlineExceeded || code == codes.Canceled) {
				// The connection lost with the address it came in on:
				// expected - "applying" may have gone with it, the
				// confirmation tells whether the node applied it.
				lost = true
				break
			}
			return errors.New(status.Convert(err).Message())
		}
		got++
		if resp.GetRevertAtUnix() != 0 {
			revertAt = time.Unix(resp.GetRevertAtUnix(), 0)
		}
		if len(resp.GetAddresses()) > 0 {
			addrs = resp.GetAddresses()
		}
	}
	candidates := netconfig.ConfirmEndpoints(n.Address, cfg, addrs, lost)
	var last error
	for time.Now().Before(revertAt.Add(-time.Second)) {
		for _, ep := range candidates {
			if last = o.confirmNetworkAt(n, ep); last == nil {
				return o.moved(m, ep)
			}
			if status.Code(last) == codes.FailedPrecondition {
				return errors.New(netconfig.NothingOnTrial(time.Now(), revertAt, status.Convert(last).Message()))
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("couldn't confirm over %s before the node reverts (%s) - it goes back to its previous configuration by itself", strings.Join(candidates, ", "), status.Convert(last).Message())
}

// confirmNetworkAt confirms node n's network configuration on trial over
// a new connection to endpoint.
func (o *clusterCtl) confirmNetworkAt(n ctxNode, endpoint string) error {
	conn, err := o.dialAt(n, endpoint)
	if err != nil {
		return err
	}
	defer conn.Close()
	c, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	_, err = janusv1beta1.NewNetworkServiceClient(conn).NetworkConfigConfirm(c, &emptypb.Empty{}, grpc.WaitForReady(true))
	return err // a status: FailedPrecondition is "nothing on trial"
}

// moved records that member m's node answers at endpoint now: the
// context's node, and the connection made again there.
func (o *clusterCtl) moved(m clusters.Member, endpoint string) error {
	o.mu.Lock()
	if c, ok := o.conns[m.Name]; ok {
		c.Close()
		delete(o.conns, m.Name)
	}
	o.mu.Unlock()
	for i := range o.c.Nodes {
		if o.c.Nodes[i].Name == m.NodeID {
			if o.c.Nodes[i].Address == endpoint {
				return nil
			}
			fmt.Printf("  %s moved: the context reaches it at %s now (was %s)\n", m.NodeID, endpoint, o.c.Nodes[i].Address)
			o.c.Nodes[i].Address = endpoint
		}
	}
	return o.cfg.save()
}

// forget is the engine's Forget: member m's node, released, out of the
// context - the entry would name its replacement's address.
func (o *clusterCtl) forget(_ context.Context, m clusters.Member) error {
	o.mu.Lock()
	if c, ok := o.conns[m.Name]; ok {
		c.Close()
		delete(o.conns, m.Name)
	}
	o.mu.Unlock()
	n := len(o.c.Nodes)
	o.c.Nodes = slices.DeleteFunc(o.c.Nodes, func(x ctxNode) bool { return x.Name == m.NodeID })
	if len(o.c.Nodes) == n {
		return nil
	}
	if err := o.cfg.save(); err != nil {
		return err
	}
	fmt.Printf("  %s is out of context %s: powered off, its address %s its replacement's now (janusctl fleet adopt to bring it back once reinstalled)\n", m.NodeID, o.ctxName, m.Address)
	return nil
}

// release is the engine's Release: member m, out of the cluster, gives
// its address up - its node powered off.
func (o *clusterCtl) release(ctx context.Context, m clusters.Member) error {
	conn, err := o.conn(ctx, m)
	if err != nil {
		return err
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := janusv1beta1.NewSystemServiceClient(conn).Shutdown(sctx, &emptypb.Empty{}); err != nil {
		return fmt.Errorf("powering %s off: %s", m.Name, status.Convert(err).Message())
	}
	fmt.Printf("  %s is powering off: its address goes to its replacement\n", m.Name)
	return nil
}

// conn is member m's connection, made once.
func (o *clusterCtl) conn(_ context.Context, m clusters.Member) (grpc.ClientConnInterface, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c, ok := o.conns[m.Name]; ok {
		return c, nil
	}
	c, err := o.dial(m)
	if err != nil {
		return nil, err
	}
	o.conns[m.Name] = c
	return c, nil
}

// confirmFirewall confirms m's ruleset on trial over fresh connections,
// until shortly before it reverts: one that shuts this machine out can't
// be, and reverts by itself.
func (o *clusterCtl) confirmFirewall(_ context.Context, m clusters.Member, revertAt time.Time) error {
	return o.confirmTrial(m, revertAt, "ruleset", func(c context.Context, conn *grpc.ClientConn) error {
		_, err := janusv1beta1.NewNetworkServiceClient(conn).FirewallConfirm(c, &emptypb.Empty{}, grpc.WaitForReady(true))
		return err
	})
}

func (o *clusterCtl) confirmSecurity(_ context.Context, m clusters.Member, revertAt time.Time) error {
	return o.confirmTrial(m, revertAt, "policy", func(c context.Context, conn *grpc.ClientConn) error {
		_, err := janusv1beta1.NewSecurityServiceClient(conn).SecurityConfirm(c, &emptypb.Empty{}, grpc.WaitForReady(true))
		return err
	})
}

// confirmTrial confirms what is on trial on m - over a connection opened
// after it was applied, as the node wants - until shortly before it
// reverts at revertAt.
func (o *clusterCtl) confirmTrial(m clusters.Member, revertAt time.Time, what string, confirm func(context.Context, *grpc.ClientConn) error) error {
	var last error
	for time.Until(revertAt) > 2*time.Second {
		if last = o.confirmFresh(m, confirm); last == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("couldn't reach the node over a new connection - the %s reverts by itself: %v", what, last)
}

func (o *clusterCtl) confirmFresh(m clusters.Member, confirm func(context.Context, *grpc.ClientConn) error) error {
	conn, err := o.dial(m)
	if err != nil {
		return err
	}
	defer conn.Close()
	c, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return confirm(c, conn)
}

// ready: m's node is one of the context's.
func (o *clusterCtl) ready(_ context.Context, m clusters.Member) error {
	_, err := o.node(m.NodeID)
	return err
}

// cluster is the context's cluster named name.
func (o *clusterCtl) cluster(name string) *clusters.Cluster {
	for _, c := range o.Store.List() {
		if c.Name == name {
			return c
		}
	}
	log.Fatalf("janusctl cluster: no cluster %q in context %q (janusctl cluster list)", name, o.ctxName)
	return nil
}

// forCluster is a context for cluster id's calls: its id lets them
// through the members' advisory locks.
func forCluster(id string, timeout time.Duration) (context.Context, context.CancelFunc) {
	c, cancel := context.WithTimeout(context.Background(), timeout)
	return metadata.AppendToOutgoingContext(c, pki.ClusterApplyKey, id), cancel
}

// exclusive holds cluster id's lock file while an operation runs: one at
// a time from this machine.
func (o *clusterCtl) exclusive(id string) func() {
	dir := filepath.Join(contextDir(o.ctxName), "clusters", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		log.Fatalf("janusctl cluster: another janusctl works on this cluster: wait for it")
	}
	return func() { f.Close() }
}

// report prints what cluster id's journal got since since, oldest first.
func (o *clusterCtl) report(id string, since time.Time) {
	entries := o.Store.Entries(id, 200)
	slices.Reverse(entries)
	for _, e := range entries {
		if e.Time.Before(since) {
			continue
		}
		line := e.Message
		if e.Error != "" {
			line += ": " + e.Error
		}
		fmt.Println("  " + line)
	}
}

// member is the member a node of the context makes: its name, the
// address the others reach it on - the context's, unless address says.
func (o *clusterCtl) member(node, address string) clusters.Member {
	n, err := o.node(node)
	if err != nil {
		log.Fatal(err)
	}
	if address == "" {
		host, _, err := net.SplitHostPort(n.Address)
		if ip := net.ParseIP(host); err != nil || ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			log.Fatalf("janusctl cluster: %s's address in the context is %s - not where the other members reach it: give that IP (-address %s=IP)", n.Name, n.Address, n.Name)
		}
		address = host
	}
	return clusters.Member{NodeID: n.Name, Name: n.Name, Address: address}
}

// addresses parses -address NODE=IP flags.
type addresses map[string]string

func (a addresses) String() string { return "" }
func (a addresses) Set(v string) error {
	node, ip, ok := strings.Cut(v, "=")
	if !ok || net.ParseIP(ip) == nil {
		return fmt.Errorf("%q: NODE=IP", v)
	}
	a[node] = ip
	return nil
}

// stringList parses a repeatable flag, commas splitting a value too.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }
func (l *stringList) Set(s string) error {
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			*l = append(*l, v)
		}
	}
	return nil
}

// memberVars parses -var KEY=VALUE flags.
type memberVars map[string]string

func (v memberVars) String() string { return "" }
func (v memberVars) Set(s string) error {
	k, val, ok := strings.Cut(s, "=")
	if !ok || k == "" {
		return fmt.Errorf("%q: KEY=VALUE", s)
	}
	v[k] = val
	return nil
}

// readConfigDir is a cluster's configuration in dir: haproxy.cfg,
// files/..., keepalived.conf, bird.conf, firewall.nft.
func readConfigDir(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || (rel != "files" && !strings.HasPrefix(rel, "files/"))) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[rel] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := clusters.CheckFiles(files); err != nil {
		return nil, fmt.Errorf("%s: %w - a file holding a key goes to the members with janusctl cluster certificate", dir, err)
	}
	return files, nil
}

// lineChanges is how many lines b adds to a and takes away (an LCS).
func lineChanges(a, b []byte) (added, removed int) {
	x, y := strings.Split(string(a), "\n"), strings.Split(string(b), "\n")
	if len(a) == 0 {
		x = nil
	}
	if len(b) == 0 {
		y = nil
	}
	lcs := make([][]int, len(x)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	common := lcs[0][0]
	return len(y) - common, len(x) - common
}

func clusterCtlUsage(verb string) {
	printHelp(os.Stderr, commands.sub("cluster").sub(verb), []string{"cluster", verb})
	os.Exit(2)
}

func runClusterCtl(globalCtx string, args []string) {
	actor := func(o *clusterCtl) string { return o.c.User }
	switch args[0] {
	case "list":
		o := openClusterCtl(globalCtx)
		defer o.close()
		tw := table("CLUSTER", "ID", "MEMBERS", "VERSION", "MANAGES")
		for _, c := range o.Store.List() {
			var names []string
			for _, m := range c.Members {
				names = append(names, m.Name)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", c.Name, clusters.ShortID(c.ID), strings.Join(names, ","), c.Desired, strings.Join(c.Managed, ","))
		}
		_ = tw.Flush()
	case "create":
		fs := flag.NewFlagSet("cluster create", flag.ExitOnError)
		source := fs.String("source", "", "the node whose configuration becomes version 1, its certificates and keys every member's")
		port := fs.Int("peers-port", clusters.DefaultPeersPort, "HAProxy's peers port")
		dir := fs.String("dir", "", "write version 1's files there, to edit and apply")
		addr := addresses{}
		fs.Var(addr, "address", "NODE=IP: the address the other members reach NODE on (default: the context's)")
		parseAnywhere(fs, args[1:])
		if fs.NArg() < 2 || *source == "" {
			clusterCtlUsage("create")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		name, nodes := fs.Arg(0), fs.Args()[1:]
		if !slices.Contains(nodes, *source) {
			log.Fatalf("janusctl cluster create: the source %s is one of the nodes", *source)
		}
		var members []clusters.Member
		for _, n := range nodes {
			members = append(members, o.member(n, addr[n]))
		}
		c, err := o.Store.Create(name, *port, []string{"haproxy", "files"})
		check("cluster create", err)
		c, err = o.Store.Update(c.ID, func(c *clusters.Cluster) error {
			c.Members, c.SecretsFrom = members, *source
			return nil
		})
		check("cluster create", err)
		defer o.exclusive(c.ID)()
		since := time.Now()
		o.Journal(c.ID, actor(o), "create", "", 0, "cluster %s created with %d members, from %s", name, len(members), *source)
		fmt.Printf("Cluster %s (%s): checking %s, then joining them\n", name, clusters.ShortID(c.ID), strings.Join(nodes, ", "))
		ctx, cancel := forCluster(c.ID, 10*time.Minute)
		defer cancel()
		if err := o.Create(ctx, c.ID, *source, actor(o)); err != nil {
			o.report(c.ID, since)
			// Back as it was: the members leave, the record goes.
			_ = o.Remove(ctx, c.ID, true)
			log.Fatalf("janusctl cluster create: %v - nothing kept; the members left it", err)
		}
		o.report(c.ID, since)
		if *dir != "" {
			writeVersion(o, c.ID, 1, *dir)
		}
		fmt.Printf("Cluster %s: %d members, version 1 from %s on each. Its configuration: janusctl cluster checkout %s DIR, edit, janusctl cluster apply %s DIR.\n", name, len(members), *source, name, name)
	case "checkout":
		fs := flag.NewFlagSet("cluster checkout", flag.ExitOnError)
		version := fs.Int("version", 0, "this version (default: the one the members run)")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 2 {
			clusterCtlUsage("checkout")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		n := *version
		if n == 0 {
			n = c.Desired
		}
		writeVersion(o, c.ID, n, fs.Arg(1))
	case "apply":
		fs := flag.NewFlagSet("cluster apply", flag.ExitOnError)
		manage := fs.String("manage", "", "what the cluster manages from now on: haproxy,files,acme,vrrp,bgp,firewall (default: as before)")
		dryRun := fs.Bool("dry-run", false, "say what would change, change nothing")
		note := fs.String("m", "", "what this version changes")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 2 {
			clusterCtlUsage("apply")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		files, err := readConfigDir(fs.Arg(1))
		check("cluster apply", err)
		managed := c.Managed
		if *manage != "" {
			managed = strings.Split(*manage, ",")
			for _, d := range managed {
				if !slices.Contains(clusters.Domains, d) {
					log.Fatalf("janusctl cluster apply: -manage: unknown domain %q (%s)", d, strings.Join(clusters.Domains, ", "))
				}
			}
		}
		var current map[string][]byte
		if v, err := o.Store.Version(c.ID, c.Desired); err == nil {
			current = v.Content
		}
		changed := printChanges(current, files)
		if !slices.Equal(managed, c.Managed) {
			fmt.Printf("  manages %s (was %s)\n", strings.Join(managed, ","), strings.Join(c.Managed, ","))
		}
		// A member that doesn't run the version, or that the last check
		// found drifted or released: the apply puts it back, whether or
		// not the directory changed.
		stale := false
		st := o.Store.State(c.ID)
		for _, m := range c.Members {
			if ms := st.Members[m.Name]; ms.Applied != c.Desired || len(ms.Drift) > 0 || len(ms.Released) > 0 {
				stale = true
			}
		}
		if *dryRun {
			return
		}
		if !changed && slices.Equal(managed, c.Managed) && !stale {
			fmt.Printf("Cluster %s: every member runs version %d already - nothing to apply\n", c.Name, c.Desired)
			return
		}
		defer o.exclusive(c.ID)()
		since := time.Now()
		n := c.Desired
		if changed {
			v, err := o.Store.NewVersion(c.ID, actor(o), *note, files)
			check("cluster apply", err)
			n = v.Version
			o.Journal(c.ID, actor(o), "version", "", n, "version %d made: %s", n, clusters.ListOrNone([]string{*note}))
		}
		if !slices.Equal(managed, c.Managed) {
			check("cluster apply", o.SetManaged(c.ID, managed, n, actor(o)))
		}
		ctx, cancel := forCluster(c.ID, 10*time.Minute)
		defer cancel()
		err = o.Apply(ctx, c.ID, n, nil, actor(o))
		o.report(c.ID, since)
		check("cluster apply", err)
		fmt.Printf("Cluster %s: version %d on every member\n", c.Name, n)
	case "check":
		fs := flag.NewFlagSet("cluster check", flag.ExitOnError)
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 1 {
			clusterCtlUsage("check")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		defer o.exclusive(c.ID)()
		since := time.Now()
		ctx, cancel := forCluster(c.ID, 5*time.Minute)
		defer cancel()
		o.Reconcile(ctx, c)
		o.report(c.ID, since)
		if !printClusterCheck(c, o.Store.State(c.ID)) {
			os.Exit(1)
		}
	case "add":
		fs := flag.NewFlagSet("cluster add", flag.ExitOnError)
		address := fs.String("address", "", "the address the other members reach the node on (default: the context's)")
		vars := memberVars{}
		fs.Var(vars, "var", "KEY=VALUE: a variable the cluster's templates use for it, repeatable")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 2 {
			clusterCtlUsage("add")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		defer o.exclusive(c.ID)()
		since := time.Now()
		ctx, cancel := forCluster(c.ID, 10*time.Minute)
		defer cancel()
		m := o.member(fs.Arg(1), *address)
		if len(vars) > 0 {
			m.Vars = vars
		}
		err := o.AddMember(ctx, c.ID, m, actor(o))
		o.report(c.ID, since)
		check("cluster add", err)
	case "remove":
		fs := flag.NewFlagSet("cluster remove", flag.ExitOnError)
		force := fs.Bool("force", false, "even if it doesn't drain or answer - a node gone for good")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 2 {
			clusterCtlUsage("remove")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		defer o.exclusive(c.ID)()
		since := time.Now()
		ctx, cancel := forCluster(c.ID, 10*time.Minute)
		defer cancel()
		err := o.RemoveMember(ctx, c.ID, fs.Arg(1), *force, actor(o))
		o.report(c.ID, since)
		check("cluster remove", err)
	case "replace":
		fs := flag.NewFlagSet("cluster replace", flag.ExitOnError)
		address := fs.String("address", "", "the address the other members reach the new node on (default: the context's)")
		vars := memberVars{}
		fs.Var(vars, "var", "KEY=VALUE: a variable the cluster's templates use for it, repeatable (default: the old member's)")
		newImage := fs.Bool("new-image", false, "the new node may run another image - the cluster changing image member by member")
		keep := fs.Bool("keep-address", false, "NEW takes OLD's address over once OLD has left - OLD is powered off")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 3 {
			clusterCtlUsage("replace")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		old, node := fs.Arg(1), fs.Arg(2)
		m := o.member(node, *address)
		if len(vars) > 0 {
			m.Vars = vars
		}
		defer o.exclusive(c.ID)()
		since := time.Now()
		ctx, cancel := forCluster(c.ID, 20*time.Minute)
		defer cancel()
		if *keep {
			fmt.Printf("Cluster %s: %s joins drained, learns its stick tables; %s is drained, leaves and powers off; %s takes its address and comes into service\n", c.Name, node, old, node)
		} else {
			fmt.Printf("Cluster %s: %s joins drained, learns its stick tables, then takes %s's place\n", c.Name, node, old)
		}
		err := o.Replace(ctx, c.ID, old, m, clusters.ReplaceOptions{NewImage: *newImage, KeepAddress: *keep}, actor(o))
		o.report(c.ID, since)
		check("cluster replace", err)
		if *keep {
			fmt.Printf("%s replaced %s, at its address. %s is powered off, out of the context\n", node, old, old)
		} else {
			fmt.Printf("%s replaced %s. %s is on its own, still drained until it reboots (janusctl -n %s cluster undrain to use it again)\n", node, old, old, old)
		}
	case "readdress":
		fs := flag.NewFlagSet("cluster readdress", flag.ExitOnError)
		gateway := fs.String("gateway", "", "the interface's IPv4 default gateway")
		gateway6 := fs.String("gateway6", "", "its IPv6 default gateway")
		parseAnywhere(fs, args[1:])
		if fs.NArg() < 3 {
			clusterCtlUsage("readdress")
		}
		to := clusters.Addressing{Addresses: fs.Args()[2:], Gateway: *gateway, Gateway6: *gateway6}
		if err := to.Check(); err != nil {
			log.Fatalf("janusctl cluster readdress: %v", err)
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		name := fs.Arg(1)
		defer o.exclusive(c.ID)()
		since := time.Now()
		ctx, cancel := forCluster(c.ID, 20*time.Minute)
		defer cancel()
		fmt.Printf("Cluster %s: %s drained, moved to %s on trial, the members told, back in service\n", c.Name, name, to)
		err := o.Readdress(ctx, c.ID, name, to, actor(o))
		o.report(c.ID, since)
		check("cluster readdress", err)
		fmt.Printf("%s is at %s\n", name, to.Address())
	case "upgrade":
		runClusterUpgrade(globalCtx, args)
	case "delete":
		fs := flag.NewFlagSet("cluster delete", flag.ExitOnError)
		force := fs.Bool("force", false, "even if a member doesn't answer")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 1 {
			clusterCtlUsage("delete")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		release := o.exclusive(c.ID)
		ctx, cancel := forCluster(c.ID, 5*time.Minute)
		defer cancel()
		err := o.Remove(ctx, c.ID, *force)
		release()
		check("cluster delete", err)
		fmt.Printf("Cluster %s deleted: its members are on their own again, its CA gone\n", c.Name)
	case "vars":
		fs := flag.NewFlagSet("cluster vars", flag.ExitOnError)
		parseAnywhere(fs, args[1:])
		if fs.NArg() < 2 {
			clusterCtlUsage("vars")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		member := fs.Arg(1)
		if c.Member(member) == nil {
			log.Fatalf("janusctl cluster vars: %s isn't a member of %s", member, c.Name)
		}
		if fs.NArg() > 2 {
			c2, err := o.Store.Update(c.ID, func(c *clusters.Cluster) error {
				m := c.Member(member)
				if m.Vars == nil {
					m.Vars = map[string]string{}
				}
				for _, kv := range fs.Args()[2:] {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || k == "" {
						return fmt.Errorf("%q: KEY=VALUE (KEY= unsets it)", kv)
					}
					if v == "" {
						delete(m.Vars, k)
					} else {
						m.Vars[k] = v
					}
				}
				return c.Check()
			})
			check("cluster vars", err)
			c = c2
		}
		vars := c.Member(member).Vars
		keys := make([]string, 0, len(vars))
		for k := range vars {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("%s=%s\n", k, vars[k])
		}
		if fs.NArg() > 2 {
			fmt.Fprintf(os.Stderr, "The next apply renders %s's templates with them: janusctl cluster apply %s DIR\n", member, c.Name)
		}
	case "certificate":
		fs := flag.NewFlagSet("cluster certificate", flag.ExitOnError)
		name := fs.String("name", "", "its name in HAProxy's store (default: the file's)")
		crtList := fs.String("crt-list", "", "a crt-list to bind it into")
		sni := fs.String("sni", "", "the names it's served for in that crt-list, comma-separated")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 2 {
			clusterCtlUsage("certificate")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		pemBundle, err := os.ReadFile(fs.Arg(1))
		check("cluster certificate", err)
		if *name == "" {
			*name = filepath.Base(fs.Arg(1))
		}
		req := &janusv1beta1.CertificateUploadRequest{Name: *name, PemBundle: pemBundle, CrtList: *crtList}
		if *sni != "" {
			req.Sni = strings.Split(*sni, ",")
		}
		defer o.exclusive(c.ID)()
		since := time.Now()
		ctx, cancel := forCluster(c.ID, 5*time.Minute)
		defer cancel()
		err = o.UploadCertificate(ctx, c.ID, req, actor(o))
		o.report(c.ID, since)
		check("cluster certificate", err)
	case "tickets":
		fs := flag.NewFlagSet("cluster tickets", flag.ExitOnError)
		renew := fs.Bool("renew", false, "replace every key of the ring at once")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 1 {
			clusterCtlUsage("tickets")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		defer o.exclusive(c.ID)()
		since := time.Now()
		ctx, cancel := forCluster(c.ID, 5*time.Minute)
		defer cancel()
		var err error
		if *renew {
			err = o.RenewTickets(ctx, c, actor(o))
		} else {
			err = o.RotateTickets(ctx, c)
		}
		if err == nil {
			_ = o.Store.UpdateState(c.ID, func(s *clusters.State) { s.TicketsRotated = time.Now().UTC() })
		}
		o.report(c.ID, since)
		check("cluster tickets", err)
	case "balancer":
		fs := flag.NewFlagSet("cluster balancer", flag.ExitOnError)
		hook := fs.String("url", "", "the hook's URL")
		caFile := fs.String("ca", "", "the only CA its certificate may chain to (PEM)")
		secretFile := fs.String("secret-file", "", "a file holding the secret the calls are signed with")
		noSecret := fs.Bool("no-secret", false, "calls unsigned from now on")
		delay := fs.Int("drain-delay", -1, "seconds a member serves on once the balancer was told it goes")
		off := fs.Bool("off", false, "no hook any more")
		doSync := fs.Bool("sync", false, "call it with the members now")
		kind := fs.String("kind", "", "webhook or routeros")
		fingerprint := fs.String("fingerprint", "", "the SHA-256 of its HTTPS certificate, pinned")
		user := fs.String("router-user", "", "routeros: the router's user")
		passwordFile := fs.String("password-file", "", "routeros: a file holding the router user's password")
		var prefixes stringList
		fs.Var(&prefixes, "prefix", "routeros: a service prefix the members carry (203.0.113.10/32), repeatable")
		distance := fs.Int("distance", -1, "routeros: the routes' distance (1)")
		routingTable := fs.String("routing-table", "", "routeros: the routes' routing table (main)")
		allowHTTP := fs.Bool("allow-http", false, "routeros: a lab's router over plain HTTP")
		checkGateway := fs.String("check-gateway", "", "routeros: ping (the router checks each member) or none")
		readOnly := fs.String("read-only", "", "routeros: yes (the members' BGP brings the routes: read them, write none) or no")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 1 {
			clusterCtlUsage("balancer")
		}
		if *passwordFile != "" && *secretFile != "" {
			log.Fatal("janusctl cluster balancer: -password-file or -secret-file, not both")
		}
		if *passwordFile != "" {
			*secretFile = *passwordFile
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		since := time.Now()
		switch {
		case *off:
			defer o.exclusive(c.ID)()
			check("cluster balancer", o.SetBalancer(ctx, c.ID, nil, nil, actor(o)))
		case *hook != "" || *caFile != "" || *secretFile != "" || *noSecret || *delay >= 0 || *kind != "" || *fingerprint != "" ||
			*user != "" || len(prefixes) > 0 || *distance >= 0 || *routingTable != "" || *allowHTTP || *checkGateway != "" || *readOnly != "":
			defer o.exclusive(c.ID)()
			b := clusters.Balancer{}
			if c.Balancer != nil {
				b = *c.Balancer
			}
			if *kind != "" {
				b.Kind = *kind
			}
			if *hook != "" {
				b.URL = *hook
			}
			if *fingerprint != "" {
				b.Fingerprint = *fingerprint
			}
			if *user != "" {
				b.User = *user
			}
			if len(prefixes) > 0 {
				b.Prefixes = prefixes
			}
			if *distance >= 0 {
				b.Distance = *distance
			}
			if *routingTable != "" {
				b.RoutingTable = *routingTable
			}
			if *allowHTTP {
				b.AllowHTTP = true
			}
			switch *checkGateway {
			case "":
			case "ping", "none":
				b.CheckGateway = *checkGateway == "ping"
			default:
				log.Fatal("janusctl cluster balancer: -check-gateway ping or none")
			}
			switch *readOnly {
			case "":
			case "yes", "no":
				b.ReadOnly = *readOnly == "yes"
			default:
				log.Fatal("janusctl cluster balancer: -read-only yes or no")
			}
			if *caFile != "" {
				pemBytes, err := os.ReadFile(*caFile)
				check("cluster balancer", err)
				b.CACert = string(pemBytes)
			}
			if *delay >= 0 {
				b.DrainDelaySeconds = *delay
			}
			var secret *string
			if *noSecret {
				empty := ""
				secret = &empty
			} else if *secretFile != "" {
				raw, err := os.ReadFile(*secretFile)
				check("cluster balancer", err)
				s := strings.TrimSpace(string(raw))
				secret = &s
			}
			err := o.SetBalancer(ctx, c.ID, &b, secret, actor(o))
			o.report(c.ID, since)
			check("cluster balancer", err)
		case *doSync:
			err := o.SyncBalancer(ctx, c.ID, actor(o))
			o.report(c.ID, since)
			check("cluster balancer", err)
		}
		c = o.cluster(fs.Arg(0))
		if c.Balancer == nil {
			fmt.Printf("Cluster %s has no balancer hook.\n", c.Name)
			return
		}
		st := o.Store.State(c.ID).Balancer
		if b := c.Balancer; b.IsRouterOS() {
			fmt.Printf("Router:       %s, as %s%s\n", b.URL, b.User, map[bool]string{true: "", false: " (no password)"}[b.HasSecret])
			if b.ReadOnly {
				fmt.Printf("Routes:       to %s - read, never written: the members' BGP brings them (table %s)\n", strings.Join(b.Prefixes, ", "), cmp.Or(b.RoutingTable, "main"))
			} else {
				fmt.Printf("Routes:       to %s - one per member in service, distance %d, table %s, comment %s%s\n", strings.Join(b.Prefixes, ", "),
					max(b.Distance, 1), cmp.Or(b.RoutingTable, "main"), clusters.RouterOSComment(c.ID), map[bool]string{true: ", check-gateway=ping", false: ""}[b.CheckGateway])
			}
			if view, err := o.RouterRoles(ctx, c); err != nil {
				fmt.Printf("Router says:  can't be read: %v\n", err)
			} else {
				for _, m := range c.Members {
					var each []string
					for _, r := range view.Members[m.Name] {
						each = append(each, fmt.Sprintf("%s %s (%d of %d active)", r.Prefix, r.Role, r.Active, r.Total))
					}
					fmt.Printf("  %-12s %s\n", m.Name, strings.Join(each, ", "))
				}
			}
		} else {
			fmt.Printf("Hook:         %s\n", b.URL)
			fmt.Printf("Signed:       %s\n", map[bool]string{true: "yes", false: "no"}[b.HasSecret])
		}
		switch {
		case c.Balancer.Fingerprint != "":
			fmt.Printf("Trusts:       its certificate, SHA-256 %s\n", c.Balancer.Fingerprint)
		case c.Balancer.CACert != "":
			fmt.Println("Trusts:       its own CA")
		}
		fmt.Printf("Drain delay:  %ds\n", c.Balancer.DrainDelaySeconds)
		if !st.SentAt.IsZero() {
			fmt.Printf("Last told:    %s\n", st.SentAt.Local().Format("2006-01-02 15:04:05"))
		}
		if st.Error != "" {
			fmt.Printf("Last call:    %s\n", st.Error)
		}
		tw := table("MEMBER", "ADDRESS", "IN SERVICE")
		for _, m := range o.BalancerList(c) {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", m.Name, m.Address, map[bool]string{true: "yes", false: "no"}[m.InService])
		}
		_ = tw.Flush()
	case "security-secret":
		fs := flag.NewFlagSet("cluster security-secret", flag.ExitOnError)
		remove := fs.Bool("remove", false, "take LIST's credential away")
		parseAnywhere(fs, args[1:])
		if fs.NArg() < 1 || fs.NArg() > 3 || (*remove && fs.NArg() != 2) {
			clusterCtlUsage("security-secret")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		if fs.NArg() == 1 || (fs.NArg() == 2 && !*remove) {
			// Names only: a credential is never shown.
			fmt.Printf("Credentials:  %s\n", clusters.ListOrNone(c.SecuritySecrets))
			if version, missing := o.SecuritySecretsMissing(c.ID); len(missing) > 0 {
				fmt.Printf("Missing:      %s - version %d's policy asks for them: it can't be applied until the cluster has them\n", strings.Join(missing, ", "), version)
			}
			if fs.NArg() == 2 {
				log.Fatalf("janusctl cluster security-secret: give %s's credential in a file (- for the standard input), or -remove", fs.Arg(1))
			}
			return
		}
		value := ""
		if !*remove {
			var raw []byte
			var err error
			if fs.Arg(2) == "-" {
				raw, err = io.ReadAll(io.LimitReader(os.Stdin, 64<<10))
			} else {
				raw, err = os.ReadFile(fs.Arg(2))
			}
			if err != nil {
				log.Fatalf("janusctl cluster security-secret: %v", err)
			}
			if value = strings.TrimRight(string(raw), "\r\n"); value == "" {
				log.Fatal("janusctl cluster security-secret: the file is empty - -remove takes a credential away")
			}
		}
		// As the cluster: the members lock their policy to its calls.
		defer o.exclusive(c.ID)()
		ctx, cancel := forCluster(c.ID, 5*time.Minute)
		defer cancel()
		if err := o.SetSecuritySecret(ctx, c.ID, fs.Arg(1), value, actor(o)); err != nil {
			log.Fatalf("janusctl cluster security-secret: %v", err)
		}
		if *remove {
			fmt.Printf("list %s's credential taken from cluster %s\n", fs.Arg(1), c.Name)
		} else {
			fmt.Printf("list %s's credential given to cluster %s, and sent to its members with the policy\n", fs.Arg(1), c.Name)
		}
	case "letsencrypt":
		fs := flag.NewFlagSet("cluster letsencrypt", flag.ExitOnError)
		note := fs.String("m", "", "what this version changes")
		keyFile := fs.String("account-key", "", "an existing account's private key (PEM), for every member")
		base := fs.Int("base", 0, "the version the new one starts from (default: the members', refused when a newer one waits)")
		renew := fs.String("renew", "", "obtain these certificates now on the member that orders (comma-separated, or all)")
		test := fs.Bool("test", false, "every member fetches the CA's directory the way it is set")
		parseAnywhere(fs, args[1:])
		if fs.NArg() < 1 || fs.NArg() > 2 {
			clusterCtlUsage("letsencrypt")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		switch {
		case *test:
			ctx, cancel := forCluster(c.ID, time.Minute)
			defer cancel()
			failed := false
			tw := table("MEMBER", "REACHED", "HOW", "")
			for _, ch := range o.CheckACMEPath(ctx, c, nil) {
				r := ch.Result
				switch {
				case ch.Error != "":
					failed = true
					fmt.Fprintf(tw, "%s\tno\t\t%s\n", ch.Member, ch.Error)
				case !r.GetOk():
					failed = true
					fmt.Fprintf(tw, "%s\tno\t%s\t%s\n", ch.Member, r.GetVia(), r.GetError())
				default:
					fmt.Fprintf(tw, "%s\tyes\t%s\t%s in %d ms\n", ch.Member, r.GetVia(), r.GetDirectory(), r.GetMilliseconds())
				}
			}
			_ = tw.Flush()
			if failed {
				os.Exit(1)
			}
			return
		case *renew != "":
			var names []string
			if *renew != "all" {
				names = strings.Split(*renew, ",")
			}
			ctx, cancel := forCluster(c.ID, time.Minute)
			defer cancel()
			got, err := o.RenewACME(ctx, c, names, actor(o))
			check("cluster letsencrypt", err)
			fmt.Printf("Cluster %s: %s obtaining %s now; the others pull it at the next janusctl cluster check %s\n", c.Name, c.SecretsFrom, clusters.ListOrNone(got), c.Name)
			return
		case fs.NArg() == 1:
			showClusterACME(o, c)
			return
		}
		data, err := os.ReadFile(fs.Arg(1))
		check("cluster letsencrypt", err)
		cfg, err := acme.ParseConfig(data)
		if err != nil {
			log.Fatalf("janusctl cluster letsencrypt: %s: %v", fs.Arg(1), err)
		}
		opts := clusters.ACMEOptions{Note: *note, Base: *base}
		if *keyFile != "" {
			key, err := os.ReadFile(*keyFile)
			check("cluster letsencrypt", err)
			opts.AccountKey = string(key)
		}
		defer o.exclusive(c.ID)()
		since := time.Now()
		ctx, cancel := forCluster(c.ID, 10*time.Minute)
		defer cancel()
		n, err := o.ConfigureACME(ctx, c.ID, cfg, opts, actor(o))
		o.report(c.ID, since)
		var ue *clusters.UnappliedError
		if errors.As(err, &ue) {
			log.Fatalf("janusctl cluster letsencrypt: version %d is newer than the one the members run (%d) and isn't applied: -base %d to start from it (its changes applied with Let's Encrypt's), -base %d to leave it aside", ue.Newest, ue.Desired, ue.Newest, ue.Desired)
		}
		check("cluster letsencrypt", err)
		if n > 0 {
			fmt.Printf("Cluster %s: Let's Encrypt's configuration in version %d, on every member - its secrets on %s, which orders, pulled by the others\n", c.Name, n, c.SecretsFrom)
		} else {
			fmt.Printf("Cluster %s: version %d has this configuration already, on every member - its secrets given to %s, pulled by the others\n", c.Name, c.Desired, c.SecretsFrom)
		}
	case "journal":
		fs := flag.NewFlagSet("cluster journal", flag.ExitOnError)
		n := fs.Int("n", 50, "the newest N entries")
		parseAnywhere(fs, args[1:])
		if fs.NArg() != 1 {
			clusterCtlUsage("journal")
		}
		o := openClusterCtl(globalCtx)
		defer o.close()
		c := o.cluster(fs.Arg(0))
		entries := o.Store.Entries(c.ID, *n)
		slices.Reverse(entries)
		tw := table("TIME", "WHO", "WHAT", "MEMBER", "VERSION", "")
		for _, e := range entries {
			v := ""
			if e.Version > 0 {
				v = fmt.Sprint(e.Version)
			}
			msg := e.Message
			if e.Error != "" {
				msg += ": " + e.Error
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Time.Local().Format("2006-01-02 15:04:05"), e.Actor, e.Action, e.Member, v, msg)
		}
		_ = tw.Flush()
	}
}

// showClusterACME prints cluster c's Let's Encrypt: who orders, whether
// the cluster manages the configuration, each member's way to the CA,
// and the orderer's configuration - its secrets empty.
func showClusterACME(o *clusterCtl, c *clusters.Cluster) {
	ctx, cancel := forCluster(c.ID, time.Minute)
	defer cancel()
	managed := "no - each member's own; janusctl cluster letsencrypt " + c.Name + " FILE makes it the cluster's"
	if c.Manages("acme") {
		managed = fmt.Sprintf("yes - version %d's letsencrypt.json, the same on every member, locked there", c.Desired)
	}
	fmt.Printf("Ordered by:  %s\n", c.SecretsFrom)
	fmt.Printf("Managed:     %s\n", managed)
	tw := table("MEMBER", "STATE", "REACHES THE CA", "ORDERED BY", "CERTIFICATES")
	for _, m := range c.Members {
		st, err := o.Nodes.ACMEStatus(ctx, m)
		if err != nil {
			fmt.Fprintf(tw, "%s\t%s\t\t\t\n", m.Name, err)
			continue
		}
		var certs []string
		for _, cs := range st.GetCertificates() {
			certs = append(certs, cs.GetName()+" "+cs.GetState())
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", m.Name, strings.ToLower(strings.TrimPrefix(st.GetState().String(), "MODULE_STATE_")),
			strings.ToLower(strings.TrimPrefix(st.GetPathMode().String(), "ACME_PATH_MODE_")), or(st.GetOrderedBy(), "-"), or(strings.Join(certs, ", "), "-"))
	}
	_ = tw.Flush()
	if m := c.Member(c.SecretsFrom); m != nil {
		cfg, err := o.Nodes.ACMEConfig(ctx, *m)
		check("cluster letsencrypt", err)
		out, err := acme.Marshal(cfg)
		check("cluster letsencrypt", err)
		fmt.Printf("\n%s's configuration (secrets empty - kept when applied empty):\n", m.Name)
		os.Stdout.Write(out)
	}
}

// writeVersion writes version n of cluster id's files into dir - a new
// directory, or one this version's files only replace.
func writeVersion(o *clusterCtl, id string, n int, dir string) {
	v, err := o.Store.Version(id, n)
	check("cluster checkout", err)
	for p, data := range v.Content {
		path := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil { // the cluster's config: owner-only (security review 2026-11-05 #28)
			log.Fatal(err)
		}
	}
	fmt.Printf("Version %d's %d file(s) written to %s\n", n, len(v.Content), dir)
}

// printChanges says what files change from before: whether any does.
func printChanges(before, after map[string][]byte) bool {
	paths := map[string]bool{}
	for p := range before {
		paths[p] = true
	}
	for p := range after {
		paths[p] = true
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	changed := false
	for _, p := range sorted {
		a, inA := before[p]
		b, inB := after[p]
		switch {
		case !inA:
			add, _ := lineChanges(nil, b)
			fmt.Printf("  %s: added (%d lines)\n", p, add)
		case !inB:
			fmt.Printf("  %s: removed\n", p)
		case string(a) != string(b):
			add, rm := lineChanges(a, b)
			fmt.Printf("  %s: +%d -%d lines\n", p, add, rm)
		default:
			continue
		}
		changed = true
	}
	return changed
}

// printClusterCheck is each member's state: whether it's all well.
func printClusterCheck(c *clusters.Cluster, st clusters.State) bool {
	ok := true
	tw := table("MEMBER", "VERSION", "PEERS", "TABLES", "CERTIFICATE", "STATE")
	for _, m := range c.Members {
		s := st.Members[m.Name]
		var state []string
		if s.Drained {
			state = append(state, "drained")
		}
		if len(s.Drift) > 0 {
			state = append(state, "drifted: "+strings.Join(s.Drift, ","))
		}
		if len(s.Released) > 0 {
			state = append(state, "released: "+strings.Join(s.Released, ","))
		}
		if s.Error != "" {
			state = append(state, "error: "+s.Error)
		}
		if s.Applied != c.Desired || s.PeersUp < s.PeersTotal || len(state) > 0 {
			ok = false
		}
		if len(state) == 0 {
			state = append(state, "ok")
		}
		tables := "in sync"
		if !s.TablesSynced {
			tables = "learning"
		}
		cert := "-"
		if !s.CertNotAfter.IsZero() {
			cert = s.CertNotAfter.Local().Format("2006-01-02")
		}
		fmt.Fprintf(tw, "%s\t%d\t%d/%d\t%s\t%s\t%s\n", m.Name, s.Applied, s.PeersUp, s.PeersTotal, tables, cert, strings.Join(state, "; "))
	}
	_ = tw.Flush()
	if !ok {
		fmt.Fprintf(os.Stderr, "Cluster %s wants a look - version %d is the cluster's; a drifted member gets it back with janusctl cluster apply\n", c.Name, c.Desired)
	}
	return ok
}
