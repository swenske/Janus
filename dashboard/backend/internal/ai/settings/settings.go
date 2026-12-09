// Package settings is the AI assistant's configuration: the connectors
// (each one's API key a secret) and the policy - off by default. Sealed
// with the Controller's master key, kept in backups and the standby's
// copy like Consul's and ACME's. JANUS_CONTROLLER_AI=off locks it off.
//
// Connectors are shared - an admin's, for everyone - or personal: an
// account's own (personal.go), when the policy allows them.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/egress"
	"github.com/swenske/Janus/dashboard/backend/internal/ai/provider"
	"github.com/swenske/Janus/internal/tlstrust"
)

// Sealer seals and opens secrets with the master key.
type Sealer interface {
	Seal(plaintext []byte, purpose string) ([]byte, error)
	Open(sealed []byte, purpose string) ([]byte, error)
}

const purpose = "ai"

// ErrLocked refuses turning the assistant on when the environment says
// off.
var ErrLocked = errors.New("the AI assistant is turned off by the Controller's environment (JANUS_CONTROLLER_AI=off)")

// Connector is a model provider an admin set up.
type Connector struct {
	ID   string        `json:"id"`
	Name string        `json:"name"`
	Kind provider.Kind `json:"kind"`
	// BaseURL: empty, the provider's public API.
	BaseURL string `json:"base_url,omitempty"`
	APIKey  string `json:"api_key,omitempty"` // secret
	// Model is the one a new conversation uses; Models those a user may
	// pick (empty: Model only).
	Model  string   `json:"model"`
	Models []string `json:"models,omitempty"`
	// Effort: Claude's (low ... max).
	Effort string `json:"effort,omitempty"`
	// NoFallbacks turns Claude's server-side fallback off.
	NoFallbacks bool   `json:"no_fallbacks,omitempty"`
	TLS         Trust  `json:"tls"`
	Proxy       string `json:"proxy,omitempty"`
	// AllowHTTP: a local model over plain http (loopback/private/ULA).
	AllowHTTP bool `json:"allow_http,omitempty"`
	// Compact: no table of contents in the prompt (a small local model).
	Compact bool `json:"compact,omitempty"`
	// Retention is what the admin noted of the provider's data
	// retention, shown to users in the notice.
	Retention string `json:"retention,omitempty"`

	// Personal: an account's own connector (its ID starts with
	// PersonalPrefix where conversations name it). It connects only to
	// public addresses and the private ones Policy.PrivateHosts lists,
	// never through a proxy, and spends no shared budget.
	Personal bool `json:"-"`
	guard    egress.Guard
}

// Trust is tlstrust.Trust without a client certificate.
type Trust struct {
	CAPEM       string `json:"ca_pem,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	ServerName  string `json:"server_name,omitempty"`
}

// TLS is t as tlstrust has it.
func (t Trust) TLS() tlstrust.Trust {
	return tlstrust.Trust{CAPEM: t.CAPEM, Fingerprint: t.Fingerprint, ServerName: t.ServerName}
}

// Host is where the connector sends conversations - what users are
// told.
func (c Connector) Host() string {
	base := c.BaseURL
	if base == "" {
		switch c.Kind {
		case provider.Anthropic:
			base = "https://api.anthropic.com"
		case provider.OpenAI:
			base = provider.DefaultOpenAIURL
		case provider.Gemini:
			base = provider.DefaultGeminiURL
		}
	}
	if i := strings.Index(base, "://"); i >= 0 {
		base = base[i+3:]
	}
	host, _, _ := strings.Cut(base, "/")
	return host
}

// Config is the connector's provider configuration, its HTTP client
// made from its settings.
func (c Connector) Config(model string) (provider.Config, error) {
	if model == "" {
		model = c.Model
	}
	pc := provider.Config{Kind: c.Kind, BaseURL: c.BaseURL, APIKey: c.APIKey, Model: model, Effort: c.Effort, Fallbacks: !c.NoFallbacks}
	if c.Kind == provider.Fake {
		return pc, nil
	}
	base := c.BaseURL
	if base == "" {
		base = "https://" + c.Host()
	}
	if c.Personal && c.guard == nil {
		return pc, errors.New("a personal connector without its address check")
	}
	hc, err := egress.New(base, egress.Options{Trust: c.TLS.TLS(), Proxy: c.Proxy, AllowHTTP: c.AllowHTTP, Guard: c.guard})
	if err != nil {
		return pc, err
	}
	pc.HTTP = hc
	return pc, nil
}

// Policy is who may use the assistant and how.
type Policy struct {
	Enabled bool `json:"enabled"`
	// MinRole: reader, operator or admin (an account's role, or its
	// highest grant's).
	MinRole string `json:"min_role"`
	// Default is the connector a new conversation uses.
	Default string `json:"default_connector"`
	// Pseudonymize replaces addresses and names with aliases before
	// anything leaves (secrets are always removed).
	Pseudonymize bool `json:"pseudonymize"`
	// Proposals: the assistant may propose changes (haproxy.cfg, a
	// server's state), each approved by the user who asked - off: it
	// reads only.
	Proposals bool `json:"proposals"`
	// GitHubOff keeps the assistant off the project on GitHub (releases,
	// issues, pull requests) - on by default: what it sends there is
	// its search words.
	GitHubOff bool `json:"github_off,omitempty"`
	// Personal lets each user add their own connectors - their own key,
	// their own local model - beside the shared ones.
	Personal bool `json:"personal_connectors,omitempty"`
	// PrivateHosts are the private addresses personal connectors may
	// reach (egress.ParseAllowed): every public one may.
	PrivateHosts []string `json:"private_hosts,omitempty"`
	// RetentionDays: conversations kept that long after their last
	// message.
	RetentionDays int `json:"retention_days"`
	// DailyTokens: a user's budget (input + output) on the shared
	// connectors, 0 = none; their own connectors spend none of it.
	DailyTokens int64 `json:"daily_tokens"`
	// MaxToolCalls in one turn.
	MaxToolCalls int `json:"max_tool_calls"`
	// NoticeVersion: users accept the notice again when it changes.
	NoticeVersion int `json:"notice_version"`
}

// Settings are the whole configuration.
type Settings struct {
	Policy     Policy      `json:"policy"`
	Connectors []Connector `json:"connectors"`
	// MCP: the tools offered to MCP clients (tokens marked for it).
	MCP bool `json:"mcp"`
}

// Defaults: off, readers and up, secrets removed but no pseudonyms, 30
// days, 30 tool calls a turn.
func Defaults() Settings {
	return Settings{Policy: Policy{MinRole: "reader", RetentionDays: 30, MaxToolCalls: 30, NoticeVersion: 1}}
}

// Connector is the connector named id (empty: the default).
func (s Settings) Connector(id string) (Connector, bool) {
	if id == "" {
		id = s.Policy.Default
	}
	for _, c := range s.Connectors {
		if c.ID == id {
			return c, true
		}
	}
	return Connector{}, false
}

// Redacted is s without its keys.
func (s Settings) Redacted() Settings {
	out := s.clone()
	for i := range out.Connectors {
		out.Connectors[i].APIKey = ""
	}
	return out
}

func (s Settings) clone() Settings {
	b, _ := json.Marshal(s)
	var out Settings
	_ = json.Unmarshal(b, &out)
	return out
}

// MergeSecrets fills each connector's key s leaves empty from saved's -
// only for the same connector sending to the same place: kind, URL,
// proxy, trust and http allowance unchanged. Otherwise an admin who
// can't read the key could send it to a server of their choice.
func (s *Settings) MergeSecrets(saved Settings) {
	for i := range s.Connectors {
		c := &s.Connectors[i]
		if c.APIKey != "" {
			continue
		}
		old, ok := saved.Connector(c.ID)
		if ok && old.Kind == c.Kind && strings.TrimRight(old.BaseURL, "/") == strings.TrimRight(c.BaseURL, "/") &&
			old.Proxy == c.Proxy && old.TLS == c.TLS && old.AllowHTTP == c.AllowHTTP {
			c.APIKey = old.APIKey
		}
	}
}

var (
	idPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)
	efforts      = map[string]bool{"": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}
	roles        = map[string]bool{"reader": true, "operator": true, "admin": true}
)

// Validate says what's wrong with s.
func (s Settings) Validate(allowFake bool) []string {
	var errs []string
	p := s.Policy
	if !roles[p.MinRole] {
		errs = append(errs, "min_role: reader, operator or admin")
	}
	if p.RetentionDays < 1 || p.RetentionDays > 3650 {
		errs = append(errs, "retention_days: 1 to 3650")
	}
	if p.MaxToolCalls < 1 || p.MaxToolCalls > 100 {
		errs = append(errs, "max_tool_calls: 1 to 100")
	}
	if p.DailyTokens < 0 {
		errs = append(errs, "daily_tokens: 0 (none) or more")
	}
	if _, err := egress.ParseAllowed(p.PrivateHosts); err != nil {
		errs = append(errs, "private_hosts: "+err.Error())
	}
	if len(p.PrivateHosts) > 100 {
		errs = append(errs, "private_hosts: 100 at most")
	}
	errs = append(errs, validateConnectors(s.Connectors, allowFake)...)
	if p.Enabled {
		// Personal connectors alone: no shared default needed.
		if _, ok := s.Connector(""); !ok && (!p.Personal || p.Default != "") {
			errs = append(errs, "default_connector: one of the connectors")
		}
	}
	return errs
}

// validateConnectors says what's wrong with each of l.
func validateConnectors(l []Connector, allowFake bool) []string {
	var errs []string
	seen := map[string]bool{}
	for _, c := range l {
		at := fmt.Sprintf("connector %q: ", c.ID)
		if !idPattern.MatchString(c.ID) || seen[c.ID] {
			errs = append(errs, at+"an id of lower-case letters, digits and -, unique")
		}
		seen[c.ID] = true
		switch c.Kind {
		case provider.Anthropic, provider.OpenAI, provider.Gemini:
		case provider.Fake:
			if !allowFake {
				errs = append(errs, at+"the test connector is for tests only")
			}
		default:
			errs = append(errs, at+"kind: anthropic, openai or gemini")
		}
		if strings.TrimSpace(c.Name) == "" || len(c.Name) > 64 {
			errs = append(errs, at+"a name (64 characters at most)")
		}
		if c.BaseURL != "" {
			if err := egress.CheckURL(c.BaseURL, egress.Options{AllowHTTP: c.AllowHTTP}); err != nil {
				errs = append(errs, at+"base_url: "+err.Error())
			}
		}
		if c.Kind == provider.OpenAI && c.BaseURL == "" && c.APIKey == "" {
			errs = append(errs, at+"OpenAI's API needs a key (a local server: give its base_url)")
		}
		if (c.Kind == provider.Anthropic || c.Kind == provider.Gemini) && c.APIKey == "" {
			errs = append(errs, at+"an API key")
		}
		for _, m := range append([]string{c.Model}, c.Models...) {
			if !modelPattern.MatchString(m) {
				errs = append(errs, at+fmt.Sprintf("model %q", m))
			}
		}
		if !efforts[c.Effort] {
			errs = append(errs, at+"effort: low, medium, high, xhigh or max")
		}
		if err := c.TLS.TLS().Validate(); err != nil {
			errs = append(errs, at+"tls: "+err.Error())
		}
		if strings.ContainsAny(c.APIKey, "\r\n") {
			errs = append(errs, at+"api_key: one line")
		}
		if len(c.Retention) > 200 {
			errs = append(errs, at+"retention: 200 characters at most")
		}
	}
	return errs
}

// Store keeps the settings, sealed, in dir.
type Store struct {
	dir    string
	key    Sealer
	locked bool
	// AllowFake admits the test connector (tests, the UI preview).
	AllowFake bool

	mu       sync.Mutex
	settings Settings
}

type stateFile struct {
	Sealed []byte `json:"sealed"`
}

// Open reads what dir holds - the defaults the first time. locked: the
// environment turned the assistant off.
func Open(dir string, key Sealer, locked bool) (*Store, error) {
	s := &Store{dir: dir, key: key, locked: locked, settings: Defaults()}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var st stateFile
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("ai settings: %w", err)
	}
	plain, err := key.Open(st.Sealed, purpose)
	if err != nil {
		return nil, fmt.Errorf("ai settings: %w", err)
	}
	if err := json.Unmarshal(plain, &s.settings); err != nil {
		return nil, fmt.Errorf("ai settings: %w", err)
	}
	return s, nil
}

// Locked: JANUS_CONTROLLER_AI=off.
func (s *Store) Locked() bool { return s.locked }

// Get is the settings, keys included; locked, the policy says off.
func (s *Store) Get() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.settings.clone()
	if s.locked {
		out.Policy.Enabled, out.MCP = false, false
	}
	return out
}

// Set replaces the settings: a key sent empty keeps the saved one (same
// connector, same destination).
func (s *Store) Set(next Settings) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked && (next.Policy.Enabled || next.MCP) {
		return Settings{}, ErrLocked
	}
	for i := range next.Connectors {
		c := &next.Connectors[i]
		c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
		c.APIKey = strings.TrimSpace(c.APIKey)
		c.Name = strings.TrimSpace(c.Name)
	}
	next.MergeSecrets(s.settings)
	if errs := next.Validate(s.AllowFake); len(errs) > 0 {
		return Settings{}, errors.New(strings.Join(errs, "; "))
	}
	// A changed notice (provider, host, pseudonyms) is accepted again.
	if noticeOf(next) != noticeOf(s.settings) {
		next.Policy.NoticeVersion = s.settings.Policy.NoticeVersion + 1
	} else {
		next.Policy.NoticeVersion = s.settings.Policy.NoticeVersion
	}
	prev := s.settings
	s.settings = next
	if err := s.saveLocked(); err != nil {
		s.settings = prev
		return Settings{}, err
	}
	return next.clone(), nil
}

// noticeOf is what users are told before they use the assistant.
func noticeOf(s Settings) string {
	var b strings.Builder
	fmt.Fprintf(&b, "pseudonymize=%v;proposals=%v;", s.Policy.Pseudonymize, s.Policy.Proposals)
	if s.Policy.GitHubOff {
		// Absent until a Controller turned it off: the notice users
		// accepted before stays theirs.
		b.WriteString("github=off;")
	}
	for _, c := range s.Connectors {
		fmt.Fprintf(&b, "%s=%s@%s(%s);", c.ID, c.Kind, c.Host(), c.Retention)
	}
	return b.String()
}

func (s *Store) saveLocked() error {
	plain, err := json.Marshal(s.settings)
	if err != nil {
		return err
	}
	sealed, err := s.key.Seal(plain, purpose)
	if err != nil {
		return err
	}
	b, err := json.Marshal(stateFile{Sealed: sealed})
	if err != nil {
		return err
	}
	return WriteDurable(filepath.Join(s.dir, "settings.json"), b)
}

// WriteDurable replaces path with data: tmp, fsync, rename, the
// directory's fsync.
func WriteDurable(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
