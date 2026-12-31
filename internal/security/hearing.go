package security

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/swenske/Janus/internal/events"
	"github.com/swenske/Janus/internal/haproxy"
	"github.com/swenske/Janus/internal/haproxystat"
)

// What applications log, held against clients (syslog.go has the policy,
// internal/security/hear the listening). The daemon hands a match: which
// source, who sent the line, when, and the address the line named, if
// any. janusd finds the client:
//
//   - the line names an address that isn't the node's: that address, if
//     the node itself saw it - it has an entry in HAProxy's table. An
//     address the node never saw is not believed.
//   - the line names the node, or nobody - the application sees the
//     node's address on TCP passed through: the clients that have a
//     connection to that application, through HAProxy, young enough for a
//     sign-in (the source's "within"). One client: it is the one. Several:
//     nobody is held to it. None: nothing.
//
// A client found gets the source's weight added to what is reported
// against it (Report): detection.reports is the threshold, the ladder
// the consequence.

// What became of a line.
const (
	HeardAttributed   = "attributed"   // held against one client
	HeardAmbiguous    = "ambiguous"    // several clients could have been it
	HeardUnattributed = "unattributed" // no client was found for it
)

// Hearing's paces and bounds.
const (
	// heardWait is how long janusd waits on the daemon for a match.
	heardWait = 20 * time.Second
	// heardStale is the age past which a match is not judged: the
	// connections it would be compared with are no longer the ones.
	heardStale = 10 * time.Second
	// serversFor is how long the servers' addresses are kept.
	serversFor = 10 * time.Second
	// heardSessions bounds the streams one look reads.
	heardSessions = 20000
	// heardEventEvery is the least time between two events about one
	// source's lines of one kind: an attack is many lines.
	heardEventEvery = time.Minute
)

// SyslogStatus is the node's hearing as a status shows it.
type SyslogStatus struct {
	Listen    string
	Error     string
	Strangers uint64
	Sources   []SyslogSourceStatus
}

// SyslogSourceStatus is one source: what the daemon read of it, and what
// the node made of the lines that matched.
type SyslogSourceStatus struct {
	Name                                string
	Guard                               GuardSyslogSource
	Attributed, Ambiguous, Unattributed uint64
}

// hearing is the manager's state for it.
type hearing struct {
	mu      sync.Mutex
	counts  map[string]*[3]uint64 // by source: attributed, ambiguous, unattributed
	said    map[string]time.Time  // by source and kind: the last event
	servers map[netip.Addr][]string
	readAt  time.Time
}

func heardIndex(kind string) int {
	switch kind {
	case HeardAttributed:
		return 0
	case HeardAmbiguous:
		return 1
	}
	return 2
}

// hear follows the daemon's matches until ctx ends.
func (m *Manager) hear(ctx context.Context) {
	var after uint64
	pause := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	for ctx.Err() == nil {
		m.mu.Lock()
		on := m.Guard != nil && m.Skip == "" && m.active != nil && m.active.ModeOr() != ModeOff && m.active.Syslog.On()
		m.mu.Unlock()
		if !on {
			if !pause(2 * time.Second) {
				return
			}
			continue
		}
		got, err := m.Guard.Matches(after, heardWait)
		if err != nil {
			if !pause(2 * time.Second) {
				return
			}
			continue
		}
		after = got.Next
		// The lines that came together are compared with one look at
		// HAProxy's streams: under an attack an application logs
		// hundreds a second, and the node asks HAProxy once for each
		// answer of the daemon, not once a line.
		var look streamsLook
		for _, g := range got.Matches {
			m.heard(g, &look)
		}
	}
}

// streamsLook is HAProxy's streams as read once, for the lines that
// came together.
type streamsLook struct {
	done     bool
	sessions []haproxy.Session
	err      error
}

// Heard holds one matched line against a client, if one is found, and
// returns what became of it.
func (m *Manager) Heard(g GuardMatch) string { return m.heard(g, &streamsLook{}) }

func (m *Manager) heard(g GuardMatch, look *streamsLook) string {
	m.mu.Lock()
	var (
		src SyslogSource
		ok  bool
	)
	if m.active != nil && m.active.ModeOr() != ModeOff {
		src, ok = m.active.Syslog.Source(g.Source)
	}
	m.mu.Unlock()
	if !ok {
		return ""
	}
	if age := m.now().Sub(g.At); age > heardStale {
		return m.heardAs(src, HeardUnattributed, netip.Addr{}, fmt.Sprintf("read %s after it was logged: too late to tell who was connected", age.Round(time.Second)))
	}
	if g.Addr.IsValid() && !m.isLocal(g.Addr) {
		if !m.sawClient(g.Addr) {
			return m.heardAs(src, HeardUnattributed, netip.Addr{}, fmt.Sprintf("the line names %s, which no frontend that counts its clients saw", g.Addr))
		}
		return m.heardAs(src, HeardAttributed, g.Addr, "the line names it")
	}
	within := src.WithinOr()
	clients, why := m.recentClients(g.Sender, within, look)
	switch len(clients) {
	case 0:
		if why == "" {
			why = fmt.Sprintf("no client connected to %s in the %s before", g.Sender, within)
		}
		return m.heardAs(src, HeardUnattributed, netip.Addr{}, why)
	case 1:
		return m.heardAs(src, HeardAttributed, clients[0], fmt.Sprintf("the only client that connected to %s in the %s before", g.Sender, within))
	}
	return m.heardAs(src, HeardAmbiguous, netip.Addr{}, fmt.Sprintf("%d clients connected to %s in the %s before: nobody is held to it", len(clients), g.Sender, within))
}

// heardAs counts a line, says so - once a minute for a source's lines of
// one kind - and reports the client it is held against.
func (m *Manager) heardAs(src SyslogSource, kind string, client netip.Addr, why string) string {
	now := m.now()
	h := &m.hearing
	h.mu.Lock()
	if h.counts == nil {
		h.counts, h.said = map[string]*[3]uint64{}, map[string]time.Time{}
	}
	c := h.counts[src.Name]
	if c == nil {
		c = new([3]uint64)
		h.counts[src.Name] = c
	}
	c[heardIndex(kind)]++
	key := src.Name + "\n" + kind
	say := now.Sub(h.said[key]) >= heardEventEvery
	if say {
		h.said[key] = now
	}
	h.mu.Unlock()
	if say {
		ev := map[string]any{"source": src.Name, "result": kind, "detail": why}
		if client.IsValid() {
			ev["client"] = client.String()
		}
		events.Publish("security.heard", ev)
	}
	if kind == HeardAttributed && !src.AlertOnly {
		note := "a refused sign-in " + src.Name + " logged (" + why + ")"
		_, _, _ = m.Report(client, src.CauseOr(), src.WeightOr(), note, "syslog:"+src.Name)
	}
	return kind
}

// isLocal reports whether addr is the node's own, or no client's at all.
func (m *Manager) isLocal(addr netip.Addr) bool {
	if addr.IsLoopback() || addr.IsUnspecified() {
		return true
	}
	if m.LocalAddrs != nil {
		return slices.Contains(m.LocalAddrs(), addr)
	}
	return false
}

// sawClient reports whether HAProxy's table has addr: a frontend that
// counts its clients saw it within the table's expiry.
func (m *Manager) sawClient(addr netip.Addr) bool {
	if m.HAProxy == nil || !m.HAProxy.Running() {
		return false
	}
	key, ok := TableKey(TargetOf(addr))
	if !ok {
		return false
	}
	_, entries, _, err := m.HAProxy.TableShow(TableName, key, nil, 1)
	return err == nil && len(entries) > 0
}

// recentClients are the clients that have a stream towards a server at
// sender's address, begun within the last `within`. why says what kept
// the node from looking, "" when it looked.
func (m *Manager) recentClients(sender netip.Addr, within time.Duration, look *streamsLook) (clients []netip.Addr, why string) {
	if m.HAProxy == nil || !m.HAProxy.Running() {
		return nil, "HAProxy isn't running"
	}
	servers := m.serversAt(sender)
	if len(servers) == 0 {
		return nil, fmt.Sprintf("no server of HAProxy's is at %s, where the line came from", sender)
	}
	if !look.done {
		look.sessions, _, look.err = m.HAProxy.SessionList(haproxy.SessionFilter{}, heardSessions)
		look.done = true
	}
	if look.err != nil {
		return nil, "HAProxy's streams couldn't be read: " + look.err.Error()
	}
	seen := map[netip.Prefix]bool{}
	for _, s := range look.sessions {
		if s.Server == "" || !slices.Contains(servers, s.Backend+"/"+s.Server) || time.Duration(s.AgeSeconds)*time.Second > within {
			continue
		}
		addr, ok := sourceAddr(s.Source)
		if !ok {
			continue
		}
		// One client is one address, or one IPv6 /64: as everywhere in
		// the module.
		if t := TargetOf(addr); !seen[t] {
			seen[t] = true
			clients = append(clients, addr)
		}
	}
	slices.SortFunc(clients, func(a, b netip.Addr) int { return a.Compare(b) })
	return clients, ""
}

// sourceAddr is the address of a stream's source as "show sess" writes
// it: "203.0.113.7:51234", "2001:db8::1:51234".
func sourceAddr(src string) (netip.Addr, bool) {
	i := strings.LastIndexByte(src, ':')
	if i <= 0 {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(strings.Trim(src[:i], "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}

// serversAt are HAProxy's servers at addr, as "backend/server": read
// from its statistics, kept a few seconds.
func (m *Manager) serversAt(addr netip.Addr) []string {
	h := &m.hearing
	h.mu.Lock()
	defer h.mu.Unlock()
	if now := m.now(); h.servers == nil || now.Sub(h.readAt) > serversFor || now.Before(h.readAt) {
		h.servers, h.readAt = map[netip.Addr][]string{}, now
		raw, err := m.HAProxy.ShowStat()
		if err != nil {
			return nil
		}
		t, err := haproxystat.Parse(raw)
		if err != nil || !t.Has("addr") {
			return nil
		}
		for _, row := range t.Rows {
			if t.Kind(row) != haproxystat.KindServer {
				continue
			}
			a, ok := serverAddr(t.Get(row, "addr"))
			if !ok {
				continue
			}
			h.servers[a] = append(h.servers[a], t.Get(row, "pxname")+"/"+t.Get(row, "svname"))
		}
	}
	return h.servers[addr]
}

// serverAddr is the address of a server as the statistics write it:
// "192.0.2.20:6690", "[2001:db8::20]:6690".
func serverAddr(text string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(text); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	return sourceAddr(text)
}

// syslogStatus is the hearing as a status shows it; nil when the policy
// in force has the node hear nothing. The caller holds mu.
func (m *Manager) syslogStatus() *SyslogStatus {
	if m.active == nil || !m.active.Syslog.On() {
		return nil
	}
	st := &SyslogStatus{Listen: m.active.Syslog.ListenOr()}
	read := map[string]GuardSyslogSource{}
	if g := m.guard.Syslog; g != nil {
		st.Error, st.Strangers = g.Error, g.Strangers
		for _, s := range g.Sources {
			read[s.Name] = s
		}
	}
	m.hearing.mu.Lock()
	defer m.hearing.mu.Unlock()
	for _, src := range m.active.Syslog.Sources {
		s := SyslogSourceStatus{Name: src.Name, Guard: read[src.Name]}
		if c := m.hearing.counts[src.Name]; c != nil {
			s.Attributed, s.Ambiguous, s.Unattributed = c[0], c[1], c[2]
		}
		st.Sources = append(st.Sources, s)
	}
	return st
}

// keepHeard forgets what was counted for the sources p no longer names:
// the daemon counts a source anew when a policy brings it back, and the
// two halves of a source's line in the status then start together. The
// caller holds mu.
func (m *Manager) keepHeard(p *Policy) {
	h := &m.hearing
	h.mu.Lock()
	defer h.mu.Unlock()
	for name := range h.counts {
		if p == nil || p.ModeOr() == ModeOff {
			delete(h.counts, name)
		} else if _, ok := p.Syslog.Source(name); !ok {
			delete(h.counts, name)
		}
	}
}

// HeardCounts are the lines held, by source and by what became of them:
// what the node's metrics export.
func (m *Manager) HeardCounts() map[string]map[string]uint64 {
	h := &m.hearing
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]map[string]uint64{}
	for name, c := range h.counts {
		out[name] = map[string]uint64{HeardAttributed: c[0], HeardAmbiguous: c[1], HeardUnattributed: c[2]}
	}
	return out
}
