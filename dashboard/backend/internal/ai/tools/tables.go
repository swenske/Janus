package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/grpc"

	pb "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/haproxy"
)

func init() {
	register(&Tool{
		Name: "haproxy_tables",
		Description: "A node's stick tables: name, key type, size, entries in use, and the haproxy.cfg line declaring each - " +
			"what it stores (http_req_rate, conn_cur, gpc0...) and its expiry.",
		Effect: Read,
		RPCs:   []string{pb.HAProxyService_TableList_FullMethodName, pb.HAProxyService_GetConfig_FullMethodName},
		Schema: schema(nodeProp, "node"),
		run: func(ctx context.Context, env Env, in json.RawMessage) (string, error) {
			var a struct{ Node string }
			if err := decode(in, &a); err != nil {
				return "", err
			}
			n, u, err := env.Node(a.Node)
			if err != nil {
				return "", err
			}
			var tl *pb.TableListResponse
			err = doNode(ctx, n, u, pb.HAProxyService_TableList_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				var err error
				tl, err = hap(cc).TableList(ctx, empty)
				return err
			})
			if err != nil {
				return "", err
			}
			if len(tl.GetTables()) == 0 {
				return n.Name + " has no stick table.", nil
			}
			// The declarations, when the user may read the configuration.
			var cfg []byte
			_ = doNode(ctx, n, u, pb.HAProxyService_GetConfig_FullMethodName, func(ctx context.Context, cc *grpc.ClientConn) error {
				r, err := hap(cc).GetConfig(ctx, empty)
				cfg = r.GetConfig()
				return err
			})
			decl := StickTableLines(string(haproxy.RedactConfig(cfg)))
			var b strings.Builder
			fmt.Fprintf(&b, "%s's stick tables:\n", n.Name)
			for _, t := range tl.GetTables() {
				fmt.Fprintf(&b, "- %s: key type %s, size %d, %d entries in use", t.GetName(), t.GetType(), t.GetSize(), t.GetUsed())
				if d := decl[t.GetName()]; d != "" {
					fmt.Fprintf(&b, "; declared: %s", d)
				}
				b.WriteString("\n")
			}
			return strings.TrimSpace(b.String()), nil
		},
	})
}

// StickTableLines maps each table a configuration declares to its
// line: a proxy's "stick-table ..." (the table takes the proxy's name),
// a peers section's "table NAME ...".
func StickTableLines(cfg string) map[string]string {
	out := map[string]string{}
	section, name := "", ""
	for _, l := range strings.Split(cfg, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		f := strings.Fields(t)
		if l[0] != ' ' && l[0] != '\t' {
			section, name = f[0], ""
			if len(f) > 1 {
				name = f[1]
			}
			continue
		}
		switch {
		case f[0] == "stick-table" && (section == "backend" || section == "frontend" || section == "listen") && name != "":
			out[name] = t
		case f[0] == "table" && section == "peers" && len(f) > 1:
			// "peers P" tables are known to HAProxy as "P/NAME".
			out[name+"/"+f[1]] = t
			out[f[1]] = t
		}
	}
	return out
}
