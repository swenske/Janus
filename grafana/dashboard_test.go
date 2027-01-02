package grafana

import (
	"bytes"
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// janus-nodes.json, the Grafana dashboard of the Janus exporter
// (docs/metrics.md), is built here - and janus-clusters.json, the
// clusters' (clusters_test.go) -, so that a change is a reviewable diff
// of this file and the tests below hold it to what janusd exports:
//
//	go test ./grafana -run TestDashboard -update
//
// It is Grafana's classic JSON model, checked on Grafana 11.6, 12.0 and
// 13.0. Its queries are PromQL that promtool parses (hack/examples-check.sh).

var update = flag.Bool("update", false, "rewrite janus-nodes.json and janus-clusters.json")

const dashboardFile = "janus-nodes.json"

type obj = map[string]any

const docs = "https://janus.sw-servers.net/docs/"

var ds = obj{"type": "prometheus", "uid": "${datasource}"}

// sel selects the nodes the dashboard's variables chose.
const sel = `job="$job", instance=~"$instance"`

var up = "up{" + sel + "}"

// Node names in legends and table cells: "lb1.example.net:10056" ->
// "lb1", "192.0.2.10:10056" -> "192.0.2.10". A target relabeled to a
// plain name is left alone.
const (
	shortHost = `^([A-Za-z][A-Za-z0-9-]*)[.:][^ ]*`
	shortAddr = `^([0-9.]+|\[[0-9a-fA-F:]+\]):[0-9]+`
)

var (
	shortNames = []any{
		obj{"id": "renameByRegex", "options": obj{"regex": shortHost + "( · .*)?$", "renamePattern": "$1$2"}},
		obj{"id": "renameByRegex", "options": obj{"regex": shortAddr + "( · .*)?$", "renamePattern": "$1$2"}},
	}
	shortNameMappings = []any{
		obj{"type": "regex", "options": obj{"pattern": shortHost + "$", "result": obj{"text": "$1", "index": 0}}},
		obj{"type": "regex", "options": obj{"pattern": shortAddr + "$", "result": obj{"text": "$1", "index": 1}}},
	}
	colorText = obj{"type": "color-text"}
)

const (
	day  = 86400
	warn = 14 * day // the JanusCertificateExpiresSoon alert
	crit = 7 * day
)

// The extensions' columns, in this order (TestDashboardExtensions keeps
// it equal to extensions/).
var extensionColumns = []string{"bird", "consul", "keepalived", "letsencrypt", "nftables",
	"prometheus-node-exporter", "qemu-guest-agent", "security", "waf"}

// The metrics janusd exports that neither dashboard shows, and why.
var notShown = map[string]string{
	"janus_haproxy_starts_total":                       "reloads and crashes are shown apart; the rest are boots",
	"janus_haproxy_restarts_total":                     "crashes are shown: janusd starts HAProxy again after each",
	"janus_network_trial_revert_timestamp_seconds":     "the trial itself is shown (Awaiting confirmation)",
	"janus_firewall_configured":                        "the firewall's sets are shown",
	"janus_security_mode":                              "a node's own setting, not a signal",
	"janus_security_list_matches_total":                "what the lists refuse is shown as one, with the decisions' refusals",
	"janus_security_list_error":                        "a list whose fetch fails keeps what it held: janusctl security lists says why",
	"janus_security_list_fetched_timestamp_seconds":    "a list's size is shown; when it was fetched is the node's own",
	"janus_security_country_matches_total":             "what the countries' rules refuse is in the refusals",
	"janus_security_country_entries":                   "0 until they come: janusctl security countries says why",
	"janus_security_country_error":                     "a country whose fetch fails keeps what it held: janusctl security countries says why",
	"janus_security_country_fetched_timestamp_seconds": "the node's own state, in error once it is two weeks old",
	"janus_security_syslog_listening":                  "a node's own state: janusctl security status says why it doesn't listen",
	"janus_security_syslog_matched_total":              "what an application logs is that application's signal; the blocks it leads to are in the refusals",
	"janus_waf_mode":                                   "a node's own setting, not a signal",
	"janus_time_stratum":                               "the offset and the last synchronization say more",
	"janus_bgp_protocol_up":                            "the BGP sessions and the held-down protocols are shown",
	"janus_logs_volume_size_bytes":                     "what's lost on LOGS is shown; its size is the node's own",
	"janus_logs_volume_written_bytes_total":            "what's lost on LOGS is shown; what's written is the node's own",
	"janus_logship_records_sent_total":                 "what log targets lose is shown; what they get is in the target",
	"janus_logship_bytes_sent_total":                   "what log targets lose is shown; what they get is in the target",
	"janus_logship_send_errors_total":                  "the targets failing are shown; each error is retried",
	"janus_console_budget_bytes_per_second":            "a node's own setting (the Console card), not a signal",
	"janus_console_budget_burst_bytes":                 "a node's own setting, not a signal",
	"janus_console_lines_left_out_total":               "by design under load: the lines are in the service's log, the LOGS partition and the targets",
	"janus_logship_queued_records":                     "what log targets lose is shown; their queue is the node's own",
	"janus_vrrp_instance_left_master_total":            "each change of state is on the VRRP instances timeline",
	"janus_vrrp_instance_priority_zero_sent_total":     "a master giving its addresses up: on the VRRP instances timeline",
	"janus_vrrp_instance_priority_zero_received_total": "a master giving its addresses up: on the VRRP instances timeline",
}

// q is one query. Range queries draw over time, instant ones are the
// value now (stat tiles), table ones a row per series.
type q struct {
	ref, expr, legend string
	instant, table    bool
}

func (t q) target() obj {
	o := obj{
		"datasource":   ds,
		"editorMode":   "code",
		"expr":         t.expr,
		"legendFormat": cmp.Or(t.legend, "__auto"),
		"refId":        t.ref,
		"range":        !t.instant && !t.table,
		"instant":      t.instant || t.table,
	}
	if t.table {
		o["format"] = "table"
	}
	return o
}

func targets(qs []q) []any {
	out := make([]any, len(qs))
	for i, t := range qs {
		out[i] = t.target()
	}
	return out
}

// thresholds: the base color, then (value, color) pairs.
func thresholds(base string, steps ...any) obj {
	s := []any{obj{"color": base, "value": nil}}
	for i := 0; i < len(steps); i += 2 {
		s = append(s, obj{"value": steps[i], "color": steps[i+1]})
	}
	return obj{"mode": "absolute", "steps": s}
}

// state is a value a mapping names and colors.
type state struct {
	value       any
	text, color string
}

func mapping(states ...state) obj {
	opts := obj{}
	for i, s := range states {
		opts[fmt.Sprint(s.value)] = obj{"text": s.text, "color": s.color, "index": i}
	}
	return obj{"type": "value", "options": opts}
}

func prop(id string, v any) obj { return obj{"id": id, "value": v} }

func override(matcher, option string, props ...obj) obj {
	ps := make([]any, len(props))
	for i, p := range props {
		ps[i] = p
	}
	return obj{"matcher": obj{"id": matcher, "options": option}, "properties": ps}
}

func byName(name string, props ...obj) obj { return override("byName", name, props...) }
func byRef(ref string, props ...obj) obj   { return override("byFrameRefID", ref, props...) }

// builder lays the panels out on Grafana's 24-column grid.
type builder struct {
	panels []any
	rows   []obj // the collapsed rows, which hold their panels
	id, y  int
}

func (b *builder) pos(h, w, x int) obj { return obj{"h": h, "w": w, "x": x, "y": b.y} }

func (b *builder) add(p obj) obj {
	b.id++
	p["id"] = b.id
	p["datasource"] = ds
	if n := len(b.rows); n > 0 {
		r := b.rows[n-1]
		r["panels"] = append(r["panels"].([]any), p)
	} else {
		b.panels = append(b.panels, p)
	}
	return p
}

func (b *builder) row(title string, collapsed bool) {
	b.id++
	r := obj{"type": "row", "id": b.id, "title": title, "collapsed": collapsed,
		"gridPos": obj{"h": 1, "w": 24, "x": 0, "y": b.y}, "panels": []any{}}
	b.panels = append(b.panels, r)
	if collapsed {
		b.rows = append(b.rows, r)
	}
	b.y++
}

func panel(kind, title, desc string, pos obj, qs []q) obj {
	return obj{"type": kind, "title": title, "description": desc, "gridPos": pos, "targets": targets(qs)}
}

func defaults(p obj) obj { return p["fieldConfig"].(obj)["defaults"].(obj) }

func stat(title, desc string, pos obj, qs []q, thr obj, overrides ...any) obj {
	p := panel("stat", title, desc, pos, qs)
	p["fieldConfig"] = obj{
		"defaults":  obj{"unit": "none", "color": obj{"mode": "thresholds"}, "thresholds": thr, "mappings": []any{}},
		"overrides": append([]any{}, overrides...),
	}
	text := "value"
	if len(qs) > 1 {
		text = "value_and_name"
	}
	p["options"] = obj{
		"colorMode": "value", "graphMode": "none", "justifyMode": "center", "orientation": "auto",
		"textMode": text, "wideLayout": true, "showPercentChange": false,
		"reduceOptions": obj{"calcs": []any{"lastNotNull"}, "fields": "", "values": false},
	}
	return p
}

func table(title, desc string, pos obj, qs []q, transformations []any, sortBy string, overrides ...any) obj {
	p := panel("table", title, desc, pos, qs)
	p["transformations"] = transformations
	p["fieldConfig"] = obj{
		"defaults": obj{
			"custom":     obj{"align": "auto", "cellOptions": obj{"type": "auto"}, "inspect": false, "filterable": false},
			"mappings":   []any{},
			"thresholds": thresholds("text"),
			"color":      obj{"mode": "thresholds"},
		},
		"overrides": append([]any{}, overrides...),
	}
	p["options"] = obj{"showHeader": true, "cellHeight": "sm", "footer": obj{"show": false},
		"sortBy": []any{obj{"displayName": sortBy, "desc": false}}}
	return p
}

// organize hides, renames and orders a table's columns.
func organize(exclude []string, rename map[string]string, order ...string) obj {
	ex, rn, idx := obj{}, obj{}, obj{}
	for _, f := range exclude {
		ex[f] = true
	}
	for k, v := range rename {
		rn[k] = v
	}
	for i, f := range order {
		idx[f] = i
	}
	return obj{"id": "organize", "options": obj{"excludeByName": ex, "renameByName": rn, "indexByName": idx}}
}

var merge = obj{"id": "merge", "options": obj{}}

func timeline(title, desc string, pos obj, qs []q, states []state, legend bool, overrides ...any) obj {
	p := panel("state-timeline", title, desc, pos, qs)
	p["transformations"] = shortNames
	p["maxDataPoints"] = 500
	p["fieldConfig"] = obj{
		"defaults": obj{
			"custom":     obj{"fillOpacity": 75, "lineWidth": 0, "spanNulls": false, "insertNulls": false},
			"color":      obj{"mode": "fixed", "fixedColor": "text"},
			"thresholds": thresholds("text"),
			"mappings":   []any{mapping(states...)},
		},
		"overrides": append([]any{}, overrides...),
	}
	p["options"] = obj{
		"mergeValues": true, "showValue": "auto", "alignValue": "left", "rowHeight": 0.8,
		"legend":  obj{"showLegend": legend, "displayMode": "list", "placement": "bottom"},
		"tooltip": obj{"mode": "single", "sort": "none"},
	}
	return p
}

func timeseries(title, desc string, pos obj, qs []q, unit string, overrides ...any) obj {
	p := panel("timeseries", title, desc, pos, qs)
	p["transformations"] = shortNames
	p["fieldConfig"] = obj{
		"defaults": obj{
			"unit": unit,
			"custom": obj{
				"drawStyle": "line", "lineWidth": 2, "fillOpacity": 0, "lineInterpolation": "stepAfter",
				"barAlignment": -1, "showPoints": "never", "pointSize": 4, "spanNulls": false,
				"axisBorderShow": false, "axisPlacement": "auto", "gradientMode": "none",
				"stacking":        obj{"mode": "none", "group": "A"},
				"thresholdsStyle": obj{"mode": "off"},
			},
			"color":      obj{"mode": "palette-classic"},
			"thresholds": thresholds("green"),
		},
		"overrides": append([]any{}, overrides...),
	}
	p["options"] = obj{
		"legend":  obj{"showLegend": true, "displayMode": "list", "placement": "bottom", "calcs": []any{}},
		"tooltip": obj{"mode": "multi", "sort": "desc"},
	}
	return p
}

// events is a timeseries of counter increments as stacked bars, one per
// minute at least, on a 0-1 axis while nothing happened.
func events(title, desc string, pos obj, qs []q, overrides ...any) obj {
	return eventsOver(up, title, desc, pos, qs, overrides...)
}

// eventsOver is events with a zero series as long as base has one.
func eventsOver(base, title, desc string, pos obj, qs []q, overrides ...any) obj {
	qs = append(qs, q{ref: "Z", expr: "0 * count(" + base + ")", legend: "baseline"})
	overrides = append([]any{hideBaseline}, overrides...)
	p := timeseries(title, desc, pos, qs, "none", overrides...)
	p["interval"] = "1m"
	d := defaults(p)
	d["min"], d["decimals"] = 0, 0
	c := d["custom"].(obj)
	c["drawStyle"], c["lineWidth"], c["fillOpacity"], c["lineInterpolation"] = "bars", 1, 80, "linear"
	c["stacking"] = obj{"mode": "normal", "group": "A"}
	c["axisSoftMax"] = 1
	return p
}

// The zero series events() adds so the panel draws its axes when nothing
// happened, kept out of the legend and the tooltip.
var hideBaseline = byRef("Z", prop("custom.hideFrom", obj{"legend": true, "tooltip": true, "viz": false}))

// increments is the exact increase of a counter per $__interval: no
// extrapolation (increase() draws 1.33 reloads), and a reset counts
// nothing. Only the intervals where it grew are drawn.
func increments(metric, by string) string {
	s := metric + "{" + sel + "}"
	return fmt.Sprintf("(sum by (%s) (%s) - sum by (%s) (%s offset $__interval)) > 0", by, s, by, s)
}

// encode numbers each state for a state timeline: 1 for the first of
// states, 2 for the next... of a metric that is 1 for its current state.
func encode(metric, by string, states []string) string {
	terms := make([]string, len(states))
	for i, s := range states {
		terms[i] = fmt.Sprintf(`sum by (%s) (%s{%s, state="%s"})`, by, metric, sel, s)
		if i > 0 {
			terms[i] = fmt.Sprintf("%d * %s", i+1, terms[i])
		}
	}
	return strings.Join(terms, " + ")
}

func dashboard() obj {
	b := &builder{}
	green1Red := thresholds("green", 1, "red")

	// Overview.
	b.add(stat("Nodes", "Janus exporters answering Prometheus, and those that don't.", b.pos(4, 4, 0), []q{
		{ref: "A", expr: "count(" + up + " == 1) or vector(0)", legend: "answering", instant: true},
		{ref: "B", expr: "count(" + up + " == 0) or vector(0)", legend: "silent", instant: true},
	}, thresholds("text"), byRef("B", prop("thresholds", green1Red))))
	b.add(stat("HAProxy", "Nodes whose HAProxy answers on its stats socket (janus_haproxy_up), and those whose doesn't.",
		b.pos(4, 4, 4), []q{
			{ref: "A", expr: "count(janus_haproxy_up{" + sel + "} == 1) or vector(0)", legend: "serving", instant: true},
			{ref: "B", expr: "count(janus_haproxy_up{" + sel + "} == 0) or vector(0)", legend: "down", instant: true},
		}, thresholds("text"), byRef("B", prop("thresholds", green1Red))))
	expiry := b.add(stat("Next certificate expiry",
		"The soonest expiry among every certificate the selected nodes report: their API's CA and server "+
			"certificates, and every certificate HAProxy has loaded. Orange under 14 days (the "+
			"JanusCertificateExpiresSoon alert), red under 7.",
		b.pos(4, 4, 8), []q{
			{ref: "A", expr: "min(janus_certificate_expiry_timestamp_seconds{" + sel + "}) - time()", instant: true},
		}, thresholds("red", crit, "orange", warn, "green")))
	defaults(expiry)["unit"], defaults(expiry)["decimals"] = "dtdurations", 2
	b.add(stat("Awaiting confirmation",
		"Nodes with an upgrade waiting for its health confirmation, a network configuration or a firewall "+
			"ruleset on trial: each reverts unless confirmed.",
		b.pos(4, 4, 12), []q{
			{ref: "A", expr: "sum(janus_upgrade_pending_confirmation{" + sel + "}) or vector(0)", legend: "upgrade", instant: true},
			{ref: "B", expr: "sum(janus_network_trial_pending{" + sel + "}) or vector(0)", legend: "network", instant: true},
			{ref: "C", expr: "sum(janus_firewall_trial_pending{" + sel + "}) or vector(0)", legend: "firewall", instant: true},
			{ref: "D", expr: "sum(janus_security_trial_pending{" + sel + "}) or vector(0)", legend: "security", instant: true},
		}, thresholds("green", 1, "orange")))
	b.add(stat("SELinux",
		"Nodes not enforcing SELinux, and the denials their kernels logged over the dashboard's time range - "+
			"there should be none.",
		b.pos(4, 4, 16), []q{
			{ref: "A", expr: "count(janus_selinux_enforcing{" + sel + "} == 0) or vector(0)", legend: "permissive", instant: true},
			{ref: "B", expr: "round(sum(increase(janus_selinux_denials_total{" + sel + "}[$__range]))) or vector(0)", legend: "denials", instant: true},
		}, green1Red))
	b.add(stat("Kernel and STATE",
		"Processes the kernel killed for lack of memory over the time range, errors the kernel recorded "+
			"on STATE (PKI, configuration), log records the LOGS partition failed to write or had to drop, "+
			"log targets failing now and the records they lost over the time range, and the log lines HAProxy "+
			"dropped rather than wait (docs/guide/log-forwarding.md).",
		b.pos(4, 4, 20), []q{
			{ref: "A", expr: "round(sum(increase(janus_kernel_oom_kills_total{" + sel + "}[$__range]))) or vector(0)", legend: "OOM kills", instant: true},
			{ref: "B", expr: "sum(janus_state_filesystem_errors{" + sel + "}) or vector(0)", legend: "STATE errors", instant: true},
			{ref: "C", expr: "round(sum(increase(janus_logs_volume_errors_total{" + sel + "}[$__range])) + sum(increase(janus_logs_volume_dropped_records_total{" + sel + "}[$__range]))) or vector(0)", legend: "LOGS lost", instant: true},
			{ref: "D", expr: "count(janus_logship_target_up{" + sel + "} == 0) or vector(0)", legend: "log targets failing", instant: true},
			{ref: "E", expr: "round(sum(increase(janus_logship_records_dropped_total{" + sel + "}[$__range]))) or vector(0)", legend: "logs not sent", instant: true},
			{ref: "F", expr: "round(sum(increase(janus_haproxy_dropped_logs_total{" + sel + "}[$__range]))) or vector(0)", legend: "HAProxy logs dropped", instant: true},
		}, green1Red))
	b.y += 4

	// The fleet: a query per column, merged on the node.
	fleet := []struct{ ref, expr, column string }{
		{"A", "max by (instance) (" + up + ")", "Exporter"},
		{"B", "max by (instance, version) (janus_build_info{" + sel + "})", ""},
		{"C", `max by (instance, schematic) (label_replace(janus_build_info{` + sel + `}, "schematic", "$1", "schematic", "(.{8}).*"))`, ""},
		{"D", `max by (instance, haproxy) (label_replace(janus_component_info{` + sel + `, component="haproxy"}, "haproxy", "$1", "version", "(.*)"))`, ""},
		{"E", `max by (instance, kernel) (label_replace(label_join(janus_component_info{` + sel + `, component="kernel"}, "kernel", " (", "version", "variant"), "kernel", "$1)", "kernel", "(.*)"))`, ""},
		{"F", "max by (instance, slot) (janus_boot_info{" + sel + "})", ""},
		{"G", "max by (instance) (janus_haproxy_up{" + sel + "})", "HAProxy state"},
		{"H", "max by (instance) (janus_daemon_start_time_seconds{" + sel + "}) * 1000", "janusd started"},
		{"I", `max by (instance) (janus_boot_stage_seconds{` + sel + `, stage="api"})`, "Boot"},
		{"J", "max by (instance) (janus_haproxy_config_last_apply_timestamp_seconds{" + sel + "}) * 1000", "Config applied"},
		{"K", "max by (instance) (janus_time_synchronized{" + sel + "})", "NTP"},
		{"L", "max by (instance) (janus_time_offset_seconds{" + sel + "})", "Clock offset"},
		{"M", "max by (instance) (janus_selinux_enforcing{" + sel + "})", "SELinux"},
		{"N", `max by (instance) (janus_cpu_feature{` + sel + `, feature="aes-gcm"})`, "AES-GCM"},
		{"O", `max by (instance) (janus_cpu_vulnerabilities{` + sel + `, state="vulnerable"})`, "Unmitigated"},
	}
	var fleetQs []q
	exclude := []string{"Time"}
	rename := map[string]string{"instance": "Node", "version": "Janus", "schematic": "Schematic",
		"haproxy": "HAProxy", "kernel": "Kernel", "slot": "Slot"}
	order := []string{"instance", "Value #A", "version", "schematic", "haproxy", "kernel", "slot"}
	for _, c := range fleet {
		fleetQs = append(fleetQs, q{ref: c.ref, expr: c.expr, table: true})
		v := "Value #" + c.ref
		if c.column == "" {
			exclude = append(exclude, v)
			continue
		}
		rename[v] = c.column
		if c.ref != "A" {
			order = append(order, v)
		}
	}
	b.add(table("Fleet",
		"One line per node: what it runs and how it is. Janus = the release, Schematic = the "+
			"[image schematic]("+docs+"image-factory.md), Slot = the A/B slot it booted, Boot = seconds from "+
			"the kernel's start to the API listening (firmware not counted), Clock offset = measured at the last "+
			"NTP synchronization, AES-GCM = whether the processor has it in hardware - without, HAProxy prefers "+
			"ChaCha20-Poly1305 ([CPU features]("+docs+"guide/cpu-features.md)), Unmitigated = the processor's "+
			"vulnerabilities the node's kernel leaves unmitigated - all it is affected by on an image whose schematic "+
			"turns the [CPU mitigations]("+docs+"architecture.md#cpu-mitigations) off.",
		b.pos(6, 24, 0), fleetQs, []any{merge, organize(exclude, rename, order...)}, "Node",
		byName("Node", prop("mappings", shortNameMappings), prop("custom.width", 160)),
		byName("Exporter", prop("mappings", []any{mapping(state{1, "up", "green"}, state{0, "down", "red"})}),
			prop("custom.cellOptions", colorText)),
		byName("HAProxy", prop("custom.width", 90)),
		byName("Slot", prop("custom.width", 60)),
		byName("HAProxy state", prop("mappings", []any{mapping(state{1, "serving", "green"}, state{0, "down", "red"})}),
			prop("custom.cellOptions", colorText)),
		byName("janusd started", prop("unit", "dateTimeFromNow")),
		byName("Boot", prop("unit", "s"), prop("decimals", 2), prop("custom.width", 80)),
		byName("Config applied", prop("unit", "dateTimeFromNow"), prop("noValue", "never")),
		byName("NTP", prop("mappings", []any{mapping(state{1, "synced", "green"}, state{0, "not synced", "red"})}),
			prop("custom.cellOptions", colorText), prop("custom.width", 90)),
		byName("Clock offset", prop("unit", "s"), prop("decimals", 1), prop("custom.width", 100)),
		byName("SELinux", prop("mappings", []any{mapping(state{1, "enforcing", "green"}, state{0, "permissive", "red"})}),
			prop("custom.cellOptions", colorText), prop("custom.width", 100)),
		byName("AES-GCM", prop("mappings", []any{mapping(state{1, "hardware", "green"}, state{0, "software", "orange"})}),
			prop("custom.cellOptions", colorText), prop("custom.width", 90), prop("noValue", "-")),
		byName("Unmitigated", prop("mappings", []any{mapping(state{0, "none", "green"})}),
			prop("custom.cellOptions", colorText), prop("custom.width", 100), prop("noValue", "-")),
	))
	b.y += 6

	// HAProxy.
	b.row("HAProxy", false)
	b.add(timeline("HAProxy",
		`Whether each node's HAProxy answers on its stats socket (janus_haproxy_up). "no answer": the node's `+
			"exporter itself didn't answer.",
		b.pos(6, 12, 0), []q{
			{ref: "A", expr: "max by (instance) (janus_haproxy_up{" + sel + "}) or (max by (instance) (" + up + ") - 1)", legend: "{{instance}}"},
		}, []state{{1, "serving", "green"}, {0, "down", "red"}, {-1, "no answer", "purple"}}, true))
	b.add(events("Reloads, crashes and configurations",
		"Seamless reloads, HAProxy processes that exited without being stopped or replaced (crashes), and "+
			"configurations applied through the API, accepted or rejected - per interval. Nothing drawn: nothing "+
			"happened.",
		b.pos(6, 12, 12), []q{
			{ref: "A", expr: increments("janus_haproxy_reloads_total", "instance"), legend: "{{instance}} · reloads"},
			{ref: "B", expr: increments("janus_haproxy_unexpected_exits_total", "instance"), legend: "{{instance}} · crashes"},
			{ref: "C", expr: increments("janus_haproxy_config_applies_total", "instance, result"), legend: "{{instance}} · configuration {{result}}"},
		},
		override("byRegexp", ".*crashes", prop("color", obj{"mode": "fixed", "fixedColor": "red"})),
		override("byRegexp", ".*configuration rejected", prop("color", obj{"mode": "fixed", "fixedColor": "orange"})),
	))
	b.y += 6

	// Certificates.
	b.row("Certificates", false)
	b.add(table("Certificates",
		"Every certificate the nodes report: their API's CA and server certificates (source api), and every "+
			"certificate HAProxy has loaded, by file or store name (source haproxy). Orange under 14 days, red "+
			"under 7.",
		b.pos(9, 24, 0), []q{
			{ref: "A", expr: "max by (instance, source, certificate, cn) (janus_certificate_expiry_timestamp_seconds{" + sel + "}) - time()", table: true},
			{ref: "B", expr: "max by (instance, source, certificate, cn) (janus_certificate_expiry_timestamp_seconds{" + sel + "}) * 1000", table: true},
		},
		[]any{merge, organize([]string{"Time"},
			map[string]string{"instance": "Node", "source": "Source", "certificate": "Certificate", "cn": "Common name",
				"Value #A": "Expires in", "Value #B": "Expires"},
			"instance", "source", "certificate", "cn", "Value #B", "Value #A")},
		"Expires in",
		byName("Node", prop("mappings", shortNameMappings), prop("custom.width", 160)),
		byName("Source", prop("custom.width", 80)),
		byName("Expires", prop("unit", "dateTimeAsIso"), prop("custom.width", 180)),
		byName("Expires in", prop("unit", "dtdurations"), prop("decimals", 2), prop("custom.width", 220),
			prop("thresholds", thresholds("red", crit, "orange", warn, "green")), prop("custom.cellOptions", colorText)),
	))
	b.y += 9
	b.add(table("Let's Encrypt",
		"Certificates the [letsencrypt extension]("+docs+"letsencrypt.md) obtains: their state, when each was "+
			"last obtained and becomes due for renewal, and failed attempts in a row (orange from 1, red from 3).",
		b.pos(7, 18, 0), []q{
			{ref: "A", expr: "max by (instance, name, state) (janus_acme_certificate_state{" + sel + "} == 1)", table: true},
			{ref: "B", expr: "max by (instance, name) (janus_acme_certificate_last_success_timestamp_seconds{" + sel + "} > 0) * 1000", table: true},
			{ref: "C", expr: "max by (instance, name) (janus_acme_certificate_renew_timestamp_seconds{" + sel + "} > 0) * 1000", table: true},
			{ref: "D", expr: "max by (instance, name) (janus_acme_certificate_failures{" + sel + "})", table: true},
		},
		[]any{merge, organize([]string{"Time", "Value #A"},
			map[string]string{"instance": "Node", "name": "Certificate", "state": "State",
				"Value #B": "Obtained", "Value #C": "Renewal", "Value #D": "Failures"},
			"instance", "name", "state", "Value #B", "Value #C", "Value #D")},
		"Node",
		byName("Node", prop("mappings", shortNameMappings), prop("custom.width", 160)),
		byName("State", prop("mappings", []any{mapping(state{"valid", "valid", "green"}, state{"due", "due for renewal", "orange"},
			state{"pending", "not obtained yet", "orange"}, state{"expired", "expired", "red"})}),
			prop("custom.cellOptions", colorText)),
		byName("Obtained", prop("unit", "dateTimeFromNow"), prop("noValue", "never")),
		byName("Renewal", prop("unit", "dateTimeFromNow"), prop("noValue", "-")),
		byName("Failures", prop("thresholds", thresholds("green", 1, "orange", 3, "red")),
			prop("custom.cellOptions", colorText), prop("custom.width", 90)),
	))
	account := b.add(stat("ACME account",
		"Whether the ACME CA knows the account of each node that has Let's Encrypt certificates configured.",
		b.pos(7, 6, 18), []q{
			{ref: "A", expr: "max by (instance) (janus_acme_account_registered{" + sel + "}) and on (instance) " +
				"count by (instance) (janus_acme_certificate_state{" + sel + "})", legend: "{{instance}}", instant: true},
		}, thresholds("text")))
	defaults(account)["mappings"] = []any{mapping(state{1, "registered", "green"}, state{0, "not registered", "red"})}
	account["transformations"] = shortNames
	account["options"].(obj)["textMode"] = "value_and_name"
	b.y += 7

	// Extension services.
	b.row("Extension services", false)
	services := []state{{1, "running", "green"}, {2, "waiting for its configuration", "blue"},
		{3, "restarting", "red"}, {4, "stopped", "text"}}
	b.add(timeline("Services",
		"Each extension service janusd supervises ([image factory]("+docs+"image-factory.md)): running, "+
			"waiting for the files it needs (its configuration - normal until it is configured), restarting after "+
			"it exited (backoff), or stopped on purpose.",
		b.pos(8, 24, 0), []q{
			{ref: "A", expr: encode("janus_service_state", "instance, service", []string{"running", "waiting", "restarting", "stopped"}),
				legend: "{{instance}} · {{service}}"},
		}, services, true))
	b.y += 8
	b.add(table("Extensions",
		"The extensions built into each node's image ([image factory]("+docs+"image-factory.md)), and their "+
			"versions.",
		b.pos(6, 17, 0), []q{
			{ref: "A", expr: "max by (instance, extension, version) (janus_extension_info{" + sel + "})", table: true},
		},
		[]any{
			obj{"id": "groupingToMatrix", "options": obj{"columnField": "extension", "rowField": "instance",
				"valueField": "version", "emptyValue": "empty"}},
			organize(nil, map[string]string{`instance\extension`: "Node"}, append([]string{`instance\extension`}, extensionColumns...)...),
		},
		"Node",
		byName("Node", prop("mappings", shortNameMappings), prop("custom.width", 130)),
	))
	b.add(events("Service restarts",
		"Times each extension service exited and was restarted, per interval. Nothing drawn: no restart.",
		b.pos(6, 7, 17), []q{
			{ref: "A", expr: increments("janus_service_restarts_total", "instance, service"), legend: "{{instance}} · {{service}}"},
		}))
	b.y += 6

	// The node.
	b.row("Node", false)
	b.add(timeline("Awaiting confirmation",
		"An upgrade waiting for its health confirmation, a network configuration or a firewall ruleset on "+
			"trial: each reverts unless confirmed.",
		b.pos(7, 12, 0), []q{
			{ref: "A", expr: "max by (instance) (janus_upgrade_pending_confirmation{" + sel + "})", legend: "{{instance}} · upgrade"},
			{ref: "B", expr: "max by (instance) (janus_network_trial_pending{" + sel + "})", legend: "{{instance}} · network"},
			{ref: "C", expr: "max by (instance) (janus_firewall_trial_pending{" + sel + "})", legend: "{{instance}} · firewall"},
			{ref: "D", expr: "max by (instance) (janus_security_trial_pending{" + sel + "})", legend: "{{instance}} · security"},
		}, []state{{0, "nothing pending", "transparent"}, {1, "awaiting confirmation", "orange"}}, false))
	boot := b.add(table("Last boot",
		"Seconds after the kernel started at which each stage of the last boot completed: the kernel handed "+
			"over to init, init started janusd, HAProxy served, the API listened. The firmware's own time comes "+
			"before and isn't counted.",
		b.pos(7, 12, 12), []q{
			{ref: "A", expr: "max by (instance, stage) (janus_boot_stage_seconds{" + sel + "})", table: true},
		},
		[]any{
			obj{"id": "groupingToMatrix", "options": obj{"columnField": "stage", "rowField": "instance", "valueField": "Value"}},
			organize(nil, map[string]string{`instance\stage`: "Node", "kernel": "kernel → init", "init": "janusd started",
				"haproxy": "HAProxy served", "api": "API listening"},
				`instance\stage`, "kernel", "init", "haproxy", "api"),
		},
		"Node",
		byName("Node", prop("mappings", shortNameMappings)),
	))
	defaults(boot)["unit"], defaults(boot)["decimals"] = "s", 2
	b.y += 7
	b.add(timeseries("Clock offset", "The offset janusd's NTP client measured at its last synchronization.",
		b.pos(7, 12, 0), []q{
			{ref: "A", expr: "max by (instance) (janus_time_offset_seconds{" + sel + "})", legend: "{{instance}}"},
		}, "s"))
	sync := b.add(timeseries("Time since the last NTP synchronization",
		"Over an hour (the dashed line) the JanusClockNotSynchronized alert fires.",
		b.pos(7, 12, 12), []q{
			{ref: "A", expr: "time() - max by (instance) (janus_time_last_sync_timestamp_seconds{" + sel + "})", legend: "{{instance}}"},
		}, "s"))
	defaults(sync)["min"] = 0
	defaults(sync)["thresholds"] = thresholds("transparent", 3600, "red")
	defaults(sync)["custom"].(obj)["thresholdsStyle"] = obj{"mode": "dashed"}
	b.y += 7
	calls := b.add(timeseries("API calls", "Calls to each node's gRPC API per second, refused ones included.",
		b.pos(7, 12, 0), []q{
			{ref: "A", expr: "sum by (instance) (rate(janus_api_requests_total{" + sel + "}[$__rate_interval]))", legend: "{{instance}}"},
		}, "reqps"))
	defaults(calls)["min"] = 0
	errs := b.add(timeseries("API errors",
		"Calls that didn't end OK, by gRPC code. PermissionDenied and Unauthenticated: callers refused "+
			"(the JanusAPIRefusals alert); NotFound, FailedPrecondition... are ordinary answers. Nothing drawn: "+
			"no error.",
		b.pos(7, 12, 12), []q{
			{ref: "A", expr: `sum by (instance, code) (rate(janus_api_requests_total{` + sel + `, code!="OK"}[$__rate_interval])) > 0`,
				legend: "{{instance}} · {{code}}"},
			{ref: "Z", expr: "0 * count(" + up + ")", legend: "baseline"},
		}, "reqps", hideBaseline))
	defaults(errs)["min"] = 0
	defaults(errs)["custom"].(obj)["axisSoftMax"] = 0.01
	b.y += 7

	// VRRP, BGP and the firewall: most nodes have none, so the row
	// starts collapsed.
	b.row("VRRP, BGP and firewall", true)
	vrrp := []string{"MASTER", "BACKUP", "FAULT", "INIT", "STOP"}
	// The exporter's VRRP instance label meets the target's own: Prometheus
	// keeps it as exported_instance.
	b.add(timeline("VRRP instances",
		"Each VRRP instance's state ([VRRP]("+docs+"vrrp.md), the keepalived extension). The instance's name "+
			"is the exported_instance label: Prometheus renames the exporter's instance label.",
		b.pos(6, 12, 0), []q{
			{ref: "A", expr: encode("janus_vrrp_instance_state", "instance, exported_instance", vrrp),
				legend: "{{instance}} · {{exported_instance}}"},
		}, []state{{1, "MASTER", "green"}, {2, "BACKUP", "blue"}, {3, "FAULT", "red"}, {4, "INIT", "orange"}, {5, "STOP", "text"}}, true))
	prio := b.add(timeseries("VRRP priority",
		"Each VRRP instance's priority after tracking (a failed track_file - HAProxy not serving - lowers it).",
		b.pos(6, 12, 12), []q{
			{ref: "A", expr: "max by (instance, exported_instance) (janus_vrrp_instance_effective_priority{" + sel + "})",
				legend: "{{instance}} · {{exported_instance}}"},
		}, "none"))
	defaults(prio)["decimals"] = 0
	b.y += 6
	adverts := b.add(timeseries("VRRP advertisements",
		"Advertisements each VRRP instance sends and receives per second (keepalived's own counters): a master "+
			"sends one every advert_int, its backups receive them. Received flat on every node of a pair: they "+
			"don't hear each other (split brain).",
		b.pos(6, 12, 0), []q{
			{ref: "A", expr: "sum by (instance, exported_instance) (rate(janus_vrrp_instance_adverts_sent_total{" + sel + "}[$__rate_interval]))",
				legend: "{{instance}} · {{exported_instance}} sent"},
			{ref: "B", expr: "sum by (instance, exported_instance) (rate(janus_vrrp_instance_adverts_received_total{" + sel + "}[$__rate_interval]))",
				legend: "{{instance}} · {{exported_instance}} received"},
		}, "pps"))
	defaults(adverts)["min"] = 0
	advertErrs := b.add(timeseries("VRRP advert errors",
		"VRRP packets with an error each instance received, by error: packet_length, ttl (not 255: routed), "+
			"packet_type, authentication_type - dropped -, address_list (other virtual addresses than its "+
			"own). Nothing drawn: no error.",
		b.pos(6, 12, 12), []q{
			{ref: "A", expr: "sum by (instance, exported_instance, error) (increase(janus_vrrp_instance_advert_errors_total{" + sel + "}[$__rate_interval])) > 0",
				legend: "{{instance}} · {{exported_instance}} {{error}}"},
			{ref: "Z", expr: "0 * count(" + up + ")", legend: "baseline"},
		}, "none", hideBaseline))
	defaults(advertErrs)["min"] = 0
	b.y += 6
	b.add(timeline("BGP sessions",
		"Each BGP session ([BGP]("+docs+"bgp.md), the bird extension), and each haproxy_* protocol janusd "+
			"holds down while HAProxy doesn't answer.",
		b.pos(6, 12, 0), []q{
			{ref: "A", expr: "max by (instance, protocol, neighbor) (janus_bgp_session_established{" + sel + "})",
				legend: "{{instance}} · {{protocol}} ({{neighbor}})"},
			{ref: "B", expr: "max by (instance, protocol) (janus_bgp_protocol_held_down{" + sel + "})",
				legend: "{{instance}} · {{protocol}}"},
		}, []state{{1, "established", "green"}, {0, "not established", "red"}}, true,
		byRef("B", prop("mappings", []any{mapping(state{0, "announced", "green"}, state{1, "held down", "orange"})}))))
	routes := b.add(timeseries("BGP routes",
		"Routes each BIRD protocol imported and exported, the best ones it brought (preferred) and, with "+
			"import keep filtered on, those its import filter kept out (filtered).",
		b.pos(6, 12, 12), []q{
			{ref: "A", expr: "sum by (instance, protocol, direction) (janus_bgp_routes{" + sel + "})",
				legend: "{{instance}} · {{protocol}} {{direction}}"},
		}, "none"))
	defaults(routes)["decimals"], defaults(routes)["min"] = 0, 0
	b.y += 6
	// One value per protocol from its state's sample: up 3, start 2, stop 1, down 0.
	stateOf := func(st string, n int) string {
		return fmt.Sprintf("%d * max by (instance, protocol) (janus_bgp_protocol_state{state=%q, %s})", n, st, sel)
	}
	b.add(timeline("BGP protocols",
		"Each BIRD protocol's state: up, start (a BGP session connecting), stop, down - disabled, or held "+
			"down by janusd while HAProxy doesn't answer.",
		b.pos(6, 12, 0), []q{
			{ref: "A", expr: stateOf("up", 3) + " + " + stateOf("start", 2) + " + " + stateOf("stop", 1),
				legend: "{{instance}} · {{protocol}}"},
		}, []state{{3, "up", "green"}, {2, "start", "yellow"}, {1, "stop", "orange"}, {0, "down", "red"}}, true))
	inState := b.add(timeseries("BGP time in state",
		"How long each BIRD protocol has been in its state - up, or not: a session that keeps restarting "+
			"never gets far from 0.",
		b.pos(6, 12, 12), []q{
			{ref: "A", expr: "time() - max by (instance, protocol) (janus_bgp_protocol_state_since_timestamp_seconds{" + sel + "})",
				legend: "{{instance}} · {{protocol}}"},
		}, "s"))
	defaults(inState)["min"] = 0
	b.y += 6
	changes := b.add(timeseries("BGP route changes",
		"Route updates and withdraws each BIRD protocol accepted per second, on import (from its neighbor) "+
			"and export (to it) - BIRD's route change stats.",
		b.pos(6, 12, 0), []q{
			{ref: "A", expr: "sum by (instance, protocol, direction, kind) (rate(janus_bgp_route_changes_total{outcome=\"accepted\", " + sel + "}[$__rate_interval]))",
				legend: "{{instance}} · {{protocol}} {{direction}} {{kind}}"},
		}, "ops"))
	defaults(changes)["min"] = 0
	refused := b.add(timeseries("BGP updates refused",
		"Route updates each BIRD protocol refused: rejected (invalid) or filtered (by its import or export "+
			"filter). Nothing drawn: nothing refused.",
		b.pos(6, 12, 12), []q{
			{ref: "A", expr: "sum by (instance, protocol, direction, outcome) (increase(janus_bgp_route_changes_total{kind=\"updates\", outcome=~\"rejected|filtered\", " + sel + "}[$__rate_interval])) > 0",
				legend: "{{instance}} · {{protocol}} {{direction}} {{outcome}}"},
			{ref: "Z", expr: "0 * count(" + up + ")", legend: "baseline"},
		}, "none", hideBaseline))
	defaults(refused)["min"] = 0
	b.y += 6
	sets := b.add(timeseries("Firewall sets",
		"Elements in each named set of the live nftables ruleset ([firewall]("+docs+"firewall.md), the "+
			"nftables extension).",
		b.pos(6, 24, 0), []q{
			{ref: "A", expr: "max by (instance, family, table, set) (janus_firewall_set_elements{" + sel + "})",
				legend: "{{instance}} · {{family}} {{table}} {{set}}"},
		}, "none"))
	defaults(sets)["decimals"], defaults(sets)["min"] = 0, 0
	b.y += 6
	secRefused := b.add(timeseries("Connections refused by the security extension",
		"New connections the node refused - by its decisions, by its lists - and those it only observed, "+
			"counted where a refusal would have been ([security]("+docs+"guide/security-extension.md), the "+
			"security extension). Nothing drawn: nothing refused.",
		b.pos(6, 12, 0), []q{
			{ref: "A", expr: "sum by (instance, by) (increase(janus_security_refused_total{" + sel + "}[$__rate_interval])) > 0",
				legend: "{{instance}} · {{by}}"},
			{ref: "B", expr: "sum by (instance) (increase(janus_security_observed_total{" + sel + "}[$__rate_interval])) > 0",
				legend: "{{instance}} · observed"},
			{ref: "Z", expr: "0 * count(" + up + ")", legend: "baseline"},
		}, "none", hideBaseline))
	defaults(secRefused)["min"] = 0
	secLists := b.add(timeseries("Security lists and decisions",
		"Prefixes each list of the security policy holds, and the decisions in force on each node.",
		b.pos(6, 12, 12), []q{
			{ref: "A", expr: "max by (instance, list) (janus_security_list_entries{" + sel + "})", legend: "{{instance}} · {{list}}"},
			{ref: "B", expr: "max by (instance) (janus_security_decisions{" + sel + "})", legend: "{{instance}} · decisions"},
		}, "none"))
	defaults(secLists)["decimals"], defaults(secLists)["min"] = 0, 0
	b.y += 6
	wafMatched := b.add(timeseries("Requests the WAF held something against",
		"Requests whose score reached the policy's threshold - refused (block mode, a 403) or detected (detect "+
			"mode: they went on) -, the rules that found something, and the inspected requests the engine didn't "+
			"judge in time: an engine that is down or overloaded ([waf]("+docs+"guide/waf-extension.md), the "+
			"waf extension). Nothing drawn: nothing matched.",
		b.pos(6, 12, 0), []q{
			{ref: "A", expr: "sum by (instance, result) (increase(janus_waf_requests_total{" + sel + "}[$__rate_interval])) > 0",
				legend: "{{instance}} · {{result}}"},
			{ref: "B", expr: "sum by (instance) (increase(janus_waf_rule_matches_total{" + sel + "}[$__rate_interval])) > 0",
				legend: "{{instance}} · rule matches"},
			{ref: "C", expr: "sum by (instance) (increase(janus_waf_unjudged_requests_total{" + sel + "}[$__rate_interval])) > 0",
				legend: "{{instance}} · not judged in time"},
			{ref: "Z", expr: "0 * count(" + up + ")", legend: "baseline"},
		}, "none", hideBaseline))
	defaults(wafMatched)["min"] = 0
	wafEngine := b.add(timeseries("WAF engine",
		"1 while the engine runs and HAProxy reaches it, on the nodes whose policy inspects requests. At 0 the "+
			"inspected requests go on uninspected, or get a 503, as the policy's on_error says.",
		b.pos(6, 12, 12), []q{
			{ref: "A", expr: "min by (instance) (janus_waf_engine_running{" + sel + "})", legend: "{{instance}} · runs"},
			{ref: "B", expr: "min by (instance) (janus_waf_engine_reached{" + sel + "})", legend: "{{instance}} · reached"},
		}, "none"))
	defaults(wafEngine)["decimals"], defaults(wafEngine)["min"], defaults(wafEngine)["max"] = 0, 0, 1

	annotation := func(name, color, expr string) obj {
		return obj{"datasource": ds, "enable": true, "name": name, "iconColor": color, "expr": expr,
			"step": "1m", "titleFormat": name, "textFormat": "{{instance}}"}
	}
	variable := func(name, label, query string, all bool) obj {
		v := obj{"name": name, "label": label, "type": "query", "datasource": ds, "definition": query,
			"query":   obj{"qryType": 1, "query": query, "refId": "PrometheusVariableQueryEditor-VariableQuery"},
			"refresh": 2, "sort": 1, "hide": 0, "includeAll": all, "multi": all, "options": []any{}, "regex": ""}
		if all {
			v["current"] = obj{"text": []any{"All"}, "value": []any{"$__all"}}
		} else {
			v["current"] = obj{"text": "janus", "value": "janus"}
		}
		return v
	}
	return obj{
		"title":       "Janus nodes",
		"uid":         "janus-nodes",
		"description": "Janus nodes through the Janus exporter every node serves (:10056) - " + docs + "metrics.md",
		"tags":        []any{"janus", "haproxy"},
		"editable":    true,
		// A crosshair shared by every panel.
		"graphTooltip":  1,
		"time":          obj{"from": "now-24h", "to": "now"},
		"timepicker":    obj{},
		"timezone":      "browser",
		"refresh":       "1m",
		"schemaVersion": 41,
		"version":       1,
		"links": []any{obj{"title": "Janus exporter metrics", "type": "link", "icon": "doc", "targetBlank": true,
			"url": docs + "metrics.md", "tooltip": "What each metric means"}, dashboardsLink},
		"annotations": obj{"list": []any{
			obj{"builtIn": 1, "datasource": obj{"type": "grafana", "uid": "-- Grafana --"}, "enable": true, "hide": true,
				"iconColor": "rgba(0, 211, 255, 1)", "name": "Annotations & Alerts", "type": "dashboard"},
			annotation("janusd started", "blue", "changes(janus_daemon_start_time_seconds{"+sel+"}[2m]) > 0"),
			annotation("HAProxy configuration applied", "green", "changes(janus_haproxy_config_last_apply_timestamp_seconds{"+sel+"}[2m]) > 0"),
			annotation("HAProxy crashed", "red", "increase(janus_haproxy_unexpected_exits_total{"+sel+"}[2m]) > 0"),
			annotation("An HAProxy janusd doesn't run listens", "orange", "janus_haproxy_untracked_processes{"+sel+"} > 0"),
		}},
		"templating": obj{"list": []any{
			obj{"name": "datasource", "label": "Data source", "type": "datasource", "query": "prometheus",
				"current": obj{}, "hide": 0, "refresh": 1, "regex": "", "includeAll": false, "multi": false, "options": []any{}},
			variable("job", "Job", "label_values(janus_build_info, job)", false),
			variable("instance", "Node", `label_values(up{job="$job"}, instance)`, true),
		}},
		"panels": b.panels,
	}
}

func render(t *testing.T, d obj) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // PromQL's < and >, as written
	enc.SetIndent("", "  ")
	if err := enc.Encode(d); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The dashboards and the files they're kept in.
var dashboards = []struct {
	file  string
	build func() obj
}{{dashboardFile, dashboard}, {clustersFile, clustersDashboard}}

func TestDashboard(t *testing.T) {
	for _, d := range dashboards {
		got := render(t, d.build())
		if *update {
			if err := os.WriteFile(d.file, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(d.file)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s isn't what the tests build: go test ./grafana -run TestDashboard -update", d.file)
		}
	}
}

// variableQueries are dashboard d's variables' queries.
func variableQueries(d obj) []string {
	var out []string
	for _, v := range d["templating"].(obj)["list"].([]any) {
		if q, ok := v.(obj)["definition"].(string); ok {
			out = append(out, q)
		}
	}
	return out
}

// exprs is every query of dashboard d: panels, collapsed rows' panels,
// annotations.
func exprs(t *testing.T, dash obj) []string {
	t.Helper()
	var d struct {
		Panels      []panelJSON `json:"panels"`
		Annotations struct {
			List []struct {
				Expr string `json:"expr"`
			} `json:"list"`
		} `json:"annotations"`
	}
	if err := json.Unmarshal(render(t, dash), &d); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func([]panelJSON)
	walk = func(ps []panelJSON) {
		for _, p := range ps {
			for _, tg := range p.Targets {
				out = append(out, tg.Expr)
			}
			walk(p.Panels)
		}
	}
	walk(d.Panels)
	for _, a := range d.Annotations.List {
		if a.Expr != "" {
			out = append(out, a.Expr)
		}
	}
	return out
}

type panelJSON struct {
	Targets []struct {
		Expr string `json:"expr"`
	} `json:"targets"`
	Panels []panelJSON `json:"panels"`
}

var metricName = regexp.MustCompile(`\b(?:janus|haproxy|node)_[A-Za-z_]+\b`)

// declared is every metric src declares, pattern's first group - fewer
// than least: the pattern no longer matches how src declares them.
func declared(t *testing.T, src, pattern string, least int) []string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(data), -1) {
		names = append(names, m[1])
	}
	if len(names) < least {
		t.Fatalf("found %d metrics in %s: the pattern no longer matches how it declares them", len(names), src)
	}
	return names
}

// exported is every metric janusd's exporter serves (cmd/janusd/metrics.go).
func exported(t *testing.T) []string {
	return declared(t, "../cmd/janusd/metrics.go", `\b(?:gauge|counter)\("(janus_[a-z_]+)"`, 30)
}

// controllerExported is every metric the Controller serves
// (dashboard/backend/metrics.go).
func controllerExported(t *testing.T) []string {
	return declared(t, "../dashboard/backend/metrics.go", `\b(?:Name: |g\()"(janus_[a-z_]+)"`, 20)
}

// Every metric a dashboard queries is one janusd exports - the clusters'
// dashboard's, one the Controller exports too, or HAProxy's own exporter
// and node_exporter's it names -, and every metric janusd or the
// Controller exports is shown by one or listed with the reason it isn't:
// a new metric gets a panel or a reason.
func TestDashboardMetrics(t *testing.T) {
	served, ctl := exported(t), controllerExported(t)
	used, asked := map[string]bool{}, map[string]bool{}
	for _, d := range dashboards {
		dash := d.build()
		queries := exprs(t, dash)
		variables := variableQueries(dash)
		for i, e := range append(queries, variables...) {
			for _, m := range metricName.FindAllString(e, -1) {
				// A variable's query asks for a metric, it doesn't show it.
				if i < len(queries) {
					used[m] = true
				}
				asked[m] = true
				_, ext := externalMetrics[m]
				switch {
				case slices.Contains(served, m):
				case d.file == clustersFile && (slices.Contains(ctl, m) || ext):
				case d.file == clustersFile:
					t.Errorf("%s queries %s, which neither janusd nor the Controller exports, nor externalMetrics names", d.file, m)
				default:
					t.Errorf("%s queries %s, which janusd doesn't export", d.file, m)
				}
			}
		}
	}
	for _, x := range []struct {
		who     string
		served  []string
		skipped map[string]string
	}{{"janusd", served, notShown}, {"the Controller", ctl, controllerNotShown}} {
		for _, m := range x.served {
			_, skipped := x.skipped[m]
			switch {
			case used[m] && skipped:
				t.Errorf("%s is shown: remove it from the list of those that aren't", m)
			case !used[m] && !skipped:
				t.Errorf("%s exports %s, which no panel shows: add a panel, or a reason it isn't", x.who, m)
			}
		}
		for m := range x.skipped {
			if !slices.Contains(x.served, m) {
				t.Errorf("%s isn't one %s exports, yet listed as not shown", m, x.who)
			}
		}
	}
	for m := range externalMetrics {
		if !asked[m] {
			t.Errorf("externalMetrics names %s, which no panel or variable queries", m)
		}
	}
}

// Every selector of a Janus metric (or of up) keeps to the nodes the
// variables chose.
func TestDashboardSelectsItsNodes(t *testing.T) {
	selector := regexp.MustCompile(`\b(janus_[a-z_]+|up)\b(\{[^}]*\})?`)
	for _, e := range exprs(t, dashboard()) {
		for _, m := range selector.FindAllStringSubmatch(e, -1) {
			if !strings.Contains(m[2], `job="$job"`) || !strings.Contains(m[2], `instance=~"$instance"`) {
				t.Errorf("%s%s doesn't keep to $job and $instance: %s", m[1], m[2], e)
			}
		}
	}
}

// The extensions' columns are the official extensions (extensions/).
func TestDashboardExtensions(t *testing.T) {
	entries, err := os.ReadDir("../extensions")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if _, err := os.Stat("../extensions/" + e.Name() + "/manifest.json"); err == nil {
			names = append(names, e.Name())
		}
	}
	if !slices.Equal(names, extensionColumns) {
		t.Errorf("extensionColumns = %v, extensions/ has %v", extensionColumns, names)
	}
}
