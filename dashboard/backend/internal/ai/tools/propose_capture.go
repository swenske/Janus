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

	"github.com/swenske/Janus/dashboard/backend/internal/ai/captures"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/pcapsum"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/pcapfilter"
)

// Captures keeps the packet captures for their author to download (set
// by dashboardd; nil: captures aren't offered).
var Captures *captures.Store

// The bounds of a capture the assistant proposes.
const (
	captureMaxSeconds  = 60
	captureMaxPackets  = 20000
	captureStreamGrace = 30 * time.Second
)

// filterSyntax is what the node's filter compiler (internal/pcapfilter)
// takes: a filter outside it is refused there, after the user approved.
const filterSyntax = "the node takes only this part of tcpdump's syntax: protocols ip, ip6, arp, tcp, udp, icmp, icmp6; " +
	"[tcp|udp] [src|dst] host ADDRESS, net CIDR, port N, portrange N-M; and, or, not, parentheses - and/or have the same " +
	"precedence, left to right, so use parentheses. Not supported: host names, service names (port https), byte offsets " +
	"(tcp[13] & 2 != 0), vlan, ether, greater/less"

func init() {
	register(&Tool{
		Name: "propose_capture",
		Description: "Propose a packet capture on a node's interface, as HAProxy › Packet capture runs it. Give what the user asked for: " +
			"seconds = the duration they said (1 to 60), filter = the traffic in question in the node's subset of tcpdump syntax (TLS: \"tcp port 443\"; HTTP: \"tcp port 80\"; " +
			"DNS: \"port 53\"; add \"and host ADDRESS\" to narrow it; \"\" captures everything), content = \"application\" when the question is about " +
			"TLS (server names, versions, ciphers, alerts), HTTP requests, responses and their times, or DNS names, \"packets\" when only addresses, " +
			"ports, TCP flags, sizes and handshake times matter (handshakes, resets, retransmissions, network round trips). The user approves it " +
			"first (admins only: a capture sees whatever crosses the wire); you then get a summary - the conversations (packets each way, SYN, FIN, " +
			"RST, retransmissions, zero windows, SNI), TCP handshake times by server timed on the node (SYN to SYN-ACK: the way to the server and " +
			"back; SYN-ACK to ACK: to the client and back); with content \"application\" also, by server, the time from an HTTP request to its " +
			"response's first packet (the slowest requests named), from a ClientHello to the ServerHello, the TLS version and cipher chosen, the " +
			"TLS alerts sent in clear, and the server names, HTTP requests, statuses and DNS questions counted over the whole capture; then the " +
			"first packets one by one. The user can download " +
			"the whole capture (pcap) from the card. network_status lists the interfaces.",
		Effect: Action, RPCs: []string{pb.SystemService_PacketCapture_FullMethodName},
		Schema: schema(nodeProp+`,"interface":{"type":"string","description":"The interface: eth0, a VLAN (eth0.20), lo."},`+
			`"seconds":{"type":"integer","minimum":1,"maximum":60,"description":"How long to capture: what the user asked, 60 at most."},`+
			`"filter":{"type":"string","maxLength":500,"description":"Examples: tcp port 443; tcp port 80 and host 192.0.2.10; udp port 53; (tcp port 80 or tcp port 443) and not net 10.0.0.0/8; \"\" for everything. `+filterSyntax+`."},`+
			`"content":{"type":"string","enum":["packets","application"],"description":"application: also TLS server names (SNI) and ALPN, versions, ciphers and alerts in clear, HTTP/1 lines and headers (credentials removed) and their times, DNS questions; packets: addresses, ports, flags, sizes and handshake times only."},`+
			`"max_packets":{"type":"integer","minimum":1,"maximum":20000,"description":"Stop earlier, after this many packets; 20000 when not given."},`+reasonProp,
			"node", "interface", "seconds", "filter", "content", "reason"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node, Interface, Reason string
				Filter, Content         *string
				Seconds                 *int
				MaxPackets              int `json:"max_packets"`
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			a.Interface = strings.TrimSpace(a.Interface)
			if a.Interface == "" {
				return "", fmt.Errorf("%w: an interface (network_status lists them)", ErrInput)
			}
			// A small model leaves out what it may: the defaults it got
			// weren't what the user asked (30 s of TLS server names gave
			// 10 s of headers). Each is asked for.
			switch {
			case a.Seconds == nil:
				return "", fmt.Errorf("%w: seconds - how long the user asked to capture (1 to 60)", ErrInput)
			case *a.Seconds < 1 || *a.Seconds > captureMaxSeconds:
				return "", fmt.Errorf("%w: seconds is 1 to %d, not %d - for longer, tell the user and capture %d", ErrInput, captureMaxSeconds, *a.Seconds, captureMaxSeconds)
			case a.Filter == nil:
				return "", fmt.Errorf("%w: filter - the traffic in question in tcpdump syntax (\"tcp port 443\" for TLS), \"\" for everything", ErrInput)
			case a.Content == nil:
				return "", fmt.Errorf("%w: content - \"application\" for TLS server names, HTTP or DNS, \"packets\" for addresses, ports and flags only", ErrInput)
			case a.MaxPackets < 0 || a.MaxPackets > captureMaxPackets:
				return "", fmt.Errorf("%w: max_packets is 1 to %d", ErrInput, captureMaxPackets)
			}
			if a.MaxPackets == 0 {
				a.MaxPackets = captureMaxPackets
			}
			seconds := *a.Seconds
			mode := pcapsum.ModeHeaders
			switch *a.Content {
			case "packets", "headers":
			case "application", "http":
				mode = pcapsum.ModeHTTP
			default:
				return "", fmt.Errorf("%w: content is \"application\" or \"packets\"", ErrInput)
			}
			// The node's own compiler, before the card: a filter it
			// refuses would fail only once approved.
			filter := strings.TrimSpace(*a.Filter)
			if filter != "" {
				if _, err := pcapfilter.Compile(filter, 1); err != nil {
					return "", fmt.Errorf("%w: filter %q: %v - %s", ErrInput, filter, err, filterSyntax)
				}
			}
			if Captures == nil {
				return "", errors.New("packet captures aren't available on this Controller")
			}
			pr, err := proposer(env)
			if err != nil {
				return "", err
			}
			n, u, err := env.Change(a.Node)
			if err != nil {
				return "", err
			}
			if !u.Allows(pb.SystemService_PacketCapture_FullMethodName) {
				return "", fmt.Errorf("the user may not capture packets on %s (an admin's): say what to capture instead", n.Name)
			}
			shown := filter
			if shown == "" {
				shown = "(everything)"
			}
			gets, content := "each packet's addresses, ports, TCP flags and sizes - never what it carries", "packets"
			if mode == pcapsum.ModeHTTP {
				gets = "each packet's headers, and what crosses in clear at the start of a message: TLS server names (SNI) and ALPN, the TLS version " +
					"and cipher chosen, TLS alerts, HTTP/1 request and status lines with their headers (credential headers removed), DNS questions"
				content = "packets and application (SNI, HTTP, DNS)"
			}
			p := proposals.Proposal{
				Kind: "capture", Node: n.ID, NodeName: n.Name,
				Title: fmt.Sprintf("Capture packets on %s %s", n.Name, a.Interface),
				Change: fmt.Sprintf("interface: %s\nfilter: %s\nfor: %d s\npackets: %d at most\nthe assistant gets: %s\n",
					a.Interface, shown, seconds, a.MaxPackets, content),
				Why: a.Reason,
				Notes: []string{
					"The assistant gets " + gets + ".",
					"The whole capture can be downloaded from this card for 24 hours: kept on the Controller, sealed, yours only, never in a backup.",
					"Changes nothing on the node; the Controller's own connection is left out.",
				},
			}
			req := &pb.PacketCaptureRequest{Interface: a.Interface, BpfFilter: filter, DurationSeconds: uint32(seconds)}
			apply := func(ctx context.Context, u nodeproxy.User) (string, error) {
				do := func(ctx context.Context, fn func(context.Context, *grpc.ClientConn) error) error {
					return doNode(ctx, n, u, pb.SystemService_PacketCapture_FullMethodName, fn)
				}
				pcap, sum, stopped, err := runCapture(ctx, do, req, mode, a.MaxPackets)
				if err != nil {
					return "", err
				}
				c, err := Captures.Save(captures.Capture{Account: u.Name, Node: n.ID, NodeName: n.Name, Interface: a.Interface, Filter: filter, Packets: sum.Packets}, pcap)
				if err != nil {
					return "", fmt.Errorf("the capture ran but couldn't be kept: %w", err)
				}
				proposals.Attach(ctx, proposals.Download{ID: c.ID, Name: c.FileName(), Size: c.Size, Expires: c.Expires})
				head := fmt.Sprintf("Capture on %s %s, filter %s, %s", n.Name, a.Interface, shown, stopped)
				return head + "\n" + sum.Text() + "\nThe user can download the whole capture from the proposal's card.", nil
			}
			out, err := pr.Propose(ctx, p, apply, strings.Join([]string{a.Interface, filter}, "\n"))
			if err != nil {
				return "", err
			}
			return Outcome(out), nil
		},
	})
}

// runCapture reads req's stream through do until the node ends it, or
// until maxPackets - or captures.MaxBytes - came: the capture's bytes
// cut after the last packet read, its summary, and why it stopped.
func runCapture(ctx context.Context, do func(context.Context, func(context.Context, *grpc.ClientConn) error) error,
	req *pb.PacketCaptureRequest, mode pcapsum.Mode, maxPackets int) ([]byte, *pcapsum.Summary, string, error) {
	var pcap bytes.Buffer
	sum := &pcapsum.Summary{Mode: mode, Max: maxPackets}
	stopped := fmt.Sprintf("%d s", req.GetDurationSeconds())
	err := do(ctx, func(ctx context.Context, cc *grpc.ClientConn) error {
		ctx, cancel := context.WithTimeout(ctx, time.Duration(req.GetDurationSeconds())*time.Second+captureStreamGrace)
		defer cancel()
		stream, err := sys(cc).PacketCapture(ctx, req)
		if err != nil {
			return err
		}
		for {
			msg, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if pcap.Len()+len(msg.GetBytes()) > captures.MaxBytes {
				stopped = fmt.Sprintf("stopped at %d MiB", captures.MaxBytes>>20)
				return nil
			}
			pcap.Write(msg.GetBytes())
			if _, err := sum.Write(msg.GetBytes()); err != nil {
				return err
			}
			if sum.Full() {
				stopped = fmt.Sprintf("stopped after %d packets", sum.Packets)
				return nil
			}
		}
	})
	if err != nil {
		return nil, nil, "", err
	}
	// The last batch may end inside a packet, or go past Max: keep the
	// whole packets read.
	return pcap.Bytes()[:pcap.Len()-sum.Pending()], sum, stopped, nil
}
