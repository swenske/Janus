// Package pcapsum turns a packet capture - the libpcap stream a node's
// PacketCapture sends - into what the AI assistant reads: the
// conversations it holds and a line a packet, as tcpdump would print
// them, and where the time goes (timing.go). Headers only by default:
// addresses, ports, TCP flags, lengths, never a payload; TCP handshakes
// timed. ModeHTTP adds what the application layer says in clear: an
// HTTP/1 request or status line and its headers (credential headers
// masked), a TLS ClientHello's server name and ALPN, a ServerHello's
// version and cipher, a TLS alert, a DNS question - each counted over
// the whole capture too, past the lines listed -, and the time from a
// request to its response, from a ClientHello to the ServerHello. Pure:
// no I/O, fed as the stream comes.
package pcapsum

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// Mode is what the summary shows of each packet.
type Mode int

const (
	// ModeHeaders: link, network and transport headers only.
	ModeHeaders Mode = iota
	// ModeHTTP: also HTTP/1 request and status lines with their
	// headers, and TLS ClientHellos' SNI and ALPN.
	ModeHTTP
)

// MaxLines is the most packets a summary lists one by one; MaxFlows the
// most conversations it lists; MaxNames the most server names, HTTP
// requests or DNS questions it counts.
const (
	MaxLines = 400
	MaxFlows = 30
	MaxNames = 50
)

// Masked replaces a credential header's value.
const Masked = "[... removed]"

// credentialHeaders are masked whatever the mode.
var credentialHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "cookie": true, "set-cookie": true,
	"x-api-key": true, "x-auth-token": true, "x-csrf-token": true, "x-xsrf-token": true,
	"x-amz-security-token": true, "x-goog-api-key": true, "api-key": true,
}

// Summary reads a capture as it comes.
type Summary struct {
	Mode Mode
	// Max stops the decoding after that many packets (0: none): what
	// came after is left in Pending - the capture is cut there.
	Max int

	buf     []byte
	started bool
	order   binary.ByteOrder
	nano    bool
	link    uint32

	first, last time.Time
	Packets     int
	Bytes       int64 // on the wire
	lines       []string
	flows       map[flowKey]*flow
	other       map[string]int // non-IP, by kind
	err         error

	// ModeHTTP's counts over the whole capture.
	hellos, requests, questions int
	sni                         map[string]int // "name (ALPN a,b)"
	http                        map[string]int // "METHOD host path"
	status                      map[string]int // "200"
	dns                         map[string]int // "A name"

	// Times by server (timing.go).
	servers map[netip.AddrPort]*server
	slowest []slowRequest
}

// ErrFormat: not a libpcap stream.
var ErrFormat = errors.New("not a pcap capture")

// Pending is how many bytes fed so far belong to a packet not whole
// yet: what a capture cut short ends with.
func (s *Summary) Pending() int { return len(s.buf) }

// Full says Max packets were read.
func (s *Summary) Full() bool { return s.Max > 0 && s.Packets >= s.Max }

// Write feeds the next bytes of the capture.
func (s *Summary) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	s.buf = append(s.buf, p...)
	if !s.started {
		if len(s.buf) < 24 {
			return len(p), nil
		}
		switch {
		case bytes.Equal(s.buf[:4], []byte{0xd4, 0xc3, 0xb2, 0xa1}):
			s.order = binary.LittleEndian
		case bytes.Equal(s.buf[:4], []byte{0xa1, 0xb2, 0xc3, 0xd4}):
			s.order = binary.BigEndian
		case bytes.Equal(s.buf[:4], []byte{0x4d, 0x3c, 0xb2, 0xa1}):
			s.order, s.nano = binary.LittleEndian, true
		case bytes.Equal(s.buf[:4], []byte{0xa1, 0xb2, 0x3c, 0x4d}):
			s.order, s.nano = binary.BigEndian, true
		default:
			s.err = ErrFormat
			return 0, s.err
		}
		s.link = s.order.Uint32(s.buf[20:24])
		s.buf = s.buf[24:]
		s.started = true
	}
	for len(s.buf) >= 16 && !s.Full() {
		incl := int(s.order.Uint32(s.buf[8:12]))
		if incl > 1<<20 {
			s.err = ErrFormat
			return 0, s.err
		}
		if len(s.buf) < 16+incl {
			break
		}
		sec, frac := s.order.Uint32(s.buf[0:4]), s.order.Uint32(s.buf[4:8])
		ts := time.Unix(int64(sec), int64(frac)*1000)
		if s.nano {
			ts = time.Unix(int64(sec), int64(frac))
		}
		orig := int(s.order.Uint32(s.buf[12:16]))
		s.packet(ts, s.buf[16:16+incl], orig)
		s.buf = s.buf[16+incl:]
	}
	if len(s.buf) == 0 {
		s.buf = nil // let the batches' memory go
	}
	return len(p), nil
}

type flowKey struct {
	proto string
	a, b  netip.AddrPort // a < b
}

type flow struct {
	key                    flowKey
	ab, ba                 int // packets each way
	bytes                  int64
	syn, synack, fin, rst  int
	zeroWindow             int
	first, last            time.Time
	retransmits            int
	endA, endB             uint32 // the furthest byte each side sent
	seenA, seenB           bool
	httpRequests, httpResp int
	sni                    string // its first ClientHello's server name

	// timing.go: who is who, once a SYN, a request or a ClientHello
	// said it, and when each step came.
	client, server             netip.AddrPort
	synAt, synackAt, ackAt     time.Time
	helloAt                    time.Time
	helloMS                    float64
	waiting                    []pending // requests not answered yet
	firstByteN                 int
	firstByteSum, firstByteMax float64
	tls, alert                 string // "TLS 1.3 TLS_AES_128_GCM_SHA256", "fatal unknown_ca from the client"
}

// count adds one to m[k], keeping at most MaxNames keys: past them, a
// new key counts in "(others)".
func count(m *map[string]int, k string) {
	if *m == nil {
		*m = map[string]int{}
	}
	if _, ok := (*m)[k]; !ok && len(*m) >= MaxNames {
		k = "(others)"
	}
	(*m)[k]++
}

func (s *Summary) packet(ts time.Time, data []byte, orig int) {
	if s.Packets == 0 {
		s.first = ts
	}
	s.last = ts
	s.Packets++
	s.Bytes += int64(orig)
	line := s.decode(ts, data, orig)
	if len(s.lines) < MaxLines {
		s.lines = append(s.lines, fmt.Sprintf("+%.6f %s", ts.Sub(s.first).Seconds(), line))
	}
}

func (s *Summary) countOther(kind string) {
	if s.other == nil {
		s.other = map[string]int{}
	}
	s.other[kind]++
}

// decode is one packet's line; it counts its conversation.
func (s *Summary) decode(ts time.Time, d []byte, orig int) string {
	if s.link != 1 { // LINKTYPE_ETHERNET: what a node's capture is
		s.countOther(fmt.Sprintf("link type %d", s.link))
		return fmt.Sprintf("link type %d, %d bytes", s.link, orig)
	}
	if len(d) < 14 {
		s.countOther("truncated")
		return fmt.Sprintf("truncated frame, %d bytes", orig)
	}
	et := binary.BigEndian.Uint16(d[12:14])
	d = d[14:]
	vlan := ""
	for (et == 0x8100 || et == 0x88a8) && len(d) >= 4 {
		vlan += fmt.Sprintf("vlan %d ", binary.BigEndian.Uint16(d[0:2])&0x0fff)
		et = binary.BigEndian.Uint16(d[2:4])
		d = d[4:]
	}
	switch et {
	case 0x0800:
		return vlan + s.ipv4(ts, d, orig)
	case 0x86dd:
		return vlan + s.ipv6(ts, d, orig)
	case 0x0806:
		s.countOther("ARP")
		return vlan + arp(d)
	case 0x88cc:
		s.countOther("LLDP")
		return vlan + "LLDP"
	default:
		s.countOther(fmt.Sprintf("ethertype 0x%04x", et))
		return vlan + fmt.Sprintf("ethertype 0x%04x, %d bytes", et, orig)
	}
}

func arp(d []byte) string {
	if len(d) < 28 || binary.BigEndian.Uint16(d[2:4]) != 0x0800 || d[4] != 6 || d[5] != 4 {
		return "ARP"
	}
	spa, _ := netip.AddrFromSlice(d[14:18])
	tpa, _ := netip.AddrFromSlice(d[24:28])
	switch binary.BigEndian.Uint16(d[6:8]) {
	case 1:
		return fmt.Sprintf("ARP who-has %s tell %s", tpa, spa)
	case 2:
		return fmt.Sprintf("ARP reply %s is-at %x:%x:%x:%x:%x:%x", spa, d[8], d[9], d[10], d[11], d[12], d[13])
	}
	return "ARP"
}

func (s *Summary) ipv4(ts time.Time, d []byte, orig int) string {
	if len(d) < 20 || d[0]>>4 != 4 {
		s.countOther("bad IPv4")
		return "IPv4, malformed"
	}
	ihl := int(d[0]&0x0f) * 4
	total := int(binary.BigEndian.Uint16(d[2:4]))
	if ihl < 20 || len(d) < ihl {
		s.countOther("bad IPv4")
		return "IPv4, malformed"
	}
	src, _ := netip.AddrFromSlice(d[12:16])
	dst, _ := netip.AddrFromSlice(d[16:20])
	frag := binary.BigEndian.Uint16(d[6:8])
	extra := ""
	if frag&0x1fff != 0 {
		return fmt.Sprintf("IPv4 %s > %s fragment, offset %d, %d bytes", src, dst, int(frag&0x1fff)*8, orig)
	}
	if frag&0x2000 != 0 {
		extra = ", more fragments"
	}
	payload := d[ihl:]
	if total >= ihl && total-ihl < len(payload) {
		payload = payload[:total-ihl] // Ethernet padding
	}
	return s.transport(ts, d[9], src, dst, payload, total-ihl, orig, d[8]) + extra
}

func (s *Summary) ipv6(ts time.Time, d []byte, orig int) string {
	if len(d) < 40 || d[0]>>4 != 6 {
		s.countOther("bad IPv6")
		return "IPv6, malformed"
	}
	plen := int(binary.BigEndian.Uint16(d[4:6]))
	next := d[6]
	src, _ := netip.AddrFromSlice(d[8:24])
	dst, _ := netip.AddrFromSlice(d[24:40])
	payload := d[40:]
	if plen < len(payload) {
		payload = payload[:plen]
	}
	// Extension headers: hop-by-hop, routing, destination options.
	for (next == 0 || next == 43 || next == 60) && len(payload) >= 8 {
		l := (int(payload[1]) + 1) * 8
		if l > len(payload) {
			break
		}
		next, payload, plen = payload[0], payload[l:], plen-l
	}
	if next == 44 {
		return fmt.Sprintf("IPv6 %s > %s fragment, %d bytes", src, dst, orig)
	}
	return s.transport(ts, next, src, dst, payload, plen, orig, d[7])
}

func (s *Summary) transport(ts time.Time, proto byte, src, dst netip.Addr, p []byte, length, orig int, ttl byte) string {
	switch proto {
	case 6:
		return s.tcp(ts, src, dst, p, length, orig)
	case 17:
		if len(p) < 8 {
			return fmt.Sprintf("UDP %s > %s, truncated", src, dst)
		}
		sp, dp := binary.BigEndian.Uint16(p[0:2]), binary.BigEndian.Uint16(p[2:4])
		a, b := netip.AddrPortFrom(src, sp), netip.AddrPortFrom(dst, dp)
		f := s.flow("UDP", a, b, ts, orig)
		_ = f
		line := fmt.Sprintf("UDP %s > %s len=%d", a, b, max(length-8, 0))
		if s.Mode == ModeHTTP && (sp == 53 || dp == 53) {
			d := dnsLine(p[8:])
			if q, ok := strings.CutPrefix(d, " DNS query "); ok {
				s.questions++
				count(&s.dns, q)
			}
			line += d
		}
		return line
	case 1:
		s.countOther("ICMP")
		return fmt.Sprintf("ICMP %s > %s %s ttl=%d", src, dst, icmp4(p), ttl)
	case 58:
		s.countOther("ICMPv6")
		return fmt.Sprintf("ICMPv6 %s > %s %s", src, dst, icmp6(p))
	case 112:
		s.countOther("VRRP")
		return fmt.Sprintf("VRRP %s > %s", src, dst)
	case 89:
		s.countOther("OSPF")
		return fmt.Sprintf("OSPF %s > %s", src, dst)
	default:
		s.countOther(fmt.Sprintf("IP protocol %d", proto))
		return fmt.Sprintf("IP %s > %s protocol %d, %d bytes", src, dst, proto, orig)
	}
}

func icmp4(p []byte) string {
	if len(p) < 4 {
		return "truncated"
	}
	switch t, c := p[0], p[1]; t {
	case 0:
		return fmt.Sprintf("echo reply id %d seq %d", be16(p, 4), be16(p, 6))
	case 8:
		return fmt.Sprintf("echo request id %d seq %d", be16(p, 4), be16(p, 6))
	case 3:
		msg := map[byte]string{0: "net unreachable", 1: "host unreachable", 3: "port unreachable", 4: "fragmentation needed", 13: "administratively prohibited"}[c]
		if msg == "" {
			msg = fmt.Sprintf("code %d", c)
		}
		if c == 4 {
			msg += fmt.Sprintf(", next-hop MTU %d", be16(p, 6))
		}
		return "destination unreachable: " + msg
	case 11:
		return "time exceeded"
	default:
		return fmt.Sprintf("type %d code %d", t, c)
	}
}

func icmp6(p []byte) string {
	if len(p) < 4 {
		return "truncated"
	}
	switch t := p[0]; t {
	case 1:
		return fmt.Sprintf("destination unreachable code %d", p[1])
	case 2:
		return fmt.Sprintf("packet too big, MTU %d", be32(p, 4))
	case 3:
		return "time exceeded"
	case 128:
		return fmt.Sprintf("echo request id %d seq %d", be16(p, 4), be16(p, 6))
	case 129:
		return fmt.Sprintf("echo reply id %d seq %d", be16(p, 4), be16(p, 6))
	case 133:
		return "router solicitation"
	case 134:
		return "router advertisement"
	case 135, 136:
		kind := map[byte]string{135: "neighbor solicitation", 136: "neighbor advertisement"}[t]
		if len(p) >= 24 {
			a, _ := netip.AddrFromSlice(p[8:24])
			return kind + " " + a.String()
		}
		return kind
	default:
		return fmt.Sprintf("type %d code %d", t, p[1])
	}
}

func be16(p []byte, i int) uint16 {
	if len(p) < i+2 {
		return 0
	}
	return binary.BigEndian.Uint16(p[i:])
}

func be32(p []byte, i int) uint32 {
	if len(p) < i+4 {
		return 0
	}
	return binary.BigEndian.Uint32(p[i:])
}

func (s *Summary) flow(proto string, src, dst netip.AddrPort, ts time.Time, orig int) *flow {
	a, b, forward := src, dst, true
	if dst.Addr().Less(src.Addr()) || (dst.Addr() == src.Addr() && dst.Port() < src.Port()) {
		a, b, forward = dst, src, false
	}
	k := flowKey{proto, a, b}
	if s.flows == nil {
		s.flows = map[flowKey]*flow{}
	}
	f := s.flows[k]
	if f == nil {
		f = &flow{key: k, first: ts}
		s.flows[k] = f
	}
	f.last = ts
	f.bytes += int64(orig)
	if forward {
		f.ab++
	} else {
		f.ba++
	}
	return f
}

func (s *Summary) tcp(ts time.Time, src, dst netip.Addr, p []byte, length, orig int) string {
	if len(p) < 20 {
		return fmt.Sprintf("TCP %s > %s, truncated", src, dst)
	}
	sp, dp := binary.BigEndian.Uint16(p[0:2]), binary.BigEndian.Uint16(p[2:4])
	seq, ack := binary.BigEndian.Uint32(p[4:8]), binary.BigEndian.Uint32(p[8:12])
	off := int(p[12]>>4) * 4
	fl := p[13]
	win := binary.BigEndian.Uint16(p[14:16])
	a, b := netip.AddrPortFrom(src, sp), netip.AddrPortFrom(dst, dp)
	f := s.flow("TCP", a, b, ts, orig)
	var flags strings.Builder
	for _, x := range []struct {
		bit byte
		c   byte
	}{{0x02, 'S'}, {0x01, 'F'}, {0x04, 'R'}, {0x08, 'P'}, {0x10, '.'}, {0x20, 'U'}, {0x40, 'E'}, {0x80, 'W'}} {
		if fl&x.bit != 0 {
			flags.WriteByte(x.c)
		}
	}
	syn, fin, rst, ackf := fl&0x02 != 0, fl&0x01 != 0, fl&0x04 != 0, fl&0x10 != 0
	switch {
	case syn && ackf:
		f.synack++
	case syn:
		f.syn++
	}
	if fin {
		f.fin++
	}
	if rst {
		f.rst++
	}
	if win == 0 && !rst && !syn {
		f.zeroWindow++
	}
	s.handshake(f, ts, a, b, syn, ackf, rst)
	payload := []byte{}
	if off >= 20 && off <= len(p) {
		payload = p[off:]
	}
	plen := max(length-off, 0)
	// A segment whose data this side already sent - it ends at or
	// before the furthest byte seen: a retransmission.
	forward := a == f.key.a
	if plen > 0 && !syn {
		end, seen := &f.endA, &f.seenA
		if !forward {
			end, seen = &f.endB, &f.seenB
		}
		next := seq + uint32(plen)
		if *seen && int32(next-*end) <= 0 {
			f.retransmits++
		}
		if !*seen || int32(next-*end) > 0 {
			*end, *seen = next, true
		}
	}
	line := fmt.Sprintf("TCP %s > %s [%s] seq %d", a, b, flags.String(), seq)
	if ackf {
		line += fmt.Sprintf(" ack %d", ack)
	}
	line += fmt.Sprintf(" win %d len %d", win, plen)
	if s.Mode == ModeHTTP && len(payload) > 0 {
		if h := httpLines(payload); h != "" {
			if bytes.HasPrefix(payload, []byte("HTTP/")) {
				f.httpResp++
				if code, ok := statusCode(payload); ok {
					count(&s.status, code)
				}
				s.response(f, ts, a)
			} else {
				f.httpRequests++
				s.requests++
				k := requestKey(payload)
				count(&s.http, k)
				s.request(f, ts, a, b, k)
			}
			line += h
		} else if sni, alpn, ok := readHello(payload); ok {
			s.hellos++
			f.roles(a, b)
			if f.helloAt.IsZero() {
				f.helloAt = ts
			}
			if f.sni == "" {
				f.sni = sni
			}
			k := sni
			if k == "" {
				k = "(no server name)"
			}
			if len(alpn) > 0 {
				k += " (ALPN " + strings.Join(alpn, ",") + ")"
			}
			count(&s.sni, k)
			line += "\n    " + helloLine(sni, alpn)
		} else {
			line += s.tlsRecord(f, ts, a, payload)
		}
	}
	return line
}

// statusCode is an HTTP/1 response's status code.
func statusCode(p []byte) (string, bool) {
	l, _, _ := bytes.Cut(p, []byte("\r\n"))
	f := strings.Fields(string(l))
	if len(f) < 2 || len(f[1]) != 3 {
		return "", false
	}
	return printable([]byte(f[1])), true
}

// requestKey is an HTTP/1 request's method, Host and path - its query
// left out, so requests to one resource count together.
func requestKey(p []byte) string {
	head, _, _ := bytes.Cut(p, []byte("\r\n\r\n"))
	lines := strings.Split(string(head), "\r\n")
	f := strings.Fields(lines[0])
	if len(f) < 2 {
		return printable([]byte(lines[0]))
	}
	path, _, _ := strings.Cut(f[1], "?")
	host := "(no Host)"
	for _, l := range lines[1:] {
		if name, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "host") {
			host = printable([]byte(strings.TrimSpace(v)))
			break
		}
	}
	return printable([]byte(f[0])) + " " + host + " " + printable([]byte(path))
}

var methods = [][]byte{[]byte("GET "), []byte("POST "), []byte("PUT "), []byte("DELETE "), []byte("HEAD "), []byte("OPTIONS "), []byte("PATCH "), []byte("CONNECT "), []byte("TRACE ")}

// httpLines is an HTTP/1 message's start line and headers, indented,
// credential headers masked - "" when p doesn't start one.
func httpLines(p []byte) string {
	start := bytes.HasPrefix(p, []byte("HTTP/1."))
	for _, m := range methods {
		start = start || bytes.HasPrefix(p, m)
	}
	if !start {
		return ""
	}
	head := p
	if i := bytes.Index(p, []byte("\r\n\r\n")); i >= 0 {
		head = p[:i]
	}
	var b strings.Builder
	for i, l := range strings.Split(string(head), "\r\n") {
		if i >= 40 || b.Len() > 3000 {
			b.WriteString("\n    [more headers]")
			break
		}
		l = strings.Map(func(r rune) rune {
			if r < 0x20 && r != '\t' || r == 0x7f {
				return '.'
			}
			return r
		}, l)
		if i > 0 {
			if name, _, ok := strings.Cut(l, ":"); ok && credentialHeaders[strings.ToLower(strings.TrimSpace(name))] {
				l = name + ": " + Masked
			}
		}
		b.WriteString("\n    " + l)
	}
	return b.String()
}

// helloLine is a TLS ClientHello's line: its server name and ALPN.
func helloLine(sni string, alpn []string) string {
	out := "TLS ClientHello"
	if sni != "" {
		out += " SNI " + sni
	}
	if len(alpn) > 0 {
		out += " ALPN " + strings.Join(alpn, ",")
	}
	return out
}

// readHello reads a TLS ClientHello's server name and ALPN; ok is
// false when p isn't one (a ClientHello cut short has neither).
func readHello(p []byte) (sni string, alpn []string, ok bool) {
	if len(p) < 9 || p[0] != 22 || p[1] != 3 || p[5] != 1 {
		return "", nil, false
	}
	h := p[9:] // client_version(2) random(32) ...
	if len(h) < 34 {
		return "", nil, true
	}
	h = h[34:]
	skip := func(n int) bool {
		if len(h) < n {
			return false
		}
		h = h[n:]
		return true
	}
	if len(h) < 1 || !skip(1+int(h[0])) { // session id
		return "", nil, true
	}
	if len(h) < 2 || !skip(2+int(be16(h, 0))) { // cipher suites
		return "", nil, true
	}
	if len(h) < 1 || !skip(1+int(h[0])) { // compression
		return "", nil, true
	}
	if len(h) < 2 {
		return "", nil, true
	}
	ext := h[2:]
	if n := int(be16(h, 0)); n < len(ext) {
		ext = ext[:n]
	}
	for len(ext) >= 4 {
		t, l := be16(ext, 0), int(be16(ext, 2))
		if len(ext) < 4+l {
			break
		}
		v := ext[4 : 4+l]
		switch t {
		case 0: // server_name: list len(2), type(1), name len(2), name
			if len(v) >= 5 && v[2] == 0 {
				if n := int(be16(v, 3)); len(v) >= 5+n {
					sni = printable(v[5 : 5+n])
				}
			}
		case 16: // ALPN: list len(2), (len(1) proto)*
			for q := v[min(2, len(v)):]; len(q) >= 1 && len(q) >= 1+int(q[0]); q = q[1+int(q[0]):] {
				alpn = append(alpn, printable(q[1:1+int(q[0])]))
			}
		}
		ext = ext[4+l:]
	}
	return sni, alpn, true
}

func printable(b []byte) string {
	return strings.Map(func(r rune) rune {
		if r < 0x21 || r > 0x7e {
			return '.'
		}
		return r
	}, string(b))
}

// dnsLine is a DNS message's question, and its answer count.
func dnsLine(p []byte) string {
	if len(p) < 12 {
		return ""
	}
	qr := p[2]&0x80 != 0
	rcode := p[3] & 0x0f
	qd, an := be16(p, 4), be16(p, 6)
	name, i := dnsName(p, 12)
	if qd == 0 || i < 0 || len(p) < i+4 {
		return ""
	}
	qt := map[uint16]string{1: "A", 28: "AAAA", 5: "CNAME", 15: "MX", 16: "TXT", 33: "SRV", 12: "PTR", 2: "NS", 6: "SOA", 65: "HTTPS"}[be16(p, i)]
	if qt == "" {
		qt = fmt.Sprintf("type %d", be16(p, i))
	}
	if !qr {
		return fmt.Sprintf(" DNS query %s %s", qt, name)
	}
	rc := map[byte]string{0: "ok", 2: "SERVFAIL", 3: "NXDOMAIN", 5: "REFUSED"}[rcode]
	if rc == "" {
		rc = fmt.Sprintf("rcode %d", rcode)
	}
	return fmt.Sprintf(" DNS answer %s %s: %s, %d answer(s)", qt, name, rc, an)
}

func dnsName(p []byte, i int) (string, int) {
	var labels []string
	for steps := 0; i < len(p) && steps < 64; steps++ {
		l := int(p[i])
		switch {
		case l == 0:
			return strings.Join(labels, ".") + ".", i + 1
		case l&0xc0 == 0xc0: // a pointer: the name ends here
			if i+1 >= len(p) {
				return "", -1
			}
			rest, _ := dnsName(p, int(be16(p, i)&0x3fff))
			return strings.TrimSuffix(strings.Join(append(labels, rest), "."), ".") + ".", i + 2
		case i+1+l > len(p):
			return "", -1
		}
		labels = append(labels, printable(p[i+1:i+1+l]))
		i += 1 + l
	}
	return "", -1
}

// Text is the summary for the assistant: totals, conversations, then
// the packets one by one (the first MaxLines).
func (s *Summary) Text() string {
	var b strings.Builder
	if s.err != nil {
		fmt.Fprintf(&b, "The capture couldn't be read past a point: %v\n", s.err)
	}
	dur := s.last.Sub(s.first)
	fmt.Fprintf(&b, "%d packets, %s on the wire, over %.3f s.\n", s.Packets, size(s.Bytes), dur.Seconds())
	if s.Packets == 0 {
		return b.String()
	}
	flows := make([]*flow, 0, len(s.flows))
	for _, f := range s.flows {
		flows = append(flows, f)
	}
	sort.Slice(flows, func(i, j int) bool {
		pi, pj := flows[i].ab+flows[i].ba, flows[j].ab+flows[j].ba
		if pi != pj {
			return pi > pj
		}
		return flows[i].first.Before(flows[j].first)
	})
	if len(flows) > 0 {
		fmt.Fprintf(&b, "\nConversations (%d", len(flows))
		if len(flows) > MaxFlows {
			fmt.Fprintf(&b, ", the %d with the most packets", MaxFlows)
		}
		b.WriteString("):\n")
		for _, f := range flows[:min(len(flows), MaxFlows)] {
			fmt.Fprintf(&b, "  %s %s <> %s: %d packets (%d >, %d <), %s, +%.3f to +%.3f s", f.key.proto, f.key.a, f.key.b,
				f.ab+f.ba, f.ab, f.ba, size(f.bytes), f.first.Sub(s.first).Seconds(), f.last.Sub(s.first).Seconds())
			if f.key.proto == "TCP" {
				if f.sni != "" {
					fmt.Fprintf(&b, ", SNI %s", f.sni)
				}
				fmt.Fprintf(&b, ", SYN %d, SYN-ACK %d, FIN %d, RST %d", f.syn, f.synack, f.fin, f.rst)
				if f.retransmits > 0 {
					fmt.Fprintf(&b, ", retransmissions %d", f.retransmits)
				}
				if f.zeroWindow > 0 {
					fmt.Fprintf(&b, ", zero windows %d", f.zeroWindow)
				}
				if !f.synackAt.IsZero() {
					fmt.Fprintf(&b, ", SYN to SYN-ACK %s", ms(float64(f.synackAt.Sub(f.synAt))/float64(time.Millisecond)))
					if !f.ackAt.IsZero() {
						fmt.Fprintf(&b, ", SYN-ACK to ACK %s", ms(float64(f.ackAt.Sub(f.synackAt))/float64(time.Millisecond)))
					}
				}
				if f.tls != "" {
					fmt.Fprintf(&b, ", %s", f.tls)
					if !f.helloAt.IsZero() {
						fmt.Fprintf(&b, " (ServerHello after %s)", ms(f.helloMS))
					}
				}
				if f.alert != "" {
					fmt.Fprintf(&b, ", TLS alert %s", f.alert)
				}
				if f.httpRequests+f.httpResp > 0 {
					fmt.Fprintf(&b, ", HTTP requests %d, responses %d", f.httpRequests, f.httpResp)
					if f.firstByteN > 0 {
						fmt.Fprintf(&b, " (first packet after %s on average, %s at most)", ms(f.firstByteSum/float64(f.firstByteN)), ms(f.firstByteMax))
					}
				}
			}
			b.WriteString("\n")
		}
	}
	if len(s.other) > 0 {
		var kinds []string
		for k, n := range s.other {
			kinds = append(kinds, fmt.Sprintf("%s %d", k, n))
		}
		sort.Strings(kinds)
		fmt.Fprintf(&b, "\nOther packets: %s\n", strings.Join(kinds, ", "))
	}
	s.timesText(&b)
	if s.Mode == ModeHTTP {
		counted(&b, fmt.Sprintf("TLS server names (%d ClientHellos)", s.hellos), s.sni)
		counted(&b, fmt.Sprintf("HTTP requests (%d)", s.requests), s.http)
		counted(&b, "HTTP responses by status", s.status)
		counted(&b, fmt.Sprintf("DNS questions (%d)", s.questions), s.dns)
	}
	fmt.Fprintf(&b, "\nPackets")
	if s.Packets > len(s.lines) {
		fmt.Fprintf(&b, " (the first %d of %d)", len(s.lines), s.Packets)
	}
	b.WriteString(":\n")
	for _, l := range s.lines {
		b.WriteString(l + "\n")
	}
	return b.String()
}

// counted lists m under title, most frequent first - nothing when m is
// empty.
func counted(b *strings.Builder, title string, m map[string]int) {
	if len(m) == 0 {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	fmt.Fprintf(b, "\n%s:\n", title)
	for _, k := range keys {
		fmt.Fprintf(b, "  %s: %d\n", k, m[k])
	}
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
