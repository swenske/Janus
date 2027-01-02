package security

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swenske/Janus/internal/haproxy"
)

// fakeHAProxy is a stick table: verdicts by key, and the entries a
// filter finds.
type fakeHAProxy struct {
	mu      sync.Mutex
	gpt     map[string]int64
	over    map[string][]haproxy.TableEntry // by the second filter's data
	entries map[string]haproxy.TableEntry   // by key
	fps     []haproxy.TableEntry            // the fingerprints' table
	// sessions are the streams "show sess" lists, stat what "show stat"
	// answers.
	sessions []haproxy.Session
	stat     string
	maps     map[string][]string // as MapReplace left them
	replaced func()              // after each, with the lock held
	vars     map[string]int64
	// cleared are the entries TableClear removed, as "table key"; made,
	// the fingerprints a verdict was ever written for: HAProxy keeps
	// such an entry once its verdict is taken back.
	cleared []string
	made    map[string]bool
}

func (f *fakeHAProxy) SessionList(haproxy.SessionFilter, int) ([]haproxy.Session, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sessions), false, nil
}

func (f *fakeHAProxy) ShowStat() ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []byte(f.stat), nil
}

func (f *fakeHAProxy) Running() bool { return true }

func (f *fakeHAProxy) MapReplace(name string, lines []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.maps == nil {
		f.maps = map[string][]string{}
	}
	f.maps[filepath.Base(name)] = lines
	if f.replaced != nil {
		f.replaced()
	}
	return nil
}

func (f *fakeHAProxy) ProcVar(name string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.vars[name]
	if !ok {
		return 0, errors.New("not set")
	}
	return v, nil
}

// tableKey is a key of one of the two tables: the fingerprints' apart.
func tableKey(table, key string) string {
	if table == FPTableName {
		return "fp:" + key
	}
	return key
}

func (f *fakeHAProxy) TableSet(table, key string, values []haproxy.TableValue) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if table == FPTableName {
		if f.made == nil {
			f.made = map[string]bool{}
		}
		f.made[key] = true
	}
	key = tableKey(table, key)
	for _, v := range values {
		if v.Data == "gpt0" {
			if v.Value == 0 {
				delete(f.gpt, key)
			} else {
				f.gpt[key] = v.Value
			}
		}
	}
	return nil
}

func (f *fakeHAProxy) TableShow(table, key string, filters []haproxy.TableFilter, _ int) (haproxy.StickTable, []haproxy.TableEntry, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	head := haproxy.StickTable{Name: table, Type: "ipv6"}
	if table == FPTableName && key != "" {
		// One fingerprint: as counted, or the entry its verdict made.
		for _, e := range f.fps {
			if e.Key == key {
				return head, []haproxy.TableEntry{e}, false, nil
			}
		}
		if f.made[key] {
			return head, []haproxy.TableEntry{entry(key, "gpt0", fmt.Sprint(f.gpt["fp:"+key]), "gpc0", "0")}, false, nil
		}
		return head, nil, false, nil
	}
	if table == FPTableName {
		var out []haproxy.TableEntry
		if len(filters) == 1 { // the verdicts
			for k, v := range f.gpt {
				if fp, ok := strings.CutPrefix(k, "fp:"); ok {
					out = append(out, entry(fp, "gpt0", fmt.Sprint(v)))
				}
			}
			return head, out, false, nil
		}
		return head, f.fps, false, nil
	}
	if key != "" {
		if e, ok := f.entries[key]; ok {
			return head, []haproxy.TableEntry{e}, false, nil
		}
		return head, nil, false, nil
	}
	if len(filters) == 1 && filters[0].Data == "gpt0" {
		var out []haproxy.TableEntry
		for k, v := range f.gpt {
			if !strings.HasPrefix(k, "fp:") {
				out = append(out, entry(k, "gpt0", fmt.Sprint(v)))
			}
		}
		return head, out, false, nil
	}
	var out []haproxy.TableEntry
	for _, e := range f.over[filters[1].Data] {
		if f.gpt[e.Key] == 0 { // the first filter: not judged yet
			out = append(out, e)
		}
	}
	return head, out, false, nil
}

func (f *fakeHAProxy) TableClear(table, key string, _ []haproxy.TableFilter, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleared = append(f.cleared, table+" "+key)
	if table == FPTableName {
		delete(f.made, key)
	}
	return nil
}

func (f *fakeHAProxy) verdict(key string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gpt[key]
}

type testModule struct {
	*Manager
	hap  *fakeHAProxy
	docs []string
	fail error
	now  time.Time
}

func (tm *testModule) last() string {
	if len(tm.docs) == 0 {
		return ""
	}
	return tm.docs[len(tm.docs)-1]
}

// newModule is a Manager on temporary directories, its rules recorded
// instead of applied.
func newModule(t *testing.T, policy string) *testModule {
	t.Helper()
	oldBinary, oldDir, oldRun := Binary, Dir, RunDir
	t.Cleanup(func() { Binary, Dir, RunDir = oldBinary, oldDir, oldRun })
	Binary, Dir, RunDir = os.Args[0], t.TempDir(), t.TempDir()
	if policy != "" {
		if err := os.WriteFile(PolicyPath(), []byte(policy), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tm := &testModule{Manager: New(), hap: &fakeHAProxy{gpt: map[string]int64{}, over: map[string][]haproxy.TableEntry{}, entries: map[string]haproxy.TableEntry{}}}
	tm.now = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	tm.Manager.now = func() time.Time { return tm.now }
	tm.ApplyNFT = func(doc string) error {
		if tm.fail != nil {
			return tm.fail
		}
		tm.docs = append(tm.docs, doc)
		return nil
	}
	tm.HAProxy = tm.hap
	tm.HAProxyVersion = func() string { return "3.4.11" }
	tm.Ports = []int{9505, 9506}
	tm.LocalAddrs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("192.0.2.10")} }
	if err := tm.Boot(); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	return tm
}

func TestManagerDecisions(t *testing.T) {
	tm := newModule(t, `{"mode": "block", "allow": ["203.0.114.0/24"]}`)
	if !strings.Contains(tm.last(), "table inet janus_security {") || !strings.Contains(tm.last(), "192.0.2.10") {
		t.Fatalf("the rules at boot:\n%s", tm.last())
	}
	caller := netip.MustParseAddr("198.41.0.99")
	block := func(force bool, targets ...string) error {
		_, err := tm.Decide(DecideRequest{Targets: targets, Action: ActionBlock, Duration: time.Hour, By: "alice", Caller: caller, Force: force})
		return err
	}
	// What must never be blocked by a slip.
	for target, want := range map[string]string{
		"203.0.114.7":   "allowed by the policy",
		"192.0.2.10":    "an address of this node",
		"192.0.2.0/24":  "an address of this node",
		"198.41.0.99":   "say force to block yourself",
		"198.41.0.0/24": "say force to block yourself",
		"127.0.0.1":     "loopback",
		"198.0.0.0/12":  "wider than a /16",
		"example.org":   "isn't an address",
	} {
		if err := block(false, target); err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("blocking %s: %v, want a refusal about %q", target, err, want)
		}
	}
	if n, _ := tm.Decisions(netip.Addr{}, "", 0); len(n) != 0 {
		t.Fatalf("refused requests left decisions: %+v", n)
	}
	if err := block(true, "198.41.0.99"); err != nil {
		t.Errorf("blocking oneself with force: %v", err)
	}
	if n, err := tm.Revoke([]string{"198.41.0.99"}, "alice"); n != 1 || err != nil {
		t.Errorf("Revoke = %d %v", n, err)
	}

	// A single address: one element with its timeout, and the table's
	// verdict.
	if err := block(false, "198.41.0.4"); err != nil {
		t.Fatal(err)
	}
	if want := "add element inet janus_security block4 { 198.41.0.4 timeout 3600s }\n"; tm.last() != want {
		t.Errorf("a host's document = %q, want %q", tm.last(), want)
	}
	if tm.hap.verdict("::ffff:198.41.0.4") != verdictBlocked {
		t.Error("the stick table has no verdict for the blocked address")
	}
	// A prefix: its set rewritten whole.
	if err := block(false, "198.51.0.0/16", "2001:db8:1::/64"); err != nil {
		t.Fatal(err)
	}
	if want := "flush set inet janus_security blocknet4\nadd element inet janus_security blocknet4 {\n198.51.0.0/16\n}\nflush set inet janus_security blocknet6\nadd element inet janus_security blocknet6 {\n2001:db8:1::/64\n}\n"; tm.last() != want {
		t.Errorf("a prefix's document = %q", tm.last())
	}
	if tm.hap.verdict("2001:db8:1::") != verdictBlocked {
		t.Error("an IPv6 /64 is a key of the table: no verdict")
	}

	// Why an address is refused.
	e, err := tm.Explain(netip.MustParseAddr("198.51.7.7"))
	if err != nil || e.Verdict != ActionBlock || !strings.Contains(e.Reason, "a decision blocks 198.51.0.0/16 (manual, by alice)") {
		t.Errorf("Explain = %+v %v", e, err)
	}
	if e, _ := tm.Explain(netip.MustParseAddr("203.0.114.9")); e.Verdict != ActionAllow {
		t.Errorf("an allowed address: %+v", e)
	}
	if e, _ := tm.Explain(netip.MustParseAddr("8.8.8.8")); e.Verdict != "" || e.Reason != "nothing is held against it" {
		t.Errorf("an unknown address: %+v", e)
	}

	// Its hour passes.
	tm.now = tm.now.Add(61 * time.Minute)
	tm.expire()
	if tm.hap.verdict("::ffff:198.41.0.4") != 0 || !strings.Contains(strings.Join(tm.docs[len(tm.docs)-1:], ""), "blocknet4") {
		t.Errorf("after an hour: verdict %d, last document %q", tm.hap.verdict("::ffff:198.41.0.4"), tm.last())
	}
	if ds, total := tm.Decisions(netip.Addr{}, "", 0); total != 0 {
		t.Errorf("decisions left after their time: %+v", ds)
	}

	// The decisions survive a restart, with what is left of them.
	if err := block(false, "198.41.0.5"); err != nil {
		t.Fatal(err)
	}
	tm.Save()
	tm.now = tm.now.Add(20 * time.Minute)
	again := New()
	again.now = func() time.Time { return tm.now }
	var doc string
	again.ApplyNFT = func(d string) error { doc = d; return nil }
	if err := again.Boot(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc, "198.41.0.5 timeout 2400s") {
		t.Errorf("after a restart the rules lack what is left of the decision:\n%s", doc)
	}
}

func TestManagerTrial(t *testing.T) {
	tm := newModule(t, "")
	if st := tm.Status(); st.Mode != ModeOff || st.Configured {
		t.Fatalf("a node without a policy: %+v", st)
	}
	if tm.last() != "destroy table inet janus_security\n" {
		t.Errorf("without a policy the table should go: %q", tm.last())
	}
	if _, errs, _, err := tm.ApplyTrial([]byte(`{"mode": "nope"}`), 0); err == nil || len(errs) == 0 {
		t.Errorf("an invalid policy: %v %v", errs, err)
	}
	revertAt, errs, _, err := tm.ApplyTrial([]byte(`{"mode": "block", "allow": ["203.0.114.0/24"]}`), 30*time.Second)
	if err != nil || len(errs) > 0 || !revertAt.Equal(tm.now.Add(30*time.Second)) {
		t.Fatalf("ApplyTrial = %v %v %v", revertAt, errs, err)
	}
	if st := tm.Status(); st.Mode != ModeBlock || !st.TrialPending || st.Configured {
		t.Errorf("on trial: %+v", st)
	}
	if _, err := os.Stat(PolicyPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("a policy on trial is already saved")
	}
	// The daemon's copy follows what is in force.
	guard, _ := os.ReadFile(filepath.Join(RunDir, PolicyFile))
	if !strings.Contains(string(guard), `"mode": "block"`) {
		t.Errorf("the daemon's copy: %s", guard)
	}
	// A confirmation over a connection from before the trial proves
	// nothing.
	if err := tm.Confirm(tm.now.Add(-time.Second)); !errors.Is(err, ErrOldConnection) {
		t.Errorf("Confirm over an old connection: %v", err)
	}
	// Not confirmed: back to no policy.
	tm.mu.Lock()
	trial := tm.trial
	tm.mu.Unlock()
	tm.revert(trial)
	if st := tm.Status(); st.Mode != ModeOff || st.TrialPending || tm.last() != "destroy table inet janus_security\n" {
		t.Errorf("after the revert: %+v, %q", st, tm.last())
	}
	if err := tm.Confirm(tm.now.Add(time.Second)); !errors.Is(err, ErrNoTrial) {
		t.Errorf("Confirm with nothing on trial: %v", err)
	}
	// Applied again and confirmed: saved.
	if _, _, _, err := tm.ApplyTrial([]byte(`{"mode": "block", "lists": [{"name": "a", "url": "https://x.example/l", "header": {"name": "X-Key", "value": "k1"}}]}`), 0); err != nil {
		t.Fatal(err)
	}
	if err := tm.Confirm(tm.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	saved, _ := os.ReadFile(PolicyPath())
	if !strings.Contains(string(saved), `"value": "k1"`) {
		t.Errorf("the saved policy: %s", saved)
	}
	doc, isDefault := tm.Policy()
	if isDefault || strings.Contains(string(doc), "k1") || !strings.Contains(string(doc), Secret) {
		t.Errorf("the policy as read back: %s", doc)
	}
	// Read, changed and applied back: the masked credential is kept.
	changed := strings.Replace(string(doc), `"mode": "block"`, `"mode": "observe"`, 1)
	if _, errs, _, err := tm.ApplyTrial([]byte(changed), 0); err != nil {
		t.Fatalf("the policy applied back with its mask: %v %v", errs, err)
	}
	guard, _ = os.ReadFile(filepath.Join(RunDir, PolicyFile))
	if !strings.Contains(string(guard), `"value": "k1"`) || !strings.Contains(string(guard), `"mode": "observe"`) {
		t.Errorf("the daemon's copy lost the credential: %s", guard)
	}
	// Rules the kernel refuses: the policy before is put back at once.
	if err := tm.Confirm(tm.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	tm.fail = errors.New("nft: no")
	if _, _, _, err := tm.ApplyTrial([]byte(`{"mode": "block"}`), 0); err == nil {
		t.Error("a policy whose rules were refused was accepted")
	}
	tm.fail = nil
	if st := tm.Status(); st.Mode != ModeObserve || st.TrialPending {
		t.Errorf("after refused rules: %+v", st)
	}
	// An empty document: no policy.
	if _, _, _, err := tm.ApplyTrial(nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := tm.Confirm(tm.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(PolicyPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("removing the policy left its file")
	}
}

func entry(key string, data ...string) haproxy.TableEntry {
	e := haproxy.TableEntry{Key: key}
	for i := 0; i+1 < len(data); i += 2 {
		e.Data = append(e.Data, haproxy.TableData{Name: data[i], Value: data[i+1]})
	}
	return e
}

func TestDetection(t *testing.T) {
	tm := newModule(t, `{"mode": "block", "allow": ["203.0.114.0/24"], "detection": {"probes": {"over": 20}, "ban": ["10m", "1h", "24h"], "forget": "7d"}}`)
	scanner := entry("::ffff:198.41.0.4", "gpt0", "0", "gpc0_rate(60000)", "45")
	tm.hap.over["gpc_rate[0]"] = []haproxy.TableEntry{scanner, entry("::ffff:203.0.114.9", "gpc0_rate(60000)", "99")}
	tm.hap.over["conn_rate"] = []haproxy.TableEntry{entry("2001:db8:7:7::", "conn_rate(10000)", "900")}
	tm.detect()
	ds, total := tm.Decisions(netip.Addr{}, "", 0)
	if total != 2 {
		t.Fatalf("decisions after the first look: %+v", ds)
	}
	by := map[string]Decision{}
	for _, d := range ds {
		by[d.Key] = d
	}
	d := by["198.41.0.4"]
	if d.Action != ActionBlock || d.Cause != CauseProbes || d.Origin != OriginEngine || d.Strikes != 1 || !d.Until.Equal(tm.now.Add(10*time.Minute)) || !strings.Contains(d.Note, "45 of known probes in a minute (more than 20)") {
		t.Errorf("the scanner's decision: %+v", d)
	}
	if d := by["2001:db8:7:7::/64"]; d.Cause != CauseConnections || !strings.Contains(d.Note, "900 new connections") {
		t.Errorf("the flood's decision: %+v", d)
	}
	if _, ok := by["203.0.114.9"]; ok {
		t.Error("an allowed address was blocked by the detection")
	}
	if tm.hap.verdict("::ffff:198.41.0.4") != verdictBlocked || tm.hap.verdict("2001:db8:7:7::") != verdictBlocked {
		t.Error("the table has no verdict for what was detected")
	}
	// Still over the threshold at the next look: judged already.
	tm.detect()
	if _, total := tm.Decisions(netip.Addr{}, "", 0); total != 2 {
		t.Error("the same address was judged twice")
	}
	// It comes back after its ten minutes: an hour; then a day, and a
	// day again - the ladder's last step.
	for i, want := range []time.Duration{time.Hour, 24 * time.Hour, 24 * time.Hour} {
		tm.now = d.Until.Add(time.Second)
		tm.expire()
		tm.detect()
		var ok bool
		if d, ok = tm.store.Get(netip.MustParsePrefix("198.41.0.4/32")); !ok || d.Until.Sub(tm.now) != want || d.Strikes != i+2 {
			t.Fatalf("time %d: %+v, want a block of %s", i+2, d, want)
		}
	}
	// A week without it: forgotten.
	tm.hap.over = map[string][]haproxy.TableEntry{}
	tm.now = d.Until.Add(8 * 24 * time.Hour)
	tm.expire()
	tm.forget()
	tm.hap.over["gpc_rate[0]"] = []haproxy.TableEntry{scanner}
	tm.detect()
	if d, _ := tm.store.Get(netip.MustParsePrefix("198.41.0.4/32")); d.Strikes != 1 || d.Until.Sub(tm.now) != 10*time.Minute {
		t.Errorf("after a week away: %+v", d)
	}

	// An older HAProxy: floods and errors only.
	old := newModule(t, `{"mode": "block", "detection": {}}`)
	old.HAProxyVersion = func() string { return "3.0.35" }
	old.hap.over["gpc_rate[0]"] = []haproxy.TableEntry{scanner}
	old.hap.over["http_err_rate"] = []haproxy.TableEntry{entry("::ffff:198.41.0.8", "http_err_rate(10000)", "500")}
	old.detect()
	if ds, total := old.Decisions(netip.Addr{}, "", 0); total != 1 || ds[0].Cause != CauseErrors {
		t.Errorf("on HAProxy 3.0: %+v", ds)
	}
	if _, warnings := old.Check([]byte(`{"mode": "block", "detection": {}}`)); len(warnings) == 0 || !strings.Contains(warnings[0], "older than 3.2") {
		t.Errorf("no warning about HAProxy 3.0: %v", warnings)
	}
}

// A policy that observes or blocks with no detection on and no list that
// judges finds nothing by itself: the node says so, and only then.
func TestAPolicyThatDetectsNothingSaysSo(t *testing.T) {
	tm := newModule(t, "")
	for doc, want := range map[string]bool{
		`{"mode": "observe"}`:                          true,
		`{"mode": "block"}`:                            true,
		`{"mode": "block", "allow": ["192.0.2.0/24"]}`: true,
		`{"mode": "observe", "detection": {"connections": {"off": true}, "errors": {"off": true}, "probes": {"off": true}, "auth": {"off": true}, "reports": {"off": true}}}`: true,
		`{"mode": "observe", "lists": [{"name": "ours", "url": "https://lists.example.net/a.txt", "action": "allow"}]}`:                                                       true,
		`{"mode": "observe", "lists": [{"name": "ours", "url": "https://lists.example.net/a.txt", "enabled": false}]}`:                                                        true,
		`{"mode": "off"}`:                                false,
		`{"mode": "observe", "detection": {}}`:           false,
		`{"mode": "block", "detection": {"probes": {}}}`: false,
		`{"mode": "observe", "lists": [{"name": "ours", "url": "https://lists.example.net/a.txt", "action": "observe"}]}`: false,
		`{"mode": "block", "lists": [{"name": "ours", "url": "https://lists.example.net/a.txt"}]}`:                        false,
	} {
		errs, warnings := tm.Check([]byte(doc))
		if len(errs) > 0 {
			t.Errorf("%s: refused: %v", doc, errs)
			continue
		}
		if got := slices.Contains(warnings, NothingDetected); got != want {
			t.Errorf("%s: warned %v, want %v (%q)", doc, got, want, warnings)
		}
	}
}

func TestObserveModeRefusesNothing(t *testing.T) {
	tm := newModule(t, `{"mode": "observe", "detection": {}}`)
	if strings.Contains(tm.last(), " drop") {
		t.Fatalf("observe mode loaded a rule that drops:\n%s", tm.last())
	}
	tm.hap.over["conn_rate"] = []haproxy.TableEntry{entry("::ffff:198.41.0.4", "conn_rate(10000)", "900")}
	before := len(tm.docs)
	tm.detect()
	d, ok := tm.store.Get(netip.MustParsePrefix("198.41.0.4/32"))
	if !ok || d.Action != ActionObserve {
		t.Fatalf("what the node would block: %+v", d)
	}
	if len(tm.docs) != before {
		t.Errorf("an observation changed the rules: %q", tm.last())
	}
	if tm.hap.verdict("::ffff:198.41.0.4") != verdictJudged {
		t.Errorf("the table's verdict for an observed address = %d, want judged, not blocked", tm.hap.verdict("::ffff:198.41.0.4"))
	}
	if e, _ := tm.Explain(netip.MustParseAddr("198.41.0.4")); e.Verdict != ActionObserve || !strings.Contains(e.Reason, "would block") {
		t.Errorf("Explain = %+v", e)
	}
	// An operator's block, in observe mode: recorded, not refused.
	if _, err := tm.Decide(DecideRequest{Targets: []string{"198.41.0.5"}, Action: ActionBlock}); err != nil {
		t.Fatal(err)
	}
	if tm.hap.verdict("::ffff:198.41.0.5") != verdictJudged {
		t.Error("observe mode marked an address as refused in HAProxy")
	}
	if e, _ := tm.Explain(netip.MustParseAddr("198.41.0.5")); e.Verdict != ActionObserve || !strings.Contains(e.Reason, "only observes") {
		t.Errorf("Explain = %+v", e)
	}
	// The module blocks: what it only observed is judged again.
	if _, _, _, err := tm.ApplyTrial([]byte(`{"mode": "block", "detection": {}}`), 0); err != nil {
		t.Fatal(err)
	}
	tm.syncTables() // as the switch does, in the background
	tm.detect()
	if d, _ := tm.store.Get(netip.MustParsePrefix("198.41.0.4/32")); d.Action != ActionBlock {
		t.Errorf("observed, then seen again by a module that blocks: %+v", d)
	}
	if !strings.Contains(tm.last(), "198.41.0.4") {
		t.Errorf("the kernel wasn't told: %q", tm.last())
	}
}

func TestReports(t *testing.T) {
	tm := newModule(t, `{"mode": "block", "detection": {"reports": {"over": 5}}}`)
	addr := netip.MustParseAddr("198.41.0.4")
	for i := 1; i <= 5; i++ {
		score, blocked, err := tm.Report(addr, "auth", 1, "failed sign-in", "nas")
		if err != nil || score != i || blocked {
			t.Fatalf("report %d: %d %v %v", i, score, blocked, err)
		}
		tm.now = tm.now.Add(time.Second)
	}
	if e, _ := tm.Explain(addr); e.Score[CauseReports] != 5 {
		t.Errorf("the reported weight shown = %v", e.Score)
	}
	_, blocked, err := tm.Report(addr, "auth", 1, "failed sign-in", "nas")
	if err != nil || !blocked {
		t.Fatalf("the sixth report: %v %v", blocked, err)
	}
	d, _ := tm.store.Get(netip.MustParsePrefix("198.41.0.4/32"))
	if d.Cause != "auth" || d.Origin != OriginReport || d.By != "nas" || !strings.Contains(d.Note, "failed sign-in") {
		t.Errorf("the decision a report led to: %+v", d)
	}
	// Reports spread over more than ten minutes add up to nothing.
	slow := netip.MustParseAddr("2001:db8:9:9::1")
	for range 8 {
		if _, blocked, _ := tm.Report(slow, "", 1, "", "nas"); blocked {
			t.Fatal("slow reports led to a block")
		}
		tm.now = tm.now.Add(3 * time.Minute)
	}
	for _, bad := range []struct {
		cause  string
		weight int
	}{{"Not A Cause", 1}, {"auth", 5000}} {
		if _, _, err := tm.Report(addr, bad.cause, bad.weight, "", ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("Report(%+v) = %v", bad, err)
		}
	}
}

func TestReservedAndSkip(t *testing.T) {
	tm := newModule(t, `{"mode": "block"}`)
	if _, err := tm.Decide(DecideRequest{Targets: []string{"198.41.0.4"}, Action: ActionBlock}); err != nil {
		t.Fatal(err)
	}
	// An operator's firewall ruleset replaces everything: the module's
	// table comes back with it, its decisions inside.
	if doc := tm.Reserved(); !strings.Contains(doc, "table inet janus_security {") || !strings.Contains(doc, "198.41.0.4") {
		t.Errorf("Reserved:\n%s", doc)
	}
	// A rescue volume said to skip: nothing is loaded this boot, and
	// everything is once its window has closed.
	tm.Save()
	skipped := New()
	skipped.Skip = "the rescue volume says skip"
	var docs []string
	skipped.ApplyNFT = func(d string) error { docs = append(docs, d); return nil }
	if err := skipped.Boot(); err != nil || len(docs) != 0 {
		t.Fatalf("a skipped boot applied %d document(s): %v", len(docs), err)
	}
	if st := skipped.Status(); st.Mode != ModeOff || !strings.Contains(st.Error, "rescue") {
		t.Errorf("a skipped boot's status: %+v", st)
	}
	if err := skipped.Unskip(); err != nil || len(docs) != 1 || !strings.Contains(docs[0], "198.41.0.4") {
		t.Errorf("after the window: %v, %v", docs, err)
	}
}

func TestHitsRing(t *testing.T) {
	tm := newModule(t, `{"mode": "block"}`)
	for i := range maxHits + 10 {
		tm.AddHit(Hit{Addr: netip.MustParseAddr(fmt.Sprintf("198.41.%d.%d", i/250, i%250+1)), Port: 443, By: "decision", Refused: true})
	}
	if got := tm.Hits(netip.Addr{}, 1000); len(got) != maxHits || got[0].Addr != netip.MustParseAddr("198.41.1.16") {
		t.Errorf("%d hits kept, the newest %v", len(got), got[0].Addr)
	}
	if got := tm.Hits(netip.MustParseAddr("198.41.1.16"), 10); len(got) != 1 {
		t.Errorf("one address's hits = %v", got)
	}
	_ = slices.Clone(tm.docs)
}

func TestFingerprints(t *testing.T) {
	tm := newModule(t, `{"mode": "block"}`)
	tm.HAProxyConfig = func() string {
		return "frontend web\n    http-request track-sc1 var(txn.janus_fp),digest(md5),hex,lower table janus_security_fp\n"
	}
	curl, python := "7587a1ac9a4f17b4e4e5fe226716f4df", "a47a9c89d887de4fa164a0ed20429475"
	tm.hap.fps = []haproxy.TableEntry{
		entry(curl, "gpt0", "0", "gpc0", "40", "gpc0_rate(60000)", "3"),
		entry(python, "gpt0", "0", "gpc0", "900", "gpc0_rate(60000)", "250"),
		entry("not-a-fingerprint", "gpc0", "1"),
	}
	fps, tracked, err := tm.Fingerprints(0)
	if err != nil || !tracked || len(fps) != 2 || fps[0].Key != python || fps[0].Rate != 250 || fps[0].Seen != 900 || fps[0].Refused {
		t.Fatalf("Fingerprints = %+v %v %v", fps, tracked, err)
	}
	if err := tm.DecideFingerprint("  "+strings.ToUpper(python), true, time.Hour, "a scraper", "alice"); err != nil {
		t.Fatal(err)
	}
	if tm.hap.verdict("fp:"+python) != verdictBlocked {
		t.Error("the fingerprint table has no verdict for the refused fingerprint")
	}
	// One refused and never seen is listed too.
	gone := "00000000000000000000000000000001"
	if err := tm.DecideFingerprint(gone, true, 0, "", "alice"); err != nil {
		t.Fatal(err)
	}
	fps, _, _ = tm.Fingerprints(0)
	if len(fps) != 3 || !fps[0].Refused || fps[0].Decision.Note != "a scraper" || fps[2].Key != gone || !fps[2].Refused {
		t.Errorf("after two refusals: %+v", fps)
	}
	for _, bad := range []string{"", "xyz", python + "00", "7587a1ac9a4f17b4e4e5fe226716f4dg"} {
		if err := tm.DecideFingerprint(bad, true, 0, "", ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("DecideFingerprint(%q) = %v", bad, err)
		}
	}
	// A new HAProxy process starts with an empty table: the verdicts are
	// written again, and one HAProxy kept without a decision is taken out.
	tm.hap.mu.Lock()
	delete(tm.hap.gpt, "fp:"+python)
	tm.hap.gpt["fp:"+curl] = verdictBlocked
	tm.hap.mu.Unlock()
	tm.syncTables()
	if tm.hap.verdict("fp:"+python) != verdictBlocked || tm.hap.verdict("fp:"+curl) != 0 {
		t.Errorf("after a sync: %d, %d", tm.hap.verdict("fp:"+python), tm.hap.verdict("fp:"+curl))
	}
	// Kept across a restart; its hour passes; let in again by hand.
	tm.Save()
	again, err := OpenStore(filepath.Join(Dir, decisionsFile), tm.now)
	if err != nil || len(again.Fingerprints()) != 2 {
		t.Fatalf("reloaded: %+v %v", again.Fingerprints(), err)
	}
	tm.now = tm.now.Add(61 * time.Minute)
	tm.expire()
	if tm.hap.verdict("fp:"+python) != 0 || tm.hap.verdict("fp:"+gone) != verdictBlocked {
		t.Error("a fingerprint's hour passed and it is still refused, or the one without an end was let in")
	}
	if err := tm.DecideFingerprint(gone, false, 0, "", "alice"); err != nil || tm.hap.verdict("fp:"+gone) != 0 {
		t.Errorf("letting a fingerprint in again: %v", err)
	}
	// The one no client ever showed leaves the table with its verdict;
	// the one HAProxy counted stays, let in.
	if want := []string{FPTableName + " " + gone}; !slices.Equal(tm.hap.cleared, want) {
		t.Errorf("entries removed from the fingerprint table: %v, want %v", tm.hap.cleared, want)
	}
	// No frontend tracks them: said, not an error.
	tm.HAProxyConfig = func() string { return "frontend web\n    bind :80\n" }
	if _, tracked, err := tm.Fingerprints(0); tracked || err != nil {
		t.Errorf("without the lines: tracked %v, %v", tracked, err)
	}
}

// An operator's unblock holds: the counts HAProxy still has against the
// address - a minute's worth - don't block it again at the next look.
func TestUnblockForgives(t *testing.T) {
	tm := newModule(t, `{"mode": "block", "detection": {"probes": {"over": 20}}}`)
	tm.hap.over["gpc_rate[0]"] = []haproxy.TableEntry{entry("::ffff:198.41.0.4", "gpc0_rate(60000)", "45")}
	tm.detect()
	if _, total := tm.Decisions(netip.Addr{}, "", 0); total != 1 {
		t.Fatal("the scanner isn't blocked")
	}
	if n, err := tm.Revoke([]string{"198.41.0.4"}, "alice"); n != 1 || err != nil {
		t.Fatalf("Revoke = %d %v", n, err)
	}
	tm.now = tm.now.Add(5 * time.Second)
	tm.detect()
	if ds, total := tm.Decisions(netip.Addr{}, "", 0); total != 0 {
		t.Fatalf("blocked again five seconds after it was unblocked: %+v", ds)
	}
	// Past that, if it still probes, it is blocked again - for longer.
	tm.now = tm.now.Add(Forgive)
	tm.detect()
	d, ok := tm.store.Get(netip.MustParsePrefix("198.41.0.4/32"))
	if !ok || d.Strikes != 2 {
		t.Errorf("still probing after it was forgiven: %+v", d)
	}
}

// The verdicts HAProxy holds follow the mode: a block the module no
// longer makes - it observes now, or it is off - must not stay refused in
// HAProxy's table, where the kernel's rules can't take it back.
func TestVerdictsFollowTheMode(t *testing.T) {
	tm := newModule(t, `{"mode": "block"}`)
	if _, err := tm.Decide(DecideRequest{Targets: []string{"198.41.0.4"}, Action: ActionBlock}); err != nil {
		t.Fatal(err)
	}
	fp := "7587a1ac9a4f17b4e4e5fe226716f4df"
	if err := tm.DecideFingerprint(fp, true, 0, "", "alice"); err != nil {
		t.Fatal(err)
	}
	verdicts := func() (int64, int64) { return tm.hap.verdict("::ffff:198.41.0.4"), tm.hap.verdict("fp:" + fp) }
	if a, f := verdicts(); a != verdictBlocked || f != verdictBlocked {
		t.Fatalf("in block mode: %d %d", a, f)
	}
	apply := func(doc string) {
		t.Helper()
		if _, errs, _, err := tm.ApplyTrial([]byte(doc), 0); err != nil {
			t.Fatalf("%v %v", errs, err)
		}
		tm.syncTables() // what the apply starts by itself, here in step
	}
	apply(`{"mode": "observe"}`)
	if a, f := verdicts(); a != verdictJudged || f != verdictJudged {
		t.Errorf("observing: %d %d, want judged without refusing", a, f)
	}
	apply(``)
	if a, f := verdicts(); a != 0 || f != 0 {
		t.Errorf("the module off: %d %d left in HAProxy's tables", a, f)
	}
	apply(`{"mode": "block"}`)
	if a, f := verdicts(); a != verdictBlocked || f != verdictBlocked {
		t.Errorf("blocking again: %d %d", a, f)
	}
}

// imageRules moves RulesDir to a directory with rules like the image's.
func imageRules(t *testing.T) {
	t.Helper()
	old := RulesDir
	t.Cleanup(func() { RulesDir = old })
	RulesDir = t.TempDir()
	for name, content := range map[string]string{PathsMap: "/.env 5\n", AgentsMap: "sqlmap 10\n", AIBotsMap: "gptbot 1\nclaudebot 1\n"} {
		if err := os.WriteFile(filepath.Join(RulesDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// haproxyMap is a map as the module writes it for HAProxy's next start.
func haproxyMap(t *testing.T, m *Manager, name string) string {
	t.Helper()
	if m.HAProxyFiles() == "" {
		t.Fatal("no file for HAProxy")
	}
	data, err := os.ReadFile(filepath.Join(m.HAProxyDir, MapsDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// reloadsAsked waits for the reloads the module asks for in the
// background, then a moment more for one too many.
func reloadsAsked(t *testing.T, reloads *atomic.Int32, want int32, after string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); reloads.Load() < want && time.Now().Before(deadline); {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := reloads.Load(); got != want {
		t.Errorf("%s: %d reload(s) of HAProxy asked so far, want %d", after, got, want)
	}
}

// A frontend's deny line reads the AI crawlers' map whatever the mode:
// the map holds names only while the module refuses, and HAProxy - which
// reads a map when it starts - is reloaded when a change of mode fills
// or empties it. A module that observes, or is off, refuses nobody.
func TestAICrawlersDeniedOnlyWhileBlocking(t *testing.T) {
	imageRules(t)
	tm := newModule(t, `{"mode": "observe"}`)
	tm.HAProxyDir = t.TempDir()
	var reloads atomic.Int32
	tm.ReloadHAProxy = func() error { reloads.Add(1); return nil }
	apply := func(doc string, want int32) {
		t.Helper()
		if _, errs, _, err := tm.ApplyTrial([]byte(doc), 0); err != nil {
			t.Fatalf("%s: %v %v", doc, errs, err)
		}
		reloadsAsked(t, &reloads, want, doc)
	}
	denied := func() bool { return strings.Contains(haproxyMap(t, tm.Manager, AIBotsMap), "gptbot 1\n") }
	scored := func() bool { return strings.Contains(haproxyMap(t, tm.Manager, AgentsMap), "gptbot 1\n") }

	if denied() {
		t.Fatal("a node that starts observing denies the AI crawlers")
	}
	apply(`{"mode": "block"}`, 1)
	if !denied() || scored() {
		t.Error("block mode: the AI crawlers aren't in their map")
	}
	apply(`{"mode": "observe"}`, 2)
	if denied() {
		t.Error("observe mode denies the AI crawlers")
	}
	// Nothing HAProxy loaded changes between observing and off.
	apply(``, 2)
	if denied() {
		t.Error("the module off denies the AI crawlers")
	}
	// Scored like scanners: in the scanners' map, in every mode.
	apply(`{"mode": "observe", "detection": {"rules": {"ai_bots": "score"}}}`, 3)
	if denied() || !scored() {
		t.Error("ai_bots score, observing: the crawlers aren't scored")
	}
	apply(`{"mode": "block", "detection": {"rules": {"ai_bots": "score"}}}`, 3)
	if denied() || !scored() {
		t.Error("ai_bots score, blocking: the crawlers aren't scored")
	}
	// Left alone: in no map, in every mode.
	apply(`{"mode": "block", "detection": {"rules": {"ai_bots": "allow"}}}`, 4)
	if denied() || scored() {
		t.Error("ai_bots allow, blocking: the crawlers are in a map")
	}
	apply(`{"mode": "observe", "detection": {"rules": {"ai_bots": "allow"}}}`, 4)
	if denied() || scored() {
		t.Error("ai_bots allow, observing: the crawlers are in a map")
	}
	// The probes' rules are the same in every mode.
	if paths := haproxyMap(t, tm.Manager, PathsMap); !strings.Contains(paths, "/.env 5\n") {
		t.Errorf("the paths' map while observing:\n%s", paths)
	}
}

// A rescue volume keeps the module's rules out for a boot: nothing is
// refused then, the AI crawlers neither - until its window has closed.
func TestAICrawlersWhileSkipped(t *testing.T) {
	imageRules(t)
	newModule(t, `{"mode": "block"}`)
	skipped := New()
	skipped.Skip = "the rescue volume says skip"
	skipped.ApplyNFT = func(string) error { return nil }
	skipped.HAProxyDir = t.TempDir()
	var reloads atomic.Int32
	skipped.ReloadHAProxy = func() error { reloads.Add(1); return nil }
	if err := skipped.Boot(); err != nil {
		t.Fatal(err)
	}
	if ai := haproxyMap(t, skipped, AIBotsMap); strings.Contains(ai, "gptbot") {
		t.Errorf("a skipped boot denies the AI crawlers:\n%s", ai)
	}
	if err := skipped.Unskip(); err != nil {
		t.Fatal(err)
	}
	reloadsAsked(t, &reloads, 1, "after the window")
	if ai := haproxyMap(t, skipped, AIBotsMap); !strings.Contains(ai, "gptbot 1\n") {
		t.Errorf("after the window, in block mode:\n%s", ai)
	}
}

// The firewall asks for the module's table while it holds its own lock -
// the one every apply of the manager waits for. Reserved must never wait
// for the manager's: a ruleset applied while a decision is being made
// would never return.
func TestReservedNeverWaitsForTheManager(t *testing.T) {
	tm := newModule(t, `{"mode": "block"}`)
	if _, err := tm.Decide(DecideRequest{Targets: []string{"198.41.0.4"}, Action: ActionBlock}); err != nil {
		t.Fatal(err)
	}
	tm.mu.Lock()
	done := make(chan string, 1)
	go func() { done <- tm.Reserved() }()
	select {
	case doc := <-done:
		if !strings.Contains(doc, "table inet janus_security {") || !strings.Contains(doc, "198.41.0.4") {
			t.Errorf("Reserved:\n%s", doc)
		}
	case <-time.After(2 * time.Second):
		t.Error("Reserved waits for the manager's lock")
	}
	tm.mu.Unlock()
}

// What the kernel counts where a refusal would have been is a refusal
// only when one was made: not in observe mode, and not for a list that
// only observes.
func TestStatusCountsOnlyRefusals(t *testing.T) {
	tm := newModule(t, "")
	tm.ListNFT = func(what ...string) ([]byte, error) {
		if what[0] != "counters" {
			return nil, nil // a set of single addresses: none here
		}
		return []byte(`{"nftables": [
		 {"counter": {"family": "inet", "name": "decisions", "table": "janus_security", "packets": 12}},
		 {"counter": {"family": "inet", "name": "observed", "table": "janus_security", "packets": 19}},
		 {"counter": {"family": "inet", "name": "l_refusing", "table": "janus_security", "packets": 40}},
		 {"counter": {"family": "inet", "name": "l_watching", "table": "janus_security", "packets": 7}}]}`), nil
	}
	lists := `"lists": [{"name": "refusing", "url": "https://x.example/a"}, {"name": "watching", "url": "https://x.example/b", "action": "observe"}]`
	apply := func(mode string) Status {
		t.Helper()
		if _, errs, _, err := tm.ApplyTrial([]byte(`{"mode": "`+mode+`", `+lists+`}`), 0); err != nil || len(errs) > 0 {
			t.Fatalf("apply %s: %v %v", mode, errs, err)
		}
		// Counted again: the table was made anew.
		tm.now = tm.now.Add(time.Minute)
		return tm.Status()
	}
	// Observing: the kernel counted, nothing was refused.
	st := apply("observe")
	if st.RefusedByDecisions != 0 || st.RefusedByLists != 0 || st.Counters.Observed != 19 || st.Counters.Decisions != 12 {
		t.Errorf("observe mode: refused %d by decisions, %d by lists, observed %d", st.RefusedByDecisions, st.RefusedByLists, st.Counters.Observed)
	}
	// Each list's matches are still its own.
	for _, l := range st.Lists {
		if want := map[string]uint64{"refusing": 40, "watching": 7}[l.List.Name]; l.Hits != want {
			t.Errorf("list %s matched %d, want %d", l.List.Name, l.Hits, want)
		}
	}
	// Blocking: decisions refuse, and the list that refuses; the one that
	// only observes doesn't.
	st = apply("block")
	if st.RefusedByDecisions != 12 || st.RefusedByLists != 40 {
		t.Errorf("block mode: refused %d by decisions, %d by lists", st.RefusedByDecisions, st.RefusedByLists)
	}
}
