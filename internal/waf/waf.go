package waf

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/swenske/Janus/internal/events"
	"github.com/swenske/Janus/internal/extensions"
	"github.com/swenske/Janus/internal/haproxystat"
	"github.com/swenske/Janus/internal/modcfg"
	"github.com/swenske/Janus/internal/oomadj"
	"github.com/swenske/Janus/internal/ring"
)

// Where the engine and its files are - vars, so tests can move them.
var (
	Binary = "/usr/local/sbin/coraza-spoa"
	// RunDir is the engine's own: the configuration janusd writes for it.
	RunDir = "/run/janus/waf"
	// RulesFile lists the numbers of the rules the engine carries - the
	// Core Rule Set's and its own settings' -, one a line: written when
	// the extension is built, from the files the engine is built with.
	RulesFile = "/usr/lib/janus/waf/rule-ids"
)

const (
	// ServiceID is the extension's service.
	ServiceID = "waf"
	// PolicyFile is the policy on STATE (modcfg.Dir); runFile, the
	// engine's configuration under RunDir.
	PolicyFile = "waf.json"
	runFile    = "coraza-spoa.yaml"
	// ConfigFile and SPOEFile are janusd's files beside haproxy.cfg.
	ConfigFile = "janus-waf.cfg"
	SPOEFile   = "janus-waf.spoe"
)

// ErrNotAvailable is returned on a node whose image has no waf
// extension.
var ErrNotAvailable = errors.New("the waf extension isn't in this node's image - optional modules are chosen when the image is built")

// ErrInvalid marks a policy that was refused: the complaints say why.
var ErrInvalid = errors.New("invalid policy")

// Services is what Manager needs of janusd's extension supervisor.
type Services interface {
	Signal(id string, sig syscall.Signal) error
	StartService(id string) error
	StopService(id string) error
	State(id string) (extensions.ServiceState, error)
}

// Manager is the extension on a node. One per janusd.
type Manager struct {
	// HAProxyDir is where haproxy.cfg is: janusd's two files go beside
	// it.
	HAProxyDir string
	// HAProxyConfig returns the node's haproxy.cfg, to tell which
	// frontends have the lines.
	HAProxyConfig func() string
	// ReloadHAProxy reloads it: what it reads of the policy changed.
	ReloadHAProxy func() error
	// ShowStat is HAProxy's statistics: whether it reaches the engine.
	ShowStat func() ([]byte, error)
	// ProcVar reads a process variable of the running HAProxy: what the
	// frontends' lines count (RefusedVar, UnjudgedVar).
	ProcVar func(name string) (int64, error)
	// Services is janusd's supervisor of extension services: given once
	// it exists - HAProxy starts, and asks for its files, before it.
	Services Services

	mod *modcfg.Module

	mu sync.Mutex
	// active is the policy in force: what HAProxy's files are made from,
	// read without the lock - HAProxy asks for them when it starts and
	// when it checks a configuration, a reload asked from Apply included.
	active  atomic.Pointer[Policy]
	version struct {
		once   sync.Once
		engine string
		rules  string
	}
	// matches are the last rules the engine matched, counts how many
	// since janusd started (matches.go); changed, when the policy last
	// changed here - what was matched before was judged by another one.
	matches *ring.Ring[Match]
	counts  struct{ matches, detected atomic.Uint64 }
	// hap are HAProxy's own counts (haproxyCounts), added up across its
	// reloads.
	hap struct {
		mu                sync.Mutex
		refused, unjudged reloadCounter
	}
	changed atomic.Int64
	ruleIDs struct {
		once sync.Once
		set  map[int]bool
	}
}

// New makes the Manager.
func New() *Manager {
	return &Manager{matches: ring.New[Match](MatchesKept), mod: &modcfg.Module{
		Name: "coraza-spoa", Binary: Binary, File: PolicyFile, RunFile: runFile, RunDir: RunDir,
		CheckArgs: func(path string) []string { return []string{"-config", path, "-validate"} },
		Runtime: func(saved string) string {
			p, err := Load([]byte(saved))
			if err != nil {
				return ""
			}
			return string(EngineConfig(p))
		},
	}}
}

// Available reports whether the extension is in the image.
func (m *Manager) Available() bool { return m.mod.Available() }

// Boot reads the saved policy and writes the engine its configuration -
// unless the policy is off: the engine then isn't started. Called before
// HAProxy starts, which asks for its files (HAProxyFiles).
func (m *Manager) Boot() error {
	if !m.Available() {
		return nil
	}
	saved, isDefault, err := m.mod.Saved()
	if err != nil || isDefault {
		return err
	}
	p, err := Load([]byte(saved))
	if err != nil {
		return fmt.Errorf("the saved policy: %v - the node runs without it", err)
	}
	m.active.Store(p)
	if p.ModeOr() == ModeOff {
		return nil
	}
	if err := m.mod.Boot(); err != nil {
		return err
	}
	log.Printf("waf: policy loaded, mode %s", p.ModeOr())
	return nil
}

// Policy returns the saved policy; isDefault: there is none.
func (m *Manager) Policy() (doc []byte, isDefault bool, err error) {
	saved, isDefault, err := m.mod.Saved()
	return []byte(saved), isDefault, err
}

// Check validates a policy document without applying it: its complaints
// - the engine's own among them, for the rules -, and what is worth a
// look in one that passes.
func (m *Manager) Check(doc []byte) (errs, warnings []string, err error) {
	if !m.Available() {
		return nil, nil, ErrNotAvailable
	}
	p, errs := Parse(doc)
	if len(errs) > 0 {
		return errs, nil, ErrInvalid
	}
	if errs, err := m.engineCheck(p); err != nil {
		return errs, nil, err
	}
	return nil, m.warnings(p), nil
}

// engineCheck has the engine read the configuration p makes: a rule of
// the policy's own it can't parse is refused in its words.
func (m *Manager) engineCheck(p *Policy) ([]string, error) {
	lines, err := m.mod.Check(string(EngineConfig(p)))
	if err == nil {
		return nil, nil
	}
	if len(lines) == 0 {
		return nil, err
	}
	return engineComplaints(lines), ErrInvalid
}

// engineComplaints reads what the engine said of a configuration it
// refused - JSON lines, the error in one of them - into sentences.
func engineComplaints(lines []string) []string {
	var out []string
	for _, l := range lines {
		var rec struct {
			Level   string `json:"level"`
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal([]byte(l), &rec) != nil {
			out = append(out, l)
			continue
		}
		if rec.Level != "fatal" && rec.Level != "error" {
			continue
		}
		msg := rec.Error
		// "initializing application "janus": invalid WAF config from
		// string: ..." - the last part is what the operator can act on.
		if i := strings.LastIndex(msg, "invalid WAF config from string: "); i >= 0 {
			msg = msg[i+len("invalid WAF config from string: "):]
		}
		if msg == "" {
			msg = rec.Message
		}
		out = append(out, "the engine refuses the rules: "+msg)
	}
	if len(out) == 0 {
		return lines
	}
	return out
}

func (m *Manager) warnings(p *Policy) []string {
	var out []string
	if p.ModeOr() == ModeOff {
		return nil
	}
	if p.Everything() {
		out = append(out, "every request of the protected frontends is inspected: that costs milliseconds of processor each - a few hundred requests a second for each processor of the node. Name the paths worth it (inspect.paths)")
	}
	if m.HAProxyConfig != nil {
		protected, _, outdated := frontends(m.HAProxyConfig())
		if len(protected) == 0 {
			out = append(out, "no frontend of haproxy.cfg has the waf's lines: nothing is inspected until one does")
		}
		if len(outdated) > 0 {
			out = append(out, OutdatedWarning(outdated))
		}
	}
	if unknown := m.unknownRules(p.Exclude); len(unknown) > 0 {
		_, rules := m.versions()
		what := "the engine's rules"
		if rules != "" {
			what = "the OWASP Core Rule Set " + rules
		}
		out = append(out, fmt.Sprintf("exclude: %s %s no rule of %s: nothing is taken out for %s", numbers(unknown),
			map[bool]string{true: "names", false: "name"}[len(unknown) == 1], what, map[bool]string{true: "it", false: "them"}[len(unknown) == 1]))
	}
	return out
}

// unknownRules are the numbers among ids that name no rule the engine
// carries - none when the image doesn't list them. A rule of the
// policy's own directives isn't one of them: exclude doesn't reach it.
func (m *Manager) unknownRules(ids []int) []int {
	m.ruleIDs.once.Do(func() {
		data, err := os.ReadFile(RulesFile)
		if err != nil {
			return
		}
		set := map[int]bool{}
		for _, f := range strings.Fields(string(data)) {
			if n, err := strconv.Atoi(f); err == nil {
				set[n] = true
			}
		}
		if len(set) > 0 {
			m.ruleIDs.set = set
		}
	})
	if m.ruleIDs.set == nil {
		return nil
	}
	var out []int
	for _, id := range ids {
		if !m.ruleIDs.set[id] {
			out = append(out, id)
		}
	}
	return out
}

// numbers writes rule numbers on a line: the first ones, then how many
// more.
func numbers(ids []int) string {
	const most = 8
	var b strings.Builder
	for i, id := range ids {
		if i == most {
			fmt.Fprintf(&b, " and %d more", len(ids)-most)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.Itoa(id))
	}
	return b.String()
}

// Apply makes doc the node's policy - an empty one removes it: checked,
// saved, given to the engine, and to HAProxy with a reload when what it
// reads of the policy changed.
func (m *Manager) Apply(doc []byte, by string) (errs, warnings []string, err error) {
	if !m.Available() {
		return nil, nil, ErrNotAvailable
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var p *Policy
	if len(bytes.TrimSpace(doc)) > 0 {
		var perrs []string
		if p, perrs = Parse(doc); len(perrs) > 0 {
			return perrs, nil, ErrInvalid
		}
		if errs, err := m.engineCheck(p); err != nil {
			return errs, nil, err
		}
	}
	before := m.active.Load()
	on := p != nil && p.ModeOr() != ModeOff
	was := before != nil && before.ModeOr() != ModeOff

	saved := ""
	if p != nil {
		saved = string(p.Canonical())
	}
	if err := m.mod.Save(saved); err != nil {
		return nil, nil, err
	}
	if p != nil && !on {
		// Kept, and no engine to run for it.
		if err := os.Remove(m.mod.RunPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
	}
	m.active.Store(p)

	// The engine before HAProxy sends it anything; HAProxy told to stop
	// before the engine goes.
	if on {
		if err := m.engineRuns(); err != nil {
			return nil, nil, fmt.Errorf("the policy is saved, but the engine didn't take it: %v", err)
		}
	}
	if err := m.haproxyFollows(before, p); err != nil {
		return nil, nil, fmt.Errorf("the policy is saved, but HAProxy wasn't reloaded with it: %v", err)
	}
	if was && !on {
		if m.Services != nil {
			if err := m.Services.StopService(ServiceID); err != nil {
				log.Printf("waf: %v", err)
			}
		}
	}
	mode := p.ModeOr()
	if p == nil {
		log.Printf("waf: policy removed - by %s", by)
	} else {
		log.Printf("waf: policy applied, mode %s - by %s", mode, by)
	}
	m.changed.Store(time.Now().Unix())
	events.Publish("waf.policy", map[string]any{"mode": mode, "saved": p != nil, "by": by})
	if p == nil {
		return nil, nil, nil
	}
	return nil, m.warnings(p), nil
}

// engineRuns has the engine run with the configuration just written:
// reloaded when it runs, started when it was stopped.
func (m *Manager) engineRuns() error {
	if m.Services == nil {
		return nil
	}
	st, err := m.Services.State(ServiceID)
	if err != nil {
		return err
	}
	switch st.State {
	case "running":
		return m.Services.Signal(ServiceID, syscall.SIGHUP)
	case "stopped":
		return m.Services.StartService(ServiceID)
	}
	return nil // waiting for the file it now has, or restarting: it reads it next
}

// haproxyFollows writes HAProxy's files for p and reloads it when they
// differ from before's.
func (m *Manager) haproxyFollows(before, p *Policy) error {
	if m.HAProxyDir == "" {
		return nil
	}
	if SPOEConfig(before) == SPOEConfig(p) && HAProxyConfig(before) == HAProxyConfig(p) {
		return nil
	}
	if m.ReloadHAProxy == nil {
		return nil
	}
	// The reload asks for the files (HAProxyFiles), written from active.
	return m.ReloadHAProxy()
}

// HAProxyFiles writes janusd's two files for the policy in force and
// returns the one to give HAProxy; "" when the extension isn't in the
// image. Called before each start and each check of HAProxy.
func (m *Manager) HAProxyFiles() string {
	if !m.Available() || m.HAProxyDir == "" {
		return ""
	}
	p := m.active.Load()
	// A new HAProxy starts its counts again at zero: what the running one
	// counted is read first.
	if p != nil && p.ModeOr() != ModeOff {
		m.haproxyCounts()
	}
	if err := writeIfChanged(filepath.Join(m.HAProxyDir, SPOEFile), []byte(SPOEConfig(p))); err != nil {
		log.Printf("waf: %v - HAProxy runs without the engine", err)
		return ""
	}
	file := filepath.Join(m.HAProxyDir, ConfigFile)
	if err := writeIfChanged(file, []byte(HAProxyConfig(p))); err != nil {
		log.Printf("waf: %v - HAProxy runs without the engine", err)
		return ""
	}
	return file
}

func writeIfChanged(path string, data []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Status is the extension as a status call shows it.
type Status struct {
	Mode       string
	Configured bool
	// Service is the engine's, as janusd supervises it.
	Service extensions.ServiceState
	// Reached says whether HAProxy reaches the engine ("up", "down", ""
	// when HAProxy doesn't say).
	Reached string
	// EngineVersion and RulesVersion: coraza-spoa's, and the Core Rule
	// Set it carries.
	EngineVersion, RulesVersion string
	// Inspected says what the policy has inspected, in words.
	Inspected string
	OnError   string
	// Protected are the frontends that have the lines; Unprotected, the
	// HTTP ones that don't.
	Protected, Unprotected []string
	// Outdated are those among Protected whose lines don't count: an
	// earlier release's. What they refuse, and what the engine doesn't
	// judge there, is in no count.
	Outdated []string
	// Changed is when the policy last changed since janusd started - zero
	// when it didn't: what the engine matched before was judged by
	// another policy.
	Changed time.Time
	// Counts: what the engine matched since janusd started.
	Counts Counts
}

// Status reads the extension's state.
func (m *Manager) Status() (Status, error) {
	if !m.Available() {
		return Status{}, ErrNotAvailable
	}
	p := m.active.Load()
	st := Status{Mode: p.ModeOr(), Configured: p != nil, OnError: p.OnErrorOr(), Counts: m.Counts()}
	if at := m.changed.Load(); at > 0 {
		st.Changed = time.Unix(at, 0)
	}
	if m.Services != nil {
		if svc, err := m.Services.State(ServiceID); err == nil {
			st.Service = svc
		}
	}
	st.EngineVersion, st.RulesVersion = m.versions()
	if p != nil && p.ModeOr() != ModeOff {
		st.Inspected = inspected(p)
		st.Reached = m.reached()
	}
	if m.HAProxyConfig != nil {
		st.Protected, st.Unprotected, st.Outdated = frontends(m.HAProxyConfig())
	}
	return st, nil
}

// inspected says which requests a policy has inspected.
func inspected(p *Policy) string {
	if p.Everything() {
		return "every request"
	}
	var parts []string
	if len(p.Inspect.Methods) > 0 {
		parts = append(parts, strings.Join(p.Inspect.Methods, ", ")+" requests")
	} else {
		parts = append(parts, "requests")
	}
	if len(p.Inspect.Paths) > 0 {
		parts = append(parts, "under "+strings.Join(p.Inspect.Paths, ", "))
	}
	return strings.Join(parts, " ")
}

// reached is HAProxy's view of the engine: its backend's server.
func (m *Manager) reached() string {
	if m.ShowStat == nil {
		return ""
	}
	raw, err := m.ShowStat()
	if err != nil {
		return ""
	}
	t, err := haproxystat.Parse(raw)
	if err != nil {
		return ""
	}
	for _, row := range t.Rows {
		if t.Get(row, "pxname") == Backend && t.Kind(row) == haproxystat.KindServer {
			// A server is "UP" from HAProxy's start until its first check
			// says otherwise: before that check, HAProxy doesn't know.
			if cs := t.Get(row, "check_status"); cs == "INI" || cs == "" {
				return ""
			}
			if strings.HasPrefix(t.Get(row, "status"), "UP") {
				return "up"
			}
			return "down"
		}
	}
	return ""
}

// versions asks the engine once what it is: "version\tv0.9.2", then its
// modules, the Core Rule Set among them.
func (m *Manager) versions() (engine, rules string) {
	m.version.once.Do(func() {
		cmd := exec.Command(Binary, "-version")
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := oomadj.Run(cmd, oomadj.Default); err != nil {
			return
		}
		for _, line := range strings.Split(out.String(), "\n") {
			f := strings.Fields(line)
			switch {
			case len(f) == 2 && f[0] == "version":
				m.version.engine = f[1]
			case len(f) >= 3 && f[0] == "dep" && strings.HasSuffix(f[1], "/coraza-coreruleset/crs/v4"):
				m.version.rules = strings.TrimPrefix(f[2], "v")
			}
		}
	})
	return m.version.engine, m.version.rules
}

// sections are the keywords that begin a section of haproxy.cfg.
var sections = []string{"global", "defaults", "frontend", "backend", "listen", "peers", "userlist", "resolvers", "mailers", "cache", "program", "ring", "http-errors", "crt-store", "fcgi-app", "log-forward", "traces", "acme", "log-profile", "aggregate-applet", "dynamic-update"}

// Frontends reads a haproxy.cfg: the frontends and listeners that have
// the engine's filter, and those in HTTP mode that don't - a TCP one has
// no request to judge. A section that names no mode counts as HTTP when
// the defaults before it say so.
func Frontends(cfg string) (protected, unprotected []string) {
	protected, unprotected, _ = frontends(cfg)
	return protected, unprotected
}

// OutdatedWarning says of frontends that their lines are an earlier
// release's.
func OutdatedWarning(names []string) string {
	return fmt.Sprintf("%s %s the waf's lines of an earlier release, which don't count: what is refused there, and what the engine doesn't judge in time, shows in no count - take the lines again (janusctl haproxy waf lines)",
		strings.Join(names, ", "), map[bool]string{true: "has", false: "have"}[len(names) == 1])
}

// frontends is Frontends, with those among the protected whose lines
// don't count what HAProxy refuses and what the engine doesn't judge.
func frontends(cfg string) (protected, unprotected, outdated []string) {
	var (
		name            string
		filtered, tcp   bool
		counts          bool
		inDefaults      bool
		defaultsAreHTTP bool
	)
	flush := func() {
		if name == "" {
			return
		}
		switch {
		case filtered:
			protected = append(protected, name)
			if !counts {
				outdated = append(outdated, name)
			}
		case !tcp:
			unprotected = append(unprotected, name)
		}
		name = ""
	}
	for _, line := range strings.Split(cfg, "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if slices.Contains(sections, f[0]) {
			flush()
			inDefaults = f[0] == "defaults"
			if inDefaults {
				defaultsAreHTTP = false
			}
			if (f[0] == "frontend" || f[0] == "listen") && len(f) > 1 {
				name, filtered, tcp, counts = f[1], false, !defaultsAreHTTP, false
			}
			continue
		}
		if f[0] == "mode" && len(f) > 1 {
			switch {
			case inDefaults:
				defaultsAreHTTP = f[1] == "http"
			case name != "":
				tcp = f[1] != "http"
			}
		}
		if name != "" && f[0] == "http-request" && slices.ContainsFunc(f, func(w string) bool { return strings.HasPrefix(w, "set-var("+UnjudgedVar+")") }) {
			counts = true
		}
		if name != "" && f[0] == "filter" && slices.Contains(f, "spoe") && slices.ContainsFunc(f, func(w string) bool { return strings.HasSuffix(strings.Trim(w, `"'`), "/"+SPOEFile) }) {
			filtered = true
		}
	}
	flush()
	return protected, unprotected, outdated
}
