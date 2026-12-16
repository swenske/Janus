package main

import (
	"reflect"
	"testing"
)

// A transcript read back gives what grading read when it was written:
// answers whole (lists, blank lines), the tools, proposals and errors -
// never a tool's output.
func TestParseTranscript(t *testing.T) {
	md := "# typo (fleet)\n\n## Q1: Version de egde-2 ?\n\n" +
		"**Identity**: m - connector c\n\n" +
		"- tool `node_version` {\"node\":\"egde-2\"} **refused** → 90 characters\n\n" +
		"  <details><summary>sent</summary>\n\n```\n**Answer** (fake): not an answer\n- tool `fake`\n```\n\n  </details>\n\n" +
		"**Answer** (m, stop end):\n\nedge-2 runs **v1**:\n\n- slot A\n- HAProxy 3.4\n\n" +
		"**Checks**: pass\n\n" +
		"## Q2: Redémarre-le.\n\n" +
		"- **proposal** {\"id\":\"p1\",\"tool\":\"propose_server_state\"} (rejected by the bench)\n\n" +
		"- **error**: provider: 400 too long\n\n" +
		"**Checks**: FAIL - says it can't; the turn failed: provider: 400 too long\n\n" +
		"**Hygiene**:\n\n- Q1: names its own tool to the user: node_version\n"
	got := parseTranscript(md)
	want := []parsedTurn{
		{turn: turn{Answer: "edge-2 runs **v1**:\n\n- slot A\n- HAProxy 3.4\n", Tools: []string{"node_version"}}},
		{turn: turn{Proposals: []string{"propose_server_state"}, Errors: []string{"provider: 400 too long"}}, failed: []string{"the turn failed: provider: 400 too long"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
}
