package waf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// What janusd writes from a policy: the engine's configuration, and the
// two files HAProxy reads. Tried as they are behind HAProxy 3.0, 3.2 and
// 3.4 before any of this was written.

// Names shared by what janusd writes and what a frontend's lines say.
const (
	// Listen is where the engine answers HAProxy: the loopback. HAProxy
	// runs in a chroot and reaches no Unix socket outside it.
	Listen = "127.0.0.1:10058"
	// Backend is the HAProxy backend that reaches the engine.
	Backend = "janus_waf"
	// Engine is the SPOE engine's name in a frontend's filter line, and
	// the prefix of the variables it sets (txn.coraza.action...).
	Engine = "coraza"
	// ClosedVar is the process variable a frontend's line reads to know
	// whether a request the engine didn't judge is refused.
	ClosedVar = "proc.janus_waf_closed"
	// RefusedVar and UnjudgedVar are counted by a frontend's lines, in
	// HAProxy itself: the requests it refused on the engine's verdict,
	// and those the engine didn't judge - it was down, or answered too
	// late. Only HAProxy knows either: the engine logs a verdict whether
	// HAProxy still waited for it or not.
	RefusedVar  = "proc.janus_waf_refused"
	UnjudgedVar = "proc.janus_waf_unjudged"
	// app is the one application the engine is given.
	app = "janus"
)

// engineConfig is coraza-spoa's configuration file.
type engineConfig struct {
	Bind               string      `json:"bind"`
	LogLevel           string      `json:"log_level"`
	LogFile            string      `json:"log_file"`
	LogFormat          string      `json:"log_format"`
	DefaultApplication string      `json:"default_application"`
	Applications       []engineApp `json:"applications"`
}

type engineApp struct {
	Name             string `json:"name"`
	Directives       string `json:"directives"`
	ResponseCheck    bool   `json:"response_check"`
	TransactionTTLMS int    `json:"transaction_ttl_ms"`
	LogLevel         string `json:"log_level"`
	LogFile          string `json:"log_file"`
	LogFormat        string `json:"log_format"`
}

// Directives are the engine's rules for p, in its language: Coraza's
// recommended settings, the Core Rule Set at the policy's paranoia level
// and threshold, the rules taken out, the policy's own, and last whether
// a match refuses.
func Directives(p *Policy) string {
	var b strings.Builder
	b.WriteString("Include @coraza.conf-recommended\n")
	b.WriteString("Include @crs-setup.conf.example\n")
	fmt.Fprintf(&b, "SecAction \"id:900000,phase:1,pass,t:none,nolog,setvar:tx.blocking_paranoia_level=%d\"\n", p.ParanoiaOr())
	fmt.Fprintf(&b, "SecAction \"id:900110,phase:1,pass,t:none,nolog,setvar:tx.inbound_anomaly_score_threshold=%d\"\n", p.ThresholdOr())
	b.WriteString("Include @owasp_crs/*.conf\n")
	if len(p.Exclude) > 0 {
		b.WriteString("SecRuleRemoveById")
		for _, id := range p.Exclude {
			b.WriteString(" " + strconv.Itoa(id))
		}
		b.WriteString("\n")
	}
	for _, d := range p.Directives {
		b.WriteString(d + "\n")
	}
	if p.ModeOr() == ModeBlock {
		b.WriteString("SecRuleEngine On\n")
	} else {
		b.WriteString("SecRuleEngine DetectionOnly\n")
	}
	return b.String()
}

// EngineConfig is the file the engine reads for p. It is JSON: the engine
// reads YAML, which JSON is, and no rule of an operator's can then be
// anything but text in it.
func EngineConfig(p *Policy) []byte {
	cfg := engineConfig{
		Bind: Listen, LogLevel: "info", LogFile: "/dev/stdout", LogFormat: "json",
		DefaultApplication: app,
		Applications: []engineApp{{
			Name: app, Directives: Directives(p), TransactionTTLMS: 60000,
			LogLevel: "info", LogFile: "/dev/stdout", LogFormat: "json",
		}},
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(cfg)
	return b.Bytes()
}

const generated = "# Written by janusd for the waf extension - never edited by hand, it is\n# written again at every start and check of HAProxy. A frontend uses it\n# with the lines of docs/guide/waf-extension.md.\n"

// SPOEConfig is the file a frontend's filter line names: which requests
// HAProxy sends to the engine, and how. Nothing is sent while the policy
// is off, or there is none.
func SPOEConfig(p *Policy) string {
	var b strings.Builder
	b.WriteString(generated)
	fmt.Fprintf(&b, "[%s]\n", Engine)
	b.WriteString("spoe-agent janus-waf\n")
	b.WriteString("    messages    coraza-req\n")
	fmt.Fprintf(&b, "    option      var-prefix      %s\n", Engine)
	b.WriteString("    option      set-on-error    error\n")
	b.WriteString("    timeout     hello           2s\n")
	b.WriteString("    timeout     idle            2m\n")
	b.WriteString("    timeout     processing      500ms\n")
	fmt.Fprintf(&b, "    use-backend %s\n", Backend)
	// Only the exchanges that fail are logged: one line a judged request
	// would double HAProxy's log for nothing the engine's own doesn't say.
	b.WriteString("    log         global\n")
	b.WriteString("    option      dontlog-normal\n\n")
	b.WriteString("spoe-message coraza-req\n")
	// The engine wants its arguments in this order.
	fmt.Fprintf(&b, "    args app=str(%s) src-ip=src src-port=src_port dst-ip=dst dst-port=dst_port method=method path=path query=query version=req.ver headers=req.hdrs body=req.body exportRuleIDs=bool(false)\n", app)
	if p.ModeOr() == ModeOff {
		b.WriteString("    acl waf_off always_false\n")
		b.WriteString("    event on-frontend-http-request if waf_off\n")
		return b.String()
	}
	var cond []string
	if in := p.Inspect; in != nil {
		if len(in.Paths) > 0 {
			b.WriteString("    acl waf_path path_beg " + strings.Join(in.Paths, " ") + "\n")
			cond = append(cond, "waf_path")
		}
		if len(in.Methods) > 0 {
			b.WriteString("    acl waf_method method " + strings.Join(in.Methods, " ") + "\n")
			cond = append(cond, "waf_method")
		}
	}
	b.WriteString("    event on-frontend-http-request")
	if len(cond) > 0 {
		b.WriteString(" if " + strings.Join(cond, " "))
	}
	b.WriteString("\n")
	return b.String()
}

// HAProxyConfig is janusd's configuration file for HAProxy: the backend
// that reaches the engine - with settings of its own, whatever the
// configuration's defaults are -, and the variable that says whether a
// request the engine didn't judge is refused.
func HAProxyConfig(p *Policy) string {
	closed := 0
	if p.ModeOr() != ModeOff && p.OnErrorOr() == OnErrorDeny {
		closed = 1
	}
	var b strings.Builder
	b.WriteString(generated)
	b.WriteString("global\n")
	fmt.Fprintf(&b, "    set-var %s int(%d)\n", ClosedVar, closed)
	// The frontends' counters start with each HAProxy: janusd adds them
	// up across reloads.
	fmt.Fprintf(&b, "    set-var %s int(0)\n", RefusedVar)
	fmt.Fprintf(&b, "    set-var %s int(0)\n\n", UnjudgedVar)
	// Named, and not as the backend: nothing else inherits it, and
	// HAProxy 3.3 refuses a defaults section named as a proxy.
	b.WriteString("defaults janus_waf_defaults\n")
	b.WriteString("    mode tcp\n")
	b.WriteString("    timeout connect 1s\n")
	b.WriteString("    timeout server 2m\n\n")
	fmt.Fprintf(&b, "backend %s from janus_waf_defaults\n", Backend)
	b.WriteString("    option spop-check\n")
	// Down at the first check that fails: a request is then let through,
	// or refused, at once - not after the engine's timeout.
	fmt.Fprintf(&b, "    server waf %s check inter 1s fall 1 rise 1\n", Listen)
	return b.String()
}

// FrontendLines are the lines a frontend takes to be protected, as the
// guide shows them (examples/waf/haproxy.cfg holds the same, by test).
func FrontendLines(haproxyDir string) string {
	return "# waf: the requests the policy names are judged before they go on\n" +
		"# (their bodies too, up to what HAProxy buffers).\n" +
		"option http-buffer-request\n" +
		fmt.Sprintf("filter spoe engine %s config %s/%s\n", Engine, haproxyDir, SPOEFile) +
		"# waf: counted - what is refused on the engine's verdict, and what the\n" +
		"# engine didn't judge in time.\n" +
		fmt.Sprintf("http-request set-var(%s) var(%s),add(1) if { var(txn.%s.action) -m str deny }\n", RefusedVar, RefusedVar, Engine) +
		fmt.Sprintf("http-request set-var(%s) var(%s),add(1) if { var(txn.%s.error) -m int gt 0 }\n", UnjudgedVar, UnjudgedVar, Engine) +
		fmt.Sprintf("http-request deny deny_status 403 if { var(txn.%s.action) -m str deny }\n", Engine) +
		"# waf: a request the engine couldn't judge is refused when the policy\n" +
		"# says so (on_error).\n" +
		fmt.Sprintf("http-request deny deny_status 503 if { var(txn.%s.error) -m int gt 0 } { var(%s) -m int gt 0 }", Engine, ClosedVar)
}
