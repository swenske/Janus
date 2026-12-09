package proposals

import (
	"fmt"
	"strings"
)

// maxDiffLines bounds the lines compared line by line once the common
// head and tail are set aside; past it the middle shows as replaced.
const maxDiffLines = 800

// Diff shows how b differs from a, line by line: "@@ line N @@" hunks,
// context lines starting with a space, removed "-", added "+".
func Diff(a, b string, context int) string {
	x, y := splitLines(a), splitLines(b)
	head := 0
	for head < len(x) && head < len(y) && x[head] == y[head] {
		head++
	}
	tail := 0
	for tail < len(x)-head && tail < len(y)-head && x[len(x)-1-tail] == y[len(y)-1-tail] {
		tail++
	}
	mx, my := x[head:len(x)-tail], y[head:len(y)-tail]
	if len(mx) == 0 && len(my) == 0 {
		return ""
	}
	type op struct {
		k    byte
		line string
		at   int // its line number in a (in b for an addition)
	}
	var ops []op
	for i := 0; i < head; i++ {
		ops = append(ops, op{' ', x[i], i + 1})
	}
	if len(mx) > maxDiffLines || len(my) > maxDiffLines {
		for i, l := range mx {
			ops = append(ops, op{'-', l, head + i + 1})
		}
		for i, l := range my {
			ops = append(ops, op{'+', l, head + i + 1})
		}
	} else {
		// The longest common subsequence of the middles.
		n, m := len(mx), len(my)
		lcs := make([][]int32, n+1)
		for i := range lcs {
			lcs[i] = make([]int32, m+1)
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if mx[i] == my[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else {
					lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
				}
			}
		}
		i, j := 0, 0
		for i < n || j < m {
			switch {
			case i < n && j < m && mx[i] == my[j]:
				ops = append(ops, op{' ', mx[i], head + i + 1})
				i++
				j++
			case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
				ops = append(ops, op{'-', mx[i], head + i + 1})
				i++
			default:
				ops = append(ops, op{'+', my[j], head + j + 1})
				j++
			}
		}
	}
	for i := len(x) - tail; i < len(x); i++ {
		ops = append(ops, op{' ', x[i], i + 1})
	}
	// Hunks: the changes with context lines around them.
	keep := make([]bool, len(ops))
	for i, o := range ops {
		if o.k == ' ' {
			continue
		}
		for k := max(0, i-context); k <= min(len(ops)-1, i+context); k++ {
			keep[k] = true
		}
	}
	var out strings.Builder
	for i := 0; i < len(ops); i++ {
		if !keep[i] {
			continue
		}
		if i == 0 || !keep[i-1] {
			fmt.Fprintf(&out, "@@ line %d @@\n", ops[i].at)
		}
		out.WriteByte(ops[i].k)
		out.WriteString(ops[i].line)
		out.WriteByte('\n')
	}
	return out.String()
}

// Counts are the lines b adds and removes against a.
func Counts(diff string) (added, removed int) {
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+"):
			added++
		case strings.HasPrefix(l, "-"):
			removed++
		}
	}
	return added, removed
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
