package hear

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/swenske/Janus/internal/security"
)

const (
	synology = `from \[(?P<addr>[^\]]+)\] failed to (sign|log) in`
	sshd     = `Failed password for .* from (?P<addr>\S+) port`
	refused  = `authentication failure`
)

func policy(listen string, sources ...security.SyslogSource) *security.Policy {
	return &security.Policy{Mode: security.ModeObserve, Syslog: &security.Syslog{Listen: listen, Sources: sources}}
}

var (
	nas   = netip.MustParseAddr("192.0.2.20")
	other = netip.MustParseAddr("192.0.2.99")
)

func TestLines(t *testing.T) {
	l := New()
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	l.Now = func() time.Time { return now }
	l.SetPolicy(policy("",
		security.SyslogSource{Name: "nas", From: []string{"192.0.2.20"}, Match: []string{synology, refused}},
		security.SyslogSource{Name: "hosts", From: []string{"192.0.2.0/24"}, Match: []string{sshd}}))

	l.Line(nas, []byte("<86>Dec 31 09:00:00 nas Connection: User [admin] from [10.0.0.5] failed to sign in to [Drive] via [password] due to authorization failure\n"))
	l.Line(nas, []byte("<86>Dec 31 09:00:01 nas pam: authentication failure; user=bob\r\n"))
	l.Line(nas, []byte("<86>Dec 31 09:00:02 nas Connection: User [admin] from [10.0.0.5] signed in to [Drive]"))
	l.Line(other, []byte("<38>Dec 31 09:00:03 web sshd[412]: Failed password for invalid user oracle from 2001:db8::7 port 51234 ssh2"))
	l.Line(other, []byte("<38>Dec 31 09:00:04 web sshd[412]: Failed password for root from scanner.example.net port 51234 ssh2"))
	l.Line(netip.MustParseAddr("203.0.113.9"), []byte("<86>x: User [a] from [198.51.100.1] failed to sign in"))
	l.Line(nas, nil)

	got := l.Matches(context.Background(), 0, 0)
	if got.Next != 4 || got.Lost != 0 || len(got.Matches) != 4 {
		t.Fatalf("matches: %+v", got)
	}
	want := []struct {
		source string
		sender netip.Addr
		addr   string
	}{
		{"nas", nas, "10.0.0.5"},
		{"nas", nas, ""},                // the pattern has no address
		{"hosts", other, "2001:db8::7"}, // an IPv6 address, as sshd writes it
		{"hosts", other, ""},            // a name isn't an address
	}
	for i, w := range want {
		m := got.Matches[i]
		addr := ""
		if m.Addr.IsValid() {
			addr = m.Addr.String()
		}
		if m.Seq != uint64(i+1) || m.Source != w.source || m.Sender != w.sender || addr != w.addr || !m.At.Equal(now) {
			t.Errorf("match %d: %+v, want %+v", i+1, m, w)
		}
	}
	st := l.Status()
	if st == nil || st.Listen != security.DefaultSyslogListen || st.Strangers != 1 || len(st.Sources) != 2 {
		t.Fatalf("status: %+v", st)
	}
	// The nas's three lines also reach "hosts", whose prefix holds it.
	if s := st.Sources[0]; s.Name != "nas" || s.Lines != 3 || s.Matched != 2 || s.Dropped != 0 || !s.LastMatch.Equal(now) {
		t.Errorf("nas: %+v", s)
	}
	if s := st.Sources[1]; s.Name != "hosts" || s.Lines != 5 || s.Matched != 2 {
		t.Errorf("hosts: %+v", s)
	}

	// A policy that keeps a source keeps its counts; one without the
	// section hears nothing.
	l.SetPolicy(policy("", security.SyslogSource{Name: "nas", From: []string{"192.0.2.20"}, Match: []string{refused}}))
	if st := l.Status(); len(st.Sources) != 1 || st.Sources[0].Lines != 3 {
		t.Errorf("after a new policy: %+v", st)
	}
	l.SetPolicy(&security.Policy{Mode: security.ModeBlock})
	if st := l.Status(); st != nil {
		t.Errorf("without the section: %+v", st)
	}
	l.Line(nas, []byte("authentication failure"))
	if got := l.Matches(context.Background(), 4, 0); len(got.Matches) != 0 {
		t.Errorf("a line heard without a policy: %+v", got)
	}
	// Off is off.
	p := policy("", security.SyslogSource{Name: "nas", From: []string{"192.0.2.20"}, Match: []string{refused}})
	p.Mode = security.ModeOff
	l.SetPolicy(p)
	if st := l.Status(); st != nil {
		t.Errorf("mode off: %+v", st)
	}
}

func TestTooMany(t *testing.T) {
	l := New()
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	l.Now = func() time.Time { return now }
	l.SetPolicy(policy("", security.SyslogSource{Name: "nas", From: []string{"192.0.2.20"}, Match: []string{refused}}))
	for range burst + 500 {
		l.Line(nas, []byte("authentication failure"))
	}
	st := l.Status().Sources[0]
	if st.Lines != burst || st.Dropped != 500 {
		t.Fatalf("at once: %d read, %d dropped", st.Lines, st.Dropped)
	}
	// A second later the source has its pace again.
	now = now.Add(time.Second)
	for range perSecond + 50 {
		l.Line(nas, []byte("authentication failure"))
	}
	if st := l.Status().Sources[0]; st.Lines != burst+perSecond || st.Dropped != 550 {
		t.Errorf("a second later: %d read, %d dropped", st.Lines, st.Dropped)
	}

	// The matches janusd didn't read in time are counted as lost, the
	// newest kept.
	got := l.Matches(context.Background(), 0, 0)
	if len(got.Matches) != maxBatch || got.Lost != 0 || got.Next != maxBatch {
		t.Fatalf("first answer: %d matches, lost %d, next %d", len(got.Matches), got.Lost, got.Next)
	}
	now = now.Add(time.Hour)
	for range ringSize {
		l.Line(nas, []byte("authentication failure"))
		now = now.Add(time.Second)
	}
	got = l.Matches(context.Background(), got.Next, 0)
	if total := uint64(burst + perSecond + ringSize); got.Lost != total-ringSize-maxBatch || got.Matches[0].Seq != total-ringSize+1 {
		t.Errorf("after %d more: lost %d, first %d", ringSize, got.Lost, got.Matches[0].Seq)
	}
	// Whoever asks after more than the daemon ever matched - it started
	// again - follows from where it is.
	if got := l.Matches(context.Background(), 1<<40, 0); got.Next != uint64(burst+perSecond+ringSize) || len(got.Matches) != 0 {
		t.Errorf("asked after the future: %+v", got)
	}
}

func TestWaits(t *testing.T) {
	l := New()
	l.SetPolicy(policy("", security.SyslogSource{Name: "nas", From: []string{"192.0.2.20"}, Match: []string{refused}}))
	start := time.Now()
	if got := l.Matches(context.Background(), 0, 150*time.Millisecond); len(got.Matches) != 0 || time.Since(start) < 140*time.Millisecond {
		t.Fatalf("nothing to wait for: %+v after %s", got, time.Since(start))
	}
	done := make(chan security.GuardMatches, 1)
	go func() { done <- l.Matches(context.Background(), 0, 20*time.Second) }()
	time.Sleep(50 * time.Millisecond)
	l.Line(nas, []byte("authentication failure"))
	select {
	case got := <-done:
		if len(got.Matches) != 1 || got.Next != 1 {
			t.Errorf("woken with %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a match didn't wake the one waiting for it")
	}
	// A caller that leaves is let go.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	start = time.Now()
	l.Matches(ctx, 1, 20*time.Second)
	if time.Since(start) > 5*time.Second {
		t.Error("a caller gone was waited for")
	}
}

// Over real sockets: a datagram, then a connection with both framings.
func TestSockets(t *testing.T) {
	l := New()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.SetPolicy(policy("127.0.0.1:0", security.SyslogSource{Name: "nas", From: []string{"127.0.0.1"}, Match: []string{synology}}))
	go l.Run(ctx)
	var udp, tcp string
	for i := 0; i < 200 && udp == ""; i++ {
		time.Sleep(10 * time.Millisecond)
		udp, tcp = l.Addrs()
	}
	if udp == "" {
		t.Fatalf("not listening: %+v", l.Status())
	}
	line := func(who string) string {
		return fmt.Sprintf("<86>Dec 31 09:00:00 nas Connection: User [%s] from [203.0.113.%s] failed to sign in to [Drive]", who, who)
	}
	c, err := net.Dial("udp", udp)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(line("1"))); err != nil {
		t.Fatal(err)
	}
	s, err := net.Dial("tcp", tcp)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	counted := line("3")
	long := line("4") + strings.Repeat(" padding", 2000) // longer than a line is kept, and than the buffer
	stream := line("2") + "\n" + fmt.Sprintf("%d %s", len(counted), counted) + long + "\n" + line("5") + "\n"
	if _, err := s.Write([]byte(stream)); err != nil {
		t.Fatal(err)
	}
	var got security.GuardMatches
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got = l.Matches(ctx, 0, 100*time.Millisecond); len(got.Matches) == 5 {
			break
		}
	}
	if len(got.Matches) != 5 {
		t.Fatalf("%d matches of 5: %+v (status %+v)", len(got.Matches), got.Matches, l.Status())
	}
	seen := map[string]bool{}
	for _, m := range got.Matches {
		if m.Sender != netip.MustParseAddr("127.0.0.1") || m.Source != "nas" {
			t.Errorf("match %+v", m)
		}
		seen[m.Addr.String()] = true
	}
	for i := 1; i <= 5; i++ {
		if a := fmt.Sprintf("203.0.113.%d", i); !seen[a] {
			t.Errorf("the line that names %s wasn't heard: %v", a, seen)
		}
	}

	// A sender the policy doesn't name: its connection is closed, its
	// datagrams aren't read.
	l.SetPolicy(policy("127.0.0.1:0", security.SyslogSource{Name: "nas", From: []string{"192.0.2.20"}, Match: []string{synology}}))
	if _, err := c.Write([]byte(line("6"))); err != nil {
		t.Fatal(err)
	}
	s2, err := net.Dial("tcp", tcp)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	_ = s2.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := s2.Read(make([]byte, 1)); err == nil || n != 0 {
		t.Errorf("a stranger's connection stayed open (read %d, %v)", n, err)
	}
	for i := 0; i < 200 && l.Status().Strangers < 2; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if st := l.Status(); st.Strangers != 2 || st.Sources[0].Lines != 5 {
		t.Errorf("after a stranger: %+v", st)
	}

	// The policy takes the section away: the port is closed.
	l.SetPolicy(&security.Policy{Mode: security.ModeBlock})
	for i := 0; i < 200; i++ {
		if u, _ := l.Addrs(); u == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if u, _ := l.Addrs(); u != "" {
		t.Error("still listening without the section")
	}
}
