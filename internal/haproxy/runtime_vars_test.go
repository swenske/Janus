package haproxy

import "testing"

// As HAProxy 3.0, 3.2 and 3.4 answer.
func TestParseProcVar(t *testing.T) {
	if n, err := parseProcVar("proc.janus_waf_refused", "proc.janus_waf_refused: type=sint value=<394>\n\n"); err != nil || n != 394 {
		t.Errorf("a counter: %d, %v", n, err)
	}
	for _, out := range []string{
		"proc.janus_waf_refused: not found\n",
		"proc.other: type=sint value=<3>\n",
		"proc.janus_waf_refused: type=str value=<3>\n",
		"",
	} {
		if _, err := parseProcVar("proc.janus_waf_refused", out); err == nil {
			t.Errorf("%q passed for an integer", out)
		}
	}
	m := &Manager{}
	for _, name := range []string{"txn.x", "proc.x; shutdown", "proc.x\nshow info"} {
		if _, err := m.ProcVar(name); err == nil {
			t.Errorf("%q passed for a process variable's name", name)
		}
	}
}
