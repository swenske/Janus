package security

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/swenske/Janus/internal/events"
	"github.com/swenske/Janus/internal/haproxy"
)

// countriesDir is where the countries' prefixes are kept, in Dir: a rule
// by country holds as soon as the node starts, and on a node that gets
// them from elsewhere. The other lists aren't kept.
const countriesDir = "security-countries"

// CountryData is a country's prefixes of one family, as last fetched.
type CountryData struct {
	Source    string         `json:"source"` // the URL they came from
	FetchedAt time.Time      `json:"fetched_at"`
	Content   string         `json:"content"` // the daemon's name for them
	V4        []netip.Prefix `json:"v4,omitempty"`
	V6        []netip.Prefix `json:"v6,omitempty"`
	savedAt   time.Time
}

// Contains reports whether the country has addr. The prefixes are sorted,
// none inside another.
func (d *CountryData) Contains(addr netip.Addr) bool {
	if d == nil {
		return false
	}
	ps := d.V6
	if addr.Is4() {
		ps = d.V4
	}
	i, found := slices.BinarySearchFunc(ps, addr, func(p netip.Prefix, a netip.Addr) int { return p.Addr().Compare(a) })
	return found || i > 0 && ps[i-1].Contains(addr)
}

func countryPath(list string) string {
	return filepath.Join(Dir, countriesDir, list+".json.gz")
}

func saveCountry(list string, d *CountryData) error {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	if err := json.NewEncoder(gz).Encode(d); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return writeDurable(countryPath(list), b.Bytes())
}

func loadCountry(list string) (*CountryData, error) {
	f, err := os.Open(countryPath(list))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	var d CountryData
	if err := json.NewDecoder(io.LimitReader(gz, 64<<20)).Decode(&d); err != nil {
		return nil, err
	}
	if len(d.V4)+len(d.V6) == 0 {
		return nil, errors.New("no address in it")
	}
	d.savedAt = d.FetchedAt
	return &d, nil
}

// useCountries makes the data of the policy in force's countries ready:
// what the node has of them in memory, or keeps on STATE. Called with the
// lock held, before the rules are made.
func (m *Manager) useCountries() {
	next := map[string]*CountryData{}
	if m.active != nil {
		for _, l := range m.active.Countries.lists() {
			d := m.countries[l.Name]
			if d == nil || d.Source != l.URL {
				var err error
				if d, err = loadCountry(l.Name); err != nil && !errors.Is(err, os.ErrNotExist) {
					log.Printf("security: %s: %v", countryPath(l.Name), err)
				}
			}
			// Another source, another set of addresses.
			if d != nil && d.Source == l.URL {
				next[l.Name] = d
			}
		}
	}
	m.countries = next
	m.makeCountrySets()
}

// makeCountrySets makes the node's rules from the countries' data.
func (m *Manager) makeCountrySets() {
	m.countrySets = nil
	m.judging = judgingOf(m.active, m.countries, m.judging)
	if m.active == nil || m.active.Countries == nil {
		return
	}
	for _, r := range m.active.Countries.Rules {
		if r.Scope != ScopeNode {
			continue
		}
		s := CountrySet{
			Name: r.Name, Only: len(r.Only) > 0, Ports: r.Ports, Refuse: r.Blocks() && m.active.ModeOr() == ModeBlock,
			Ready4: m.judging[r.Name+":4"], Ready6: m.judging[r.Name+":6"],
		}
		for _, code := range r.Codes() {
			for _, f := range families {
				if d := m.countries[countryList(code, f)]; d != nil {
					s.V4, s.V6 = append(s.V4, d.V4...), append(s.V6, d.V6...)
				}
			}
		}
		m.countrySets = append(m.countrySets, s)
	}
}

// forgetCountries removes from STATE the countries the saved policy
// doesn't name.
func (m *Manager) forgetCountries() {
	keep := map[string]bool{}
	if m.saved != nil {
		for _, l := range m.saved.Countries.lists() {
			keep[l.Name+".json.gz"] = true
		}
	}
	dir := filepath.Join(Dir, countriesDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !keep[e.Name()] {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// syncCountries brings the country rules in step with what the daemon
// has. Called without the lock.
func (m *Manager) syncCountries(st GuardStatus) {
	m.mu.Lock()
	p, now := m.active, m.now()
	wanted := map[string]List{}
	if p != nil && p.Countries != nil {
		for _, l := range p.Countries.lists() {
			wanted[l.Name] = l
		}
	}
	type todo struct {
		list List
		at   time.Time
	}
	var todos []todo
	for _, gl := range st.Lists {
		l, ok := wanted[gl.Name]
		if !ok || gl.Content == "" {
			continue
		}
		d := m.countries[gl.Name]
		if d == nil || d.Content != gl.Content {
			todos = append(todos, todo{l, gl.FetchedAt})
			continue
		}
		// The same addresses, fetched again: only their date moves - on
		// STATE once a day, which is enough to tell data gone old.
		if gl.FetchedAt.After(d.FetchedAt) {
			next := *d
			next.FetchedAt = gl.FetchedAt
			if now.Sub(d.savedAt) > 24*time.Hour {
				next.savedAt = now
				if err := saveCountry(gl.Name, &next); err != nil {
					log.Printf("security: %v", err)
				}
			}
			m.countries[gl.Name] = &next
		}
	}
	if len(todos) == 0 && m.countriesRefused && m.loaded && len(m.countrySets) > 0 {
		m.applyCountries()
	}
	m.mu.Unlock()
	if len(todos) == 0 {
		return
	}
	got := map[string]*CountryData{}
	for _, t := range todos {
		c, err := m.Guard.List(t.list.Name)
		if err != nil {
			m.mu.Lock()
			m.guardEr = err.Error()
			m.mu.Unlock()
			continue
		}
		if len(c.V4)+len(c.V6) == 0 {
			continue
		}
		d := &CountryData{Source: t.list.URL, FetchedAt: t.at, Content: c.Content, V4: c.V4, V6: c.V6, savedAt: now}
		if err := saveCountry(t.list.Name, d); err != nil {
			log.Printf("security: %s isn't kept across a reboot: %v", t.list.Name, err)
		}
		got[t.list.Name] = d
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != p || len(got) == 0 {
		return // another policy meanwhile: the next look
	}
	for name, d := range got {
		m.countries[name] = d
		log.Printf("security: %s loaded: %d prefix(es)", name, len(d.V4)+len(d.V6))
		events.Publish("security.list_loaded", map[string]any{"list": name, "entries": len(d.V4) + len(d.V6)})
	}
	m.makeCountrySets()
	m.remember()
	if m.loaded && len(m.countrySets) > 0 {
		m.applyCountries()
	}
	m.syncCountryMaps()
}

// applyCountries gives the kernel the node's country rules; refused, the
// ones it had stay, and the next look tries again. Called with the lock
// held.
func (m *Manager) applyCountries() {
	const what = "the country rules: "
	err := m.ApplyNFT(CountriesDocument(m.countrySets))
	m.countriesRefused = err != nil
	switch {
	case err != nil:
		m.lastErr = what + err.Error()
		log.Printf("security: %s", m.lastErr)
	case strings.HasPrefix(m.lastErr, what):
		m.lastErr = ""
	}
}

// syncCountryMaps makes HAProxy's two maps from the policy, the
// countries' data and the allowed addresses as they are now, and gives
// them to the running HAProxy: it isn't reloaded for a country's
// addresses, its counts would start over. Called with the lock held.
func (m *Manager) syncCountryMaps() {
	if m.makeCountryMaps() {
		go m.pushCountryMaps()
	}
}

// makeCountryMaps makes the two maps; whether they changed. Called with
// the lock held.
func (m *Manager) makeCountryMaps() bool {
	var allowed []netip.Prefix
	hasRule := m.active != nil && m.active.Countries != nil && slices.ContainsFunc(m.active.Countries.Rules, func(r CountryRule) bool { return r.Scope == ScopeFrontend })
	p := m.active
	if !hasRule || m.Skip != "" {
		p = nil
	} else {
		v4, v6 := m.rules().allowed()
		allowed = append(v4, v6...)
	}
	next := countryMapsOf(p, m.countries, m.judging, allowed, p.ModeOr() == ModeBlock)
	prev := m.countryMaps.Swap(next)
	if prev == nil {
		return p != nil
	}
	return *prev != *next
}

// loadedCountryMaps are the country maps' contents, empty ones before the first.
func (m *Manager) loadedCountryMaps() *countryMaps {
	if c := m.countryMaps.Load(); c != nil {
		return c
	}
	return countryMapsOf(nil, nil, nil, nil, false)
}

// pushCountryMaps writes the maps' files and replaces the maps of the
// running HAProxy.
func (m *Manager) pushCountryMaps() {
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	if m.HAProxyDir == "" {
		return
	}
	maps := m.loadedCountryMaps()
	dir := filepath.Join(m.HAProxyDir, MapsDir)
	countries, rules := filepath.Join(dir, CountriesMap), filepath.Join(dir, CountryRulesMap)
	for _, f := range [][2]string{{countries, maps.countries}, {rules, maps.rules}} {
		if err := writeIfChanged(f[0], []byte(f[1])); err != nil {
			log.Printf("security: %v", err)
		}
	}
	if m.HAProxy == nil || !m.HAProxy.Running() || len(m.countryFrontends()) == 0 {
		return
	}
	replace := func(path, content string) bool {
		err := m.HAProxy.MapReplace(path, strings.Split(strings.TrimPrefix(content, mapHeader), "\n"))
		if err != nil && !errors.Is(err, haproxy.ErrNotFound) {
			log.Printf("security: HAProxy's %s: %v - tried again", filepath.Base(path), err)
			return false
		}
		return true
	}
	// Two maps, each replaced at once, and no moment when the rules are
	// not there: a client refused before and after would get in between
	// (a large country takes HAProxy a second). The countries go first:
	// the earlier rules judge them as they did, or as the new ones will -
	// rules ahead of their countries would refuse whom they let in. Nor
	// are they taken off a HAProxy that just started: it read the files.
	if m.pushed.rules != maps.rules {
		if r := eased(m.pushed.rules, maps.rules); r != m.pushed.rules {
			if !replace(rules, r) {
				return
			}
			m.pushed.rules = r
		}
	}
	if m.pushed.countries != maps.countries {
		if !replace(countries, maps.countries) {
			return
		}
		m.pushed.countries = maps.countries
	}
	if m.pushed.rules != maps.rules && replace(rules, maps.rules) {
		m.pushed.rules = maps.rules
	}
}

// eased is the rules HAProxy has, letting in the addresses of no known
// country wherever next does: a rule whose countries' addresses are gone
// waits for them, and would refuse its own clients once they left the
// map.
func eased(rules, next string) string {
	for l := range strings.Lines(next) {
		key, verdict, _ := strings.Cut(strings.TrimSpace(l), " ")
		if verdict != countryPass || !strings.HasSuffix(key, ":"+unknown4) && !strings.HasSuffix(key, ":"+unknown6) {
			continue
		}
		for _, v := range []string{countryRefuse, countryObserve} {
			rules = strings.Replace(rules, "\n"+key+" "+v+"\n", "\n"+key+" "+countryPass+"\n", 1)
		}
	}
	return rules
}

func (m *Manager) countryFrontends() map[string][]string {
	if m.HAProxyConfig == nil {
		return nil
	}
	return CountryFrontends(m.HAProxyConfig())
}

// countryTally is what HAProxy counted for the frontends' rules since the
// module's rules were loaded: a new process counts from nothing.
type countryTally struct {
	pid   int
	last  map[string]int64
	total map[string]uint64
}

// startCountries takes what a HAProxy older than this janusd had counted
// as the point to count from. Once, at the start and not at the first
// look: a first policy's matches before that look would be left out.
func (m *Manager) startCountries(pid int) {
	m.countCountries(pid)
	m.tallyMu.Lock()
	defer m.tallyMu.Unlock()
	if m.tally.last == nil {
		m.tally.last = map[string]int64{}
	}
}

// countCountries reads what the frontends' rules matched in HAProxy.
func (m *Manager) countCountries(pid int) {
	m.mu.Lock()
	var names []string
	if m.active != nil && m.active.Countries != nil {
		for _, r := range m.active.Countries.Rules {
			if r.Scope == ScopeFrontend {
				names = append(names, r.Name)
			}
		}
	}
	m.mu.Unlock()
	if len(names) == 0 || m.HAProxy == nil || pid == 0 {
		return
	}
	now := map[string]int64{}
	for _, name := range names {
		// Not set: nothing matched yet, or no frontend asks the rule.
		if v, err := m.HAProxy.ProcVar(countryVar(name)); err == nil {
			now[name] = v
		}
	}
	m.tallyMu.Lock()
	defer m.tallyMu.Unlock()
	t := &m.tally
	first := t.last == nil
	if t.total == nil {
		t.total = map[string]uint64{}
	}
	for name, v := range now {
		was, known := t.last[name]
		switch {
		case first: // counted before janusd started: not since the rules were loaded
			continue
		case t.pid != pid || !known || v < was:
			was = 0
		}
		t.total[name] += uint64(v - was)
	}
	t.pid, t.last = pid, now
}

// CountryRuleStatus is a country rule as the node has it.
type CountryRuleStatus struct {
	Rule CountryRule
	// Matches since the rules were loaded: refused when Refuses.
	Matches uint64
	Refuses bool
	// Waiting: a rule that lets only some countries in, and judges no
	// client of a family - or of both - until their addresses come.
	Waiting bool
	// Frontends ask the rule (scope frontend).
	Frontends []string
}

// CountryDataStatus is a country's data of one family.
type CountryDataStatus struct {
	List, Country, Family string
	Entries               int
	FetchedAt, NextFetch  time.Time
	Error, Via            string
	Wanted                bool
}

// countryStatus fills the status' rules by country; the lock is held.
func (m *Manager) countryStatus(st *Status) {
	if m.active == nil || m.active.Countries == nil {
		return
	}
	st.CountrySource = m.active.Countries.SourceOr()
	byName := map[string]GuardList{}
	for _, gl := range m.guard.Lists {
		byName[gl.Name] = gl
	}
	for _, r := range m.active.Countries.Rules {
		st.Countries = append(st.Countries, CountryRuleStatus{
			Rule: r, Refuses: r.Blocks() && st.Mode == ModeBlock,
			Waiting: len(r.Only) > 0 && (!m.judging[r.Name+":4"] || !m.judging[r.Name+":6"]),
		})
	}
	for _, l := range m.active.Countries.lists() {
		code, family, _ := CountryOf(l.Name)
		gl, d := byName[l.Name], m.countries[l.Name]
		ds := CountryDataStatus{List: l.Name, Country: code, Family: family, NextFetch: gl.NextFetch, Error: gl.Error, Via: gl.Via, Wanted: gl.Wanted}
		if d != nil {
			ds.Entries, ds.FetchedAt = len(d.V4)+len(d.V6), d.FetchedAt
			if age := m.now().Sub(d.FetchedAt); age > staleCountry && ds.Error == "" {
				ds.Error = fmt.Sprintf("%d days old", int(age.Hours()/24))
			}
		}
		st.CountryData = append(st.CountryData, ds)
	}
}

// countryCounts gives the status' rules what they matched; no lock.
func (m *Manager) countryCounts(st *Status) {
	if len(st.Countries) == 0 {
		return
	}
	fronts := m.countryFrontends()
	m.tallyMu.Lock()
	defer m.tallyMu.Unlock()
	for i := range st.Countries {
		c := &st.Countries[i]
		if c.Rule.Scope == ScopeFrontend {
			c.Matches, c.Frontends = m.tally.total[c.Rule.Name], fronts[c.Rule.Name]
		} else {
			c.Matches = st.Counters.Countries[c.Rule.Name]
		}
		if c.Refuses {
			st.RefusedByCountries += c.Matches
		}
	}
}

// explainCountries says what the country rules make of addr: the
// countries that have it, why a rule of the node refuses it or would, and
// what the frontends' rules do with it. The lock is held.
func (m *Manager) explainCountries(addr netip.Addr) (codes []string, blocked, observed string, frontends []string) {
	if m.active == nil || m.active.Countries == nil {
		return nil, "", "", nil
	}
	family := "6"
	if addr.Is4() {
		family = "4"
	}
	for _, code := range m.active.Countries.codes() {
		if m.countries[countryList(code, family)].Contains(addr) {
			codes = append(codes, code)
		}
	}
	if isPrivate(addr) {
		return codes, "", "", nil
	}
	for _, r := range m.active.Countries.Rules {
		in := slices.ContainsFunc(codes, func(c string) bool { return slices.Contains(r.Codes(), c) })
		if in == (len(r.Only) > 0) || len(r.Only) > 0 && !m.judging[r.Name+":"+family] {
			continue
		}
		why := fmt.Sprintf("country rule %s: in %s", r.Name, strings.Join(codes, ", "))
		if len(r.Only) > 0 {
			why = fmt.Sprintf("country rule %s: not in %s", r.Name, strings.Join(r.Only, ", "))
		}
		if len(r.Ports) > 0 {
			why += fmt.Sprintf(", on ports %s", strings.Trim(fmt.Sprint(r.Ports), "[]"))
		}
		switch {
		case r.Scope == ScopeFrontend:
			what := "counted"
			if r.Blocks() && m.active.ModeOr() == ModeBlock {
				what = "refused"
			}
			frontends = append(frontends, why+" - "+what+" on the frontends that ask it")
		case r.Blocks():
			blocked = defaultTo(blocked, why)
		default:
			observed = defaultTo(observed, why+", and it only observes")
		}
	}
	return codes, blocked, observed, frontends
}

// countryWarnings is what is worth a look in p's rules by country.
func (m *Manager) countryWarnings(p *Policy) []string {
	if p.Countries == nil || len(p.Countries.Rules) == 0 {
		return nil
	}
	var w, unused []string
	fronts := m.countryFrontends()
	for _, r := range p.Countries.Rules {
		switch {
		case r.Scope == ScopeFrontend:
			if len(fronts[r.Name]) == 0 {
				unused = append(unused, r.Name)
			}
		case len(r.Ports) == 0:
			s := fmt.Sprintf("country rule %s applies to every service of the node at once - sites, TCP passed through, whatever listens -, the Janus API aside", r.Name)
			if len(r.Only) > 0 {
				s += "; a certificate authority that checks from another country (Let's Encrypt, HTTP-01) is refused too"
			}
			w = append(w, s)
		}
		delete(fronts, r.Name)
	}
	if len(unused) > 0 {
		w = append(w, "no frontend of haproxy.cfg asks these country rules, they judge nobody: "+strings.Join(unused, ", "))
	}
	if len(fronts) > 0 {
		w = append(w, "haproxy.cfg asks country rules the policy doesn't have, which let everyone in: "+strings.Join(sortedKeys(fronts), ", "))
	}
	return w
}
