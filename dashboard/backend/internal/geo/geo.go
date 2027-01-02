// Package geo says which country and which network operator an address
// belongs to, from two databases the Controller downloads and reads
// itself (docs/guide/security-extension.md "Where an address comes
// from"): DB-IP's Lite databases by default, or any other pair in the
// MaxMind DB format. Off until an admin turns it on; no address is ever
// sent anywhere.
package geo

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

// Dir is the package's directory in the Controller's data.
const Dir = "geo"

const settingsFile = "settings.json"

// DB-IP's free databases (CC BY 4.0), made again each month.
const (
	DefaultCountryURL = "https://download.db-ip.com/free/dbip-country-lite-{month}.mmdb.gz"
	DefaultASNURL     = "https://download.db-ip.com/free/dbip-asn-lite-{month}.mmdb.gz"
)

// month is what an address may hold: the month the database is for.
const month = "{month}"

// The sizes a download is refused past: today's are 10 MB, 5 compressed.
const (
	maxDownload = 64 << 20
	maxDatabase = 128 << 20
)

const (
	// retryAfter is how long a database that couldn't be fetched, or
	// this month's while it isn't out yet, waits for the next try.
	retryAfter = 6 * time.Hour
	// maxAge is how long a database is kept when its address names no
	// month.
	maxAge = 7 * 24 * time.Hour
)

// Settings are what an admin chooses.
type Settings struct {
	Enabled bool `json:"enabled"`
	// CountryURL and ASNURL are where the databases come from, plain or
	// gzip; {month} stands for the month ("2027-01"). Empty: DB-IP's.
	CountryURL string `json:"country_url,omitempty"`
	ASNURL     string `json:"asn_url,omitempty"`
}

// Validate refuses an address that can't be fetched.
func (s Settings) Validate() error {
	for name, raw := range map[string]string{"country_url": s.CountryURL, "asn_url": s.ASNURL} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(strings.ReplaceAll(raw, month, "2027-01"))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return fmt.Errorf("%s: %q isn't an http(s) address", name, raw)
		}
		if u.User != nil {
			return fmt.Errorf("%s: an address with a password in it isn't supported", name)
		}
	}
	return nil
}

// Database is one of the two databases, as the settings page shows it.
type Database struct {
	// Name is what the database says it is ("DBIP-Country-Lite").
	Name string `json:"name,omitempty"`
	// Built is when its publisher made it.
	Built *time.Time `json:"built,omitempty"`
	// Month is the one it was fetched for, when its address names one.
	Month   string     `json:"month,omitempty"`
	URL     string     `json:"url,omitempty"`
	Fetched *time.Time `json:"fetched,omitempty"`
	// Tried and Error are the last try's, Error empty when it went well.
	// What was there before a failure stays in use.
	Tried *time.Time `json:"tried,omitempty"`
	Error string     `json:"error,omitempty"`

	reader *maxminddb.Reader
}

// Place is where an address belongs: an empty field isn't known.
type Place struct {
	// Country is its ISO 3166-1 code ("FR").
	Country string `json:"country,omitempty"`
	// ASN and Org are the operator of its network.
	ASN uint   `json:"asn,omitempty"`
	Org string `json:"org,omitempty"`
}

// Store holds the settings and the databases.
type Store struct {
	dir    string
	client *http.Client
	now    func() time.Time

	mu       sync.RWMutex
	settings Settings
	country  Database
	asn      Database
	busy     bool

	refresh sync.Mutex // one refresh at a time
	kick    chan struct{}
}

// state is settingsFile: the settings, and what is known of each file.
type state struct {
	Settings
	Country Database `json:"country"`
	ASN     Database `json:"asn"`
}

// Open reads dir's settings and databases. A database that can't be read
// is fetched again, not an error.
func Open(dataDir string) (*Store, error) {
	s := &Store{dir: filepath.Join(dataDir, Dir), client: &http.Client{Timeout: 5 * time.Minute}, now: time.Now, kick: make(chan struct{}, 1)}
	data, err := os.ReadFile(filepath.Join(s.dir, settingsFile))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("%s: %w", settingsFile, err)
	}
	s.settings, s.country, s.asn = st.Settings, st.Country, st.ASN
	if s.settings.Enabled {
		s.load()
	}
	return s, nil
}

// load opens the files kept on disk; one that is missing (a restored
// backup has none) or damaged is forgotten, so that it is due. Called
// with mu held, or before anything else has the store.
func (s *Store) load() {
	for _, k := range s.kinds() {
		if k.db.reader != nil {
			continue
		}
		data, err := os.ReadFile(k.path)
		if err == nil {
			k.db.reader, err = open(data, k.word)
		}
		if err != nil {
			*k.db = Database{}
		}
	}
}

type kind struct {
	db        *Database
	path, url string
	word      string // in the database's type
}

func (s *Store) kinds() [2]kind {
	or := func(v, d string) string {
		if v == "" {
			return d
		}
		return v
	}
	return [2]kind{
		{&s.country, filepath.Join(s.dir, "country.mmdb"), or(s.settings.CountryURL, DefaultCountryURL), "Country"},
		{&s.asn, filepath.Join(s.dir, "asn.mmdb"), or(s.settings.ASNURL, DefaultASNURL), "ASN"},
	}
}

// open reads a database and checks the whole of it.
func open(data []byte, word string) (*maxminddb.Reader, error) {
	r, err := maxminddb.OpenBytes(data)
	if err != nil {
		return nil, fmt.Errorf("not a MaxMind DB file: %w", err)
	}
	if t := r.Metadata.DatabaseType; !strings.Contains(t, word) {
		return nil, fmt.Errorf("a database of type %q, not one of type %s", t, word)
	}
	if err := r.Verify(); err != nil {
		return nil, fmt.Errorf("a damaged database: %w", err)
	}
	return r, nil
}

// Status is the settings and the state of each database.
type Status struct {
	Settings
	DefaultCountryURL string   `json:"default_country_url"`
	DefaultASNURL     string   `json:"default_asn_url"`
	Country           Database `json:"country"`
	ASN               Database `json:"asn"`
	// Busy: a download is under way.
	Busy bool `json:"busy"`
}

// Status returns it.
func (s *Store) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return Status{Settings: s.settings, DefaultCountryURL: DefaultCountryURL, DefaultASNURL: DefaultASNURL, Country: s.country, ASN: s.asn, Busy: s.busy}
}

// Set saves the settings. Turned off, the databases are deleted; a
// database whose address changed is fetched again, the one there staying
// in use until then.
func (s *Store) Set(set Settings) error {
	if err := set.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.settings
	s.settings = set
	if err := s.save(); err != nil {
		s.settings = was
		return err
	}
	if !set.Enabled {
		for _, k := range s.kinds() {
			*k.db = Database{}
			if err := os.Remove(k.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return s.save()
	}
	s.load()
	// A failure of the previous settings says nothing of these.
	for _, k := range s.kinds() {
		k.db.Tried, k.db.Error = nil, ""
	}
	s.Kick()
	return nil
}

// Kick has Run look at the databases now.
func (s *Store) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// save writes settingsFile; mu is held.
func (s *Store) save() error {
	data, err := json.MarshalIndent(state{s.settings, s.country, s.asn}, "", "  ")
	if err != nil {
		return err
	}
	return s.write(filepath.Join(s.dir, settingsFile), append(data, '\n'))
}

func (s *Store) write(path string, data []byte) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Run keeps the databases current until ctx ends.
func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		s.Refresh(ctx, false)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
	}
}

// due reports whether a database is to be fetched now.
func due(db Database, address string, now time.Time) bool {
	current := db.reader != nil && db.URL == address
	if current && strings.Contains(address, month) {
		current = db.Month == now.UTC().Format("2006-01")
	} else if current {
		current = db.Fetched != nil && now.Sub(*db.Fetched) < maxAge
	}
	return !current && (db.Tried == nil || now.Sub(*db.Tried) >= retryAfter)
}

// Refresh fetches the databases that are due - both when force.
func (s *Store) Refresh(ctx context.Context, force bool) {
	s.refresh.Lock()
	defer s.refresh.Unlock()
	for i := range 2 {
		s.mu.Lock()
		k := s.kinds()[i]
		now := s.now()
		if !s.settings.Enabled || !force && !due(*k.db, k.url, now) {
			s.mu.Unlock()
			continue
		}
		s.busy = true
		s.mu.Unlock()

		got, data, err := s.fetch(ctx, k, now)

		s.mu.Lock()
		s.busy = false
		// The settings may have changed meanwhile: what came is for the
		// ones of before.
		if !s.settings.Enabled || s.kinds()[i].url != k.url {
			s.mu.Unlock()
			continue
		}
		if err == nil {
			err = s.write(k.path, data)
		}
		if err == nil {
			*k.db = got
		} else {
			k.db.Error = err.Error()
		}
		k.db.Tried = &now
		if err := s.save(); err != nil && k.db.Error == "" {
			k.db.Error = err.Error()
		}
		s.mu.Unlock()
	}
}

// errNotFound: the address answers, and has no such file.
var errNotFound = errors.New("not found (404)")

// fetch downloads and checks a database: this month's, or last month's
// while this one's isn't out.
func (s *Store) fetch(ctx context.Context, k kind, now time.Time) (Database, []byte, error) {
	months := []string{""}
	if strings.Contains(k.url, month) {
		first := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
		months = []string{first.Format("2006-01"), first.AddDate(0, -1, 0).Format("2006-01")}
	}
	var data []byte
	var err error
	var of string
	for _, of = range months {
		data, err = s.get(ctx, strings.ReplaceAll(k.url, month, of))
		if !errors.Is(err, errNotFound) {
			break
		}
	}
	if err != nil {
		return Database{}, nil, err
	}
	r, err := open(data, k.word)
	if err != nil {
		return Database{}, nil, err
	}
	built := r.Metadata.BuildTime().UTC()
	return Database{Name: r.Metadata.DatabaseType, Built: &built, Month: of, URL: k.url, Fetched: &now, reader: r}, data, nil
}

func (s *Store) get(ctx context.Context, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "janus-controller")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", address, errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", address, resp.Status)
	}
	data, err := readAll(resp.Body, maxDownload)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	if !bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		return data, nil
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	data, err = readAll(gz, maxDatabase)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	return data, nil
}

func readAll(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("larger than %d MiB", limit>>20)
	}
	return data, nil
}

// Lookup says where addr belongs; the zero Place when nothing is known.
func (s *Store) Lookup(addr netip.Addr) Place {
	s.mu.RLock()
	country, asn := s.country.reader, s.asn.reader
	s.mu.RUnlock()
	addr = addr.Unmap().WithZone("")
	var p Place
	if country != nil {
		var rec struct {
			Country struct {
				Code string `maxminddb:"iso_code"`
			} `maxminddb:"country"`
		}
		// ZZ is DB-IP's "nobody's".
		if err := country.Lookup(addr).Decode(&rec); err == nil && rec.Country.Code != "ZZ" {
			p.Country = rec.Country.Code
		}
	}
	if asn != nil {
		var rec struct {
			Number uint   `maxminddb:"autonomous_system_number"`
			Org    string `maxminddb:"autonomous_system_organization"`
		}
		if err := asn.Lookup(addr).Decode(&rec); err == nil {
			p.ASN, p.Org = rec.Number, rec.Org
		}
	}
	return p
}
