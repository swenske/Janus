package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"google.golang.org/grpc"

	pb "github.com/swenske/Janus/gen/janus/v1alpha1"
	"github.com/swenske/Janus/internal/haproxystat"
)

// haproxy_stats reads `show stat` for the model: one line per frontend,
// backend and server with the figures a diagnosis rests on, in words.
// The RPC's CSV went as protojson's bytes - base64 - which no model
// reads: one made up a backend and its times from it.
func init() {
	register(&Tool{
		Name: "haproxy_stats",
		Description: "HAProxy's statistics on a node (`show stat`): for each frontend, backend and server its state, sessions, " +
			"rates, queue, average times (queue, connect, response, total), response codes, errors, retries and check result. " +
			"Give proxy for one frontend or backend and its servers.",
		Effect: Read, RPCs: []string{pb.HAProxyService_Stats_FullMethodName},
		Schema: schema(nodeProp+`,"proxy":{"type":"string","description":"A frontend or backend's name; every one when empty."}`, "node"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct{ Node, Proxy string }
			if err := decode(in, &a); err != nil {
				return "", err
			}
			n, u, err := env.Node(a.Node)
			if err != nil {
				return "", err
			}
			var raw []byte
			err = doNode(ctx, n, u, pb.HAProxyService_Stats_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				r, err := hap(cc).Stats(ctx, empty)
				raw = r.GetRawCsv()
				return err
			})
			if err != nil {
				return "", err
			}
			return statsText(n.Name, raw, a.Proxy)
		},
	})
}

// statsText is a node's `show stat`, raw, as lines: each proxy's
// frontend, backend, then its servers indented; only proxy's when given.
func statsText(node string, raw []byte, proxy string) (string, error) {
	t, err := haproxystat.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("show stat: %w", err)
	}
	type px struct {
		front, back []string
		servers     [][]string
	}
	var order []string
	byName := map[string]*px{}
	for _, row := range t.Rows {
		name := t.Get(row, "pxname")
		p := byName[name]
		if p == nil {
			p = &px{}
			byName[name] = p
			order = append(order, name)
		}
		switch t.Kind(row) {
		case haproxystat.KindFrontend:
			p.front = row
		case haproxystat.KindBackend:
			p.back = row
		case haproxystat.KindServer:
			p.servers = append(p.servers, row)
		}
	}
	if proxy != "" {
		if byName[proxy] == nil {
			names := append([]string(nil), order...)
			sort.Strings(names)
			return "", fmt.Errorf("%w: no frontend or backend %q on %s - there are: %s", ErrInput, proxy, node, strings.Join(names, ", "))
		}
		order = []string{proxy}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "HAProxy statistics of %s (show stat). sessions = current/max/limit; rate = new sessions a second, now/max; "+
		"times = averages over the last 1024 requests, in ms (response: HTTP only); counts since HAProxy started; "+
		"an error count not shown is 0.\n", node)
	for _, name := range order {
		p := byName[name]
		if p.front != nil {
			b.WriteString(statLine(t, p.front, "frontend "+name))
		}
		if p.back != nil {
			b.WriteString(statLine(t, p.back, "backend "+name))
		}
		for _, s := range p.servers {
			b.WriteString("  " + statLine(t, s, "server "+t.Get(s, "svname")))
		}
	}
	return b.String(), nil
}

// statLine is one row: what it is, its state, then its figures.
func statLine(t *haproxystat.Table, row []string, what string) string {
	get := func(c string) string { return t.Get(row, c) }
	kind := t.Kind(row)
	var parts []string
	add := func(s string, ok bool) {
		if ok {
			parts = append(parts, s)
		}
	}
	nonzero := func(label, c string) {
		if v, ok := t.Uint(row, c); ok && v > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", label, v))
		}
	}
	head := what
	if a := get("addr"); a != "" && kind == haproxystat.KindServer {
		head += " " + a
	}
	if kind == haproxystat.KindBackend {
		var m []string
		for _, c := range []string{"mode", "algo"} {
			if v := get(c); v != "" && v != "unknown" {
				m = append(m, v)
			}
		}
		if len(m) > 0 {
			head += " (" + strings.Join(m, ", ") + ")"
		}
	}
	state := get("status")
	if kind == haproxystat.KindServer {
		if cs := get("check_status"); cs != "" {
			check := strings.TrimPrefix(cs, "* ")
			if c := get("check_code"); c != "" {
				check += " " + c
			}
			if d := get("check_duration"); d != "" {
				check += " in " + d + " ms"
			}
			state += ", check " + check
		}
		if w := get("weight"); w != "" {
			state += ", weight " + w
		}
	}
	if kind == haproxystat.KindBackend {
		state += fmt.Sprintf(", servers %s active %s backup", zeroIfEmpty(get("act")), zeroIfEmpty(get("bck")))
	}
	add("sessions "+strings.Trim(get("scur")+"/"+get("smax")+"/"+get("slim"), "/"), get("scur") != "")
	add("total "+get("stot"), get("stot") != "")
	add("rate "+get("rate")+"/"+get("rate_max"), get("rate") != "")
	if kind == haproxystat.KindFrontend {
		add("requests a second "+get("req_rate"), get("req_rate") != "" && get("req_rate") != "0")
	}
	if kind != haproxystat.KindFrontend {
		add("queue "+get("qcur")+"/"+get("qmax"), get("qcur") != "")
		if get("ttime") != "" {
			times := fmt.Sprintf("times queue %s connect %s response %s total %s", get("qtime"), get("ctime"), get("rtime"), get("ttime"))
			if m := get("rtime_max"); m != "" && m != "0" {
				times += " (response max " + m + ")"
			}
			parts = append(parts, times)
		}
	}
	nonzero("2xx", "hrsp_2xx")
	nonzero("4xx", "hrsp_4xx")
	nonzero("5xx", "hrsp_5xx")
	nonzero("request errors", "ereq")
	nonzero("denied requests", "dreq")
	nonzero("denied responses", "dresp")
	nonzero("connection errors", "econ")
	nonzero("response errors", "eresp")
	nonzero("retries", "wretr")
	nonzero("redispatches", "wredis")
	nonzero("aborted by the client", "cli_abrt")
	nonzero("aborted by the server", "srv_abrt")
	nonzero("failed checks", "chkfail")
	nonzero("went down", "chkdown")
	nonzero("seconds down", "downtime")
	if kind != haproxystat.KindFrontend {
		nonzero("seconds since its state changed", "lastchg")
	}
	return head + ": " + state + "; " + strings.Join(parts, ", ") + "\n"
}

func zeroIfEmpty(s string) string {
	if s == "" {
		return "0"
	}
	return s
}
