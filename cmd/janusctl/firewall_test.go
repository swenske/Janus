package main

import (
	"strings"
	"testing"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
)

func TestFirewallSecurityLine(t *testing.T) {
	const mine = "table inet filter {\n}\n"
	const table = "table inet janus_security {\n}\n"
	for _, tc := range []struct {
		name, ruleset string
		mode          janusv1beta1.SecurityMode
		want          string // what the line holds; "" no line
	}{
		{"observing", table, janusv1beta1.SecurityMode_SECURITY_MODE_OBSERVE, "refuse nothing"},
		{"blocking, beside a ruleset", mine + table, janusv1beta1.SecurityMode_SECURITY_MODE_BLOCK, "blocking"},
		{"not loaded", mine, janusv1beta1.SecurityMode_SECURITY_MODE_BLOCK, ""},
		{"off", table, janusv1beta1.SecurityMode_SECURITY_MODE_OFF, ""},
		{"nothing at all", "", janusv1beta1.SecurityMode_SECURITY_MODE_OBSERVE, ""},
	} {
		got := firewallSecurityLine([]byte(tc.ruleset), tc.mode)
		if (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want it to hold %q", tc.name, got, tc.want)
		}
	}
}
