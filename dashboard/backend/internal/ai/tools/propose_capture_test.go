package tools

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/captures"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	"github.com/swenske/Janus/dashboard/backend/internal/store"
	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/pki"
)

type plainKey struct{}

func (plainKey) Seal(p []byte, purpose string) ([]byte, error) {
	return append([]byte(purpose+"|"), p...), nil
}

func (plainKey) Open(b []byte, purpose string) ([]byte, error) {
	return bytes.TrimPrefix(b, []byte(purpose+"|")), nil
}

// pcapOf is a capture as a node streams it: n HTTP requests from
// 192.0.2.10 to 198.51.100.6:80.
func pcapOf(n int) []byte {
	b := make([]byte, 24)
	binary.LittleEndian.PutUint32(b[0:], 0xa1b2c3d4)
	binary.LittleEndian.PutUint16(b[4:], 2)
	binary.LittleEndian.PutUint16(b[6:], 4)
	binary.LittleEndian.PutUint32(b[16:], 65535)
	binary.LittleEndian.PutUint32(b[20:], 1)
	for i := range n {
		payload := "GET /health HTTP/1.1\r\nHost: app\r\nCookie: sid=s3cr3t\r\n\r\n"
		tcp := make([]byte, 20)
		binary.BigEndian.PutUint16(tcp[0:], uint16(50000+i))
		binary.BigEndian.PutUint16(tcp[2:], 80)
		tcp[12], tcp[13] = 5<<4, 0x18
		ip := make([]byte, 20)
		ip[0], ip[8], ip[9] = 0x45, 64, 6
		binary.BigEndian.PutUint16(ip[2:], uint16(40+len(payload)))
		copy(ip[12:], []byte{192, 0, 2, 10})
		copy(ip[16:], []byte{198, 51, 100, 6})
		frame := append(append(append(make([]byte, 12), 0x08, 0x00), ip...), append(tcp, payload...)...)
		var h [16]byte
		binary.LittleEndian.PutUint32(h[0:], uint32(1765310400+i))
		binary.LittleEndian.PutUint32(h[8:], uint32(len(frame)))
		binary.LittleEndian.PutUint32(h[12:], uint32(len(frame)))
		b = append(append(b, h[:]...), frame...)
	}
	return b
}

type captureNode struct {
	pb.UnimplementedSystemServiceServer
	got   *pb.PacketCaptureRequest
	pcap  []byte
	batch int // 37 by default
}

// PacketCapture streams the capture in batches cut anywhere, as the
// node's 200 ms batches are.
func (f *captureNode) PacketCapture(r *pb.PacketCaptureRequest, s pb.SystemService_PacketCaptureServer) error {
	f.got = r
	size := f.batch
	if size == 0 {
		size = 37
	}
	for b := f.pcap; len(b) > 0; {
		n := min(len(b), size)
		if err := s.Send(&pb.Data{Bytes: b[:n]}); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

func TestProposeCapture(t *testing.T) {
	f := &captureNode{pcap: pcapOf(30)}
	fakeSystemNode(t, "n-cap", f)
	old := Captures
	Captures = captures.Open(t.TempDir(), plainKey{})
	t.Cleanup(func() { Captures = old })
	node := &store.Node{ID: "n-cap", Name: "edge-1"}
	tool, _ := Get("propose_capture")
	in := func(content string, max int) json.RawMessage {
		return json.RawMessage(`{"node":"edge-1","interface":"eth0","filter":"tcp port 80","seconds":5,"max_packets":` +
			itoa(max) + `,"content":"` + content + `","reason":"are the health checks answered?"}`)
	}

	operator := nodeproxy.User{Name: "olga", Perms: []nodeproxy.Perm{{Role: pki.RoleOperator}}}
	d := &decider{env: env{node: node, user: operator}, board: &proposals.Board{}, approve: true}
	if _, err := tool.Run(context.Background(), d, in("packets", 10)); err == nil || !strings.Contains(err.Error(), "may not capture") || f.got != nil {
		t.Fatalf("an operator's: %v", err)
	}

	admin := nodeproxy.User{Name: "olga", Perms: []nodeproxy.Perm{{Role: pki.RoleAdmin}}}
	d = &decider{env: env{node: node, user: admin}, board: &proposals.Board{}, approve: false, as: admin}
	if out, err := tool.Run(context.Background(), d, in("packets", 10)); err != nil || !strings.Contains(out, "rejected") || f.got != nil {
		t.Fatalf("rejected: %q %v", out, err)
	}
	card := d.seen[0]
	if card.Kind != "capture" || !strings.Contains(card.Change, "filter: tcp port 80") || !strings.Contains(card.Notes[0], "never what it carries") {
		t.Fatalf("card: %+v", card)
	}

	d.approve = true
	out, err := tool.Run(context.Background(), d, in("packets", 10))
	if err != nil {
		t.Fatal(err)
	}
	if f.got.GetInterface() != "eth0" || f.got.GetBpfFilter() != "tcp port 80" || f.got.GetDurationSeconds() != 5 || f.got.GetIncludeOwnStream() {
		t.Fatalf("request %+v", f.got)
	}
	for _, want := range []string{"Approved by the user and applied", "stopped after 10 packets", "10 packets", "192.0.2.10:50000 > 198.51.100.6:80 [P.]", "download the whole capture"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "GET /health") || strings.Contains(out, "s3cr3t") {
		t.Errorf("headers mode shows the content:\n%s", out)
	}
	dl := d.final.Download
	if dl == nil || dl.Size == 0 || !strings.HasPrefix(dl.Name, "janus-edge-1-eth0-") || time.Until(dl.Expires) < 23*time.Hour {
		t.Fatalf("download %+v", dl)
	}
	c, pcap, err := Captures.Get("olga", dl.ID)
	if err != nil || c.Packets != 10 || !bytes.Equal(pcap, f.pcap[:len(pcap)]) || len(pcap) != dl.Size {
		t.Fatalf("kept: %+v %d bytes %v", c, len(pcap), err)
	}
	// Whole packets only: the next one starts where it ends.
	if next := f.pcap[len(pcap):]; len(next) < 16 || binary.LittleEndian.Uint32(next[0:]) != uint32(1765310400+10) {
		t.Fatalf("cut inside a packet at %d", len(pcap))
	}
	if _, _, err := Captures.Get("rita", dl.ID); err == nil {
		t.Error("another account's download")
	}

	out, err = tool.Run(context.Background(), d, in("application", 100))
	if err != nil || !strings.Contains(out, "30 packets") || !strings.Contains(out, "    GET /health HTTP/1.1") || strings.Contains(out, "s3cr3t") || !strings.Contains(out, "5 s") {
		t.Fatalf("http: %v\n%s", err, out)
	}

	// One batch carrying more than asked (a busy link: the node's
	// batches hold up to 32 KiB): cut at the limit, not after the batch.
	f.batch = len(f.pcap)
	if out, err := tool.Run(context.Background(), d, in("headers", 12)); err != nil || !strings.Contains(out, "stopped after 12 packets") { // the first names still work
		t.Fatalf("one batch: %v\n%s", err, out)
	}
	if c, pcap, err := Captures.Get("olga", d.final.Download.ID); err != nil || c.Packets != 12 || !bytes.Equal(pcap, f.pcap[:len(pcap)]) ||
		binary.LittleEndian.Uint32(f.pcap[len(pcap):]) != uint32(1765310400+12) {
		t.Fatalf("one batch kept: %+v %d bytes %v", c, len(pcap), err)
	}
}

// TestProposeCaptureAsksWhatWasLeftOut: a model that leaves out the
// duration, the filter or the content is told to give them - the
// defaults it got weren't what the user asked - and a duration out of
// bounds is refused, not replaced.
func TestProposeCaptureAsksWhatWasLeftOut(t *testing.T) {
	f := &captureNode{pcap: pcapOf(3)}
	fakeSystemNode(t, "n-cap2", f)
	old := Captures
	Captures = captures.Open(t.TempDir(), plainKey{})
	t.Cleanup(func() { Captures = old })
	node := &store.Node{ID: "n-cap2", Name: "edge-2"}
	tool, _ := Get("propose_capture")
	admin := nodeproxy.User{Name: "olga", Perms: []nodeproxy.Perm{{Role: pki.RoleAdmin}}}
	d := &decider{env: env{node: node, user: admin}, board: &proposals.Board{}, approve: false, as: admin}
	for in, want := range map[string]string{
		`{"node":"edge-2","interface":"eth0","reason":"SNI over 30 s"}`:                                                     "seconds - how long the user asked",
		`{"node":"edge-2","interface":"eth0","seconds":30,"reason":"SNI over 30 s"}`:                                        "filter - the traffic in question",
		`{"node":"edge-2","interface":"eth0","seconds":30,"filter":"tcp port 443","reason":"SNI over 30 s"}`:                "content - \"application\" for TLS server names",
		`{"node":"edge-2","interface":"eth0","seconds":120,"filter":"","content":"packets","reason":"r"}`:                   "seconds is 1 to 60, not 120",
		`{"node":"edge-2","interface":"eth0","seconds":0,"filter":"","content":"packets","reason":"r"}`:                     "seconds is 1 to 60, not 0",
		`{"node":"edge-2","interface":"eth0","seconds":5,"filter":"","content":"tls","reason":"r"}`:                         `content is "application" or "packets"`,
		`{"node":"edge-2","interface":"eth0","seconds":5,"filter":"","content":"packets","max_packets":50000,"reason":"r"}`: "max_packets is 1 to 20000",
		// Filters the node's compiler refuses: back before the card.
		`{"node":"edge-2","interface":"eth0","seconds":5,"filter":"tcp port https","content":"packets","reason":"r"}`:               "service names aren't supported",
		`{"node":"edge-2","interface":"eth0","seconds":5,"filter":"host api.example.com","content":"packets","reason":"r"}`:         "host names aren't resolved",
		`{"node":"edge-2","interface":"eth0","seconds":5,"filter":"tcp[13] & 2 != 0","content":"packets","reason":"r"}`:             "the node takes only this part of tcpdump's syntax",
		`{"node":"edge-2","interface":"eth0","seconds":5,"filter":"vlan 20 and tcp port 443","content":"packets","reason":"r"}`:     `unsupported filter keyword "vlan"`,
		`{"node":"edge-2","interface":"eth0","seconds":5,"filter":"(tcp port 80 or tcp port 443","content":"packets","reason":"r"}`: `missing ")"`,
	} {
		_, err := tool.Run(context.Background(), d, json.RawMessage(in))
		if !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
	if len(d.seen) != 0 || f.got != nil {
		t.Fatalf("a card or a capture for an incomplete call: %d %v", len(d.seen), f.got)
	}
	// Given, what the user asked is what the card says: no packet limit
	// below the maximum unless asked.
	_, err := tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","interface":"eth0","seconds":30,"filter":"tcp port 443","content":"application","reason":"SNI over 30 s"}`))
	if err != nil {
		t.Fatal(err)
	}
	// The whole subset passes.
	_, err = tool.Run(context.Background(), d, json.RawMessage(`{"node":"edge-2","interface":"eth0","seconds":5,"filter":"(tcp port 80 or tcp portrange 8000-8999) and not src net 10.0.0.0/8 or icmp6 or arp","content":"packets","reason":"r"}`))
	if err != nil {
		t.Fatal(err)
	}
	card := d.seen[0]
	for _, want := range []string{"filter: tcp port 443\n", "for: 30 s\n", "packets: 20000 at most\n", "the assistant gets: packets and application (SNI, HTTP, DNS)\n"} {
		if !strings.Contains(card.Change, want) {
			t.Errorf("no %q on the card:\n%s", want, card.Change)
		}
	}
	if !strings.Contains(card.Notes[0], "TLS server names (SNI)") {
		t.Errorf("notes: %q", card.Notes[0])
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
