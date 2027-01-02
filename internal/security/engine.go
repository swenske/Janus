package security

import (
	"errors"
	"fmt"
	"log"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/swenske/Janus/internal/events"
	"github.com/swenske/Janus/internal/haproxy"
)

// The detection (docs/guide/security-extension.md "What the node detects"):
// HAProxy counts, for each address a protected frontend sees, its new
// connections, its requests answered 4xx, the score of its known probes
// and its refused sign-ins. Every few seconds janusd asks HAProxy for the
// addresses over a threshold - HAProxy filters, a table of a million
// addresses costs one short answer - and each one found is an offence: a
// block for the first duration of the ladder, the next one if the address
// comes back after its block, and so on. In observe mode the decision is
// recorded and nothing is refused.

// detectLimit bounds the addresses one look takes for one cause.
const detectLimit = 500

// detect judges what HAProxy counted.
func (m *Manager) detect() {
	m.mu.Lock()
	p, loaded := m.active, m.loaded
	m.mu.Unlock()
	if p == nil || p.Detection == nil || p.ModeOr() == ModeOff || !loaded || m.HAProxy == nil || !m.HAProxy.Running() {
		return
	}
	th := p.Detection.Thresholds()
	type look struct {
		data, unit, cause string
		over              int
	}
	looks := []look{
		{"conn_rate", "new connections in 10 s", CauseConnections, th.Connections},
		{"http_err_rate", "requests answered 4xx in 10 s", CauseErrors, th.Errors},
	}
	if m.HAProxyVersion != nil && scoresReadable(m.HAProxyVersion()) {
		looks = append(looks,
			look{fmt.Sprintf("gpc_rate[%d]", scoreProbes), "of known probes in a minute", CauseProbes, th.Probes},
			look{fmt.Sprintf("gpc_rate[%d]", scoreAuth), "refused sign-ins in a minute", CauseAuth, th.Auth})
	}
	var found []Decision
	for _, l := range looks {
		if l.over <= 0 {
			continue
		}
		// Not the addresses already judged: gpt0 says so.
		_, entries, _, err := m.HAProxy.TableShow(TableName, "", []haproxy.TableFilter{
			{Data: "gpt0", Op: "eq", Value: 0},
			{Data: l.data, Op: "gt", Value: int64(l.over)},
		}, detectLimit)
		if err != nil {
			if !errors.Is(err, haproxy.ErrNotFound) {
				m.noteDetectError(err)
			}
			return
		}
		for _, e := range entries {
			target, ok := KeyTarget(e.Key)
			if !ok {
				continue
			}
			if d, ok := m.judge(target, l.cause, OriginEngine, "detection", fmt.Sprintf("%s %s (more than %d)", entryValue(e, l.data), l.unit, l.over)); ok {
				found = append(found, d)
			}
		}
	}
	// What one look found goes into the rules together: under a flood a
	// look finds hundreds, and nft is asked once.
	if len(found) > 0 {
		m.mu.Lock()
		if err := m.apply(found); err != nil {
			log.Printf("security: %v", err)
		}
		m.mu.Unlock()
	}
}

// entryValue is what an entry stores under a filter's data name:
// "gpc_rate[0]" is shown as "gpc0_rate(60000)", "conn_rate" as
// "conn_rate(10000)".
func entryValue(e haproxy.TableEntry, data string) string {
	want := data
	if base, idx, ok := strings.Cut(strings.TrimSuffix(data, "]"), "["); ok {
		// gpc_rate[0] -> gpc0_rate, gpc[1] -> gpc1
		if head, tail, found := strings.Cut(base, "_"); found {
			want = head + idx + "_" + tail
		} else {
			want = base + idx
		}
	}
	for _, d := range e.Data {
		if name, _, _ := strings.Cut(d.Name, "("); name == want {
			return d.Value
		}
	}
	return "many"
}

var detectErrOnce sync.Once

func (m *Manager) noteDetectError(err error) {
	detectErrOnce.Do(func() { log.Printf("security: reading HAProxy's table: %v - detection waits", err) })
}

// offence is one address found over a threshold, judged and put into
// the rules at once. It reports whether a block resulted.
func (m *Manager) offence(target netip.Prefix, cause, origin, by, note string) bool {
	d, ok := m.judge(target, cause, origin, by, note)
	if !ok {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.apply([]Decision{d}); err != nil {
		log.Printf("security: %v", err)
	}
	return d.Action == ActionBlock
}

// judge records the decision an address over a threshold gets - a block
// for the ladder's next duration, or what would be one while the module
// observes -, unless it is allowed, forgiven or already judged. The
// caller puts it into the rules (apply).
func (m *Manager) judge(target netip.Prefix, cause, origin, by, note string) (Decision, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil || m.active == nil || !m.loaded {
		return Decision{}, false
	}
	// One recorded while the module observed refuses nobody: once it
	// blocks, the same target is judged again.
	if d, ok := m.store.Get(target); ok && (d.Action != ActionObserve || m.active.ModeOr() != ModeBlock) {
		return Decision{}, false
	}
	if until, ok := m.forgiven[target]; ok && until.After(m.now()) {
		return Decision{}, false // an operator just unblocked it
	}
	for _, a := range m.allowPrefixes() {
		if a.Overlaps(target) {
			return Decision{}, false
		}
	}
	for _, d := range m.store.Covering(target.Addr()) {
		if d.Action == ActionAllow {
			return Decision{}, false
		}
	}
	if Blockable(target, false) != "" {
		return Decision{}, false
	}
	if m.store.Len() >= m.active.MaxDecisionsOr() {
		m.lastErr = fmt.Sprintf("%d decisions are in force, the most the policy admits (max_decisions): new detections are not recorded", m.store.Len())
		return Decision{}, false
	}
	now := m.now()
	det := m.active.Detection
	strikes := m.store.Strike(target, now, det.ForgetAfter())
	ladder := det.Ladder()
	d := Decision{
		Target: target, Key: TargetString(target), Action: ActionBlock, Cause: cause, Origin: origin, By: by, Note: note,
		Since: now, Until: now.Add(ladder[min(strikes, len(ladder))-1]), Strikes: strikes,
	}
	if m.active.ModeOr() != ModeBlock {
		d.Action = ActionObserve
	}
	m.store.Put(d)
	verb := "blocked"
	if d.Action == ActionObserve {
		verb = "would be blocked (the module observes)"
	}
	log.Printf("security: %s %s until %s: %s, %s (time %d)", d.Key, verb, d.Until.Format(time.RFC3339), cause, note, strikes)
	events.Publish("security.detected", map[string]any{"target": d.Key, "action": d.Action, "cause": cause, "origin": origin, "note": note, "strikes": strikes, "until": d.Until.Unix()})
	return d, true
}

// reportWindow is what was reported against each address lately.
type reportWindow struct {
	mu sync.Mutex
	by map[netip.Prefix][]reported
}

type reported struct {
	at     time.Time
	weight int
}

const (
	reportSpan     = 10 * time.Minute
	maxReported    = 100_000
	maxReportEntry = 64
)

// add records weight against target and returns the window's sum.
func (w *reportWindow) add(target netip.Prefix, weight int, now time.Time) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.by == nil {
		w.by = map[netip.Prefix][]reported{}
	}
	if len(w.by) >= maxReported {
		for k, v := range w.by {
			if len(v) == 0 || now.Sub(v[len(v)-1].at) > reportSpan {
				delete(w.by, k)
			}
		}
		if len(w.by) >= maxReported {
			clear(w.by) // a flood of reports: start again rather than grow
		}
	}
	list := append(w.by[target], reported{now, weight})
	list = fresh(list, now)
	if len(list) > maxReportEntry {
		// Too many to keep one by one: the oldest are added into one.
		sum := 0
		for _, r := range list[:len(list)-maxReportEntry+1] {
			sum += r.weight
		}
		list = append([]reported{{list[len(list)-maxReportEntry].at, sum}}, list[len(list)-maxReportEntry+1:]...)
	}
	w.by[target] = list
	return total(list)
}

func (w *reportWindow) sum(target netip.Prefix, now time.Time) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return total(fresh(w.by[target], now))
}

func (w *reportWindow) forget(target netip.Prefix) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.by, target)
}

func fresh(list []reported, now time.Time) []reported {
	i := 0
	for i < len(list) && now.Sub(list[i].at) > reportSpan {
		i++
	}
	return list[i:]
}

func total(list []reported) int {
	sum := 0
	for _, r := range list {
		sum += r.weight
	}
	return sum
}

// Report adds weight to what is held against addr for cause: something
// outside HAProxy saw it misbehave - an application's failed sign-in, the
// node's own API. It returns the address's reported weight within the
// last 10 minutes, and whether the report led to a block.
func (m *Manager) Report(addr netip.Addr, cause string, weight int, note, by string) (score int, blocked bool, err error) {
	if !Available() {
		return 0, false, ErrNotAvailable
	}
	addr = addr.Unmap()
	if !addr.IsValid() {
		return 0, false, fmt.Errorf("%w: not an address", ErrInvalid)
	}
	if cause == "" {
		cause = CauseReports
	}
	if !causeName.MatchString(cause) {
		return 0, false, fmt.Errorf("%w: cause %q must be lowercase letters, digits, dashes and underscores", ErrInvalid, cause)
	}
	if weight <= 0 {
		weight = 1
	}
	if weight > 1000 {
		return 0, false, fmt.Errorf("%w: a weight of 1000 at most", ErrInvalid)
	}
	if len(note) > 500 {
		return 0, false, fmt.Errorf("%w: a note of 500 characters at most", ErrInvalid)
	}
	target := TargetOf(addr)
	score = m.reports.add(target, weight, m.now())
	m.mu.Lock()
	over := m.detection().Thresholds().Reports
	mode := m.active.ModeOr()
	m.mu.Unlock()
	if mode == ModeOff || over <= 0 || score <= over {
		return score, false, nil
	}
	detail := "reported weight " + strconv.Itoa(score) + " in 10 minutes (more than " + strconv.Itoa(over) + ")"
	if note != "" {
		detail += ": " + note
	}
	blocked = m.offence(target, cause, OriginReport, by, detail)
	m.reports.forget(target)
	return score, blocked, nil
}
