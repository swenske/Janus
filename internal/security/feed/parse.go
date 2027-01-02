// Package feed is the security daemon's work (cmd/janus-guard): it
// fetches the lists a policy names and turns what the outside sent into
// addresses - checked, bounded, sorted. Everything here reads text the
// node doesn't control; nothing here writes a rule.
package feed

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/swenske/Janus/internal/security"
)

// Limits on what a list may be.
const (
	// MaxBody is the most bytes read of a list, once decompressed.
	MaxBody = 256 << 20
	// MaxLine is the longest line of a text list.
	MaxLine = 64 << 10
	// widest prefixes a list may hold: wider is a mistake, or a list
	// that would refuse a tenth of the Internet in one line.
	widest4 = 8
	widest6 = 16
	// maxRange bounds the prefixes one "first - last" range becomes.
	maxRange = 64
)

// Set is a list's addresses: prefixes sorted, none inside another.
type Set struct {
	V4, V6 []netip.Prefix
	// Skipped are the entries left out: not an address, too wide, or of
	// a range a block list must not hold.
	Skipped int
	// Content names the addresses: equal sets, equal names.
	Content string
}

// Len is how many prefixes s holds.
func (s *Set) Len() int {
	if s == nil {
		return 0
	}
	return len(s.V4) + len(s.V6)
}

// Contains reports whether one of s's prefixes holds addr.
func (s *Set) Contains(addr netip.Addr) bool {
	if s == nil {
		return false
	}
	addr = addr.Unmap()
	list := s.V6
	if addr.Is4() {
		list = s.V4
	}
	// The prefixes are sorted and disjoint: the one that could hold addr
	// is the last that starts at or before it.
	i, found := slices.BinarySearchFunc(list, addr, func(p netip.Prefix, a netip.Addr) int { return p.Addr().Compare(a) })
	if found {
		return true
	}
	return i > 0 && list[i-1].Contains(addr)
}

// ErrTooLong is a list with more entries than its policy admits.
var ErrTooLong = errors.New("the list is longer than the policy admits (max_entries)")

// Parse reads a list as l describes it. An entry that isn't an address,
// or that a list must not hold, is skipped and counted; a list longer
// than l admits is refused whole - half a list is not the list.
func Parse(r io.Reader, l security.List) (*Set, error) {
	br := bufio.NewReaderSize(io.LimitReader(r, MaxBody+1), 64<<10)
	// Compressed whatever the transport said: some lists are .gz files.
	if magic, err := br.Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("gzip: %v", err)
		}
		defer gz.Close()
		br = bufio.NewReaderSize(io.LimitReader(gz, MaxBody+1), 64<<10)
	}
	c := &collector{max: l.MaxEntriesOr(), private: l.AllowPrivate || l.ActionOr() == security.ActionAllow, widest4: widest4, widest6: widest6}
	if l.IsCountry() {
		// A country may have a whole /7: that is its size, no mistake.
		c.widest4, c.widest6 = 4, 8
	}
	format := l.Format
	if format == "" {
		format = "text"
		if first := firstByte(br); first == '{' || first == '[' {
			format = "json"
		}
	}
	var err error
	switch format {
	case "json":
		err = parseJSON(br, l.Field, c)
	case "crowdsec":
		err = parseCrowdSec(br, c)
	case "csv":
		err = parseCSV(br, ',', l.Field, c)
	case "tsv":
		err = parseCSV(br, '\t', l.Field, c)
	default:
		err = parseText(br, c)
	}
	if err != nil {
		return nil, err
	}
	if c.read > MaxBody {
		return nil, fmt.Errorf("the list is over %d MiB", MaxBody>>20)
	}
	return c.set(), nil
}

// firstByte is the first byte that isn't white space, without consuming
// anything.
func firstByte(br *bufio.Reader) byte {
	for n := 1; n <= 512; n++ {
		b, err := br.Peek(n)
		if len(b) < n {
			return 0
		}
		if c := b[n-1]; c != ' ' && c != '\t' && c != '\r' && c != '\n' && c != 0xef && c != 0xbb && c != 0xbf {
			return c
		}
		if err != nil {
			return 0
		}
	}
	return 0
}

// collector gathers a list's entries.
type collector struct {
	max     int
	private bool // private and reserved ranges are kept
	// the widest prefixes kept
	widest4, widest6 int
	v4, v6           []netip.Prefix
	skipped          int
	read             int64
}

// reserved are the ranges a block list must not hold: the node's own
// networks are in them, and nothing hostile from the Internet is.
var reserved = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "224.0.0.0/3",
		"::/127", "64:ff9b:1::/48", "100::/64", "2001:db8::/32", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// add takes one entry as text; false: there are too many.
func (c *collector) add(s string) bool {
	pfx, err := security.ParseTarget(s)
	if err != nil {
		c.skipped++
		return true
	}
	return c.addPrefix(pfx)
}

func (c *collector) addPrefix(pfx netip.Prefix) bool {
	a := pfx.Addr()
	widest := c.widest6
	if a.Is4() {
		widest = c.widest4
	}
	if pfx.Bits() < widest || a.IsUnspecified() {
		c.skipped++
		return true
	}
	if !c.private {
		for _, r := range reserved {
			if r.Overlaps(pfx) {
				c.skipped++
				return true
			}
		}
	}
	if len(c.v4)+len(c.v6) >= c.max {
		return false
	}
	if a.Is4() {
		c.v4 = append(c.v4, pfx)
	} else {
		c.v6 = append(c.v6, pfx)
	}
	return true
}

// set is what was gathered: sorted, without a prefix inside another.
func (c *collector) set() *Set {
	s := &Set{V4: minimal(c.v4), V6: minimal(c.v6), Skipped: c.skipped}
	h := sha256.New()
	for _, list := range [][]netip.Prefix{s.V4, s.V6} {
		for _, p := range list {
			b, _ := p.MarshalBinary()
			h.Write(b)
		}
	}
	s.Content = hex.EncodeToString(h.Sum(nil))[:24]
	return s
}

// minimal sorts prefixes and drops those another holds.
func minimal(ps []netip.Prefix) []netip.Prefix {
	slices.SortFunc(ps, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	out := ps[:0]
	for _, p := range ps {
		// Sorted by first address, the widest first: a prefix inside
		// another comes right after one that holds it.
		if n := len(out); n > 0 && out[n-1].Bits() <= p.Bits() && out[n-1].Contains(p.Addr()) {
			continue
		}
		out = append(out, p)
	}
	return slices.Clip(out)
}

// parseText reads a list of lines: the first word is an address or a
// prefix; "first last" or "first - last" is a range; what follows a # or
// a ; is a comment.
func parseText(br *bufio.Reader, c *collector) error {
	sc := bufio.NewScanner(br)
	sc.Buffer(make([]byte, 0, 64<<10), MaxLine)
	for sc.Scan() {
		line := sc.Bytes()
		c.read += int64(len(line)) + 1
		if i := bytes.IndexAny(line, "#;"); i >= 0 {
			line = line[:i]
		}
		f := strings.FieldsFunc(string(line), func(r rune) bool { return r == ' ' || r == '\t' || r == ',' || r == '|' })
		if len(f) == 0 {
			continue
		}
		// A range: two addresses, a dash between them or not.
		last := ""
		switch {
		case len(f) >= 3 && f[1] == "-":
			last = f[2]
		case len(f) >= 2:
			last = f[1]
		}
		if first, lastAddr, ok := rangeOf(f[0], last); ok {
			ps, ok := rangePrefixes(first, lastAddr)
			if !ok {
				c.skipped++
				continue
			}
			for _, p := range ps {
				if !c.addPrefix(p) {
					return ErrTooLong
				}
			}
			continue
		}
		if !c.add(f[0]) {
			return ErrTooLong
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return fmt.Errorf("a line of more than %d bytes: not a list of addresses", MaxLine)
		}
		return err
	}
	return nil
}

// rangeOf reads "first" and "last" (or "first-last" in one word) as the
// two ends of a range of addresses.
func rangeOf(first, last string) (a, b netip.Addr, ok bool) {
	if f, l, dashed := strings.Cut(first, "-"); dashed && !strings.Contains(first, "/") {
		first, last = f, l
	}
	a, err1 := netip.ParseAddr(first)
	b, err2 := netip.ParseAddr(last)
	if err1 != nil || err2 != nil || a.Is4() != b.Is4() || b.Less(a) {
		return a, b, false
	}
	return a.Unmap(), b.Unmap(), true
}

// rangePrefixes is the prefixes that make the range first..last; false:
// more than a list's line should need.
func rangePrefixes(first, last netip.Addr) ([]netip.Prefix, bool) {
	bits := first.BitLen()
	lo, hi := new(big.Int).SetBytes(first.AsSlice()), new(big.Int).SetBytes(last.AsSlice())
	one := big.NewInt(1)
	var out []netip.Prefix
	for lo.Cmp(hi) <= 0 {
		// The widest block that starts at lo and doesn't pass hi.
		size := bits
		if lo.Sign() != 0 {
			size = int(lo.TrailingZeroBits())
		}
		size = min(size, bits)
		for size > 0 {
			end := new(big.Int).Add(lo, new(big.Int).Lsh(one, uint(size)))
			end.Sub(end, one)
			if end.Cmp(hi) <= 0 {
				break
			}
			size--
		}
		buf := make([]byte, bits/8)
		lo.FillBytes(buf)
		addr, _ := netip.AddrFromSlice(buf)
		out = append(out, netip.PrefixFrom(addr, bits-size))
		if len(out) > maxRange {
			return nil, false
		}
		lo.Add(lo, new(big.Int).Lsh(one, uint(size)))
	}
	return out, true
}

// parseJSON reads every string of the document that is an address or a
// prefix - under the key field when one is named, anywhere otherwise: an
// array of strings, an array of objects, one object a line, or an object
// that holds the array (the crawlers' published ranges).
func parseJSON(br *bufio.Reader, field string, c *collector) error {
	dec := json.NewDecoder(br)
	for {
		if err := walkJSON(dec, field, "", 0, c); err != nil {
			if errors.Is(err, io.EOF) {
				c.read = dec.InputOffset()
				return nil
			}
			return err
		}
	}
}

func walkJSON(dec *json.Decoder, field, key string, depth int, c *collector) error {
	tok, err := dec.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return io.EOF
		}
		return fmt.Errorf("not JSON: %v", err)
	}
	switch t := tok.(type) {
	case json.Delim:
		if depth > 16 {
			return errors.New("JSON nested deeper than a list of addresses needs")
		}
		switch t {
		case '{':
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return fmt.Errorf("not JSON: %v", err)
				}
				name, _ := k.(string)
				if err := walkJSON(dec, field, name, depth+1, c); err != nil {
					return notEOF(err)
				}
			}
		case '[':
			for dec.More() {
				// An array's strings belong to the key that holds it.
				if err := walkJSON(dec, field, key, depth+1, c); err != nil {
					return notEOF(err)
				}
			}
		}
		if _, err := dec.Token(); err != nil { // the closing delimiter
			return fmt.Errorf("not JSON: %v", err)
		}
	case string:
		if field != "" && key != field {
			return nil
		}
		// Only what looks like one is an entry: a document's other
		// strings - a date, a name - are not skipped addresses.
		if field == "" && !looksLikeAddress(t) {
			return nil
		}
		if !c.add(t) {
			return ErrTooLong
		}
	}
	return nil
}

func notEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return errors.New("not JSON: the document ends early")
	}
	return err
}

func looksLikeAddress(s string) bool {
	if len(s) < 2 || len(s) > 50 {
		return false
	}
	_, err := security.ParseTarget(s)
	return err == nil
}

// parseCrowdSec reads the answer of a CrowdSec Local API's decisions
// stream (GET /v1/decisions/stream?startup=true, as a bouncer asks it):
// the addresses and ranges it bans now - "new" -, and none of those it
// says are over.
func parseCrowdSec(br *bufio.Reader, c *collector) error {
	var doc struct {
		New []struct {
			Scope string `json:"scope"`
			Type  string `json:"type"`
			Value string `json:"value"`
		} `json:"new"`
	}
	dec := json.NewDecoder(br)
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("not a CrowdSec decisions stream: %v", err)
	}
	c.read = dec.InputOffset()
	for _, d := range doc.New {
		// Bans of addresses and ranges: a captcha isn't a block, and a
		// decision on a country or an AS names no address.
		if !strings.EqualFold(d.Type, "ban") || !strings.EqualFold(d.Scope, "ip") && !strings.EqualFold(d.Scope, "range") {
			c.skipped++
			continue
		}
		if !c.add(d.Value) {
			return ErrTooLong
		}
	}
	return nil
}

// parseCSV reads delimited lines; field is the column of the address:
// its number from 1, or its name in the first line.
func parseCSV(br *bufio.Reader, comma rune, field string, c *collector) error {
	r := csv.NewReader(br)
	r.Comma, r.Comment, r.FieldsPerRecord, r.LazyQuotes, r.ReuseRecord = comma, '#', -1, true, true
	col := -1
	if n, err := strconv.Atoi(field); err == nil {
		if n < 1 {
			return fmt.Errorf("field %q: columns are numbered from 1", field)
		}
		col = n - 1
	}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			c.read = r.InputOffset()
			return nil
		}
		if err != nil {
			return fmt.Errorf("not a delimited list: %v", err)
		}
		if col < 0 {
			// The first line names the columns.
			for i, h := range rec {
				if strings.EqualFold(strings.TrimSpace(h), field) {
					col = i
				}
			}
			if col < 0 {
				return fmt.Errorf("no column named %q in the first line", field)
			}
			continue
		}
		if col >= len(rec) {
			c.skipped++
			continue
		}
		if !c.add(strings.TrimSpace(rec[col])) {
			return ErrTooLong
		}
	}
}
