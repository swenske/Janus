// Package hear is the security daemon's ear (docs/guide/security-extension.md
// "What applications log"): it takes the syslog lines of the applications
// a policy names, over UDP and TCP, and keeps of each line a pattern
// matches who sent it, when, and the address the pattern found in it -
// never the line, which names accounts. janusd asks for the matches
// (Matches) and decides which client each one is held against.
//
// It runs in janus-guard, the one process of the module that reads what
// the outside sends: a line is bounded, read only from a sender the
// policy names, and matched by RE2 expressions, linear in the line.
package hear

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/swenske/Janus/internal/security"
)

// Bounds.
const (
	// maxLine is what is kept of one line: a refused sign-in says who and
	// from where well before that.
	maxLine = 2048
	// maxFrame is the longest octet-counted message read; a longer one is
	// skipped.
	maxFrame = 64 << 10
	// ringSize is how many matches wait for janusd.
	ringSize = 4096
	// maxBatch is how many one answer carries.
	maxBatch = 256
	// maxConns bounds the TCP connections held at once; idleConn closes
	// one that says nothing.
	maxConns = 32
	idleConn = 10 * time.Minute
	// perSecond and burst bound the lines read of one source: a source
	// gone wrong, or an attack that makes an application log, costs a
	// counter, not a processor.
	perSecond = 200
	burst     = 1000
	// MaxWait is the longest Matches waits.
	MaxWait = 25 * time.Second
	// retry is how often a listener that couldn't open is tried again.
	retry = 10 * time.Second
)

// Listener hears the sources of one policy.
type Listener struct {
	// Now is the clock; tests move it.
	Now func() time.Time

	mu      sync.Mutex
	want    string // where to listen; "": nowhere
	bound   string
	err     string
	udp     net.PacketConn
	tcp     net.Listener
	conns   map[net.Conn]struct{}
	sources []*source // replaced whole by SetPolicy, never changed
	wake    chan struct{}

	strangers atomic.Uint64

	ringMu sync.Mutex
	ring   [ringSize]security.GuardMatch
	seq    uint64 // of the last match
	news   chan struct{}
}

type source struct {
	name  string
	from  []netip.Prefix
	match []*regexp.Regexp
	addr  []int // each pattern's "addr" group, -1 without

	lines, matched, dropped atomic.Uint64
	lastLine, lastMatch     atomic.Int64 // UnixNano

	rateMu sync.Mutex
	tokens float64
	filled time.Time
}

// New makes a Listener that hears nothing yet.
func New() *Listener {
	return &Listener{Now: time.Now, conns: map[net.Conn]struct{}{}, wake: make(chan struct{}, 1), news: make(chan struct{})}
}

// SetPolicy gives the listener its sources. A source that keeps its name
// keeps its counts.
func (l *Listener) SetPolicy(p *security.Policy) {
	var (
		want    string
		sources []*source
	)
	l.mu.Lock()
	if p != nil && p.ModeOr() != security.ModeOff && p.Syslog.On() {
		want = p.Syslog.ListenOr()
		for _, s := range p.Syslog.Sources {
			src := &source{name: s.Name, from: s.Senders(), match: s.Patterns(), tokens: burst}
			for _, re := range src.match {
				src.addr = append(src.addr, re.SubexpIndex(security.SyslogAddrGroup))
			}
			for _, old := range l.sources {
				if old.name == s.Name {
					src.lines.Store(old.lines.Load())
					src.matched.Store(old.matched.Load())
					src.dropped.Store(old.dropped.Load())
					src.lastLine.Store(old.lastLine.Load())
					src.lastMatch.Store(old.lastMatch.Load())
				}
			}
			sources = append(sources, src)
		}
	}
	l.want, l.sources = want, sources
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Run keeps the listener on the address its policy asks for until ctx
// ends: opened, moved when the policy moves it, tried again when it
// couldn't open.
func (l *Listener) Run(ctx context.Context) {
	tick := time.NewTicker(retry)
	defer tick.Stop()
	for {
		l.follow()
		select {
		case <-ctx.Done():
			l.mu.Lock()
			l.close()
			l.mu.Unlock()
			return
		case <-tick.C:
		case <-l.wake:
		}
	}
}

// follow opens, moves or closes the sockets after the policy.
func (l *Listener) follow() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.want == l.bound && l.err == "" {
		return
	}
	l.close()
	if l.want == "" {
		l.err = ""
		return
	}
	udp, err := net.ListenPacket("udp", l.want)
	if err == nil {
		var tcp net.Listener
		if tcp, err = net.Listen("tcp", l.want); err == nil {
			l.udp, l.tcp, l.bound = udp, tcp, l.want
			log.Printf("syslog: listening on %s, UDP and TCP, for %d source(s)", l.want, len(l.sources))
			l.err = ""
			go l.datagrams(udp)
			go l.accept(tcp)
			return
		}
		_ = udp.Close()
	}
	if msg := err.Error(); msg != l.err {
		log.Printf("syslog: %v - tried again every %s", err, retry)
		l.err = msg
	}
}

// close closes the sockets and the connections. The caller holds mu.
func (l *Listener) close() {
	if l.udp != nil {
		_ = l.udp.Close()
	}
	if l.tcp != nil {
		_ = l.tcp.Close()
	}
	for c := range l.conns {
		_ = c.Close()
	}
	l.udp, l.tcp, l.bound = nil, nil, ""
	clear(l.conns)
}

// heard are the sources that take lines from sender.
func (l *Listener) heard(sender netip.Addr) []*source {
	l.mu.Lock()
	sources := l.sources
	l.mu.Unlock()
	var out []*source
	for _, s := range sources {
		for _, p := range s.from {
			if p.Contains(sender) {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

func (l *Listener) datagrams(c net.PacketConn) {
	buf := make([]byte, 64<<10)
	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(100 * time.Millisecond) // whatever it is, not in a loop
			continue
		}
		ap, ok := addrOf(from)
		if !ok {
			continue
		}
		l.Line(ap, buf[:n])
	}
}

func addrOf(a net.Addr) (netip.Addr, bool) {
	switch v := a.(type) {
	case *net.UDPAddr:
		ip, ok := netip.AddrFromSlice(v.IP)
		return ip.Unmap().WithZone(""), ok
	case *net.TCPAddr:
		ip, ok := netip.AddrFromSlice(v.IP)
		return ip.Unmap().WithZone(""), ok
	}
	return netip.Addr{}, false
}

func (l *Listener) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		sender, ok := addrOf(c.RemoteAddr())
		if !ok || len(l.heard(sender)) == 0 {
			l.strangers.Add(1)
			_ = c.Close()
			continue
		}
		l.mu.Lock()
		full := len(l.conns) >= maxConns || l.tcp != ln
		if !full {
			l.conns[c] = struct{}{}
		}
		l.mu.Unlock()
		if full {
			_ = c.Close()
			continue
		}
		go l.stream(c, sender)
	}
}

// stream reads one sender's connection: messages counted by their length
// ("83 <34>1 ...", RFC 6587) or ended by a line feed, as each begins.
func (l *Listener) stream(c net.Conn, sender netip.Addr) {
	defer func() {
		_ = c.Close()
		l.mu.Lock()
		delete(l.conns, c)
		l.mu.Unlock()
	}()
	r := bufio.NewReaderSize(c, 8<<10)
	frame := make([]byte, maxLine)
	for {
		_ = c.SetReadDeadline(time.Now().Add(idleConn))
		first, err := r.Peek(1)
		if err != nil {
			return
		}
		if first[0] >= '1' && first[0] <= '9' {
			// A length, then a space, then that many bytes.
			head, err := r.ReadSlice(' ')
			if err != nil || len(head) > 7 {
				return // not a framing this reads
			}
			n, err := strconv.Atoi(string(head[:len(head)-1]))
			if err != nil || n <= 0 || n > maxFrame {
				return
			}
			keep := min(n, maxLine)
			if _, err := io.ReadFull(r, frame[:keep]); err != nil {
				return
			}
			if _, err := r.Discard(n - keep); err != nil {
				return
			}
			l.Line(sender, frame[:keep])
			continue
		}
		line, err := r.ReadSlice('\n')
		switch {
		case err == nil:
			l.Line(sender, line)
		case errors.Is(err, bufio.ErrBufferFull):
			// A line longer than the buffer: its beginning is what
			// counts, the rest is skipped up to its end.
			l.Line(sender, line)
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			if err != nil {
				return
			}
		default:
			return
		}
	}
}

// Line takes one line from sender: counted for each source that hears
// that sender, and kept as a match where a pattern matches.
func (l *Listener) Line(sender netip.Addr, raw []byte) {
	sources := l.heard(sender)
	if len(sources) == 0 {
		l.strangers.Add(1)
		return
	}
	if len(raw) > maxLine {
		raw = raw[:maxLine]
	}
	for len(raw) > 0 && (raw[len(raw)-1] == '\n' || raw[len(raw)-1] == '\r' || raw[len(raw)-1] == 0) {
		raw = raw[:len(raw)-1]
	}
	if len(raw) == 0 {
		return
	}
	now := l.Now()
	for _, s := range sources {
		if !s.take(now) {
			s.dropped.Add(1)
			continue
		}
		s.lines.Add(1)
		s.lastLine.Store(now.UnixNano())
		for i, re := range s.match {
			m := re.FindSubmatch(raw)
			if m == nil {
				continue
			}
			s.matched.Add(1)
			s.lastMatch.Store(now.UnixNano())
			match := security.GuardMatch{Source: s.name, Sender: sender, At: now}
			if g := s.addr[i]; g >= 0 && g < len(m) {
				if a, ok := security.SyslogAddr(string(m[g])); ok {
					match.Addr = a
				}
			}
			l.push(match)
			break
		}
	}
}

// take spends one of the source's lines; false: too many at once.
func (s *source) take(now time.Time) bool {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if !s.filled.IsZero() {
		s.tokens = min(burst, s.tokens+now.Sub(s.filled).Seconds()*perSecond)
	}
	s.filled = now
	if s.tokens < 1 {
		return false
	}
	s.tokens--
	return true
}

func (l *Listener) push(m security.GuardMatch) {
	l.ringMu.Lock()
	l.seq++
	m.Seq = l.seq
	l.ring[l.seq%ringSize] = m
	news := l.news
	l.news = make(chan struct{})
	l.ringMu.Unlock()
	close(news)
}

// Matches returns the matches after seq, waiting up to wait (MaxWait at
// most) for one when there is none.
func (l *Listener) Matches(ctx context.Context, after uint64, wait time.Duration) security.GuardMatches {
	wait = min(max(wait, 0), MaxWait)
	l.ringMu.Lock()
	if after > l.seq {
		// A daemon that started again counts from one: whoever asks
		// follows.
		after = l.seq
	}
	if after == l.seq && wait > 0 {
		news := l.news
		l.ringMu.Unlock()
		t := time.NewTimer(wait)
		select {
		case <-news:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
		l.ringMu.Lock()
	}
	defer l.ringMu.Unlock()
	out := security.GuardMatches{Matches: []security.GuardMatch{}, Next: after}
	if after >= l.seq {
		return out
	}
	start := after + 1
	if l.seq >= ringSize && start < l.seq-ringSize+1 {
		out.Lost = l.seq - ringSize + 1 - start
		start = l.seq - ringSize + 1
	}
	for s := start; s <= l.seq && len(out.Matches) < maxBatch; s++ {
		out.Matches = append(out.Matches, l.ring[s%ringSize])
		out.Next = s
	}
	return out
}

// Status is the listener as a status shows it; nil when the policy has
// it hear nothing.
func (l *Listener) Status() *security.GuardSyslog {
	l.mu.Lock()
	want, errText, sources := l.want, l.err, slices.Clone(l.sources)
	l.mu.Unlock()
	if want == "" {
		return nil
	}
	st := &security.GuardSyslog{Listen: want, Error: errText, Strangers: l.strangers.Load(), Sources: []security.GuardSyslogSource{}}
	for _, s := range sources {
		st.Sources = append(st.Sources, security.GuardSyslogSource{
			Name: s.name, Lines: s.lines.Load(), Matched: s.matched.Load(), Dropped: s.dropped.Load(),
			LastLine: unixNano(s.lastLine.Load()), LastMatch: unixNano(s.lastMatch.Load()),
		})
	}
	return st
}

func unixNano(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// Addrs are where the listener hears now, datagrams and streams ("" when
// it doesn't): what a test that asked for port 0 sends to.
func (l *Listener) Addrs() (udp, tcp string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.udp == nil || l.tcp == nil {
		return "", ""
	}
	return l.udp.LocalAddr().String(), l.tcp.Addr().String()
}
