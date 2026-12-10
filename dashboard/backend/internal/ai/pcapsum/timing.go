package pcapsum

import (
	"crypto/tls"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// Where the time goes, measured where the capture is taken - on the
// node: per server (a SYN's, a request's or a ClientHello's
// destination), TCP handshakes (SYN to SYN-ACK = the way to the server
// and back, SYN-ACK to ACK = the way to the client and back), and with
// ModeHTTP the time from an HTTP/1 request to its response's first
// packet, from a ClientHello to the ServerHello, the TLS version and
// cipher the server chose and the alerts sent in clear.

// maxSamples bounds the times kept per server and kind.
const maxSamples = 5000

// slowestKept is how many of the slowest HTTP requests are listed.
const slowestKept = 5

type server struct {
	addr                    netip.AddrPort // the zero value: "(others)"
	handshakes, unanswered  int
	toServer, toClient      []float64 // ms
	firstByte, hello        []float64 // ms
	responses, serverHellos int
	tls, alerts             map[string]int
	order                   int // first seen
}

type slowRequest struct {
	ms     float64
	key    string
	server netip.AddrPort
}

type pending struct {
	at  time.Time
	key string
}

// srv is the server's stats - past MaxNames servers, "(others)".
func (s *Summary) srv(addr netip.AddrPort) *server {
	if s.servers == nil {
		s.servers = map[netip.AddrPort]*server{}
	}
	if x := s.servers[addr]; x != nil {
		return x
	}
	if len(s.servers) >= MaxNames {
		addr = netip.AddrPort{}
		if x := s.servers[addr]; x != nil {
			return x
		}
	}
	x := &server{addr: addr, order: len(s.servers)}
	s.servers[addr] = x
	return x
}

func addSample(v *[]float64, d time.Duration) {
	if len(*v) < maxSamples {
		*v = append(*v, float64(d)/float64(time.Millisecond))
	}
}

// roles names a conversation's client and server once known: the
// sender of its SYN, request or ClientHello is the client.
func (f *flow) roles(client, server netip.AddrPort) {
	if !f.server.IsValid() {
		f.client, f.server = client, server
	}
}

// handshake times a TCP handshake: src sent a packet with these flags.
func (s *Summary) handshake(f *flow, ts time.Time, src, dst netip.AddrPort, syn, ackf, rst bool) {
	switch {
	case syn && !ackf:
		if f.synAt.IsZero() {
			f.synAt = ts
			f.roles(src, dst)
		}
	case syn && ackf:
		if f.synackAt.IsZero() && !f.synAt.IsZero() && src == f.server {
			f.synackAt = ts
			x := s.srv(f.server)
			x.handshakes++
			addSample(&x.toServer, ts.Sub(f.synAt))
		}
	case ackf && !rst:
		if f.ackAt.IsZero() && !f.synackAt.IsZero() && src == f.client {
			f.ackAt = ts
			addSample(&s.srv(f.server).toClient, ts.Sub(f.synackAt))
		}
	}
}

// request notes an HTTP request src sent; response times the oldest
// one waiting when its answer comes.
func (s *Summary) request(f *flow, ts time.Time, src, dst netip.AddrPort, key string) {
	f.roles(src, dst)
	if src == f.client && len(f.waiting) < 16 {
		f.waiting = append(f.waiting, pending{ts, key})
	}
}

func (s *Summary) response(f *flow, ts time.Time, src netip.AddrPort) {
	if src != f.server || len(f.waiting) == 0 {
		return
	}
	r := f.waiting[0]
	f.waiting = f.waiting[1:]
	d := ts.Sub(r.at)
	x := s.srv(f.server)
	x.responses++
	addSample(&x.firstByte, d)
	ms := float64(d) / float64(time.Millisecond)
	f.firstByteN++
	f.firstByteMax = max(f.firstByteMax, ms)
	f.firstByteSum += ms
	s.slowest = append(s.slowest, slowRequest{ms, r.key, f.server})
	sort.SliceStable(s.slowest, func(i, j int) bool { return s.slowest[i].ms > s.slowest[j].ms })
	if len(s.slowest) > slowestKept {
		s.slowest = s.slowest[:slowestKept]
	}
}

// tlsRecord reads what a TLS record says in clear: a ServerHello's
// version and cipher, an alert. It returns the packet line's addition.
func (s *Summary) tlsRecord(f *flow, ts time.Time, src netip.AddrPort, p []byte) string {
	if len(p) < 6 || p[1] != 3 {
		return ""
	}
	switch {
	case p[0] == 22 && p[5] == 2 && src == f.server && f.tls == "":
		version, cipher, ok := readServerHello(p)
		if !ok {
			return ""
		}
		f.tls = version + " " + cipher
		x := s.srv(f.server)
		x.serverHellos++
		if x.tls == nil {
			x.tls = map[string]int{}
		}
		x.tls[f.tls]++
		if !f.helloAt.IsZero() {
			addSample(&x.hello, ts.Sub(f.helloAt))
			f.helloMS = float64(ts.Sub(f.helloAt)) / float64(time.Millisecond)
		}
		return "\n    TLS ServerHello " + f.tls
	case p[0] == 21 && be16(p, 3) == 2 && len(p) >= 7:
		// An alert in clear: two bytes. Encrypted ones are longer.
		level := map[byte]string{1: "warning", 2: "fatal"}[p[5]]
		if level == "" {
			level = fmt.Sprintf("level %d", p[5])
		}
		a := level + " " + alertName(p[6])
		from := "client"
		if src == f.server {
			from = "server"
		}
		if f.server.IsValid() {
			x := s.srv(f.server)
			if x.alerts == nil {
				x.alerts = map[string]int{}
			}
			x.alerts[a+" from the "+from]++
		}
		if f.alert == "" {
			f.alert = a + " from the " + from
		}
		return "\n    TLS alert " + a
	}
	return ""
}

// readServerHello reads a ServerHello's version - supported_versions'
// when it has one, TLS 1.3's way - and its cipher suite.
func readServerHello(p []byte) (version, cipher string, ok bool) {
	h := p[min(9, len(p)):]
	if len(h) < 35 {
		return "", "", false
	}
	v := be16(h, 0)
	h = h[34:]
	if len(h) < 1+int(h[0])+3 {
		return "", "", false
	}
	h = h[1+int(h[0]):] // session id
	cs := be16(h, 0)
	h = h[3:] // cipher suite, compression
	if len(h) >= 2 {
		ext := h[2:]
		if n := int(be16(h, 0)); n < len(ext) {
			ext = ext[:n]
		}
		for len(ext) >= 4 {
			t, l := be16(ext, 0), int(be16(ext, 2))
			if len(ext) < 4+l {
				break
			}
			if t == 43 && l == 2 {
				v = be16(ext, 4)
			}
			ext = ext[4+l:]
		}
	}
	version = map[uint16]string{0x0300: "SSL 3.0", 0x0301: "TLS 1.0", 0x0302: "TLS 1.1", 0x0303: "TLS 1.2", 0x0304: "TLS 1.3"}[v]
	if version == "" {
		version = fmt.Sprintf("version 0x%04x", v)
	}
	return version, tls.CipherSuiteName(cs), true
}

func alertName(d byte) string {
	if n, ok := alertNames[d]; ok {
		return n
	}
	return fmt.Sprintf("alert %d", d)
}

var alertNames = map[byte]string{
	0: "close_notify", 10: "unexpected_message", 20: "bad_record_mac", 22: "record_overflow",
	40: "handshake_failure", 42: "bad_certificate", 43: "unsupported_certificate",
	44: "certificate_revoked", 45: "certificate_expired", 46: "certificate_unknown",
	47: "illegal_parameter", 48: "unknown_ca", 49: "access_denied", 50: "decode_error",
	51: "decrypt_error", 70: "protocol_version", 71: "insufficient_security",
	80: "internal_error", 86: "inappropriate_fallback", 90: "user_canceled",
	109: "missing_extension", 110: "unsupported_extension", 112: "unrecognized_name",
	113: "bad_certificate_status_response", 115: "unknown_psk_identity",
	116: "certificate_required", 120: "no_application_protocol",
}

// dist is a set of times in a few figures.
func dist(v []float64) string {
	if len(v) == 0 {
		return ""
	}
	x := append([]float64(nil), v...)
	sort.Float64s(x)
	at := func(q float64) float64 { return x[min(len(x)-1, int(q*float64(len(x))))] }
	if len(x) == 1 {
		return ms(x[0])
	}
	return fmt.Sprintf("median %s, p90 %s, max %s", ms(at(0.5)), ms(at(0.9)), ms(x[len(x)-1]))
}

func ms(v float64) string {
	if v < 10 {
		return fmt.Sprintf("%.2f ms", v)
	}
	return fmt.Sprintf("%.0f ms", v)
}

func serverName(a netip.AddrPort) string {
	if !a.IsValid() {
		return "(others)"
	}
	return a.String()
}

// timesText writes the times by server.
func (s *Summary) timesText(b *strings.Builder) {
	for _, f := range s.flows {
		if f.syn > 0 && f.synack == 0 && f.server.IsValid() {
			s.srv(f.server).unanswered++
		}
	}
	servers := make([]*server, 0, len(s.servers))
	for _, x := range s.servers {
		servers = append(servers, x)
	}
	sort.Slice(servers, func(i, j int) bool {
		wi := servers[i].handshakes + servers[i].unanswered + servers[i].responses + servers[i].serverHellos
		wj := servers[j].handshakes + servers[j].unanswered + servers[j].responses + servers[j].serverHellos
		if wi != wj {
			return wi > wj
		}
		return servers[i].order < servers[j].order
	})
	var hs, http, tl strings.Builder
	for _, x := range servers {
		if x.handshakes+x.unanswered > 0 {
			fmt.Fprintf(&hs, "  %s: %d", serverName(x.addr), x.handshakes)
			if d := dist(x.toServer); d != "" {
				fmt.Fprintf(&hs, ", SYN to SYN-ACK %s", d)
			}
			if d := dist(x.toClient); d != "" {
				fmt.Fprintf(&hs, "; SYN-ACK to ACK %s", d)
			}
			if x.unanswered > 0 {
				fmt.Fprintf(&hs, "; %d SYN unanswered", x.unanswered)
			}
			hs.WriteString("\n")
		}
		if x.responses > 0 {
			fmt.Fprintf(&http, "  %s: %d, %s\n", serverName(x.addr), x.responses, dist(x.firstByte))
		}
		if x.serverHellos > 0 || len(x.alerts) > 0 {
			fmt.Fprintf(&tl, "  %s:", serverName(x.addr))
			if x.serverHellos > 0 {
				fmt.Fprintf(&tl, " %d ServerHellos - %s", x.serverHellos, inline(x.tls))
				if d := dist(x.hello); d != "" {
					fmt.Fprintf(&tl, "; ClientHello to ServerHello %s", d)
				}
			}
			if len(x.alerts) > 0 {
				fmt.Fprintf(&tl, "; alerts in clear: %s", inline(x.alerts))
			}
			tl.WriteString("\n")
		}
	}
	if hs.Len() > 0 {
		fmt.Fprintf(b, "\nTCP handshakes by server, timed on the node (SYN to SYN-ACK: the way to the server and back; SYN-ACK to ACK: to the client and back):\n%s", hs.String())
	}
	if http.Len() > 0 {
		fmt.Fprintf(b, "\nHTTP time from a request to its response's first packet, by server:\n%s", http.String())
		if len(s.slowest) > 0 {
			b.WriteString("Slowest requests:\n")
			for _, r := range s.slowest {
				fmt.Fprintf(b, "  %s %s (%s)\n", ms(r.ms), r.key, serverName(r.server))
			}
		}
	}
	if tl.Len() > 0 {
		fmt.Fprintf(b, "\nTLS by server (what is sent in clear):\n%s", tl.String())
	}
}

// inline is m on one line, most frequent first.
func inline(m map[string]int) string {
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
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, m[k])
	}
	return strings.Join(parts, ", ")
}
