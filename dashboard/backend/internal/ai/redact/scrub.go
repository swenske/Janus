// Package redact is what the AI assistant puts between the fleet and an
// AI provider: a Scrubber that removes secrets from everything sent -
// always - and a Pseudonymizer that replaces addresses and names with
// stable aliases when the Controller's policy asks for it.
//
// Tools never ask a node for what holds secrets (BGP/VRRP/Consul
// configurations, private keys, files); the Scrubber is the net under
// that rule, for what a node returns as data: a log line with a token
// in a URL, an Authorization header in `show errors`, a password left in
// a haproxy.cfg comment (haproxy.RedactConfig doesn't mask comments).
package redact

import (
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/swenske/Janus/internal/scrub"
)

// Mark replaces a secret the Scrubber removed.
const Mark = "[secret removed]"

type rule struct {
	re   *regexp.Regexp
	with string // a replacement template ($1...)
}

var rules = []rule{
	// Janus's own: API tokens (janus_<id>_<secret>) and enrollment
	// tokens (janus-enroll_<id>_<secret>), both hex.
	{regexp.MustCompile(`\bjanus(?:-enroll)?_[0-9a-f]{6,}_[0-9a-f]{16,}\b`), Mark},
	// Credential headers, wherever they are: a request in `show errors`
	// ("00016  Authorization: Basic ..."), an httpchk line, a log.
	{regexp.MustCompile(`(?i)\b((?:proxy-)?authorization|set-cookie|cookie|x-api-key|x-auth-token)(\s*:\s*)[^\r\n]+`), "$1$2" + Mark},
	// A bearer token outside a header.
	{regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`), "$1" + Mark},
	// user:pass@ in a URL.
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^/\s:@'"]+:[^/\s@'"]+@`), "$1" + Mark + "@"},
	// Query parameters that carry a credential.
	{regexp.MustCompile(`(?i)([?&;](?:access_token|id_token|refresh_token|token|apikey|api_key|key|password|passwd|pwd|secret|sig|signature|auth|session|sessionid|code)=)[^&\s"'<>]+`), "$1" + Mark},
	// JWTs.
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{8,}`), Mark},
	// Provider and cloud keys.
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`), Mark},
	{regexp.MustCompile(`\bsk-(?:ant-)?[A-Za-z0-9_-]{20,}`), Mark},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`), Mark},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`), Mark},
	{regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), Mark},
	// key = value pairs naming a secret, in whatever format a node or a
	// user pasted (JSON, env, ini).
	{regexp.MustCompile(`(?i)("?\b(?:password|passwd|secret|secret_key|private_key|api_key|apikey|access_key|auth_token|token)"?\s*[:=]\s*)("[^"]{4,}"|'[^']{4,}'|[^\s,;"']{4,})`), "$1" + Mark},
}

// minLearnt: a learnt secret shorter than this is not replaced wherever
// it appears - "admin" or "1234" would cut ordinary words.
const minLearnt = 6

// Scrubber removes secrets from text. Its zero value applies the fixed
// rules; Learn adds the exact values a conversation is known to hold
// (the words haproxy.RedactConfig masked in a node's configuration, which
// `haproxy -c` may quote back in an error).
type Scrubber struct {
	mu     sync.Mutex
	learnt []string // longest first
}

// Learn adds secrets to replace wherever they appear.
func (s *Scrubber) Learn(secrets ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range secrets {
		v = strings.TrimSpace(v)
		if len(v) < minLearnt || v == Mark {
			continue
		}
		dup := false
		for _, have := range s.learnt {
			if have == v {
				dup = true
				break
			}
		}
		if !dup {
			s.learnt = append(s.learnt, v)
		}
	}
	sort.Slice(s.learnt, func(i, j int) bool { return len(s.learnt[i]) > len(s.learnt[j]) })
}

// Learnt is what Learn added, to keep with the conversation.
func (s *Scrubber) Learnt() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.learnt...)
}

// Text returns in without its secrets, and how many were removed.
func (s *Scrubber) Text(in string) (string, int) {
	n := 0
	out := string(scrub.PrivateKeys([]byte(in), "[private key removed]"))
	if out != in {
		n++
	}
	if c := string(scrub.Codes([]byte(out), "[pairing code removed]")); c != out {
		out = c
		n++
	}
	for _, r := range rules {
		out = r.re.ReplaceAllStringFunc(out, func(m string) string {
			n++
			return r.re.ReplaceAllString(m, r.with)
		})
	}
	s.mu.Lock()
	learnt := s.learnt
	s.mu.Unlock()
	for _, v := range learnt {
		if c := strings.Count(out, v); c > 0 {
			out = strings.ReplaceAll(out, v, Mark)
			n += c
		}
	}
	return out, n
}

// ConfigSecrets lists the words haproxy.RedactConfig took out of a
// configuration: real and redacted have the same lines (RedactConfig
// keeps them in place), and every word of a changed line that isn't in
// the redacted line is a secret.
func ConfigSecrets(real, redacted []byte) []string {
	rl := strings.Split(string(real), "\n")
	dl := strings.Split(string(redacted), "\n")
	var out []string
	for i := range rl {
		if i >= len(dl) || rl[i] == dl[i] {
			continue
		}
		kept := map[string]bool{}
		for _, w := range strings.Fields(dl[i]) {
			kept[w] = true
		}
		for _, w := range strings.Fields(rl[i]) {
			if !kept[w] {
				out = append(out, w)
			}
		}
	}
	return out
}
