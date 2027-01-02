package clusters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/swenske/Janus/internal/security"
)

// The security extension's policy as a cluster's domain (docs/cluster.md
// "Locks and drift", docs/guide/security-extension.md "In a cluster"): a
// version's security.json is the policy every member runs, locked there
// - a member joining gets it with the rest. What a node decides by
// itself stays that node's: its decisions, what is reported against an
// address, its refused fingerprints. One node's blocks reach the others
// through the Controller's sharing, not through the cluster.
//
// A list's credential is a secret, and a version never holds one: the
// policy carries its mask there (security.Secret), and the cluster keeps
// the credentials apart - sealed with the Controller's master key, or in
// a 0600 file for janusctl's, as the cluster CA's key and the balancer's
// secret are. An apply sends a member the policy with them; what a
// member gives back has them masked again, which is what drift compares.

// securityPolicy reads a version's security.json: a policy the node's
// own parser takes, with no credential in it.
func securityPolicy(data []byte) (*security.Policy, error) {
	p, errs := security.Parse(data)
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s: %s", SecurityFile, strings.Join(errs, "; "))
	}
	for _, l := range p.Lists {
		if l.Header != nil && l.Header.Value != security.Secret {
			return nil, fmt.Errorf("%s holds a credential (list %s's %s header): a version never does - write %q there and give the cluster the credential (janusctl cluster security-secret, or the cluster's page)", SecurityFile, l.Name, l.Header.Name, security.Secret)
		}
	}
	if p.HasProxyPassword() && p.Fetch.Proxy.Password != security.Secret {
		return nil, fmt.Errorf("%s holds the password of the lists' proxy: a version never does - write %q there and give the cluster the password under the name %s (janusctl cluster security-secret, or the cluster's page)", SecurityFile, security.Secret, security.ProxySecret)
	}
	return p, nil
}

// moduleBytes is what an apply of domain d sends a member: the rendered
// file, and for the security policy the same with the cluster's
// credentials in place of their masks.
func (e *Engine) moduleBytes(c *Cluster, d string, r *Rendered) ([]byte, error) {
	if d != "security" {
		return r.Modules[d], nil
	}
	return e.securityWithSecrets(c.ID, r.Modules[d])
}

func (e *Engine) securityWithSecrets(id string, masked []byte) ([]byte, error) {
	p, err := securityPolicy(masked)
	if err != nil {
		return nil, err
	}
	secrets, err := e.Store.SecuritySecrets(id)
	if err != nil {
		return nil, err
	}
	var missing []string
	for i := range p.Lists {
		l := &p.Lists[i]
		if l.Header == nil {
			continue
		}
		v, ok := secrets[l.Name]
		if !ok {
			missing = append(missing, l.Name)
			continue
		}
		l.Header = &security.Header{Name: l.Header.Name, Value: v}
	}
	if p.HasProxyPassword() {
		if v, ok := secrets[security.ProxySecret]; ok {
			p.SetProxyPassword(v)
		} else {
			missing = append(missing, security.ProxySecret)
		}
	}
	if len(missing) > 0 {
		return nil, &MissingCredentialsError{Lists: missing}
	}
	return p.Canonical(), nil
}

// noCredentialWords are in what an operation that stopped for a missing
// credential left as the cluster's error.
const noCredentialWords = "the cluster has no credential for"

// MissingCredentialsError is a security policy that can't be sent: the
// cluster holds no credential for some of its lists.
type MissingCredentialsError struct{ Lists []string }

func (e *MissingCredentialsError) Error() string {
	return fmt.Sprintf("%s: %s %s - give it first (janusctl cluster security-secret, or the cluster's page)", SecurityFile, noCredentialWords, listOf("list", e.Lists))
}

// KeptError is SetSecuritySecret's failure once the credential is kept:
// a member couldn't be given it, and the next apply sends it.
type KeptError struct{ Err error }

func (e *KeptError) Error() string { return e.Err.Error() }
func (e *KeptError) Unwrap() error { return e.Err }

func listOf(word string, names []string) string {
	if len(names) == 1 {
		return word + " " + names[0]
	}
	return word + "s " + strings.Join(names, ", ")
}

// --- the credentials, kept as the CA's key is ---

const (
	securitySecretsFile      = "security.secrets.sealed"
	securitySecretsPlainFile = "security.secrets"
	maxSecuritySecret        = 4096
)

var securityListName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func securityPurpose(id string) string { return "cluster/" + id + "/security" }

// SecuritySecrets are cluster id's lists' credentials, by list name.
func (s *Store) SecuritySecrets(id string) (map[string]string, error) {
	dir := s.clusterDir(id)
	var raw []byte
	if s.key == nil {
		b, err := os.ReadFile(filepath.Join(dir, securitySecretsPlainFile))
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		if err != nil {
			return nil, err
		}
		raw = b
	} else {
		sealed, err := os.ReadFile(filepath.Join(dir, securitySecretsFile))
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		if err != nil {
			return nil, err
		}
		if raw, err = s.key.Open(sealed, securityPurpose(id)); err != nil {
			return nil, fmt.Errorf("the security lists' credentials: %w - is this the master key they were sealed with?", err)
		}
	}
	out := map[string]string{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("the security lists' credentials: %v", err)
	}
	return out, nil
}

// setSecuritySecrets keeps the credentials for cluster id; none removes
// the file.
func (s *Store) setSecuritySecrets(id string, secrets map[string]string) error {
	dir := s.clusterDir(id)
	if len(secrets) == 0 {
		for _, f := range []string{securitySecretsFile, securitySecretsPlainFile} {
			if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	raw, err := json.Marshal(secrets)
	if err != nil {
		return err
	}
	if s.key == nil {
		return writeDurable(filepath.Join(dir, securitySecretsPlainFile), raw)
	}
	sealed, err := s.key.Seal(raw, securityPurpose(id))
	if err != nil {
		return fmt.Errorf("seal the security lists' credentials: %w", err)
	}
	return writeDurable(filepath.Join(dir, securitySecretsFile), sealed)
}

// SetSecuritySecret gives cluster id the credential of the policy's list
// named list - value "" takes it away - and sends the policy again, with
// it, to the members that run the cluster's version. The credential is
// kept even when a member couldn't be given it: the error says which,
// and the next apply sends it.
func (e *Engine) SetSecuritySecret(ctx context.Context, id, list, value, actor string) error {
	if list != security.ProxySecret && !securityListName.MatchString(list) {
		return fmt.Errorf("%q isn't a list's name: lowercase letters, digits and dashes, 32 at most", list)
	}
	if len(value) > maxSecuritySecret || strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("a credential is one line, %d bytes at most", maxSecuritySecret)
	}
	c, ok := e.Store.Get(id)
	if !ok {
		return ErrNotFound
	}
	secrets, err := e.Store.SecuritySecrets(id)
	if err != nil {
		return err
	}
	_, had := secrets[list]
	if value == "" {
		if !had {
			return fmt.Errorf("cluster %s has no credential for list %s", c.Name, list)
		}
		delete(secrets, list)
	} else {
		secrets[list] = value
	}
	if err := e.Store.setSecuritySecrets(id, secrets); err != nil {
		return err
	}
	names := make([]string, 0, len(secrets))
	for n := range secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	if _, err := e.Store.Update(id, func(c *Cluster) error {
		c.SecuritySecrets = names
		return nil
	}); err != nil {
		return err
	}
	switch {
	case value == "":
		e.Journal(id, actor, "security", "", 0, "the credential of list %s taken from the cluster: a version whose policy still asks for it can't be applied", list)
		return nil
	case had:
		e.Journal(id, actor, "security", "", 0, "the credential of list %s replaced", list)
	default:
		e.Journal(id, actor, "security", "", 0, "the credential of list %s given to the cluster: sent to its members with the policy, never shown again", list)
	}
	// An operation that stopped for want of a credential left its error
	// on the cluster: once none is missing, it no longer says anything
	// true - the version waits to be applied, and the cluster says that.
	if _, missing := e.SecuritySecretsMissing(id); len(missing) == 0 {
		_, _ = e.Store.Update(id, func(c *Cluster) error {
			if strings.Contains(c.Error, noCredentialWords) {
				c.Error = ""
			}
			return nil
		})
	}
	if err := e.resendSecurity(ctx, id, actor); err != nil {
		return &KeptError{Err: err}
	}
	return nil
}

// resendSecurity applies the security policy again, with the cluster's
// credentials, on the members that run its version: a credential changed.
func (e *Engine) resendSecurity(ctx context.Context, id, actor string) error {
	c, ok := e.Store.Get(id)
	if !ok {
		return ErrNotFound
	}
	if !c.Manages("security") || c.Desired == 0 {
		return nil
	}
	v, err := e.Store.Version(id, c.Desired)
	if err != nil {
		return err
	}
	if v.Content[SecurityFile] == nil {
		return nil
	}
	st := e.Store.State(id)
	var failed []string
	for _, m := range c.Members {
		if st.Members[m.Name].Applied != c.Desired {
			continue // the next apply gives it the version, the credentials with it
		}
		r, err := Render(v, c, m.Name)
		if err != nil {
			return err
		}
		cfg, err := e.moduleBytes(c, "security", r)
		var missing *MissingCredentialsError
		if errors.As(err, &missing) {
			// Another list's credential is still to come: nothing to
			// send yet, and nothing wrong - the cluster says which.
			return nil
		}
		if err != nil {
			return err
		}
		if err := e.Nodes.ModuleApply(ctx, m, "security", cfg, false); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", m.Name, err))
			continue
		}
		e.Journal(id, actor, "security", m.Name, c.Desired, "%s's security policy applied again with the cluster's credentials", m.Name)
	}
	if len(failed) > 0 {
		return fmt.Errorf("the credential is kept, but not every member has it yet - the next apply sends it: %s", strings.Join(failed, "; "))
	}
	return nil
}

// securitySecretsNeeded are the lists of version v's policy that take a
// credential, in the policy's order.
func securitySecretsNeeded(v *Version) []string {
	b := v.Content[SecurityFile]
	if b == nil {
		return nil
	}
	p, err := securityPolicy(b)
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range p.Lists {
		if l.Header != nil && !slices.Contains(out, l.Name) {
			out = append(out, l.Name)
		}
	}
	if p.HasProxyPassword() {
		out = append(out, security.ProxySecret)
	}
	return out
}

// SecuritySecretsMissing are the lists that need a credential cluster
// id doesn't hold, and the version that asks for them: its newest one -
// what the next apply sends, the one an apply just stopped on -, else the
// one its members run. What the cluster's page and `janusctl cluster
// security-secret` say; version 0: nothing is missing.
func (e *Engine) SecuritySecretsMissing(id string) (version int, lists []string) {
	c, ok := e.Store.Get(id)
	if !ok || !c.Manages("security") {
		return 0, nil
	}
	candidates := []int{c.Desired}
	if all, err := e.Store.Versions(id); err == nil {
		newest := 0
		for _, v := range all {
			newest = max(newest, v.Version)
		}
		if newest > c.Desired {
			candidates = []int{newest, c.Desired}
		}
	}
	for _, n := range candidates {
		if n == 0 {
			continue
		}
		v, err := e.Store.Version(id, n)
		if err != nil {
			continue
		}
		var out []string
		for _, name := range securitySecretsNeeded(v) {
			if !slices.Contains(c.SecuritySecrets, name) {
				out = append(out, name)
			}
		}
		if len(out) > 0 {
			return n, out
		}
	}
	return 0, nil
}
