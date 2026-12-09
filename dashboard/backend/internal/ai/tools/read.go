package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/redact"
	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/haproxy"
)

var empty = &emptypb.Empty{}

func sys(cc *grpc.ClientConn) pb.SystemServiceClient   { return pb.NewSystemServiceClient(cc) }
func hap(cc *grpc.ClientConn) pb.HAProxyServiceClient  { return pb.NewHAProxyServiceClient(cc) }
func netw(cc *grpc.ClientConn) pb.NetworkServiceClient { return pb.NewNetworkServiceClient(cc) }
func clu(cc *grpc.ClientConn) pb.ClusterServiceClient  { return pb.NewClusterServiceClient(cc) }

// nodeRead registers a tool that makes one RPC with no input but the
// node.
func nodeRead(name, desc, method string, fn func(context.Context, *grpc.ClientConn) (proto.Message, error)) {
	register(&Tool{
		Name: name, Description: desc, Effect: Read, RPCs: []string{method},
		Schema: schema(nodeProp, "node"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct{ Node string }
			if err := decode(in, &a); err != nil {
				return "", err
			}
			return call(ctx, env, a.Node, method, fn)
		},
	})
}

func init() {
	register(&Tool{
		Name:        "fleet_nodes",
		Description: "List the nodes you may see: ID, name, labels, whether each trusts the fleet. Start here to find a node's name.",
		Effect:      Read,
		Schema:      schema(""),
		run: func(_ context.Context, env Env, in json.RawMessage) (string, error) {
			if err := decode(in, &struct{}{}); err != nil {
				return "", err
			}
			b, err := json.Marshal(env.Nodes())
			return string(b), err
		},
	})

	nodeRead("node_version", "A node's Janus version, kernel, HAProxy branch and version, schematic, extensions and boot slots.",
		pb.SystemService_Version_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return sys(cc).Version(ctx, empty)
		})
	nodeRead("node_load", "A node's load average, CPU time counters (busy, steal...) and memory.",
		pb.SystemService_SystemStat_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return sys(cc).SystemStat(ctx, empty)
		})
	nodeRead("node_memory", "A node's memory (/proc/meminfo).",
		pb.SystemService_Memory_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return sys(cc).Memory(ctx, empty)
		})
	nodeRead("node_cpu", "A node's CPUs: model, cores, flags (AES-NI...).",
		pb.SystemService_CPUInfo_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return sys(cc).CPUInfo(ctx, empty)
		})
	nodeRead("node_services", "The services janusd supervises on a node (haproxy, keepalived, bird...) and their state.",
		pb.SystemService_ServiceList_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return sys(cc).ServiceList(ctx, empty)
		})
	nodeRead("node_processes", "A node's processes: memory, CPU time.",
		pb.SystemService_Processes_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return sys(cc).Processes(ctx, empty)
		})
	nodeRead("node_connections", "A node's TCP/UDP sockets (netstat): listeners and connections with their state.",
		pb.SystemService_Netstat_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return sys(cc).Netstat(ctx, empty)
		})
	nodeRead("node_sysctl", "A node's tunable kernel parameters: values, defaults, and the suggestions janusd drew from what it observed.",
		pb.SystemService_SysctlList_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return sys(cc).SysctlList(ctx, empty)
		})
	nodeRead("node_sysctl_history", "The kernel parameter changes applied on a node, newest first.",
		pb.SystemService_SysctlHistory_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return sys(cc).SysctlHistory(ctx, &pb.SysctlHistoryRequest{Limit: 50})
		})

	nodeRead("haproxy_info", "HAProxy's `show info` on a node: version, uptime, connections, rates, limits, dropped logs.",
		pb.HAProxyService_ShowInfo_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return hap(cc).ShowInfo(ctx, empty)
		})
	nodeRead("haproxy_stats", "HAProxy's `show stat` on a node: every frontend, backend and server's counters (sessions, rates, errors, response codes, check status). Large.",
		pb.HAProxyService_Stats_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return hap(cc).Stats(ctx, empty)
		})
	nodeRead("haproxy_backends", "A node's backends and their servers: state (UP, DOWN, MAINT, DRAIN), weight, check result.",
		pb.HAProxyService_BackendList_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return hap(cc).BackendList(ctx, empty)
		})
	nodeRead("haproxy_config_history", "The haproxy.cfg versions a node kept: when, by whom, sizes.",
		pb.HAProxyService_ConfigHistory_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return hap(cc).ConfigHistory(ctx, &pb.ConfigHistoryRequest{Limit: 20})
		})
	nodeRead("haproxy_tables", "A node's stick tables: name, type, size, entries in use.",
		pb.HAProxyService_TableList_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return hap(cc).TableList(ctx, empty)
		})
	nodeRead("haproxy_certificates", "The certificates a node's HAProxy serves: subjects, names, expiry - never keys.",
		pb.HAProxyService_CertificateList_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return hap(cc).CertificateList(ctx, empty)
		})
	nodeRead("haproxy_acme", "Let's Encrypt on a node: each certificate's state, next renewal, last error.",
		pb.HAProxyService_ACMEStatus_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return hap(cc).ACMEStatus(ctx, empty)
		})

	nodeRead("network_status", "A node's interfaces, addresses, routes and DNS as applied, and a pending trial.",
		pb.NetworkService_NetworkStatus_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return netw(cc).NetworkStatus(ctx, empty)
		})
	nodeRead("network_neighbors", "A node's ARP/NDP neighbour table.",
		pb.NetworkService_NeighborList_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return netw(cc).NeighborList(ctx, &pb.NeighborListRequest{})
		})
	nodeRead("firewall_rules", "A node's nftables tables, chains and rules as loaded, with counters.",
		pb.NetworkService_FirewallList_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return netw(cc).FirewallList(ctx, empty)
		})
	nodeRead("vrrp_status", "keepalived on a node: each VRRP instance's state (MASTER, BACKUP), priority, virtual addresses.",
		pb.NetworkService_VRRPStatus_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return netw(cc).VRRPStatus(ctx, empty)
		})
	nodeRead("bgp_status", "BIRD on a node: each BGP session's state, routes exported and imported.",
		pb.NetworkService_BGPStatus_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return netw(cc).BGPStatus(ctx, empty)
		})
	nodeRead("consul_status", "The Consul agent on a node: its state, members, registered services.",
		pb.NetworkService_ConsulStatus_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return netw(cc).ConsulStatus(ctx, empty)
		})
	nodeRead("cluster_status", "A node's cluster membership: peers, whether its stick tables are learnt, drained or not.",
		pb.ClusterService_ClusterStatus_FullMethodName,
		func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
			return clu(cc).ClusterStatus(ctx, empty)
		})

	register(&Tool{
		Name: "haproxy_config",
		Description: "A node's haproxy.cfg, each line numbered. Passwords and credential values are masked ([redacted]) whatever your role; " +
			"line numbers are the real file's. Use from_line/to_line for a part of a long file.",
		Effect: Read, RPCs: []string{pb.HAProxyService_GetConfig_FullMethodName},
		Schema: schema(nodeProp+`,"from_line":{"type":"integer","minimum":1},"to_line":{"type":"integer","minimum":1}`, "node"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node     string
				FromLine int `json:"from_line"`
				ToLine   int `json:"to_line"`
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			var cfg []byte
			n, u, err := env.Node(a.Node)
			if err != nil {
				return "", err
			}
			err = doNode(ctx, n, u, pb.HAProxyService_GetConfig_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				r, err := hap(cc).GetConfig(ctx, empty)
				cfg = r.GetConfig()
				return err
			})
			if err != nil {
				return "", err
			}
			// The node masks for whoever may not apply a configuration
			// only: the provider never gets what an admin would.
			masked := haproxy.RedactConfig(cfg)
			env.Learn(redact.ConfigSecrets(cfg, masked)...)
			return numbered(masked, a.FromLine, a.ToLine), nil
		},
	})

	register(&Tool{
		Name:        "haproxy_errors",
		Description: "HAProxy's `show errors` on a node: the last request/response each proxy refused as invalid, with its bytes (credential headers masked).",
		Effect:      Read, RPCs: []string{pb.HAProxyService_ErrorsShow_FullMethodName},
		Schema: schema(nodeProp+`,"proxy":{"type":"string","description":"A frontend or backend; every one when empty."}`, "node"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct{ Node, Proxy string }
			if err := decode(in, &a); err != nil {
				return "", err
			}
			return call(ctx, env, a.Node, pb.HAProxyService_ErrorsShow_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
				return hap(cc).ErrorsShow(ctx, &pb.ErrorsShowRequest{Proxy: a.Proxy})
			})
		},
	})

	register(&Tool{
		Name:        "haproxy_sessions",
		Description: "HAProxy's live streams on a node (`show sess`), filtered by frontend, backend or client address; 100 at most unless limit says otherwise (500 max).",
		Effect:      Read, RPCs: []string{pb.HAProxyService_SessionList_FullMethodName},
		Schema: schema(nodeProp+`,"frontend":{"type":"string"},"backend":{"type":"string"},"source":{"type":"string","description":"A client's address, with or without its port."},"limit":{"type":"integer","minimum":1,"maximum":500}`, "node"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node, Frontend, Backend, Source string
				Limit                           uint32
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			if a.Limit == 0 || a.Limit > 500 {
				a.Limit = 100
			}
			return call(ctx, env, a.Node, pb.HAProxyService_SessionList_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) (proto.Message, error) {
				return hap(cc).SessionList(ctx, &pb.SessionListRequest{Frontend: a.Frontend, Backend: a.Backend, Source: a.Source, Limit: a.Limit})
			})
		},
	})

	register(&Tool{
		Name: "node_logs",
		Description: "A service's log lines on a node (haproxy, janusd, keepalived, bird, consul...), the last ones: tail lines (200 by default, 2000 at most), " +
			"only those containing `contains` when given. boot 0 is this boot, -1 the one before (nodes with a LOGS partition).",
		Effect: Read, RPCs: []string{pb.SystemService_Logs_FullMethodName},
		Schema: schema(nodeProp+`,"service":{"type":"string"},"tail":{"type":"integer","minimum":1,"maximum":2000},"contains":{"type":"string"},"boot":{"type":"integer","maximum":0}`, "node", "service"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node, Service, Contains string
				Tail, Boot              int32
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			if a.Tail <= 0 || a.Tail > 2000 {
				a.Tail = 200
			}
			return streamText(ctx, env, a.Node, pb.SystemService_Logs_FullMethodName, a.Contains, func(ctx context.Context, cc *grpc.ClientConn) (dataStream, error) {
				return sys(cc).Logs(ctx, &pb.LogsRequest{Id: a.Service, TailLines: a.Tail, Boot: a.Boot})
			})
		},
	})

	register(&Tool{
		Name:        "node_kernel_log",
		Description: "A node's kernel messages (dmesg): this boot, or boot -1, -2... Only lines containing `contains` when given.",
		Effect:      Read, RPCs: []string{pb.SystemService_Dmesg_FullMethodName},
		Schema: schema(nodeProp+`,"contains":{"type":"string"},"boot":{"type":"integer","maximum":0}`, "node"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node, Contains string
				Boot           int32
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			return streamText(ctx, env, a.Node, pb.SystemService_Dmesg_FullMethodName, a.Contains, func(ctx context.Context, cc *grpc.ClientConn) (dataStream, error) {
				return sys(cc).Dmesg(ctx, &pb.DmesgRequest{Boot: a.Boot})
			})
		},
	})

	register(&Tool{
		Name:        "node_events",
		Description: "A node's event log (config applied, reloads, trials, reboots, OOM kills, AVC denials...): the last ones, 100 by default.",
		Effect:      Read, RPCs: []string{pb.SystemService_Events_FullMethodName},
		Schema: schema(nodeProp+`,"limit":{"type":"integer","minimum":1,"maximum":1000}`, "node"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node  string
				Limit int
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			if a.Limit <= 0 || a.Limit > 1000 {
				a.Limit = 100
			}
			n, u, err := env.Node(a.Node)
			if err != nil {
				return "", err
			}
			var lines []string
			err = doNode(ctx, n, u, pb.SystemService_Events_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				// The stream follows: read what's there, then stop.
				ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				s, err := sys(cc).Events(ctx, &pb.EventsRequest{})
				if err != nil {
					return err
				}
				for {
					e, err := s.Recv()
					if err != nil {
						if errors.Is(err, io.EOF) || ctx.Err() != nil {
							return nil
						}
						return err
					}
					lines = append(lines, fmt.Sprintf("%d %s %s %s", e.GetId(), time.Unix(0, e.GetUnixTimeNs()).UTC().Format(time.RFC3339), e.GetType(), e.GetPayload()))
					if len(lines) > a.Limit {
						lines = lines[1:]
					}
				}
			})
			if err != nil {
				return "", err
			}
			return strings.Join(lines, "\n"), nil
		},
	})
}

// doNode is nodecall.Do (a var: tests count the dials).
var doNode = nodecallDo

type dataStream interface {
	Recv() (*pb.Data, error)
}

// streamText reads a Data stream that ends (no follow) into lines,
// keeping those containing filter.
func streamText(ctx context.Context, env Env, node, method, filter string, open func(context.Context, *grpc.ClientConn) (dataStream, error)) (string, error) {
	n, u, err := env.Node(node)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = doNode(ctx, n, u, method, func(ctx context.Context, cc *grpc.ClientConn) error {
		s, err := open(ctx, cc)
		if err != nil {
			return err
		}
		for {
			d, err := s.Recv()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			buf.Write(d.GetBytes())
			if buf.Len() > 8<<20 {
				return nil
			}
		}
	})
	if err != nil {
		return "", err
	}
	text := buf.String()
	if filter != "" {
		var keep []string
		for _, l := range strings.Split(text, "\n") {
			if strings.Contains(l, filter) {
				keep = append(keep, l)
			}
		}
		text = strings.Join(keep, "\n")
	}
	// the newest lines matter: cut from the start
	if r := []rune(text); len(r) > MaxOutput {
		text = fmt.Sprintf("[%d earlier characters left out]\n", len(r)-MaxOutput+200) + string(r[len(r)-MaxOutput+200:])
	}
	return text, nil
}

// numbered is cfg with its line numbers, lines from..to (1-based, 0:
// the whole file).
func numbered(cfg []byte, from, to int) string {
	lines := strings.Split(strings.TrimRight(string(cfg), "\n"), "\n")
	if from < 1 {
		from = 1
	}
	if to < 1 || to > len(lines) {
		to = len(lines)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "haproxy.cfg, %d lines", len(lines))
	if from > 1 || to < len(lines) {
		fmt.Fprintf(&b, " (lines %d-%d)", from, to)
	}
	b.WriteString(":\n")
	for i := from; i <= to && i <= len(lines); i++ {
		fmt.Fprintf(&b, "%5d  %s\n", i, lines[i-1])
	}
	return b.String()
}
