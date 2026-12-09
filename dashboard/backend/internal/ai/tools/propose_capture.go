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
)

// Captures keeps the packet captures for their author to download (set
// by dashboardd; nil: captures aren't offered).
var Captures *captures.Store

// The bounds of a capture the assistant proposes.
const (
	captureMaxSeconds  = 60
	captureMaxPackets  = 20000
	captureDefSeconds  = 10
	captureDefPackets  = 2000
	captureStreamGrace = 30 * time.Second
)

func init() {
	register(&Tool{
		Name: "propose_capture",
		Description: "Propose a packet capture on a node's interface, as HAProxy › Packet capture runs it: a filter (tcpdump syntax), a few seconds, " +
			"a number of packets at most. The user approves it first (admins only: a capture sees whatever crosses the wire); you then get a summary - " +
			"the conversations (packets each way, SYN, FIN, RST, retransmissions, zero windows) and a line per packet. content \"headers\": addresses, " +
			"ports, flags and sizes only; \"http\": also HTTP/1 request and status lines with their headers (credentials removed), TLS server names and " +
			"DNS questions - choose it only when the question is about what the application says. The user can download the whole capture (pcap) " +
			"from the card. Narrow the filter to the traffic in question (host, port), and use network_status for the interface's name.",
		Effect: Action, RPCs: []string{pb.SystemService_PacketCapture_FullMethodName},
		Schema: schema(nodeProp+`,"interface":{"type":"string","description":"The interface: eth0, a VLAN (eth0.20), lo."},`+
			`"filter":{"type":"string","maxLength":500,"description":"tcpdump-style: tcp port 443 and host 192.0.2.10. Everything when empty."},`+
			`"seconds":{"type":"integer","minimum":1,"maximum":60,"description":"How long, 10 by default."},`+
			`"max_packets":{"type":"integer","minimum":1,"maximum":20000,"description":"Stop after this many, 2000 by default."},`+
			`"content":{"type":"string","enum":["headers","http"],"description":"What you get: headers (default) or http."},`+reasonProp,
			"node", "interface", "reason"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node, Interface, Filter, Content, Reason string
				Seconds                                  int
				MaxPackets                               int `json:"max_packets"`
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			a.Interface = strings.TrimSpace(a.Interface)
			if a.Interface == "" {
				return "", fmt.Errorf("%w: an interface (network_status lists them)", ErrInput)
			}
			if a.Seconds <= 0 || a.Seconds > captureMaxSeconds {
				a.Seconds = captureDefSeconds
			}
			if a.MaxPackets <= 0 || a.MaxPackets > captureMaxPackets {
				a.MaxPackets = captureDefPackets
			}
			mode := pcapsum.ModeHeaders
			switch a.Content {
			case "", "headers":
				a.Content = "headers"
			case "http":
				mode = pcapsum.ModeHTTP
			default:
				return "", fmt.Errorf("%w: content is headers or http", ErrInput)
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
			filter := strings.TrimSpace(a.Filter)
			shown := filter
			if shown == "" {
				shown = "(everything)"
			}
			gets := "each packet's addresses, ports, TCP flags and sizes - never what it carries"
			if mode == pcapsum.ModeHTTP {
				gets = "each packet's headers, and what crosses in clear at the start of a message: HTTP/1 request and status lines with their headers " +
					"(credential headers removed), TLS server names, DNS questions"
			}
			p := proposals.Proposal{
				Kind: "capture", Node: n.ID, NodeName: n.Name,
				Title: fmt.Sprintf("Capture packets on %s %s", n.Name, a.Interface),
				Change: fmt.Sprintf("interface: %s\nfilter: %s\nfor: %d s at most\npackets: %d at most\nthe assistant gets: %s\n",
					a.Interface, shown, a.Seconds, a.MaxPackets, a.Content),
				Why: a.Reason,
				Notes: []string{
					"The assistant gets " + gets + ".",
					"The whole capture can be downloaded from this card for 24 hours: kept on the Controller, sealed, yours only, never in a backup.",
					"Changes nothing on the node; the Controller's own connection is left out.",
				},
			}
			req := &pb.PacketCaptureRequest{Interface: a.Interface, BpfFilter: filter, DurationSeconds: uint32(a.Seconds)}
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
