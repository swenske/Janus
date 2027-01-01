package waf

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/swenske/Janus/internal/extensions"
	"github.com/swenske/Janus/internal/modcfg"
)

func TestParsePolicy(t *testing.T) {
	p, errs := Parse([]byte(`{
		"inspect": {"paths": ["/login", "/admin/", "/login"], "methods": ["post", "PUT"]},
		"exclude": [942100, 920350, 942100],
		"directives": ["SecRule REQUEST_URI \"@beginsWith /private\" \"id:1000001,phase:1,deny,status:403\""]
	}`))
	if len(errs) > 0 {
		t.Fatalf("a valid policy: %v", errs)
	}
	if p.Mode != ModeDetect {
		t.Errorf("a policy that names no mode: %q, want detect - a new policy never refuses by surprise", p.Mode)
	}
	if !slices.Equal(p.Inspect.Paths, []string{"/admin/", "/login"}) || !slices.Equal(p.Inspect.Methods, []string{"POST", "PUT"}) {
		t.Errorf("inspect = %+v", p.Inspect)
	}
	if !slices.Equal(p.Exclude, []int{920350, 942100}) {
		t.Errorf("exclude = %v", p.Exclude)
	}
	if p.ParanoiaOr() != 1 || p.ThresholdOr() != 5 || p.OnErrorOr() != OnErrorPass || p.Everything() {
		t.Errorf("defaults: %d %d %s, everything %v", p.ParanoiaOr(), p.ThresholdOr(), p.OnErrorOr(), p.Everything())
	}
	// Written back as the node writes it, it reads the same.
	again, errs := Parse(p.Canonical())
	if len(errs) > 0 || string(again.Canonical()) != string(p.Canonical()) {
		t.Errorf("canonical form isn't stable: %v\n%s", errs, p.Canonical())
	}
	if e, _ := Parse([]byte(`{"mode": "block", "inspect": {}}`)); e == nil || !e.Everything() || e.Inspect != nil {
		t.Errorf("an empty inspect: %+v", e)
	}
	var none *Policy
	if none.ModeOr() != ModeOff || none.OnErrorOr() != OnErrorPass || none.ParanoiaOr() != 1 {
		t.Error("no policy isn't off with the defaults")
	}

	for doc, want := range map[string]string{
		`{"mode": "on"}`:                                         `mode "on"`,
		`{"paranoia": 5}`:                                        "paranoia 5",
		`{"threshold": -1}`:                                      "threshold -1",
		`{"on_error": "drop"}`:                                   `on_error "drop"`,
		`{"inspect": {"paths": ["login"]}}`:                      `path "login"`,
		`{"inspect": {"paths": ["/a b"]}}`:                       `path "/a b"`,
		`{"inspect": {"paths": ["/a\"}"]}}`:                      "path",
		`{"inspect": {"methods": ["GET /"]}}`:                    `method "GET /"`,
		`{"exclude": [0]}`:                                       "isn't a rule's number",
		`{"directives": [""]}`:                                   "line 1 is empty",
		`{"directives": ["SecRuleEngine Off"]}`:                  "the node sets that itself",
		`{"directives": ["  include /etc/shadow"]}`:              "the node sets that itself",
		`{"directives": ["SecAuditLog /tmp/x"]}`:                 "the node sets that itself",
		`{"directives": ["SecRule A \"b\"\nSecRuleEngine Off"]}`: "control character",
		`{"mode": "block", "extra": 1}`:                          "unknown field",
		`{"mode": "block"} {}`:                                   "something follows",
	} {
		if _, errs := Parse([]byte(doc)); len(errs) == 0 || !strings.Contains(strings.Join(errs, "; "), want) {
			t.Errorf("%s: %v, want a complaint about %q", doc, errs, want)
		}
	}
	if _, err := Load([]byte(`{"mode": "block", "later": 1}`)); err != nil {
		t.Errorf("a saved policy with a key a later release added: %v", err)
	}
}

func TestRender(t *testing.T) {
	p, errs := Parse([]byte(`{"mode": "block", "paranoia": 2, "threshold": 10, "on_error": "deny",
		"inspect": {"paths": ["/login", "/admin/"], "methods": ["POST"]},
		"exclude": [920350], "directives": ["SecRule ARGS \"@contains <x>\" \"id:1000001,phase:2,deny\""]}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	d := Directives(p)
	for _, want := range []string{
		"Include @coraza.conf-recommended\n", "Include @owasp_crs/*.conf\n",
		"setvar:tx.blocking_paranoia_level=2\"", "setvar:tx.inbound_anomaly_score_threshold=10\"",
		"SecRuleRemoveById 920350\n", `SecRule ARGS "@contains <x>" "id:1000001,phase:2,deny"` + "\n",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("the directives lack %q:\n%s", want, d)
		}
	}
	// The mode is the last word, after the policy's own rules.
	if !strings.HasSuffix(d, "\"\nSecRuleEngine On\n") {
		t.Errorf("the directives' end:\n%s", d)
	}
	p.Mode = ModeDetect
	if d := Directives(p); !strings.HasSuffix(d, "SecRuleEngine DetectionOnly\n") {
		t.Errorf("detect: %s", d)
	}
	p.Mode = ModeBlock
	cfg := string(EngineConfig(p))
	if !strings.Contains(cfg, `"bind": "127.0.0.1:10058"`) || !strings.Contains(cfg, `"log_file": "/dev/stdout"`) || !strings.Contains(cfg, `@contains <x>`) {
		t.Errorf("the engine's configuration:\n%s", cfg)
	}

	spoe := SPOEConfig(p)
	for _, want := range []string{
		"[coraza]\n", "    use-backend janus_waf\n", "    option      var-prefix      coraza\n", "    option      dontlog-normal\n",
		"    acl waf_path path_beg /admin/ /login\n", "    acl waf_method method POST\n",
		"    event on-frontend-http-request if waf_path waf_method\n",
		" args app=str(janus) src-ip=src src-port=src_port dst-ip=dst dst-port=dst_port method=method path=path query=query version=req.ver headers=req.hdrs body=req.body exportRuleIDs=bool(false)\n",
	} {
		if !strings.Contains(spoe, want) {
			t.Errorf("the SPOE file lacks %q:\n%s", want, spoe)
		}
	}
	everything := &Policy{Mode: ModeBlock}
	if s := SPOEConfig(everything); !strings.HasSuffix(s, "    event on-frontend-http-request\n") || strings.Contains(s, "acl ") {
		t.Errorf("every request:\n%s", s)
	}
	for _, off := range []*Policy{nil, {Mode: ModeOff, Inspect: &Inspect{Paths: []string{"/x"}}}} {
		if s := SPOEConfig(off); !strings.HasSuffix(s, "    acl waf_off always_false\n    event on-frontend-http-request if waf_off\n") {
			t.Errorf("off sends something:\n%s", s)
		}
	}

	hap := HAProxyConfig(p)
	for _, want := range []string{
		"global\n    set-var proc.janus_waf_closed int(1)\n    set-var proc.janus_waf_refused int(0)\n    set-var proc.janus_waf_unjudged int(0)\n",
		"defaults janus_waf_defaults\n    mode tcp\n",
		"backend janus_waf from janus_waf_defaults\n    option spop-check\n    server waf 127.0.0.1:10058 check inter 1s fall 1 rise 1\n",
	} {
		if !strings.Contains(hap, want) {
			t.Errorf("HAProxy's file lacks %q:\n%s", want, hap)
		}
	}
	if s := HAProxyConfig(nil); !strings.Contains(s, ClosedVar+" int(0)") {
		t.Errorf("no policy refuses on error:\n%s", s)
	}
	if s := HAProxyConfig(&Policy{Mode: ModeOff, OnError: OnErrorDeny}); !strings.Contains(s, ClosedVar+" int(0)") {
		t.Errorf("an off policy refuses on error:\n%s", s)
	}
}

func TestFrontends(t *testing.T) {
	cfg := `
global
    log stdout format raw local0
defaults
    mode http
frontend web
    bind :80
    filter spoe engine coraza config /etc/haproxy/janus-waf.spoe   # the waf
frontend plain
    bind :8080
frontend other-filter
    filter spoe engine mine config /etc/haproxy/files/mine.spoe
listen through
    mode tcp
    bind :6690
defaults
    timeout client 1m
frontend tcp-by-default
    bind :25
listen api
    mode http
    bind :8443
    filter spoe engine coraza config "/etc/haproxy/janus-waf.spoe"
backend app
    server a 192.0.2.10:80
`
	protected, unprotected := Frontends(cfg)
	// A quoted path is another spelling of the same file.
	if !slices.Equal(protected, []string{"web", "api"}) {
		t.Errorf("protected = %v", protected)
	}
	if !slices.Contains(unprotected, "plain") || !slices.Contains(unprotected, "other-filter") || slices.Contains(unprotected, "through") || slices.Contains(unprotected, "tcp-by-default") {
		t.Errorf("unprotected = %v", unprotected)
	}
}

// fakeServices is janusd's supervisor as the Manager uses it.
type fakeServices struct {
	state string
	calls []string
}

func (f *fakeServices) Signal(id string, sig syscall.Signal) error {
	f.calls = append(f.calls, "signal "+id+" "+sig.String())
	return nil
}
func (f *fakeServices) StartService(id string) error {
	f.calls = append(f.calls, "start "+id)
	f.state = "running"
	return nil
}
func (f *fakeServices) StopService(id string) error {
	f.calls = append(f.calls, "stop "+id)
	f.state = "stopped"
	return nil
}
func (f *fakeServices) State(id string) (extensions.ServiceState, error) {
	return extensions.ServiceState{ID: id, State: f.state}, nil
}

// fakeEngine stands for coraza-spoa: it validates like the real one - a
// directive it doesn't know is refused, in a JSON line -, and says its
// version.
const fakeEngine = `#!/bin/sh
if [ "$1" = "-version" ]; then
  printf 'version\tv0.9.2\ngo\tgo1.27.5\ndep\tgithub.com/corazawaf/coraza-coreruleset/crs/v4\tv4.32.0\th1:x=\n'
  exit 0
fi
if grep -q "SecBogus" "$2"; then
  echo '{"level":"debug","app":"janus","message":"configured as default application"}'
  echo '{"level":"fatal","error":"initializing application \"janus\": invalid WAF config from string: unknown directive \"secbogus\"","message":"Failed creating applications"}'
  exit 1
fi
echo '{"level":"info","message":"Configuration file is valid"}'
`

func newManager(t *testing.T) (*Manager, *fakeServices, *int) {
	t.Helper()
	oldBinary, oldRun, oldDir := Binary, RunDir, modcfg.Dir
	t.Cleanup(func() { Binary, RunDir, modcfg.Dir = oldBinary, oldRun, oldDir })
	dir := t.TempDir()
	Binary, RunDir, modcfg.Dir = filepath.Join(dir, "coraza-spoa"), filepath.Join(dir, "run"), filepath.Join(dir, "state")
	if err := os.WriteFile(Binary, []byte(fakeEngine), 0o755); err != nil {
		t.Fatal(err)
	}
	svc := &fakeServices{state: "waiting"}
	m := New()
	m.Services = svc
	m.HAProxyDir = filepath.Join(dir, "haproxy")
	m.HAProxyConfig = func() string {
		return "defaults\n    mode http\nfrontend web\n    " + strings.ReplaceAll(FrontendLines("/etc/haproxy"), "\n", "\n    ") + "\nfrontend plain\n    bind :8080\n"
	}
	reloads := 0
	m.ReloadHAProxy = func() error {
		reloads++
		m.HAProxyFiles() // as HAProxy's manager asks before it starts one
		return nil
	}
	m.ShowStat = func() ([]byte, error) {
		return []byte("# pxname,svname,status,type,check_status,\nweb,FRONTEND,OPEN,0,,\njanus_waf,waf,UP,2,L7OK,\njanus_waf,BACKEND,UP,1,,\n"), nil
	}
	return m, svc, &reloads
}

func TestManager(t *testing.T) {
	m, svc, reloads := newManager(t)
	if err := m.Boot(); err != nil {
		t.Fatal(err)
	}
	st, err := m.Status()
	if err != nil || st.Mode != ModeOff || st.Configured || st.EngineVersion != "v0.9.2" || st.RulesVersion != "4.32.0" {
		t.Fatalf("before any policy: %+v %v", st, err)
	}
	if !slices.Equal(st.Protected, []string{"web"}) || !slices.Equal(st.Unprotected, []string{"plain"}) {
		t.Errorf("frontends: %v / %v", st.Protected, st.Unprotected)
	}
	// Before any policy HAProxy has its files, and sends nothing.
	if f := m.HAProxyFiles(); f != filepath.Join(m.HAProxyDir, ConfigFile) {
		t.Fatalf("HAProxyFiles = %q", f)
	}
	spoe, _ := os.ReadFile(filepath.Join(m.HAProxyDir, SPOEFile))
	if !strings.Contains(string(spoe), "if waf_off") {
		t.Errorf("the SPOE file before any policy:\n%s", spoe)
	}

	// A policy with a rule the engine can't read: refused in its words,
	// nothing saved.
	errs, _, err := m.Apply([]byte(`{"mode": "block", "directives": ["SecBogus on"]}`), "alice")
	if !errors.Is(err, ErrInvalid) || len(errs) != 1 || errs[0] != `the engine refuses the rules: unknown directive "secbogus"` {
		t.Fatalf("a rule the engine refuses: %v %v", errs, err)
	}
	if _, isDefault, _ := m.Policy(); !isDefault {
		t.Error("a refused policy was saved")
	}
	if errs, _, err := m.Check([]byte(`{"mode": "blok"}`)); !errors.Is(err, ErrInvalid) || len(errs) != 1 {
		t.Errorf("Check of a wrong mode: %v %v", errs, err)
	}

	// Block, on two paths: saved, the engine given its file - the service
	// was waiting for it -, HAProxy reloaded with what to send.
	_, warnings, err := m.Apply([]byte(`{"mode": "block", "inspect": {"paths": ["/login"]}}`), "alice")
	if err != nil || len(warnings) != 0 {
		t.Fatalf("Apply: %v, warnings %v", err, warnings)
	}
	run, err := os.ReadFile(filepath.Join(RunDir, runFile))
	if err != nil || !strings.Contains(string(run), "SecRuleEngine On") {
		t.Fatalf("the engine's file: %v\n%s", err, run)
	}
	spoe, _ = os.ReadFile(filepath.Join(m.HAProxyDir, SPOEFile))
	if *reloads != 1 || !strings.Contains(string(spoe), "acl waf_path path_beg /login\n") {
		t.Errorf("%d reload(s), the SPOE file:\n%s", *reloads, spoe)
	}
	if st, _ := m.Status(); st.Mode != ModeBlock || !st.Configured || st.Reached != "up" || st.Inspected != "requests under /login" || st.OnError != OnErrorPass {
		t.Errorf("status: %+v", st)
	}
	// Before its first check of the engine, HAProxy doesn't know.
	m.ShowStat = func() ([]byte, error) {
		return []byte("# pxname,svname,status,type,check_status,\njanus_waf,waf,UP,2,INI,\n"), nil
	}
	if st, _ := m.Status(); st.Reached != "" {
		t.Errorf("reached before the first check: %q", st.Reached)
	}
	m.ShowStat = func() ([]byte, error) {
		return []byte("# pxname,svname,status,type,check_status,\njanus_waf,waf,DOWN,2,L4CON,\n"), nil
	}
	if st, _ := m.Status(); st.Reached != "down" {
		t.Errorf("reached with the engine gone: %q", st.Reached)
	}
	// The same policy again: nothing to reload; the engine, running now,
	// is told to read its file.
	svc.state = "running"
	if _, _, err := m.Apply([]byte(`{"mode": "block", "inspect": {"paths": ["/login"]}}`), "alice"); err != nil || *reloads != 1 {
		t.Errorf("the same policy: %v, %d reloads", err, *reloads)
	}
	if !slices.Contains(svc.calls, "signal waf hangup") {
		t.Errorf("the running engine wasn't told: %v", svc.calls)
	}
	// Only the rules change: the engine reads them, HAProxy has nothing
	// new to read.
	if _, _, err := m.Apply([]byte(`{"mode": "block", "inspect": {"paths": ["/login"]}, "exclude": [920350]}`), "alice"); err != nil || *reloads != 1 {
		t.Errorf("an excluded rule: %v, %d reloads", err, *reloads)
	}
	// Every request: said, and HAProxy reloaded.
	_, warnings, err = m.Apply([]byte(`{"mode": "detect", "on_error": "deny"}`), "alice")
	if err != nil || *reloads != 2 || len(warnings) != 1 || !strings.Contains(warnings[0], "every request") {
		t.Errorf("every request: %v, %d reloads, warnings %v", err, *reloads, warnings)
	}
	hap, _ := os.ReadFile(filepath.Join(m.HAProxyDir, ConfigFile))
	if !strings.Contains(string(hap), "proc.janus_waf_closed int(1)") {
		t.Errorf("on_error deny:\n%s", hap)
	}

	// A restart of janusd finds the policy.
	again := New()
	again.Services = svc
	again.HAProxyDir = m.HAProxyDir
	if err := again.Boot(); err != nil {
		t.Fatal(err)
	}
	if st, _ := again.Status(); st.Mode != ModeDetect || st.OnError != OnErrorDeny {
		t.Errorf("after a restart: %+v", st)
	}

	// Off: kept, nothing sent, the engine stopped and without its file.
	svc.calls = nil
	if _, _, err := m.Apply([]byte(`{"mode": "off"}`), "alice"); err != nil || *reloads != 3 {
		t.Fatalf("off: %v, %d reloads", err, *reloads)
	}
	if _, err := os.Stat(filepath.Join(RunDir, runFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the engine keeps its file with the policy off: %v", err)
	}
	if !slices.Equal(svc.calls, []string{"stop waf"}) {
		t.Errorf("off: %v", svc.calls)
	}
	if doc, isDefault, _ := m.Policy(); isDefault || !strings.Contains(string(doc), `"mode": "off"`) {
		t.Errorf("an off policy isn't kept: %s", doc)
	}
	off := New()
	off.Services = svc
	off.HAProxyDir = m.HAProxyDir
	if err := off.Boot(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(RunDir, runFile)); !errors.Is(err, os.ErrNotExist) {
		t.Error("a restart gave the engine a file for a policy that is off")
	}

	// Removed: no policy at all.
	if _, _, err := m.Apply(nil, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, isDefault, _ := m.Policy(); !isDefault {
		t.Error("the policy is still saved")
	}
	if st, _ := m.Status(); st.Mode != ModeOff || st.Configured {
		t.Errorf("after the removal: %+v", st)
	}
}

func TestNotAvailable(t *testing.T) {
	oldBinary := Binary
	defer func() { Binary = oldBinary }()
	Binary = filepath.Join(t.TempDir(), "none")
	m := New()
	if m.Available() || m.HAProxyFiles() != "" {
		t.Error("available without its binary")
	}
	if _, _, err := m.Apply([]byte(`{}`), "x"); !errors.Is(err, ErrNotAvailable) {
		t.Errorf("Apply: %v", err)
	}
	if _, err := m.Status(); !errors.Is(err, ErrNotAvailable) {
		t.Errorf("Status: %v", err)
	}
	if err := m.Boot(); err != nil {
		t.Errorf("Boot: %v", err)
	}
}

// The examples the docs show (examples/waf): the policy is one the node
// takes, written as it writes it; the lines of each frontend marked "waf"
// are the ones the node gives (janusctl haproxy waf lines).
func TestExamples(t *testing.T) {
	doc, err := os.ReadFile("../../examples/waf/policy.json")
	if err != nil {
		t.Fatal(err)
	}
	p, errs := Parse(doc)
	if len(errs) > 0 {
		t.Fatalf("examples/waf/policy.json: %v", errs)
	}
	if string(p.Canonical()) != string(doc) {
		t.Errorf("examples/waf/policy.json isn't written as the node writes a policy:\n%s", p.Canonical())
	}
	raw, err := os.ReadFile("../../examples/waf/haproxy.cfg")
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(raw)
	protected, unprotected, outdated := frontends(cfg)
	if !slices.Equal(protected, []string{"web", "scored"}) || len(unprotected) != 0 || len(outdated) != 0 {
		t.Errorf("examples/waf/haproxy.cfg: protected %v, unprotected %v, with lines that don't count %v", protected, unprotected, outdated)
	}
	want := FrontendLines("/etc/haproxy")
	for _, name := range []string{"web", "scored"} {
		if got := wafLines(cfg, name); got != want {
			t.Errorf("frontend %s's waf lines aren't the node's:\n%s\nwant:\n%s", name, got, want)
		}
	}
}

// wafLines are a frontend's lines from its "# waf" comment to the line
// that sends to a backend, without their indentation.
func wafLines(cfg, frontend string) string {
	var out []string
	inside, marked := false, false
	for _, line := range strings.Split(cfg, "\n") {
		if line != "" && line[0] != ' ' && line[0] != '\t' {
			inside, marked = strings.TrimSpace(line) == "frontend "+frontend, false
			continue
		}
		text := strings.TrimSpace(line)
		if !inside || text == "" {
			continue
		}
		if strings.HasPrefix(text, "# waf") {
			marked = true
		} else if strings.HasPrefix(text, "default_backend") || strings.HasPrefix(text, "use_backend") {
			marked = false
		}
		if marked {
			out = append(out, text)
		}
	}
	return strings.Join(out, "\n")
}

// A frontend with an earlier release's lines is protected, and counts
// nothing: it is named, and a policy's check says so.
func TestOutdatedLines(t *testing.T) {
	cfg := "defaults\n    mode http\nfrontend old\n    bind :80\n    filter spoe engine coraza config /etc/haproxy/janus-waf.spoe\n" +
		"    http-request deny deny_status 403 if { var(txn.coraza.action) -m str deny }\n" +
		"frontend new\n    bind :81\n    " + strings.ReplaceAll(FrontendLines("/etc/haproxy"), "\n", "\n    ") + "\n"
	protected, _, outdated := frontends(cfg)
	if !slices.Equal(protected, []string{"old", "new"}) || !slices.Equal(outdated, []string{"old"}) {
		t.Fatalf("protected %v, outdated %v", protected, outdated)
	}
	m := New()
	m.HAProxyConfig = func() string { return cfg }
	p, errs := Parse([]byte(`{"mode": "block", "inspect": {"paths": ["/login"]}}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if w := strings.Join(m.warnings(p), "\n"); !strings.Contains(w, "old has the waf's lines of an earlier release") || !strings.Contains(w, "janusctl haproxy waf lines") {
		t.Errorf("warnings: %q", w)
	}
	if w := OutdatedWarning([]string{"a", "b"}); !strings.HasPrefix(w, "a, b have ") {
		t.Errorf("two of them: %q", w)
	}
}
