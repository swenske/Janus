package pcapsum

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// A capture as a node writes it (internal/api/pcap.go): little-endian,
// microseconds, Ethernet.
type capture struct{ b []byte }

func newCapture() *capture {
	h := make([]byte, 24)
	binary.LittleEndian.PutUint32(h[0:], 0xa1b2c3d4)
	binary.LittleEndian.PutUint16(h[4:], 2)
	binary.LittleEndian.PutUint16(h[6:], 4)
	binary.LittleEndian.PutUint32(h[16:], 65535)
	binary.LittleEndian.PutUint32(h[20:], 1)
	return &capture{b: h}
}

var t0 = time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)

func (c *capture) add(at time.Duration, frame []byte) {
	var h [16]byte
	ts := t0.Add(at)
	binary.LittleEndian.PutUint32(h[0:], uint32(ts.Unix()))
	binary.LittleEndian.PutUint32(h[4:], uint32(ts.Nanosecond()/1000))
	binary.LittleEndian.PutUint32(h[8:], uint32(len(frame)))
	binary.LittleEndian.PutUint32(h[12:], uint32(len(frame)))
	c.b = append(append(c.b, h[:]...), frame...)
}

func eth(et uint16, payload []byte) []byte {
	f := make([]byte, 14, 14+len(payload))
	f[0], f[6] = 0x02, 0x02
	binary.BigEndian.PutUint16(f[12:], et)
	return append(f, payload...)
}

func ipv4(proto byte, src, dst string, payload []byte) []byte {
	h := make([]byte, 20)
	h[0] = 0x45
	binary.BigEndian.PutUint16(h[2:], uint16(20+len(payload)))
	h[8], h[9] = 64, proto
	s, d := netip.MustParseAddr(src).As4(), netip.MustParseAddr(dst).As4()
	copy(h[12:], s[:])
	copy(h[16:], d[:])
	return eth(0x0800, append(h, payload...))
}

func ipv6(next byte, src, dst string, payload []byte) []byte {
	h := make([]byte, 40)
	h[0] = 0x60
	binary.BigEndian.PutUint16(h[4:], uint16(len(payload)))
	h[6], h[7] = next, 64
	s, d := netip.MustParseAddr(src).As16(), netip.MustParseAddr(dst).As16()
	copy(h[8:], s[:])
	copy(h[24:], d[:])
	return eth(0x86dd, append(h, payload...))
}

func tcp(sp, dp uint16, seq, ack uint32, flags byte, win uint16, payload string) []byte {
	h := make([]byte, 20)
	binary.BigEndian.PutUint16(h[0:], sp)
	binary.BigEndian.PutUint16(h[2:], dp)
	binary.BigEndian.PutUint32(h[4:], seq)
	binary.BigEndian.PutUint32(h[8:], ack)
	h[12], h[13] = 5<<4, flags
	binary.BigEndian.PutUint16(h[14:], win)
	return append(h, payload...)
}

func udp(sp, dp uint16, payload []byte) []byte {
	h := make([]byte, 8)
	binary.BigEndian.PutUint16(h[0:], sp)
	binary.BigEndian.PutUint16(h[2:], dp)
	binary.BigEndian.PutUint16(h[4:], uint16(8+len(payload)))
	return append(h, payload...)
}

func clientHello(sni string, alpn ...string) []byte {
	var ext []byte
	name := append([]byte{0}, byte(len(sni)>>8), byte(len(sni)))
	name = append(name, sni...)
	list := append([]byte{byte(len(name) >> 8), byte(len(name))}, name...)
	ext = append(ext, 0, 0, byte(len(list)>>8), byte(len(list)))
	ext = append(ext, list...)
	var protos []byte
	for _, p := range alpn {
		protos = append(append(protos, byte(len(p))), p...)
	}
	al := append([]byte{byte(len(protos) >> 8), byte(len(protos))}, protos...)
	ext = append(ext, 0, 16, byte(len(al)>>8), byte(len(al)))
	ext = append(ext, al...)
	body := append([]byte{3, 3}, make([]byte, 32)...) // version, random
	body = append(body, 0)                            // session id
	body = append(body, 0, 2, 0x13, 0x01)             // one cipher suite
	body = append(body, 1, 0)                         // compression: null
	body = append(body, byte(len(ext)>>8), byte(len(ext)))
	body = append(body, ext...)
	hs := append([]byte{1, 0, byte(len(body) >> 8), byte(len(body))}, body...)
	return append([]byte{22, 3, 1, byte(len(hs) >> 8), byte(len(hs))}, hs...)
}

func dnsQuery(id uint16, name string, answer bool) []byte {
	m := make([]byte, 12)
	binary.BigEndian.PutUint16(m[0:], id)
	binary.BigEndian.PutUint16(m[4:], 1)
	if answer {
		m[2], m[3] = 0x81, 0x83 // a response, NXDOMAIN
	}
	for _, l := range strings.Split(name, ".") {
		m = append(append(m, byte(len(l))), l...)
	}
	return append(m, 0, 0, 1, 0, 1)
}

func sample() *capture {
	c := newCapture()
	const cl, sv = "192.0.2.10", "198.51.100.5"
	c.add(0, ipv4(6, cl, sv, tcp(51000, 443, 100, 0, 0x02, 64240, "")))
	c.add(time.Millisecond, ipv4(6, sv, cl, tcp(443, 51000, 900, 101, 0x12, 65160, "")))
	c.add(2*time.Millisecond, ipv4(6, cl, sv, tcp(51000, 443, 101, 901, 0x18, 502, string(clientHello("www.example.com", "h2", "http/1.1")))))
	c.add(3*time.Millisecond, ipv4(6, cl, sv, tcp(51000, 443, 101, 901, 0x18, 502, string(clientHello("www.example.com", "h2", "http/1.1"))))) // again
	c.add(4*time.Millisecond, ipv4(6, sv, cl, tcp(443, 51000, 901, 300, 0x04, 0, "")))
	c.add(10*time.Millisecond, ipv4(6, cl, "198.51.100.6", tcp(51001, 80, 5, 7, 0x18, 502,
		"GET /login?token=abc HTTP/1.1\r\nHost: app.example\r\nAuthorization: Basic dXNlcjpwYXNz\r\nCookie: sid=s3cr3t\r\nUser-Agent: curl/8\r\n\r\n")))
	c.add(11*time.Millisecond, ipv4(6, "198.51.100.6", cl, tcp(80, 51001, 7, 120, 0x18, 1000,
		"HTTP/1.1 503 Service Unavailable\r\nSet-Cookie: x=1\r\nContent-Length: 0\r\n\r\n")))
	c.add(12*time.Millisecond, ipv6(17, "2001:db8::1", "2001:db8::53", udp(40000, 53, dnsQuery(7, "app.example.com", false))))
	c.add(13*time.Millisecond, ipv6(17, "2001:db8::53", "2001:db8::1", udp(53, 40000, dnsQuery(7, "app.example.com", true))))
	arp := make([]byte, 28)
	binary.BigEndian.PutUint16(arp[0:], 1)
	binary.BigEndian.PutUint16(arp[2:], 0x0800)
	arp[4], arp[5] = 6, 4
	binary.BigEndian.PutUint16(arp[6:], 1)
	copy(arp[14:], []byte{192, 0, 2, 10})
	copy(arp[24:], []byte{192, 0, 2, 1})
	c.add(14*time.Millisecond, eth(0x0806, arp))
	c.add(15*time.Millisecond, ipv4(1, cl, sv, []byte{8, 0, 0, 0, 0, 1, 0, 2}))
	return c
}

func TestHeaders(t *testing.T) {
	s := &Summary{}
	if _, err := s.Write(sample().b); err != nil {
		t.Fatal(err)
	}
	out := s.Text()
	for _, want := range []string{
		"11 packets",
		"TCP 192.0.2.10:51000 <> 198.51.100.5:443: 5 packets (3 >, 2 <)",
		"SYN 1, SYN-ACK 1, FIN 0, RST 1, retransmissions 1",
		"+0.000000 TCP 192.0.2.10:51000 > 198.51.100.5:443 [S] seq 100 win 64240 len 0",
		"+0.001000 TCP 198.51.100.5:443 > 192.0.2.10:51000 [S.] seq 900 ack 101",
		"UDP [2001:db8::1]:40000 > [2001:db8::53]:53 len=",
		"ARP who-has 192.0.2.1 tell 192.0.2.10",
		"ICMP 192.0.2.10 > 198.51.100.5 echo request id 1 seq 2",
		"Other packets: ARP 1, ICMP 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	// Headers only: nothing an application sent.
	for _, never := range []string{"www.example.com", "GET /login", "app.example", "503 Service", "dXNlcjpwYXNz", "s3cr3t", "DNS"} {
		if strings.Contains(out, never) {
			t.Errorf("headers mode shows %q", never)
		}
	}
}

func TestHTTP(t *testing.T) {
	s := &Summary{Mode: ModeHTTP}
	// Fed a byte at a time, as batches may cut it anywhere.
	for _, b := range sample().b {
		if _, err := s.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	out := s.Text()
	for _, want := range []string{
		"TLS ClientHello SNI www.example.com ALPN h2,http/1.1",
		"    GET /login?token=abc HTTP/1.1",
		"    Host: app.example",
		"    Authorization: " + Masked,
		"    Cookie: " + Masked,
		"    HTTP/1.1 503 Service Unavailable",
		"    Set-Cookie: " + Masked,
		"HTTP requests 1, responses 1",
		"DNS query A app.example.com.",
		"DNS answer A app.example.com.: NXDOMAIN, 0 answer(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	for _, never := range []string{"dXNlcjpwYXNz", "s3cr3t", "x=1"} {
		if strings.Contains(out, never) {
			t.Errorf("a credential shows: %q", never)
		}
	}
}

// TestCounts: in ModeHTTP the server names, requests and questions are
// counted over the whole capture - past the packets listed - and each
// conversation names its server.
func TestCounts(t *testing.T) {
	c := newCapture()
	for i := range MaxLines + 100 {
		at := time.Duration(i) * time.Millisecond
		port := uint16(40000 + i)
		switch i % 5 {
		case 0:
			c.add(at, ipv4(6, "192.0.2.10", "198.51.100.6", tcp(port, 443, 1, 0, 0x18, 512, string(clientHello("api.example", "h2")))))
		case 1:
			c.add(at, ipv4(6, "192.0.2.10", "198.51.100.6", tcp(port, 443, 1, 0, 0x18, 512, string(clientHello("www.example")))))
		case 2:
			c.add(at, ipv4(6, "192.0.2.10", "198.51.100.6", tcp(port, 80, 1, 0, 0x18, 512, "GET /items?id="+fmt.Sprint(i)+" HTTP/1.1\r\nHost: shop.example\r\n\r\n")))
		case 3:
			c.add(at, ipv4(6, "198.51.100.6", "192.0.2.10", tcp(80, port, 1, 1, 0x18, 512, "HTTP/1.1 404 Not Found\r\n\r\n")))
		default:
			c.add(at, ipv4(17, "192.0.2.10", "192.0.2.53", udp(port, 53, dnsQuery(uint16(i), "shop.example", false))))
		}
	}
	// A request without Host, a late name after every listed packet.
	c.add(time.Second, ipv4(6, "192.0.2.12", "198.51.100.6", tcp(50001, 80, 1, 0, 0x18, 512, "GET /healthz HTTP/1.0\r\n\r\n")))
	c.add(time.Second, ipv4(6, "192.0.2.11", "198.51.100.6", tcp(50000, 443, 1, 0, 0x18, 512, string(clientHello("late.example")))))
	s := &Summary{Mode: ModeHTTP}
	if _, err := s.Write(c.b); err != nil {
		t.Fatal(err)
	}
	out := s.Text()
	for _, want := range []string{
		"TLS server names (201 ClientHellos):\n  api.example (ALPN h2): 100\n  www.example: 100\n  late.example: 1\n",
		"HTTP requests (101):\n  GET shop.example /items: 100\n  GET (no Host) /healthz: 1\n",
		"HTTP responses by status:\n  404: 100\n",
		"DNS questions (100):\n  A shop.example.: 100\n",
		"TCP 192.0.2.10:40000 <> 198.51.100.6:443: 1 packets (1 >, 0 <), 135 bytes, +0.000 to +0.000 s, SNI api.example, SYN 0",
		"(the first 400 of 502)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out[:min(len(out), 3000)])
		}
	}
	// Headers mode counts none of it.
	h := &Summary{}
	_, _ = h.Write(c.b)
	if out := h.Text(); strings.Contains(out, "TLS server names") || strings.Contains(out, "SNI") || strings.Contains(out, "shop.example") {
		t.Errorf("headers mode shows names:\n%s", out[:min(len(out), 2000)])
	}
	// MaxNames keys at most, the rest in "(others)".
	m := map[string]int{}
	for i := range MaxNames + 10 {
		count(&m, fmt.Sprint(i))
	}
	if len(m) != MaxNames+1 || m["(others)"] != 10 {
		t.Errorf("count: %d keys, others %d", len(m), m["(others)"])
	}
}

func TestLimits(t *testing.T) {
	c := newCapture()
	for i := range MaxLines + 50 {
		c.add(time.Duration(i)*time.Millisecond, ipv4(17, "192.0.2.1", "192.0.2.2", udp(uint16(1000+i), 9, []byte("x"))))
	}
	s := &Summary{}
	_, _ = s.Write(c.b)
	out := s.Text()
	if !strings.Contains(out, "(the first 400 of 450)") || strings.Count(out, "\n+") != MaxLines {
		t.Errorf("lines: %d", strings.Count(out, "\n+"))
	}
	if !strings.Contains(out, "Conversations (450, the 30 with the most packets)") {
		t.Errorf("flows: %s", out[:200])
	}
	// Max: the decoding stops there, the rest is pending - in one write.
	m := &Summary{Max: 7}
	if _, err := m.Write(c.b); err != nil || m.Packets != 7 || !m.Full() {
		t.Fatalf("max: %d packets, %v", m.Packets, err)
	}
	if rest := len(c.b) - 24 - 7*(16+len(ipv4(17, "192.0.2.1", "192.0.2.2", udp(1000, 9, []byte("x"))))); m.Pending() != rest {
		t.Errorf("pending %d, want %d", m.Pending(), rest)
	}
	if s := (&Summary{}); func() error { _, err := s.Write([]byte("not a capture at all....")); return err }() != ErrFormat {
		t.Error("garbage accepted")
	}
	if !strings.Contains((&Summary{}).Text(), "0 packets") {
		t.Error("an empty capture")
	}
}

func TestMalformedNeverPanics(t *testing.T) {
	base := sample().b
	for cut := 24; cut < len(base); cut += 7 {
		for _, mode := range []Mode{ModeHeaders, ModeHTTP} {
			s := &Summary{Mode: mode}
			b := append([]byte(nil), base...)
			// Corrupt one byte in each record's data, then cut.
			for i := 40; i < len(b); i += 53 {
				b[i] ^= 0xff
			}
			_, _ = s.Write(b[:cut])
			_ = s.Text()
		}
	}
}

// serverHello is a ServerHello choosing cipher: TLS 1.3's says so in
// supported_versions, its legacy version staying 1.2.
func serverHello(cipher uint16, tls13 bool) []byte {
	body := append([]byte{3, 3}, make([]byte, 32)...) // version, random
	body = append(body, 0, byte(cipher>>8), byte(cipher), 0)
	var ext []byte
	if tls13 {
		ext = []byte{0, 43, 0, 2, 3, 4}
	}
	body = append(body, byte(len(ext)>>8), byte(len(ext)))
	body = append(body, ext...)
	hs := append([]byte{2, 0, byte(len(body) >> 8), byte(len(body))}, body...)
	return append([]byte{22, 3, 3, byte(len(hs) >> 8), byte(len(hs))}, hs...)
}

// TestTimes: handshakes timed by server - the node answering a client,
// the node asking a backend, a SYN nobody answers -, and in ModeHTTP the
// time to a response, to a ServerHello, the TLS chosen and an alert in
// clear.
func TestTimes(t *testing.T) {
	ms := func(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }
	const node, client, backend = "198.51.100.6", "192.0.2.10", "10.0.0.5"
	c := newCapture()
	// A client to the node's :443: the node answers at once, the client
	// 20 ms later; TLS 1.3.
	c.add(ms(0), ipv4(6, client, node, tcp(40000, 443, 100, 0, 0x02, 64240, "")))
	c.add(ms(0.2), ipv4(6, node, client, tcp(443, 40000, 900, 101, 0x12, 65160, "")))
	c.add(ms(20.2), ipv4(6, client, node, tcp(40000, 443, 101, 901, 0x10, 502, "")))
	c.add(ms(21), ipv4(6, client, node, tcp(40000, 443, 101, 901, 0x18, 502, string(clientHello("api.example", "h2")))))
	c.add(ms(22.5), ipv4(6, node, client, tcp(443, 40000, 901, 300, 0x18, 502, string(serverHello(0x1301, true)))))
	// The node to a backend: 1 ms there and back; three requests.
	c.add(ms(30), ipv4(6, node, backend, tcp(50000, 80, 1, 0, 0x02, 64240, "")))
	c.add(ms(31), ipv4(6, backend, node, tcp(80, 50000, 7, 2, 0x12, 65160, "")))
	c.add(ms(31.05), ipv4(6, node, backend, tcp(50000, 80, 2, 8, 0x10, 502, "")))
	for i, r := range []struct {
		at, took float64
		path     string
	}{{32, 120, "/slow"}, {160, 5, "/a"}, {170, 8, "/b"}} {
		seq := uint32(2 + 100*i)
		c.add(ms(r.at), ipv4(6, node, backend, tcp(50000, 80, seq, 8, 0x18, 502, "GET "+r.path+" HTTP/1.1\r\nHost: app\r\n\r\n")))
		c.add(ms(r.at+r.took), ipv4(6, backend, node, tcp(80, 50000, 8+uint32(100*i), seq+30, 0x18, 502, "HTTP/1.1 200 OK\r\n\r\n")))
	}
	// A SYN nobody answers, sent again.
	c.add(ms(40), ipv4(6, node, "10.0.0.9", tcp(50001, 80, 1, 0, 0x02, 64240, "")))
	c.add(ms(1040), ipv4(6, node, "10.0.0.9", tcp(50001, 80, 1, 0, 0x02, 64240, "")))
	// Caught mid-way: a ClientHello the node refuses, a TLS 1.2 one.
	c.add(ms(50), ipv4(6, "192.0.2.11", node, tcp(40001, 443, 1, 1, 0x18, 502, string(clientHello("old.example")))))
	c.add(ms(51), ipv4(6, node, "192.0.2.11", tcp(443, 40001, 1, 200, 0x18, 502, "\x15\x03\x03\x00\x02\x02\x28")))
	c.add(ms(60), ipv4(6, "192.0.2.12", node, tcp(40002, 443, 1, 1, 0x18, 502, string(clientHello("api.example")))))
	c.add(ms(62), ipv4(6, node, "192.0.2.12", tcp(443, 40002, 1, 200, 0x18, 502, string(serverHello(0xc02f, false)))))

	h := &Summary{Mode: ModeHTTP}
	if _, err := h.Write(c.b); err != nil {
		t.Fatal(err)
	}
	out := h.Text()
	for _, want := range []string{
		"TCP handshakes by server, timed on the node",
		"  198.51.100.6:443: 1, SYN to SYN-ACK 0.20 ms; SYN-ACK to ACK 20 ms\n",
		"  10.0.0.5:80: 1, SYN to SYN-ACK 1.00 ms; SYN-ACK to ACK 0.05 ms\n",
		"  10.0.0.9:80: 0; 1 SYN unanswered\n",
		"HTTP time from a request to its response's first packet, by server:\n  10.0.0.5:80: 3, median 8.00 ms, p90 120 ms, max 120 ms\n",
		"Slowest requests:\n  120 ms GET app /slow (10.0.0.5:80)\n  8.00 ms GET app /b (10.0.0.5:80)\n  5.00 ms GET app /a (10.0.0.5:80)\n",
		"TLS by server (what is sent in clear):\n  198.51.100.6:443: 2 ServerHellos - TLS 1.2 TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 1, TLS 1.3 TLS_AES_128_GCM_SHA256 1; ClientHello to ServerHello median 2.00 ms, p90 2.00 ms, max 2.00 ms; alerts in clear: fatal handshake_failure from the server 1\n",
		", SYN to SYN-ACK 0.20 ms, SYN-ACK to ACK 20 ms, TLS 1.3 TLS_AES_128_GCM_SHA256 (ServerHello after 1.50 ms)",
		", TLS alert fatal handshake_failure from the server",
		"HTTP requests 3, responses 3 (first packet after 44 ms on average, 120 ms at most)",
		"\n    TLS ServerHello TLS 1.3 TLS_AES_128_GCM_SHA256\n",
		"\n    TLS alert fatal handshake_failure\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	// Headers only: the handshakes, nothing the payloads say.
	p := &Summary{}
	if _, err := p.Write(c.b); err != nil {
		t.Fatal(err)
	}
	out = p.Text()
	if !strings.Contains(out, "  10.0.0.5:80: 1, SYN to SYN-ACK 1.00 ms; SYN-ACK to ACK 0.05 ms\n") {
		t.Errorf("no handshake times without the payloads:\n%s", out)
	}
	for _, not := range []string{"HTTP time", "TLS by server", "ServerHello", "TLS alert", "Slowest"} {
		if strings.Contains(out, not) {
			t.Errorf("%q in a headers-only summary:\n%s", not, out)
		}
	}
}

// TestTLSRecordsCutShort: a ServerHello or an alert cut anywhere is
// never read past its end.
func TestTLSRecordsCutShort(t *testing.T) {
	for _, p := range [][]byte{serverHello(0x1301, true), serverHello(0xc02f, false), []byte("\x15\x03\x03\x00\x02\x02\x28")} {
		for i := range len(p) {
			s := &Summary{Mode: ModeHTTP}
			f := &flow{server: netip.MustParseAddrPort("192.0.2.1:443")}
			s.tlsRecord(f, t0, f.server, p[:i])
			readServerHello(p[:i])
		}
	}
}
