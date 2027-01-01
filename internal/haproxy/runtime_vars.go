package haproxy

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// "proc.name: type=sint value=<12>", as HAProxy 3.0 to 3.4 answer "get
// var".
var procVarLine = regexp.MustCompile(`^(\S+): type=(\w+) value=<(.*)>$`)

// ProcVar reads a process-wide integer variable ("proc.name") of the
// running HAProxy - what a configuration counts with set-var. A variable
// that isn't set, or isn't an integer, is an error.
func (m *Manager) ProcVar(name string) (int64, error) {
	if !strings.HasPrefix(name, "proc.") || strings.ContainsAny(name, " \t\n;") {
		return 0, fmt.Errorf("%q isn't a process variable's name", name)
	}
	out, err := m.statsCommand("get var " + name)
	if err != nil {
		return 0, err
	}
	return parseProcVar(name, string(out))
}

func parseProcVar(name, out string) (int64, error) {
	line := strings.TrimSpace(out)
	g := procVarLine.FindStringSubmatch(line)
	if g == nil || g[1] != name {
		return 0, fmt.Errorf("get var %s: %s", name, line)
	}
	if g[2] != "sint" {
		return 0, fmt.Errorf("get var %s: a %s, not an integer", name, g[2])
	}
	return strconv.ParseInt(g[3], 10, 64)
}
