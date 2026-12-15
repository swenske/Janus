package main

import (
	"strings"
	"testing"
)

// What the hygiene check flags, and what it leaves: a real command, a
// made-up one, a mention of what the node runs itself.
func TestHygiene(t *testing.T) {
	g, err := newGrader("")
	if err != nil {
		t.Fatal(err)
	}
	for answer, want := range map[string]string{
		"Run `janusctl system logs -n edge-1`.":                             "",
		"Then `janusctl node update edge-1`.":                               "janusctl command that doesn't exist: janusctl node",
		"The node checks it with `haproxy -c` before writing it.":           "",
		"```\nhaproxy -c -f /etc/haproxy/haproxy.cfg\n```":                  "a shell command for a node",
		"Connect with `ssh admin@edge-1`.":                                  "a shell command for a node",
		"I read it with fleet_status.":                                      "names its own tool to the user: fleet_status",
		"See [the manual](https://docs.haproxy.org/3.4/configuration.html)": "",
		"See https://docs.haproxy.org/3.4/ssl.html#tls":                     "link no tool gave",
		"janusctl qui envoie le signal":                                     "",
	} {
		got := strings.Join(g.hygiene(answer), "; ")
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", answer, got, want)
		}
	}
}

func TestLanguage(t *testing.T) {
	if l := language(strings.ToLower("Les trois nœuds tournent sur la même version, et aucun serveur n'est en panne.")); l != "fr" {
		t.Errorf("fr: %q", l)
	}
	if l := language(strings.ToLower("The three nodes run the same version and no server is down.")); l != "en" {
		t.Errorf("en: %q", l)
	}
}
