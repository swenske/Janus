package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"google.golang.org/grpc"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/proposals"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/redact"
	"github.com/swenske/Janus/dashboard/backend/internal/nodeproxy"
	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
)

// probeSends says what each kind of connectivity test sends from the
// node - on its card.
var probeSends = map[string]string{
	"dns":        "DNS queries, to the node's resolvers or the server given",
	"tcp":        "a TCP connection, closed once open",
	"tls":        "a TCP connection and a TLS handshake",
	"http":       "an HTTP request, its answer read up to 1 MiB",
	"ping":       "ICMP echo requests",
	"traceroute": "ICMP echo requests with growing TTLs",
}

// probeResultMax bounds what the assistant and the card get back.
const probeResultMax = 6000

// probeHeadersShown are the response headers the assistant reads - a
// list, so that a cookie or a token a server sends back never reaches it.
var probeHeadersShown = map[string]bool{
	"content-type": true, "content-length": true, "content-encoding": true, "server": true, "location": true, "via": true,
	"cache-control": true, "age": true, "expires": true, "etag": true, "last-modified": true, "vary": true, "x-cache": true,
	"x-served-by": true, "alt-svc": true, "retry-after": true, "www-authenticate": true, "strict-transport-security": true,
	"access-control-allow-origin": true,
}

// credentialHeader says a request header carries a credential - the
// user's to send, never the assistant's.
func credentialHeader(name string) bool {
	n := strings.ToLower(name)
	for _, w := range []string{"auth", "cookie", "token", "secret", "password", "passwd", "key", "session", "csrf", "xsrf", "signature"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// headerName: an HTTP token.
var headerName = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_|~-]{1,64}$`)

func init() {
	register(&Tool{
		Name: "propose_probe",
		Description: "Propose a connectivity test from a node, as Tools › Connectivity test runs it - DNS, TCP, TLS (the certificate chain, verified), HTTP, ping or traceroute. " +
			"It sends traffic from the node, so the user approves it first; you then get its result. It changes nothing on the node, and lasts a minute at most. " +
			"Operators and admins with the network domain. Its options: source = a VIP or anycast address to send from; connect_to = a backend's " +
			"address to reach with the site's own SNI and Host (does that server answer for the site?); alpn = which protocol the server agrees to; " +
			"headers = Host, User-Agent and the like, never a credential; ping with dont_fragment and a size = an MTU test. It can't verify against a " +
			"CA of the user's: the user can, from Tools › Connectivity test.",
		Effect: Action, RPCs: []string{pb.SystemService_Probe_FullMethodName},
		Schema: schema(nodeProp+`,"kind":{"type":"string","enum":["dns","tcp","tls","http","ping","traceroute"]},`+
			`"target":{"type":"string","description":"dns: a name; tcp: host:port; tls: host[:port], 443 by default; http: a URL; ping, traceroute: a host."},`+
			`"source":{"type":"string","description":"One of the node's addresses to send from (a VIP, an anycast address); the route's when empty."},`+
			`"record_type":{"type":"string","enum":["A","AAAA","CNAME","SRV","TXT","MX","NS","PTR"],"description":"dns; both families when empty."},`+
			`"dns_server":{"type":"string","description":"dns: host[:port] to ask; the node's resolvers when empty."},`+
			`"connect_to":{"type":"string","description":"tls, http: host[:port] to connect to instead of resolving the target - the SNI and Host stay the target's."},`+
			`"sni":{"type":"string","description":"tls, http: the target's host when empty."},`+
			`"alpn":{"type":"array","maxItems":4,"items":{"type":"string","minLength":1,"maxLength":32},"description":"tls, http: the protocols to offer, in order (h2, http/1.1); h2 and http/1.1 for http by default."},`+
			`"method":{"type":"string","enum":["GET","HEAD","OPTIONS"]},`+
			`"headers":{"type":"array","maxItems":16,"items":{"type":"object","additionalProperties":false,"required":["name","value"],`+
			`"properties":{"name":{"type":"string"},"value":{"type":"string","maxLength":512}}},`+
			`"description":"http: request headers - Host for a name the URL doesn't carry, User-Agent, Accept, X-Forwarded-For... Never a credential (Authorization, Cookie, a token or key): those are the user's to send."},`+
			`"interval_ms":{"type":"integer","minimum":200,"maximum":10000,"description":"ping: between two echo requests, 1000 by default."},`+
			`"count":{"type":"integer","minimum":1,"maximum":20,"description":"ping: 4 by default."},`+
			`"size":{"type":"integer","minimum":0,"maximum":9216,"description":"ping, traceroute: payload bytes, 56 by default."},`+
			`"dont_fragment":{"type":"boolean","description":"ping, traceroute: the DF bit - an MTU test."},`+
			`"max_hops":{"type":"integer","minimum":1,"maximum":30},`+
			`"timeout_ms":{"type":"integer","minimum":100,"maximum":10000,"description":"Each step's."},`+reasonProp,
			"node", "kind", "target", "reason"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct {
				Node, Kind, Target, Source string
				RecordType                 string `json:"record_type"`
				DNSServer                  string `json:"dns_server"`
				ConnectTo                  string `json:"connect_to"`
				SNI, Method                string
				ALPN                       []string `json:"alpn"`
				Headers                    []struct{ Name, Value string }
				IntervalMS                 uint32 `json:"interval_ms"`
				Count, Size                uint32
				DontFragment               bool   `json:"dont_fragment"`
				MaxHops                    uint32 `json:"max_hops"`
				TimeoutMS                  uint32 `json:"timeout_ms"`
				Reason                     string
			}
			if err := decode(in, &a); err != nil {
				return "", err
			}
			sends, ok := probeSends[a.Kind]
			a.Target = strings.TrimSpace(a.Target)
			if !ok || a.Target == "" {
				return "", fmt.Errorf("%w: a kind among dns, tcp, tls, http, ping, traceroute, and a target", ErrInput)
			}
			if u, err := url.Parse(a.Target); err == nil && u.User != nil {
				return "", fmt.Errorf("%w: no credentials in the target", ErrInput)
			}
			var headers []*pb.ProbeHeader
			for _, h := range a.Headers {
				switch {
				case !headerName.MatchString(h.Name):
					return "", fmt.Errorf("%w: header %q: not a header name", ErrInput, h.Name)
				case credentialHeader(h.Name):
					return "", fmt.Errorf("%w: header %s carries a credential - never yours to send: tell the user to test it from Tools › Connectivity test", ErrInput, h.Name)
				case strings.ContainsAny(h.Value, "\r\n") || strings.Contains(h.Value, "redacted") || strings.Contains(h.Value, redact.Mark):
					return "", fmt.Errorf("%w: header %s: a value on one line, never a masked secret", ErrInput, h.Name)
				}
				headers = append(headers, &pb.ProbeHeader{Name: h.Name, Value: h.Value})
			}
			for _, p := range a.ALPN {
				if strings.TrimSpace(p) == "" || strings.ContainsAny(p, "\r\n,") {
					return "", fmt.Errorf("%w: alpn: protocol names such as h2 and http/1.1", ErrInput)
				}
			}
			pr, err := proposer(env)
			if err != nil {
				return "", err
			}
			n, u, err := env.Change(a.Node)
			if err != nil {
				return "", err
			}
			if !u.Allows(pb.SystemService_Probe_FullMethodName) {
				return "", fmt.Errorf("the user may not run a connectivity test on %s (an operator's, in the network domain): say what to test instead", n.Name)
			}
			req := &pb.ProbeRequest{
				Kind: a.Kind, Target: a.Target, Source: a.Source, RecordType: a.RecordType, DnsServer: a.DNSServer,
				ConnectTo: a.ConnectTo, Sni: a.SNI, Alpn: a.ALPN, Method: a.Method, Headers: headers, Count: a.Count,
				IntervalMs: a.IntervalMS, Size: a.Size, DontFragment: a.DontFragment, MaxHops: a.MaxHops, TimeoutMs: a.TimeoutMS,
			}
			var change strings.Builder
			for _, f := range [][2]string{
				{"kind", a.Kind}, {"target", a.Target}, {"source", a.Source}, {"record type", a.RecordType},
				{"DNS server", a.DNSServer}, {"connect to", a.ConnectTo}, {"SNI", a.SNI}, {"ALPN", strings.Join(a.ALPN, ", ")},
				{"method", a.Method},
			} {
				if f[1] != "" {
					fmt.Fprintf(&change, "%s: %s\n", f[0], f[1])
				}
			}
			for _, h := range headers {
				fmt.Fprintf(&change, "header: %s: %s\n", h.GetName(), h.GetValue())
			}
			for _, f := range []struct {
				name string
				v    uint32
			}{{"count", a.Count}, {"interval (ms)", a.IntervalMS}, {"size", a.Size}, {"max hops", a.MaxHops}, {"timeout (ms)", a.TimeoutMS}} {
				if f.v != 0 {
					fmt.Fprintf(&change, "%s: %d\n", f.name, f.v)
				}
			}
			if a.DontFragment {
				change.WriteString("don't fragment\n")
			}
			p := proposals.Proposal{
				Kind: "probe", Node: n.ID, NodeName: n.Name,
				Title:  fmt.Sprintf("Run a %s test to %s from %s", a.Kind, a.Target, n.Name),
				Change: change.String(), Why: a.Reason,
				Notes: []string{
					"Sends traffic from the node: " + sends + ".",
					"Changes nothing on the node; a minute at most. Its result goes to the assistant.",
				},
			}
			apply := func(ctx context.Context, u nodeproxy.User) (string, error) {
				return runProbe(ctx, n.Name, func(ctx context.Context, fn func(context.Context, *grpc.ClientConn) error) error {
					return doNode(ctx, n, u, pb.SystemService_Probe_FullMethodName, fn)
				}, req)
			}
			out, err := pr.Propose(ctx, p, apply, strings.Join([]string{a.Target, a.Source, a.DNSServer, a.ConnectTo, a.SNI}, "\n"))
			if err != nil {
				return "", err
			}
			return Outcome(out), nil
		},
	})
}

// runProbe runs req through do and writes its events up, a line each.
func runProbe(ctx context.Context, node string, do func(context.Context, func(context.Context, *grpc.ClientConn) error) error, req *pb.ProbeRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	var b strings.Builder
	fmt.Fprintf(&b, "%s test to %s from %s:", req.GetKind(), req.GetTarget(), node)
	nameFailed := false
	err := do(ctx, func(ctx context.Context, cc *grpc.ClientConn) error {
		stream, err := sys(cc).Probe(ctx, req)
		if err != nil {
			return err
		}
		for {
			e, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if b.Len() < probeResultMax {
				b.WriteString("\n" + probeLine(e))
			}
			if e.GetStage() == "dns" && !e.GetOk() {
				nameFailed = true
			}
		}
	})
	if err != nil {
		return "", err
	}
	out := b.String()
	if len(out) > probeResultMax {
		out = out[:probeResultMax] + "\n…"
	}
	// A site's name the node can't resolve, tested to see whether one of
	// its servers answers for it: the test to propose is connect_to.
	if nameFailed && req.GetConnectTo() == "" && (req.GetKind() == "http" || req.GetKind() == "tls") {
		out += "\nThe node can't resolve this name. To test whether a given server answers for this site, propose the test " +
			"again with connect_to = the server's host:port: the SNI and Host stay the site's name."
	}
	return out, nil
}

// probeLine is one event in words: its stage, whether it went well, how
// long it took, and what it found.
func probeLine(e *pb.ProbeEvent) string {
	ok := "ok"
	if !e.GetOk() {
		ok = "failed"
	}
	head := fmt.Sprintf("%s %s %.1f ms", e.GetStage(), ok, e.GetElapsedMs())
	var d string
	switch {
	case e.GetDns() != nil:
		x := e.GetDns()
		d = fmt.Sprintf("%s %s @%s: %s", x.GetType(), x.GetName(), x.GetServer(), strings.Join(x.GetRecords(), ", "))
	case e.GetConnect() != nil:
		d = e.GetConnect().GetLocal() + " -> " + e.GetConnect().GetRemote()
	case e.GetTls() != nil:
		x := e.GetTls()
		d = fmt.Sprintf("%s %s, ALPN %q, SNI %s", x.GetVersion(), x.GetCipher(), x.GetAlpn(), x.GetServerName())
		if x.GetVerified() {
			d += ", verified"
		} else {
			d += ", NOT verified: " + x.GetVerifyError()
		}
		if x.GetOcsp() != "" {
			d += ", OCSP " + x.GetOcsp()
		}
		for i, c := range x.GetChain() {
			d += fmt.Sprintf("; cert %d: %s, by %s, %s to %s", i, c.GetSubject(), c.GetIssuer(),
				time.Unix(c.GetNotBeforeUnix(), 0).UTC().Format(time.DateOnly), time.Unix(c.GetNotAfterUnix(), 0).UTC().Format(time.DateOnly))
			if len(c.GetDnsNames()) > 0 {
				d += ", names " + strings.Join(c.GetDnsNames(), " ")
			}
			if len(c.GetIps()) > 0 {
				d += ", IPs " + strings.Join(c.GetIps(), " ")
			}
			if c.GetSha256() != "" {
				d += ", SHA-256 " + c.GetSha256()
			}
		}
	case e.GetHttp() != nil:
		x := e.GetHttp()
		d = fmt.Sprintf("%d %s %s, first byte %.1f ms, %d bytes", x.GetStatus(), x.GetStatusText(), x.GetProto(), x.GetTtfbMs(), x.GetBodyBytes())
		if x.GetBodyTruncated() {
			d += " read (the body is longer: read up to 1 MiB)"
		}
		for _, h := range x.GetHeaders() {
			if probeHeadersShown[strings.ToLower(h.GetName())] {
				d += fmt.Sprintf("; %s: %s", h.GetName(), h.GetValue())
			}
		}
		if p := x.GetBodyPreview(); p != "" {
			if len(p) > 200 {
				p = p[:200] + "…"
			}
			d += fmt.Sprintf("; body starts %q", p)
		}
	case e.GetReply() != nil:
		x := e.GetReply()
		d = fmt.Sprintf("seq %d %s from %s ttl %d, %.2f ms", x.GetSeq(), x.GetKind(), x.GetFrom(), x.GetTtl(), x.GetRttMs())
		if x.GetMtu() > 0 {
			d += fmt.Sprintf(", MTU %d", x.GetMtu())
		}
	case e.GetHop() != nil:
		x := e.GetHop()
		var rtts []string
		for _, r := range x.GetRttsMs() {
			if r < 0 {
				rtts = append(rtts, "*")
			} else {
				rtts = append(rtts, fmt.Sprintf("%.2f", r))
			}
		}
		d = fmt.Sprintf("hop %d %s %s %s ms", x.GetTtl(), x.GetAddress(), x.GetName(), strings.Join(rtts, " / "))
		if x.GetReached() {
			d += ", reached"
		}
	case e.GetSummary() != nil:
		x := e.GetSummary()
		d = fmt.Sprintf("sent %d, received %d, min/avg/max %.2f/%.2f/%.2f ms", x.GetSent(), x.GetReceived(), x.GetMinMs(), x.GetAvgMs(), x.GetMaxMs())
		if x.GetHops() > 0 {
			d += fmt.Sprintf(", %d hops, reached %v", x.GetHops(), x.GetReached())
		}
	}
	if m := e.GetMessage(); m != "" {
		if d != "" {
			d += " - "
		}
		d += m
	}
	if d == "" {
		return head
	}
	return head + ": " + strings.Join(strings.Fields(d), " ")
}
