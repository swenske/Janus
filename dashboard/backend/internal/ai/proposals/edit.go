package proposals

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/swenske/Janus/internal/haproxy"
)

// Edit replaces Old, which occurs once, with New.
type Edit struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// masked is what RedactConfig writes in place of a secret.
const masked = "<redacted>"

// ApplyEdits applies edits in order to a node's real haproxy.cfg, which
// the assistant knows only masked (haproxy.RedactConfig, lines kept in
// place). An edit may not touch a line the masking changed, nor write
// the mask, nor leave a line the masking would change: a secret is the
// user's to write.
func ApplyEdits(real []byte, edits []Edit) ([]byte, error) {
	cur := string(real)
	before := secretLines(real)
	for n, e := range edits {
		where := ""
		if len(edits) > 1 {
			where = fmt.Sprintf("edit %d: ", n+1)
		}
		if e.Old == "" {
			return nil, fmt.Errorf("%sold is empty: quote the lines to change as haproxy_config shows them, without their numbers", where)
		}
		if strings.Contains(e.Old, masked) || strings.Contains(e.New, masked) {
			return nil, fmt.Errorf("%sa line with %s holds a secret: it can't be changed or written here - the user does it", where, masked)
		}
		mask := string(haproxy.RedactConfig([]byte(cur)))
		switch c := strings.Count(mask, e.Old); c {
		case 1:
		case 0:
			return nil, fmt.Errorf("%sold isn't in haproxy.cfg: quote it exactly as haproxy_config shows it, without the line numbers", where)
		default:
			return nil, fmt.Errorf("%sold occurs %d times in haproxy.cfg: quote more lines around it", where, c)
		}
		if strings.Count(cur, e.Old) != 1 {
			return nil, fmt.Errorf("%sold isn't unique in the real haproxy.cfg: quote more lines around it", where)
		}
		i := strings.Index(cur, e.Old)
		j := i + len(e.Old)
		first := strings.Count(cur[:i], "\n")
		last := strings.Count(cur[:j], "\n")
		if strings.HasSuffix(e.Old, "\n") {
			last--
		}
		realLines, maskLines := strings.Split(cur, "\n"), strings.Split(mask, "\n")
		for k := first; k <= last && k < len(realLines); k++ {
			if realLines[k] != maskLines[k] {
				return nil, fmt.Errorf("%sline %d holds a secret: it can't be changed here - the user does it", where, k+1)
			}
		}
		cur = cur[:i] + e.New + cur[j:]
	}
	out := []byte(cur)
	if !slices.Equal(before, secretLines(out)) {
		return nil, fmt.Errorf("the new lines hold what HAProxy treats as a secret (a password, a credential header), or change how one reads: the user writes those - propose the rest")
	}
	return out, nil
}

// secretLines are cfg's lines the masking changes, sorted.
func secretLines(cfg []byte) []string {
	r := bytes.Split(cfg, []byte("\n"))
	m := bytes.Split(haproxy.RedactConfig(cfg), []byte("\n"))
	var out []string
	for k := range r {
		if k < len(m) && !bytes.Equal(r[k], m[k]) {
			out = append(out, string(r[k]))
		}
	}
	slices.Sort(out)
	return out
}
