package clusters

import (
	"fmt"
	"strings"

	"github.com/swenske/Janus/internal/waf"
)

// The waf extension's policy as a domain a cluster manages (docs/guide/
// waf-extension.md "In a cluster"): a version's waf.json is every
// member's policy - what is inspected, the mode, the rules taken out -,
// locked there. It holds no secret and is never a template: the same on
// every member. What the engine matched on a member stays that member's.

// wafPolicy reads a version's waf.json as a node would: refused here
// with what a node would say of it - its rules are the engine's to
// check, on a member, when the version is applied.
func wafPolicy(data []byte) (*waf.Policy, error) {
	p, errs := waf.Parse(data)
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s: %s", WAFFile, strings.Join(errs, "; "))
	}
	return p, nil
}
