package security

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/swenske/Janus/internal/events"
	"github.com/swenske/Janus/internal/haproxy"
)

// Where the module lives on a node. Vars, so tests can move them.
var (
	// Binary is the extension's daemon: the module is in the image when
	// it is there.
	Binary = "/usr/local/sbin/janus-guard"
	// Dir is STATE's config/: the saved policy and the decisions.
	Dir = "/etc/janus/config"
	// RunDir is the daemon's: its copy of the policy and its socket.
	RunDir = "/run/janus/security"
	// RulesDir holds the probes the image ships (Rules).
	RulesDir = "/usr/lib/janus/security"
)

// ServiceID is the daemon's service.
const ServiceID = "security"

const (
	policyFile    = "security.json"
	decisionsFile = "security-decisions.json"

	// DefaultTrial is how long an applied policy waits for its
	// confirmation; MinTrial and MaxTrial bound what can be asked for.
	DefaultTrial = 60 * time.Second
	MinTrial     = 10 * time.Second
	MaxTrial     = 600 * time.Second

	maxHits = 256
)

// PolicyPath is the saved policy's file: it holds the list sources'
// credentials, and no file call serves it (internal/api.SecretPaths).
func PolicyPath() string { return filepath.Join(Dir, policyFile) }

// ErrNotAvailable means the image doesn't have the security extension.
var ErrNotAvailable = errors.New("the security extension isn't in this node's image - optional modules are chosen when the image is built")

// Available reports whether the extension is in the image.
func Available() bool {
	_, err := os.Stat(Binary)
	return err == nil
}

// HAProxy is what the module asks of the node's HAProxy.
type HAProxy interface {
	Running() bool
	TableSet(table, key string, values []haproxy.TableValue) error
	TableShow(table, key string, filters []haproxy.TableFilter, limit int) (haproxy.StickTable, []haproxy.TableEntry, bool, error)
	TableClear(table, key string, filters []haproxy.TableFilter, all bool) error
	// SessionList and ShowStat tell who is connected to which server:
	// what an application's line is held against (hearing.go).
	SessionList(f haproxy.SessionFilter, limit int) ([]haproxy.Session, bool, error)
	ShowStat() ([]byte, error)
	// MapReplace replaces a map of the running HAProxy, and ProcVar reads
	// what its configuration counts: the rules by country.
	MapReplace(name string, lines []string) error
	ProcVar(name string) (int64, error)
}

// Manager is the module on a node. One per janusd.
type Manager struct {
	// ApplyNFT applies an nft document (internal/firewall.ApplyReserved);
	// ListNFT is `nft --json list WHAT...`, nil when what it names isn't
	// there (internal/firewall.ListObjects).
	ApplyNFT func(doc string) error
	ListNFT  func(what ...string) ([]byte, error)
	// Guard is the extension's daemon.
	Guard *Guard
	// HAProxy is the node's; nil: no stick table is kept.
	HAProxy HAProxy
	// HAProxyDir is where haproxy.cfg is: the module's own file and maps
	// go beside it.
	HAProxyDir string
	// HAProxyConfig returns the node's haproxy.cfg, to tell which
	// frontends are protected.
	HAProxyConfig func() string
	// HAProxyVersion is the running HAProxy's ("3.4.11").
	HAProxyVersion func() string
	// ReloadHAProxy reloads it: the stick table's size changed.
	ReloadHAProxy func() error
	// HAProxyPid is the running HAProxy's process: a new one starts with
	// empty tables, and gets the verdicts again.
	HAProxyPid func() int
	// Peers reports whether HAProxy runs with janusd's peers section:
	// the table is then kept across reloads and shared in a cluster.
	Peers func() bool
	// Ports are the TCP ports the rules never judge: the node's API's.
	Ports []int
	// LocalAddrs are the node's own addresses: never blocked.
	LocalAddrs func() []netip.Addr
	// Skip is why nothing is applied this boot ("" otherwise): a rescue
	// volume said so.
	Skip string

	mu      sync.Mutex
	saved   *Policy // on STATE; nil: none
	active  *Policy // in force: saved, or the one on trial
	trial   *trial
	store   *Store
	allowed map[string]GuardPrefixes // the allow lists' content, by name
	applied map[string]string        // each list's content as the rules have it
	loaded  bool                     // the table is there
	lastErr string
	guard   GuardStatus
	guardAt time.Time
	guardEr string

	hitMu sync.Mutex
	hits  []Hit // newest last

	reports reportWindow
	// forgiven are the targets an operator unblocked, and until when the
	// detection leaves them alone (Forgive).
	forgiven map[netip.Prefix]time.Time
	// tablePolicy is what HAProxy's files are made from: read without the
	// lock (HAProxyFiles).
	tablePolicy atomic.Pointer[tablePolicy]
	// crawlerMaps likewise: the crawlers' maps as last made.
	crawlerMaps atomic.Pointer[crawlerMaps]
	// countries are the prefixes of the countries the policy in force
	// names, by list, and countrySets the node's rules made from them.
	countries   map[string]*CountryData
	countrySets []CountrySet
	judging     judging
	// countriesRefused: the kernel didn't take them, they are due again.
	countriesRefused bool
	// countryMaps are HAProxy's two maps of them, as last made; pushMu
	// serializes giving them to it, pushed are those it was given.
	countryMaps atomic.Pointer[countryMaps]
	pushMu      sync.Mutex
	pushed      countryMaps
	// tally is what HAProxy counted for the frontends' country rules.
	tallyMu sync.Mutex
	tally   countryTally
	// snapshot is what the table is made from, as last changed: what
	// Reserved renders without the lock - the firewall asks for it while
	// it holds its own, which every apply of this manager waits for.
	snapshot atomic.Pointer[Ruleset]
	// stale says the firewall put the table back with empty list sets:
	// the next look at the daemon fills them again.
	stale atomic.Bool
	// tableGen counts the table's replacements: a list applied to a table
	// that was replaced meanwhile isn't recorded as applied.
	tableGen uint64
	// saveAsked has the next second write the decisions to STATE: an
	// operator's doesn't wait for the half minute the engine's do.
	saveAsked atomic.Bool

	counterMu sync.Mutex
	counters  Counters
	countedAt time.Time

	// hearing is what the applications' lines became (hearing.go).
	hearing hearing

	now func() time.Time
}

type trial struct {
	started, revertAt time.Time
	previous          *Policy
	timer             *time.Timer
}

// New makes a Manager; its fields are set before Boot.
func New() *Manager {
	return &Manager{now: time.Now, allowed: map[string]GuardPrefixes{}, applied: map[string]string{}}
}

// Boot loads the saved policy and the decisions, hands the daemon its
// copy of the policy and loads the rules. An image without the
// extension: nothing.
func (m *Manager) Boot() error {
	if !Available() {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	store, err := OpenStore(filepath.Join(Dir, decisionsFile), m.now())
	if err != nil {
		log.Printf("security: %v", err)
	}
	m.store = store
	data, err := os.ReadFile(PolicyPath())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		p, err := Load(data)
		if err != nil {
			return fmt.Errorf("the saved policy: %v - the module stays off", err)
		}
		m.saved, m.active = p, p
	}
	tp := tableOf(m.active, m.Skip != "")
	m.tablePolicy.Store(&tp)
	m.useCountries()
	m.makeCountryMaps() // HAProxy reads their files when it starts (HAProxyFiles)
	if err := m.writeGuardPolicy(); err != nil {
		return err
	}
	if m.Skip != "" {
		log.Printf("security: %s - no rule is loaded this boot", m.Skip)
		return nil
	}
	if err := m.applyAll(); err != nil {
		return err
	}
	if mode := m.active.ModeOr(); mode != ModeOff {
		log.Printf("security: rules loaded, mode %s, %d decision(s)", mode, m.store.Len())
	}
	return nil
}

// Unskip loads the rules a rescue volume kept out at boot: its window
// closed.
func (m *Manager) Unskip() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Skip == "" {
		return nil
	}
	m.Skip = ""
	err := m.applyAll()
	// HAProxy's files follow: the AI crawlers' map stayed empty while
	// nothing was refused.
	m.followTable(tableOf(m.active, true), tableOf(m.active, false))
	m.syncCountryMaps()
	return err
}

// writeGuardPolicy gives the daemon the policy in force: the lists it
// fetches. Always there, an empty one too - the daemon waits for it.
func (m *Manager) writeGuardPolicy() error {
	p := m.active
	if p == nil {
		p = &Policy{Mode: ModeOff}
	}
	if err := os.MkdirAll(RunDir, 0o750); err != nil {
		return err
	}
	tmp := filepath.Join(RunDir, "."+PolicyFile+".tmp")
	if err := os.WriteFile(tmp, p.Canonical(), 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(RunDir, PolicyFile))
}

// rules is everything the table is made from, now.
func (m *Manager) rules() Ruleset {
	p := m.active
	r := Ruleset{Mode: p.ModeOr(), Ports: m.Ports, Now: m.now(), Countries: m.countrySets}
	if m.Skip != "" {
		r.Mode = ModeOff
	}
	if p == nil {
		return r
	}
	r.Allow = m.allowPrefixes()
	r.Decisions = m.store.List()
	for _, l := range p.Lists {
		if !l.On() {
			continue
		}
		ls := ListSet{Name: l.Name, Action: l.ActionOr()}
		if ls.Action == ActionAllow {
			ls.V4, ls.V6 = m.allowed[l.Name].V4, m.allowed[l.Name].V6
		}
		r.Lists = append(r.Lists, ls)
	}
	return r
}

// allowPrefixes are the policy's allowed prefixes and the node's own
// addresses: a node never refuses itself.
func (m *Manager) allowPrefixes() []netip.Prefix {
	var out []netip.Prefix
	if m.active != nil {
		for _, a := range m.active.Allow {
			if p, err := ParseTarget(a); err == nil {
				out = append(out, p)
			}
		}
	}
	out = append(out, netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"))
	if m.LocalAddrs != nil {
		for _, a := range m.LocalAddrs() {
			a = a.Unmap()
			if a.IsValid() && !a.IsLinkLocalUnicast() {
				out = append(out, netip.PrefixFrom(a, a.BitLen()))
			}
		}
	}
	return out
}

// applyAll replaces the whole table. The lists' sets come back empty:
// the next look at the daemon fills them again (syncLists).
func (m *Manager) applyAll() error {
	r := m.rules()
	m.snapshot.Store(&r)
	if err := m.ApplyNFT(r.Document()); err != nil {
		m.loaded, m.lastErr = false, err.Error()
		return err
	}
	m.loaded, m.lastErr = r.Mode != ModeOff, ""
	m.countriesRefused = false
	m.tableGen++
	clear(m.applied)
	m.tallyMu.Lock()
	m.tally.total = nil // the kernel's counters start over too
	m.tallyMu.Unlock()
	return nil
}

// remember keeps what the table is made from now, for Reserved. Called
// with the lock held, after every change of a decision or of the allowed
// addresses.
func (m *Manager) remember() {
	r := m.rules()
	m.snapshot.Store(&r)
}

// Reserved is the module's table as the firewall puts it back when an
// operator's ruleset replaces everything (internal/firewall.Reserved).
func (m *Manager) Reserved() string {
	// Never the Manager's lock here: the firewall calls this holding its
	// own, which an apply made under the Manager's lock waits for.
	r := m.snapshot.Load()
	if r == nil || !Available() {
		return ""
	}
	now := *r
	now.Now = m.now()
	m.stale.Store(true) // the lists' sets come back empty: filled again
	return now.Document()
}

// Run keeps the module going until ctx ends: decisions end at their
// time, the lists the daemon fetched reach the rules, the store reaches
// STATE, the stick table follows the decisions, and what HAProxy counted
// is judged.
func (m *Manager) Run(ctx context.Context) {
	if !Available() {
		return
	}
	go m.hear(ctx)
	if m.HAProxyPid != nil {
		m.startCountries(m.HAProxyPid())
	}
	second := time.NewTicker(time.Second)
	defer second.Stop()
	var n, pid int
	for {
		select {
		case <-ctx.Done():
			m.Save()
			return
		case <-second.C:
		}
		n++
		m.expire()
		if n%2 == 0 && m.HAProxyPid != nil {
			now := m.HAProxyPid()
			m.countCountries(now)
			if now != 0 && now != pid {
				pid = now
				m.syncTables()
				// It read the maps when it started: a change made
				// meanwhile reaches it here.
				m.pushMu.Lock()
				m.pushed = countryMaps{}
				m.pushMu.Unlock()
				m.pushCountryMaps()
			}
		}
		if n%3 == 0 {
			m.syncLists()
		}
		if n%5 == 0 {
			m.detect()
		}
		if m.saveAsked.Swap(false) || n%30 == 0 {
			m.Save()
		}
		if n%30 == 0 {
			m.pushCountryMaps() // nothing when HAProxy has them
			m.syncTables()
		}
		if n%3600 == 0 {
			m.forget()
		}
	}
}

// Save writes the decisions to STATE if they changed.
func (m *Manager) Save() {
	m.mu.Lock()
	store := m.store
	m.mu.Unlock()
	if store == nil {
		return
	}
	if err := store.Save(); err != nil {
		log.Printf("security: saving the decisions: %v", err)
	}
}

func (m *Manager) forget() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store != nil {
		m.store.ForgetStrikes(m.now(), m.detection().ForgetAfter())
	}
}

func (m *Manager) detection() *Detection {
	if m.active == nil {
		return nil
	}
	return m.active.Detection
}

// expire ends the decisions whose time has come.
func (m *Manager) expire() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return
	}
	m.expireFingerprints()
	gone := m.store.Expire(m.now())
	if len(gone) == 0 {
		return
	}
	for _, d := range gone {
		events.Publish("security.expired", map[string]any{"target": d.Key, "action": d.Action, "cause": d.Cause})
	}
	m.unapply(gone)
}

// apply puts new decisions into the rules and the stick table.
func (m *Manager) apply(ds []Decision) error {
	if !m.loaded {
		return nil
	}
	var hosts []Decision
	nets, allow := false, false
	for _, d := range ds {
		switch {
		case d.Action == ActionAllow:
			allow = true
		case d.Action != ActionBlock:
		case d.Target.IsSingleIP():
			hosts = append(hosts, d)
		default:
			nets = true
		}
	}
	var doc strings.Builder
	doc.WriteString(HostsDocument(hosts, nil, m.now()))
	doc.WriteString(m.wholeSets(nets, allow))
	if doc.Len() > 0 {
		if err := m.ApplyNFT(doc.String()); err != nil {
			m.lastErr = err.Error()
			return err
		}
	}
	for _, d := range ds {
		m.mark(d, true)
	}
	m.remember()
	if allow {
		m.syncCountryMaps()
	}
	return nil
}

// unapply takes ended or revoked decisions out of the rules and the
// stick table.
func (m *Manager) unapply(ds []Decision) {
	if !m.loaded {
		return
	}
	var hosts []netip.Prefix
	nets, allow := false, false
	for _, d := range ds {
		switch {
		case d.Action == ActionAllow:
			allow = true
		case d.Action != ActionBlock:
		case d.Target.IsSingleIP():
			hosts = append(hosts, d.Target)
		default:
			nets = true
		}
	}
	var doc strings.Builder
	doc.WriteString(HostsDocument(nil, hosts, m.now()))
	doc.WriteString(m.wholeSets(nets, allow))
	if doc.Len() > 0 {
		if err := m.ApplyNFT(doc.String()); err != nil {
			m.lastErr = err.Error()
			log.Printf("security: %v", err)
		}
	}
	for _, d := range ds {
		m.mark(d, false)
	}
	m.remember()
	if allow {
		m.syncCountryMaps()
	}
}

// wholeSets rewrites the sets that are replaced whole: the blocked
// prefixes, the allowed ones.
func (m *Manager) wholeSets(nets, allow bool) string {
	var b strings.Builder
	r := m.rules()
	if nets {
		_, _, net4, net6 := r.blocked()
		b.WriteString(SetDocument("blocknet4", net4))
		b.WriteString(SetDocument("blocknet6", net6))
	}
	if allow {
		a4, a6 := r.allowed()
		b.WriteString(SetDocument("allow4", a4))
		b.WriteString(SetDocument("allow6", a6))
	}
	return b.String()
}

// Trial reports whether a policy waits for its confirmation.
func (m *Manager) Trial() (pending bool, revertAt time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.trial == nil {
		return false, time.Time{}
	}
	return true, m.trial.revertAt
}

// Policy returns the saved policy, its secrets masked; isDefault: none
// is saved.
func (m *Manager) Policy() (doc []byte, isDefault bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saved == nil {
		return nil, true
	}
	return m.saved.Redacted().Canonical(), false
}

// Check validates a policy document without applying it: its complaints,
// and what is worth a look in one that passes.
func (m *Manager) Check(doc []byte) (errs, warnings []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, errs := m.parse(doc)
	if len(errs) > 0 {
		return errs, nil
	}
	return nil, m.warnings(p)
}

// parse reads an operator's policy, the saved secrets behind its masks.
// An empty document is no policy.
func (m *Manager) parse(doc []byte) (*Policy, []string) {
	if len(strings.TrimSpace(string(doc))) == 0 {
		return nil, nil
	}
	p, errs := Parse(doc)
	if len(errs) > 0 {
		return nil, errs
	}
	if errs := p.KeepSecrets(m.saved); len(errs) > 0 {
		return nil, errs
	}
	return p, nil
}

// NothingDetected warns about a policy that observes or blocks with no
// detection on and no list that blocks or observes.
const NothingDetected = `nothing is detected: the policy has no detection on ("detection": {} turns the default ones on) and no list that blocks or observes - only the decisions made by hand or shared by the fleet apply`

func (m *Manager) warnings(p *Policy) []string {
	if p == nil {
		return nil
	}
	var w []string
	// A policy that finds nothing by itself: no detection on - a nil
	// Detection detects nothing -, no list that judges. Easy to write
	// ({"mode": "observe"} alone), and it looks like it works.
	judges := func(l List) bool { return l.On() && l.ActionOr() != ActionAllow }
	if p.ModeOr() != ModeOff && p.Detection.Thresholds() == (Thresholds{}) && !slices.ContainsFunc(p.Lists, judges) && len(p.Countries.codes()) == 0 {
		w = append(w, NothingDetected)
	}
	if p.Detection != nil && m.HAProxyVersion != nil && !scoresReadable(m.HAProxyVersion()) {
		w = append(w, "this node's HAProxy is older than 3.2: probes and refused sign-ins are counted, but only 3.2 and later let the node read those counts - floods and errors are still detected")
	}
	if p.Detection != nil {
		if _, unprotected := m.frontends(); len(unprotected) > 0 {
			w = append(w, "these frontends don't track the security table, nothing they see is detected: "+strings.Join(unprotected, ", "))
		}
	}
	return append(w, m.countryWarnings(p)...)
}

// ApplyTrial validates a policy and applies it on trial: unless Confirm
// is called within timeout, the policy from before the trial is put back.
// An empty document removes the policy: the module off.
func (m *Manager) ApplyTrial(doc []byte, timeout time.Duration) (revertAt time.Time, errs, warnings []string, err error) {
	if !Available() {
		return time.Time{}, nil, nil, ErrNotAvailable
	}
	timeout = cmp.Or(timeout, DefaultTrial)
	if timeout < MinTrial || timeout > MaxTrial {
		return time.Time{}, nil, nil, fmt.Errorf("the confirmation timeout must be between %s and %s", MinTrial, MaxTrial)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, errs := m.parse(doc)
	if len(errs) > 0 {
		return time.Time{}, errs, nil, errors.New("invalid policy")
	}
	previous := m.saved
	if m.trial != nil {
		m.trial.timer.Stop()
		previous = m.trial.previous
	}
	if err := m.switchTo(p); err != nil {
		// What was there before is put back at once.
		if rerr := m.switchTo(previous); rerr != nil {
			log.Printf("security: putting the previous policy back: %v", rerr)
		}
		m.trial = nil
		return time.Time{}, nil, nil, err
	}
	now := m.now()
	t := &trial{started: now, revertAt: now.Add(timeout), previous: previous}
	t.timer = time.AfterFunc(timeout, func() { m.revert(t) })
	m.trial = t
	log.Printf("security: policy applied on trial (mode %s), reverts at %s unless confirmed", p.ModeOr(), t.revertAt.Format(time.RFC3339))
	events.Publish("security.trial", map[string]any{"mode": p.ModeOr(), "revert_at": t.revertAt.Unix()})
	return t.revertAt, nil, m.warnings(p), nil
}

// switchTo makes p the policy in force: the rules, the daemon's copy,
// HAProxy's file.
func (m *Manager) switchTo(p *Policy) error {
	before := m.active
	m.active = p
	if err := m.writeGuardPolicy(); err != nil {
		m.active = before
		return err
	}
	m.useCountries()
	if m.Guard != nil {
		if err := m.Guard.Reload(); err != nil {
			// The daemon reads its file when it starts, too: a daemon
			// that is down now is no reason to refuse a policy.
			log.Printf("security: %v", err)
		}
	}
	if m.Skip == "" {
		if err := m.applyAll(); err != nil {
			m.active = before
			m.useCountries()
			return err
		}
	}
	m.syncCountryMaps()
	m.syncHAProxyFiles(before, p)
	m.keepHeard(p)
	// The verdicts HAProxy holds follow the mode: not under the lock,
	// the sync takes it.
	go m.syncTables()
	return nil
}

func (m *Manager) revert(t *trial) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.trial != t {
		return
	}
	m.trial = nil
	if err := m.switchTo(t.previous); err != nil {
		log.Printf("security: revert failed, the policy on trial stays: %v", err)
		events.Publish("security.revert_failed", map[string]any{"error": err.Error()})
		return
	}
	log.Printf("security: not confirmed in time - reverted to the previous policy")
	events.Publish("security.reverted", nil)
}

// ErrNoTrial is Confirm with nothing on trial.
var ErrNoTrial = errors.New("no security policy is on trial")

// ErrOldConnection is a confirmation over a connection that predates the
// trial.
var ErrOldConnection = errors.New("confirm over a new connection: this one was opened before the policy was applied, and established connections are never cut - it proves nothing")

// Confirm keeps the policy on trial and saves it. connOpened is when the
// connection that carries the confirmation was opened: after the trial
// started, or it proves nothing.
func (m *Manager) Confirm(connOpened time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.trial
	if t == nil {
		return ErrNoTrial
	}
	if !connOpened.After(t.started) {
		return ErrOldConnection
	}
	if m.active == nil {
		if err := os.Remove(PolicyPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if err := writeDurable(PolicyPath(), m.active.Canonical()); err != nil {
		return err
	}
	t.timer.Stop()
	m.trial = nil
	m.saved = m.active
	m.forgetCountries()
	log.Printf("security: policy confirmed (mode %s)", m.saved.ModeOr())
	events.Publish("security.confirmed", map[string]any{"mode": m.saved.ModeOr(), "sha256": PolicyHash(m.saved)})
	return nil
}

// PolicyHash names a policy by its content, secrets masked: what an
// event or a cluster compares.
func PolicyHash(p *Policy) string {
	if p == nil {
		return ""
	}
	sum := sha256.Sum256(p.Redacted().Canonical())
	return hex.EncodeToString(sum[:])
}

// DecideRequest is what Decide is asked.
type DecideRequest struct {
	Targets  []string
	Action   string // block or allow
	Duration time.Duration
	Cause    string
	Origin   string
	By       string
	Note     string
	Force    bool
	// Caller is the address the request came from: not blocked without
	// force - an operator's slip must not lock them out.
	Caller netip.Addr
}

// ErrInvalid is a request the module refuses as asked.
var ErrInvalid = errors.New("invalid request")

// Decide records decisions and applies them at once.
func (m *Manager) Decide(req DecideRequest) ([]Decision, error) {
	if !Available() {
		return nil, ErrNotAvailable
	}
	if req.Action != ActionBlock && req.Action != ActionAllow {
		return nil, fmt.Errorf("%w: block or allow", ErrInvalid)
	}
	if len(req.Targets) == 0 {
		return nil, fmt.Errorf("%w: no address", ErrInvalid)
	}
	if req.Cause == "" {
		req.Cause = CauseManual
	}
	if !causeName.MatchString(req.Cause) {
		return nil, fmt.Errorf("%w: cause %q must be lowercase letters, digits, dashes and underscores", ErrInvalid, req.Cause)
	}
	if len(req.Note) > 500 {
		return nil, fmt.Errorf("%w: a note of 500 characters at most", ErrInvalid)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return nil, errors.New("the security module didn't start: see the node's log")
	}
	now := m.now()
	var out []Decision
	for _, t := range req.Targets {
		pfx, err := ParseTarget(t)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if req.Action == ActionBlock {
			if why := m.blockable(pfx, req.Force, req.Caller); why != "" {
				return nil, fmt.Errorf("%w: %s", ErrInvalid, why)
			}
		}
		d := Decision{Target: pfx, Key: TargetString(pfx), Action: req.Action, Cause: req.Cause, Origin: cmp.Or(req.Origin, OriginOperator), By: req.By, Note: req.Note, Since: now}
		if req.Duration > 0 {
			d.Until = now.Add(req.Duration)
		}
		out = append(out, d)
	}
	if m.store.Len()+len(out) > m.active.MaxDecisionsOr() {
		return nil, fmt.Errorf("%w: %d decisions are in force, the policy admits %d (max_decisions)", ErrInvalid, m.store.Len(), m.active.MaxDecisionsOr())
	}
	for _, d := range out {
		m.store.Put(d)
		events.Publish("security.decided", map[string]any{"target": d.Key, "action": d.Action, "cause": d.Cause, "origin": d.Origin, "by": d.By, "until": unixOrZero(d.Until)})
	}
	m.saveAsked.Store(true)
	if err := m.apply(out); err != nil {
		return out, fmt.Errorf("recorded, but the rules refused it: %v", err)
	}
	return out, nil
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// blockable says why target must not be blocked, or "".
func (m *Manager) blockable(target netip.Prefix, force bool, caller netip.Addr) string {
	if why := Blockable(target, force); why != "" {
		return why
	}
	if m.LocalAddrs != nil {
		for _, a := range m.LocalAddrs() {
			if target.Contains(a.Unmap()) {
				return fmt.Sprintf("%s holds %s, an address of this node", TargetString(target), a.Unmap())
			}
		}
	}
	for _, a := range m.allowPrefixes() {
		if a.Overlaps(target) && !a.Addr().IsLoopback() {
			return fmt.Sprintf("%s is allowed by the policy (%s): an allowed address is never refused - take it out of allow first", TargetString(target), TargetString(a))
		}
	}
	if caller.IsValid() && target.Contains(caller.Unmap()) && !force {
		return fmt.Sprintf("%s holds %s, the address this request comes from: say force to block yourself", TargetString(target), caller.Unmap())
	}
	return ""
}

// Revoke ends the decisions on targets; how many there were.
func (m *Manager) Revoke(targets []string, by string) (int, error) {
	if !Available() {
		return 0, ErrNotAvailable
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return 0, nil
	}
	var gone []Decision
	for _, t := range targets {
		pfx, err := ParseTarget(t)
		if err != nil {
			return 0, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if d, ok := m.store.Get(pfx); ok {
			m.store.Delete(pfx)
			gone = append(gone, d)
			if d.Origin == OriginEngine || d.Origin == OriginReport {
				// What the node itself decided: the counts behind it are
				// still there.
				m.forgive(pfx)
			}
			events.Publish("security.revoked", map[string]any{"target": d.Key, "action": d.Action, "cause": d.Cause, "by": by})
		}
	}
	m.unapply(gone)
	m.saveAsked.Store(true)
	return len(gone), nil
}

// Forgive is how long the detection leaves alone an address an operator
// unblocked: what HAProxy counted against it is still there for a minute
// - its counts are over the last 10 seconds and the last minute -, and an
// unblock that the next look undoes is no unblock.
const Forgive = 90 * time.Second

// forgive has the detection leave target alone for a while, and forgets
// what was reported against it.
func (m *Manager) forgive(target netip.Prefix) {
	if m.forgiven == nil {
		m.forgiven = map[netip.Prefix]time.Time{}
	}
	now := m.now()
	for k, until := range m.forgiven {
		if !until.After(now) {
			delete(m.forgiven, k)
		}
	}
	m.forgiven[target] = now.Add(Forgive)
	m.reports.forget(target)
}

// Decisions returns the decisions in force - those that hold addr when
// it is valid, of one action when action is set -, limit at most, and how
// many there are in all.
func (m *Manager) Decisions(addr netip.Addr, action string, limit int) ([]Decision, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return nil, 0
	}
	var all []Decision
	if addr.IsValid() {
		all = m.store.Covering(addr)
	} else {
		all = m.store.List()
	}
	if action != "" {
		all = slices.DeleteFunc(all, func(d Decision) bool { return d.Action != action })
	}
	total := len(all)
	if limit <= 0 {
		limit = 1000
	}
	return all[:min(limit, total)], total
}

// AddHit records a match the kernel logged: a refusal, unless the module
// or the list that matched only observes.
func (m *Manager) AddHit(h Hit) {
	m.mu.Lock()
	h.Refused = m.active.ModeOr() == ModeBlock
	if h.Refused && h.By != "decision" && m.active != nil {
		for _, l := range m.active.Lists {
			if l.Name == h.By {
				h.Refused = l.ActionOr() == ActionBlock
			}
		}
		if rule, ok := strings.CutPrefix(h.By, CountryHit); ok {
			h.Refused = slices.ContainsFunc(m.countrySets, func(s CountrySet) bool { return s.Name == rule && s.Refuse })
		}
	}
	m.mu.Unlock()
	m.hitMu.Lock()
	defer m.hitMu.Unlock()
	m.hits = append(m.hits, h)
	if len(m.hits) > maxHits {
		m.hits = slices.Delete(m.hits, 0, len(m.hits)-maxHits)
	}
}

// Hits returns the last refusals, the newest first - those of addr when
// it is valid.
func (m *Manager) Hits(addr netip.Addr, limit int) []Hit {
	m.hitMu.Lock()
	defer m.hitMu.Unlock()
	var out []Hit
	for i := len(m.hits) - 1; i >= 0 && len(out) < limit; i-- {
		if !addr.IsValid() || m.hits[i].Addr == addr.Unmap() {
			out = append(out, m.hits[i])
		}
	}
	return out
}

// syncLists asks the daemon what it has and brings the rules in step: a
// list whose content changed is replaced, whole, in one transaction.
func (m *Manager) syncLists() {
	if m.Guard == nil {
		return
	}
	st, err := m.Guard.Status()
	m.mu.Lock()
	m.guardAt = m.now()
	if err != nil {
		m.guardEr = err.Error()
		m.mu.Unlock()
		return
	}
	m.guard, m.guardEr = st, ""
	m.mu.Unlock()
	m.syncCountries(st)
	m.mu.Lock()
	if !m.loaded || m.active == nil {
		m.mu.Unlock()
		return
	}
	if m.stale.Swap(false) {
		clear(m.applied) // the firewall put the table back, its list sets empty
	}
	lists := map[string]List{}
	for _, l := range m.active.Lists {
		if l.On() {
			lists[l.Name] = l
		}
	}
	type todo struct {
		list  List
		allow bool
	}
	var todos []todo
	for _, gl := range st.Lists {
		if l, ok := lists[gl.Name]; ok && gl.Content != "" && m.applied[gl.Name] != gl.Content {
			todos = append(todos, todo{l, l.ActionOr() == ActionAllow})
		}
	}
	gen := m.tableGen
	m.mu.Unlock()

	// Fetching a list from the daemon and loading it are the slow part -
	// a second or more for a long one: not under the lock, the API goes
	// on answering.
	allowChanged := false
	for _, t := range todos {
		content, err := m.Guard.List(t.list.Name)
		if err != nil {
			m.mu.Lock()
			m.guardEr = err.Error()
			m.mu.Unlock()
			continue
		}
		if !t.allow {
			if err := m.ApplyNFT(ListDocument(ListSet{Name: t.list.Name, V4: content.V4, V6: content.V6})); err != nil {
				m.mu.Lock()
				if m.tableGen == gen { // else the table changed under it: the next look
					m.lastErr = fmt.Sprintf("list %s: %v", t.list.Name, err)
					log.Printf("security: list %s: %v", t.list.Name, err)
				}
				m.mu.Unlock()
				continue
			}
		}
		m.mu.Lock()
		if m.tableGen != gen {
			// The table was replaced meanwhile: what was loaded went
			// with the old one. The next look does it again.
			m.mu.Unlock()
			return
		}
		m.applied[t.list.Name] = content.Content
		if t.allow {
			m.allowed[t.list.Name] = content
			allowChanged = true
		} else {
			log.Printf("security: list %s loaded: %d prefix(es)", t.list.Name, len(content.V4)+len(content.V6))
			events.Publish("security.list_loaded", map[string]any{"list": t.list.Name, "entries": len(content.V4) + len(content.V6)})
		}
		m.mu.Unlock()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tableGen != gen || m.active == nil {
		return
	}
	for name := range m.allowed {
		keep := false
		for _, l := range m.active.Lists {
			keep = keep || l.Name == name && l.On() && l.ActionOr() == ActionAllow
		}
		if !keep {
			delete(m.allowed, name)
			allowChanged = true
		}
	}
	if allowChanged {
		if err := m.ApplyNFT(m.wholeSets(false, true)); err != nil {
			m.lastErr = err.Error()
			log.Printf("security: the allowed addresses: %v", err)
		}
		m.remember()
		m.syncCrawlerMaps()
		m.syncCountryMaps()
	}
}

// RefreshList has the daemon fetch a list now; "": every one.
func (m *Manager) RefreshList(name string) error {
	if !Available() {
		return ErrNotAvailable
	}
	if m.Guard == nil {
		return errors.New("the security daemon isn't managed by this janusd")
	}
	m.mu.Lock()
	found := name == ""
	if m.active != nil {
		for _, l := range m.active.AllLists() {
			found = found || l.Name == name
		}
	}
	m.mu.Unlock()
	if !found {
		return fmt.Errorf("%w: the policy has no list %q", ErrInvalid, name)
	}
	return m.Guard.Refresh(name)
}

// PutList gives the daemon a pushed list: its content as its host serves
// it, or why it couldn't be fetched (failure). from is the address it
// comes from, "" when it isn't said.
func (m *Manager) PutList(name, from, failure string, content io.Reader) (GuardList, error) {
	if !Available() {
		return GuardList{}, ErrNotAvailable
	}
	if m.Guard == nil {
		return GuardList{}, errors.New("the security daemon isn't managed by this janusd")
	}
	m.mu.Lock()
	var list *List
	if m.active != nil {
		for _, l := range m.active.AllLists() {
			if l.Name == name {
				list = &l
			}
		}
	}
	why := ""
	switch {
	case list == nil:
		why = fmt.Sprintf("the policy has no list %q", name)
	case !list.On():
		why = fmt.Sprintf("list %q is off", name)
	case m.active.ModeOr() == ModeOff:
		why = "the module is off"
	case m.active.ViaOf(*list) != ViaPushed:
		why = fmt.Sprintf("list %q isn't a pushed one: the node fetches it (via %s)", name, m.active.ViaOf(*list))
	case from != "" && from != list.URL:
		why = fmt.Sprintf("list %q comes from another address now: the policy changed", name)
	}
	m.mu.Unlock()
	if why != "" {
		return GuardList{}, fmt.Errorf("%w: %s", ErrInvalid, why)
	}
	if failure != "" {
		return GuardList{}, m.Guard.PutFailure(name, from, failure)
	}
	return m.Guard.Put(name, from, content)
}

// Status is the module as a status call shows it.
type Status struct {
	Mode          string
	Configured    bool
	TrialPending  bool
	TrialRevertAt time.Time
	Counters      Counters
	// RefusedByDecisions and RefusedByLists: the connections refused
	// since the rules were loaded. Counters also has what was only
	// observed - counted in the kernel where a refusal would have been.
	RefusedByDecisions, RefusedByLists, RefusedByCountries uint64
	// Countries are the rules by country, CountryData what the node has
	// of each country, CountrySource where it comes from.
	Countries              []CountryRuleStatus
	CountryData            []CountryDataStatus
	CountrySource          string
	Decisions, Allowed     int
	Lists                  []ListStatus
	EngineVersion          string
	Error                  string
	Protected, Unprotected []string
	Recent                 []Hit
	// Syslog is nil when the policy has the node hear no application.
	Syslog *SyslogStatus
}

// ListStatus is one list of the policy as the node has it: what the
// policy says of it, what the daemon fetched, what the rules counted.
type ListStatus struct {
	List  List
	Guard GuardList
	Hits  uint64
}

// Status reads the module's state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	st := Status{Mode: m.active.ModeOr(), Configured: m.saved != nil, Error: m.lastErr, EngineVersion: m.guard.Version}
	if m.Skip != "" {
		st.Mode, st.Error = ModeOff, m.Skip
	}
	if m.trial != nil {
		st.TrialPending, st.TrialRevertAt = true, m.trial.revertAt
	}
	if m.store != nil {
		st.Decisions = m.store.Len()
	}
	if st.Error == "" && m.guardEr != "" && m.active != nil && (len(m.active.AllLists()) > 0 || m.active.Syslog.On()) {
		st.Error = m.guardEr
	}
	st.Syslog = m.syslogStatus()
	m.countryStatus(&st)
	byName := map[string]GuardList{}
	for _, gl := range m.guard.Lists {
		byName[gl.Name] = gl
	}
	var lists []List
	if m.active != nil {
		st.Allowed = len(m.active.Allow)
		lists = slices.Clone(m.active.Lists)
	}
	loaded := m.loaded
	m.mu.Unlock()

	if loaded {
		c, err := m.Counters()
		if err != nil {
			st.Error = cmp.Or(st.Error, err.Error())
		}
		st.Counters = c
	}
	// What the kernel counted where a refusal would have been isn't one
	// when nothing was refused: in observe mode, and for a list that only
	// observes. The table is made anew with each policy, so a count is
	// all of one kind.
	if st.Mode == ModeBlock {
		st.RefusedByDecisions = st.Counters.Decisions
	}
	for _, l := range lists {
		hits := st.Counters.Lists[l.Name]
		st.Lists = append(st.Lists, ListStatus{List: l, Guard: byName[l.Name], Hits: hits})
		if st.Mode == ModeBlock && l.ActionOr() == ActionBlock {
			st.RefusedByLists += hits
		}
	}
	m.countryCounts(&st)
	st.Protected, st.Unprotected = m.frontends()
	st.Recent = m.Hits(netip.Addr{}, 20)
	return st
}

// countersFor is how long the rules' counters are kept before they are
// read again: a status, a list of decisions and a scrape a second apart
// ask nft once.
const countersFor = 2 * time.Second

// Counters reads what the rules counted: by decisions and by each list,
// and for each single blocked address. Never the lists' own sets - a
// list of half a million prefixes is no answer to read at every scrape.
func (m *Manager) Counters() (Counters, error) {
	m.counterMu.Lock()
	defer m.counterMu.Unlock()
	if !m.countedAt.IsZero() {
		if age := m.now().Sub(m.countedAt); age >= 0 && age < countersFor {
			return m.counters, nil
		}
	}
	if m.ListNFT == nil {
		return Counters{}, nil
	}
	m.mu.Lock()
	var names, rules []string
	for _, s := range m.countrySets {
		rules = append(rules, s.Name)
	}
	if m.active != nil {
		for _, l := range m.active.Lists {
			names = append(names, l.Name)
		}
	}
	m.mu.Unlock()
	total := Counters{Lists: map[string]uint64{}, Countries: map[string]uint64{}, Hosts: map[netip.Addr]uint64{}}
	for _, what := range [][]string{{"counters", "table", "inet", NFTTable}, {"set", "inet", NFTTable, "block4"}, {"set", "inet", NFTTable, "block6"}} {
		doc, err := m.ListNFT(what...)
		if err != nil {
			return m.counters, err
		}
		c, err := ParseCounters(doc, names, rules)
		if err != nil {
			return m.counters, err
		}
		total.Decisions += c.Decisions
		total.Observed += c.Observed
		for k, v := range c.Lists {
			total.Lists[k] = v
		}
		for k, v := range c.Countries {
			total.Countries[k] = v
		}
		for k, v := range c.Hosts {
			total.Hosts[k] = v
		}
	}
	m.counters, m.countedAt = total, m.now()
	return total, nil
}

// Explanation is what the module knows of one address.
type Explanation struct {
	Addr      netip.Addr
	Verdict   string // block, allow, observe or ""
	Reason    string
	Decisions []Decision
	Lists     []string
	Countries []string // the countries of the policy that have it
	Score     map[string]uint32
	Recent    []Hit
}

// Explain says what a new connection from addr gets, and why.
func (m *Manager) Explain(addr netip.Addr) (Explanation, error) {
	if !Available() {
		return Explanation{}, ErrNotAvailable
	}
	addr = addr.Unmap()
	e := Explanation{Addr: addr, Score: map[string]uint32{}}
	var listErr error
	if m.Guard != nil {
		e.Lists, listErr = m.Guard.Contains(addr)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mode := m.active.ModeOr()
	if m.Skip != "" {
		mode = ModeOff
	}
	if m.store != nil {
		e.Decisions = m.store.Covering(addr)
	}
	actions := map[string]string{}
	if m.active != nil {
		for _, l := range m.active.Lists {
			if l.On() {
				actions[l.Name] = l.ActionOr()
			}
		}
	}
	e.Lists = slices.DeleteFunc(e.Lists, func(n string) bool { return actions[n] == "" })
	allowedBy, blockedBy, observedBy := "", "", ""
	for _, a := range m.allowPrefixes() {
		if a.Contains(addr) {
			allowedBy = "the policy allows " + TargetString(a)
		}
	}
	for _, d := range e.Decisions {
		switch d.Action {
		case ActionAllow:
			allowedBy = cmp.Or(allowedBy, "a decision allows "+d.Key)
		case ActionBlock:
			blockedBy = cmp.Or(blockedBy, fmt.Sprintf("a decision blocks %s (%s, by %s)", d.Key, d.Cause, cmp.Or(d.By, d.Origin)))
		case ActionObserve:
			observedBy = cmp.Or(observedBy, fmt.Sprintf("the node would block %s (%s)", d.Key, d.Cause))
		}
	}
	for _, n := range e.Lists {
		switch actions[n] {
		case ActionAllow:
			allowedBy = cmp.Or(allowedBy, "list "+n+" allows it")
		case ActionBlock:
			blockedBy = cmp.Or(blockedBy, "list "+n+" holds it")
		case ActionObserve:
			observedBy = cmp.Or(observedBy, "list "+n+" holds it, and only observes")
		}
	}
	codes, byCountry, seenByCountry, frontends := m.explainCountries(addr)
	e.Countries = codes
	blockedBy, observedBy = cmp.Or(blockedBy, byCountry), cmp.Or(observedBy, seenByCountry)
	switch {
	case mode == ModeOff:
		e.Reason = "the module is off: nothing is refused"
	case allowedBy != "":
		e.Verdict, e.Reason = ActionAllow, allowedBy+": never refused"
	case blockedBy != "" && mode == ModeBlock:
		e.Verdict, e.Reason = ActionBlock, blockedBy+": its new connections are refused"
	case blockedBy != "":
		e.Verdict, e.Reason = ActionObserve, blockedBy+", but the module only observes: nothing is refused"
	case observedBy != "":
		e.Verdict, e.Reason = ActionObserve, observedBy
	default:
		e.Reason = "nothing is held against it"
	}
	if mode != ModeOff && allowedBy == "" && len(frontends) > 0 {
		e.Reason += "; " + strings.Join(frontends, "; ")
	}
	if listErr != nil {
		e.Reason += " (the lists could not be asked: " + listErr.Error() + ")"
	}
	e.Score = m.score(addr)
	e.Recent = m.Hits(addr, 20)
	return e, nil
}

// frontends are the frontends of haproxy.cfg that track the module's
// table, and those that don't.
func (m *Manager) frontends() (protected, unprotected []string) {
	if m.HAProxyConfig == nil {
		return nil, nil
	}
	return Frontends(m.HAProxyConfig())
}
