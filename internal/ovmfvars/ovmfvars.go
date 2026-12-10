// Package ovmfvars writes the UEFI variable store of a virtual machine's
// firmware - OVMF, edk2's build for QEMU - with Secure Boot on and only
// the given certificates trusted: what the Controller gives a machine it
// creates or turns Secure Boot on for (docs/guide/secure-boot.md), and
// what hack/qemu-secureboot-test.sh boots its signed images with.
//
// The store is the 4 MiB build's (OVMF_VARS_4M.fd, 540672 bytes): a
// firmware volume holding the authenticated variable store, then the
// fault-tolerant write area. Its blank form is the same on Debian 13's
// ovmf (2025.02) and on Proxmox VE's pve-edk2-firmware (2026.08) - byte
// for byte -, and its variables are written as virt-firmware's
// virt-fw-vars writes them (--set-pk, --add-kek, --add-db, --secure-boot):
// for the same certificates and owner the output is the same bytes, which
// hack/qemu-secureboot-test.sh checks at every image build before it
// boots signed and unsigned UKIs with the store.
package ovmfvars

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf16"
)

// Size4M is the size of an OVMF 4 MiB build's variable store.
const Size4M = 540672

// The blank store's layout: the firmware volume's header, then the
// variable store's, whose variables start at varsStart and end at
// varsEnd; the fault-tolerant write area's working block follows.
const (
	varsStart = 0x64
	varsEnd   = 0x40000
)

// blankRuns are the bytes of a blank 4 MiB store that aren't 0xff, by
// offset - read from OVMF_VARS_4M.fd (md5 173134c7c1593bad9cd101dc10bef49b,
// Debian's and Proxmox's alike).
var blankRuns = []struct {
	at  int
	hex []byte
}{
	// EFI_FIRMWARE_VOLUME_HEADER: a zero reset vector, the NV data
	// GUID, length 0x84000, "_FVH", attributes, header length 0x48,
	// checksum, revision 2, block map 0x84 x 0x1000.
	{0x00, []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x8d, 0x2b, 0xf1}},
	{0x14, []byte{0x96, 0x76, 0x8b, 0x4c, 0xa9, 0x85, 0x27, 0x47, 0x07, 0x5b, 0x4f, 0x50, 0x00, 0x40, 0x08, 0x00, 0, 0, 0, 0, 0x5f, 0x46, 0x56, 0x48}},
	{0x2d, []byte{0xfe, 0x04, 0x00, 0x48, 0x00, 0xaf, 0xb8, 0x00, 0x00, 0x00, 0x02, 0x84, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		// VARIABLE_STORE_HEADER: the authenticated variables' GUID...
		0x78, 0x2c, 0xf3, 0xaa, 0x7b, 0x94, 0x9a, 0x43, 0xa1, 0x80, 0x2e, 0x14, 0x4e, 0xc3, 0x77, 0x92, 0xb8}},
	// ...its size (0x3ffb8), format 0x5a (formatted), state 0xfe
	// (healthy).
	{0x5a, []byte{0x03, 0x00, 0x5a, 0xfe, 0, 0, 0, 0, 0, 0}},
	// The fault-tolerant write working block's header.
	{0x41000, []byte{0x2b, 0x29, 0x58, 0x9e, 0x68, 0x7c, 0x7d, 0x49, 0xa0, 0xce, 0x65, 0x00, 0xfd, 0x9f, 0x1b, 0x95, 0x2c, 0xaf, 0x2c, 0x64, 0xfe}},
	{0x41018, []byte{0xe0, 0x0f, 0, 0, 0, 0, 0, 0}},
}

// Blank4M returns a blank 4 MiB variable store: no variable, Secure Boot
// in setup mode - what an OVMF machine starts with.
func Blank4M() []byte {
	b := bytes.Repeat([]byte{0xff}, Size4M)
	for _, r := range blankRuns {
		copy(b[r.at:], r.hex)
	}
	return b
}

// GUID is an EFI GUID in its textual form's byte order; bytes writes it
// as UEFI stores it (the first three fields little-endian).
type GUID [16]byte

func mustGUID(s string) GUID {
	var g GUID
	var hexs []byte
	for i := 0; i < len(s); i++ {
		if s[i] != '-' {
			hexs = append(hexs, s[i])
		}
	}
	if len(hexs) != 32 {
		panic("ovmfvars: bad GUID " + s)
	}
	for i := range g {
		var v byte
		for _, c := range hexs[2*i : 2*i+2] {
			v <<= 4
			switch {
			case c >= '0' && c <= '9':
				v |= c - '0'
			case c >= 'a' && c <= 'f':
				v |= c - 'a' + 10
			default:
				panic("ovmfvars: bad GUID " + s)
			}
		}
		g[i] = v
	}
	return g
}

func (g GUID) bytes() []byte {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b, binary.BigEndian.Uint32(g[0:4]))
	binary.LittleEndian.PutUint16(b[4:], binary.BigEndian.Uint16(g[4:6]))
	binary.LittleEndian.PutUint16(b[6:], binary.BigEndian.Uint16(g[6:8]))
	copy(b[8:], g[8:])
	return b
}

func guidFrom(b []byte) GUID {
	var g GUID
	binary.BigEndian.PutUint32(g[0:], binary.LittleEndian.Uint32(b))
	binary.BigEndian.PutUint16(g[4:], binary.LittleEndian.Uint16(b[4:]))
	binary.BigEndian.PutUint16(g[6:], binary.LittleEndian.Uint16(b[6:]))
	copy(g[8:], b[8:16])
	return g
}

func (g GUID) String() string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", g[0:4], g[4:6], g[6:8], g[8:10], g[10:16])
}

var (
	globalVariable     = mustGUID("8be4df61-93ca-11d2-aa0d-00e098032b8c")
	imageSecurityDB    = mustGUID("d719b2cb-3d3a-4596-a3bc-dad00e67656f")
	secureBootEnableID = mustGUID("f0a30bc7-af08-4556-99c4-001009c93a44")
	customModeID       = mustGUID("c076ec0c-7028-4399-a072-71ee5c448b9f")
	certX509           = mustGUID("a5c059a1-94e4-4aa7-87b5-ab155c2bf072")
	certSHA256         = mustGUID("c1c41626-504c-4092-aca9-41f936934328")
	// ovmfEnrollDefaultKeys owns dbx's placeholder entry, as
	// virt-fw-vars --secure-boot writes it.
	ovmfEnrollDefaultKeys = mustGUID("a0baa8a3-041d-48a8-bc87-c36d121b5e3d")
)

// Owner is the owner GUID of the certificates SecureBoot4M enrolls: the
// firmware stores it beside each one, and nothing compares it.
var Owner = mustGUID("49962684-302f-4dd7-8daf-c2f3024d00ea")

// Variable attributes.
const (
	attrNonVolatile     = 0x01
	attrBootService     = 0x02
	attrRuntime         = 0x04
	attrTimeBasedAuth   = 0x20
	attrSecureBootStore = attrNonVolatile | attrBootService | attrRuntime | attrTimeBasedAuth
	attrSetting         = attrNonVolatile | attrBootService
)

// initialTime is the timestamp of a signature database without a
// certificate - dbx's placeholder -, as virt-fw-vars gives it.
var initialTime = time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)

// Variable is one variable of a store.
type Variable struct {
	Name  string
	Owner GUID
	Attr  uint32
	// Time is an authenticated variable's timestamp: a later write must
	// carry a newer one. Zero for the others.
	Time time.Time
	Data []byte
}

// SecureBoot4M returns a 4 MiB variable store with Secure Boot on and
// certs trusted: the first one as the platform key (PK) and the key
// exchange key (KEK), every one in the signature database (db) - db
// decides what boots; PK and KEK only who may change the variables, so
// with no key of their own nothing on the machine can. dbx holds one
// placeholder hash (an empty one's), as OVMF's own enrollment leaves it.
func SecureBoot4M(certs ...*x509.Certificate) ([]byte, error) {
	if len(certs) == 0 {
		return nil, errors.New("no certificate to enroll")
	}
	pk := certList(certs[0])
	var db []byte
	for _, c := range certs {
		db = append(db, certList(c)...)
	}
	newest := initialTime
	for _, c := range certs {
		if c.NotBefore.After(newest) {
			newest = c.NotBefore
		}
	}
	empty := sha256.Sum256(nil)
	dbx := sigList(certSHA256, ovmfEnrollDefaultKeys, empty[:])
	vars := []Variable{
		{Name: "CustomMode", Owner: customModeID, Attr: attrSetting, Data: []byte{0}},
		{Name: "KEK", Owner: globalVariable, Attr: attrSecureBootStore, Time: certTime(certs[0]), Data: pk},
		{Name: "PK", Owner: globalVariable, Attr: attrSecureBootStore, Time: certTime(certs[0]), Data: pk},
		{Name: "SecureBootEnable", Owner: secureBootEnableID, Attr: attrSetting, Data: []byte{1}},
		{Name: "db", Owner: imageSecurityDB, Attr: attrSecureBootStore, Time: newest.UTC(), Data: db},
		{Name: "dbx", Owner: imageSecurityDB, Attr: attrSecureBootStore, Time: initialTime, Data: dbx},
	}
	return Write4M(vars)
}

// certTime is a certificate's database timestamp: when it became valid,
// or virt-fw-vars' initial time for an older one.
func certTime(c *x509.Certificate) time.Time {
	if c.NotBefore.After(initialTime) {
		return c.NotBefore.UTC()
	}
	return initialTime
}

// certList is an EFI_SIGNATURE_LIST holding one X.509 certificate.
func certList(c *x509.Certificate) []byte {
	return sigList(certX509, Owner, c.Raw)
}

// sigList is an EFI_SIGNATURE_LIST of one signature of type typ.
func sigList(typ, owner GUID, data []byte) []byte {
	sigSize := 16 + len(data)
	b := typ.bytes()
	b = binary.LittleEndian.AppendUint32(b, uint32(16+12+sigSize))
	b = binary.LittleEndian.AppendUint32(b, 0) // no header
	b = binary.LittleEndian.AppendUint32(b, uint32(sigSize))
	b = append(b, owner.bytes()...)
	return append(b, data...)
}

// Write4M returns a blank 4 MiB store holding vars, in the order given.
func Write4M(vars []Variable) ([]byte, error) {
	store := Blank4M()
	at := varsStart
	for _, v := range vars {
		b := encode(v)
		if at+len(b) > varsEnd {
			return nil, errors.New("the variables don't fit in the store")
		}
		copy(store[at:], b)
		at += len(b)
	}
	return store, nil
}

// encode is an AUTHENTICATED_VARIABLE_HEADER followed by the variable's
// name and data, padded with 0xff to 4 bytes.
func encode(v Variable) []byte {
	name := utf16.Encode([]rune(v.Name + "\x00"))
	b := binary.LittleEndian.AppendUint16(nil, 0x55aa) // StartId
	b = append(b, 0x3f, 0)                             // State: VAR_ADDED; reserved
	b = binary.LittleEndian.AppendUint32(b, v.Attr)
	b = binary.LittleEndian.AppendUint64(b, 0) // MonotonicCount
	b = append(b, efiTime(v.Time)...)
	b = binary.LittleEndian.AppendUint32(b, 0) // PubKeyIndex
	b = binary.LittleEndian.AppendUint32(b, uint32(2*len(name)))
	b = binary.LittleEndian.AppendUint32(b, uint32(len(v.Data)))
	b = append(b, v.Owner.bytes()...)
	for _, u := range name {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	b = append(b, v.Data...)
	for len(b)%4 != 0 {
		b = append(b, 0xff)
	}
	return b
}

// efiTime is an EFI_TIME, zero for the zero time; its time zone is
// written 0, as virt-fw-vars does.
func efiTime(t time.Time) []byte {
	if t.IsZero() {
		return make([]byte, 16)
	}
	t = t.UTC()
	b := binary.LittleEndian.AppendUint16(nil, uint16(t.Year()))
	b = append(b, byte(t.Month()), byte(t.Day()), byte(t.Hour()), byte(t.Minute()), byte(t.Second()), 0)
	b = binary.LittleEndian.AppendUint32(b, uint32(t.Nanosecond()))
	return append(b, 0, 0, 0, 0) // TimeZone, Daylight, pad
}

// Parse reads the variables of a 4 MiB store.
func Parse(store []byte) ([]Variable, error) {
	if len(store) != Size4M {
		return nil, fmt.Errorf("%d bytes: not a 4 MiB OVMF variable store (%d)", len(store), Size4M)
	}
	blank := Blank4M()
	if !bytes.Equal(store[:varsStart], blank[:varsStart]) {
		return nil, errors.New("not an OVMF 4 MiB variable store: its headers differ from a blank one's")
	}
	var vars []Variable
	at := varsStart
	for at+60 <= varsEnd && binary.LittleEndian.Uint16(store[at:]) == 0x55aa {
		state, attr := store[at+2], binary.LittleEndian.Uint32(store[at+4:])
		nameSize := int(binary.LittleEndian.Uint32(store[at+36:]))
		dataSize := int(binary.LittleEndian.Uint32(store[at+40:]))
		end := at + 60 + nameSize + dataSize
		if nameSize%2 != 0 || end > varsEnd {
			return nil, fmt.Errorf("a broken variable at %#x", at)
		}
		if state == 0x3f {
			u := make([]uint16, nameSize/2)
			for i := range u {
				u[i] = binary.LittleEndian.Uint16(store[at+60+2*i:])
			}
			name := string(utf16.Decode(slices.DeleteFunc(u, func(c uint16) bool { return c == 0 })))
			vars = append(vars, Variable{
				Name:  name,
				Owner: guidFrom(store[at+44:]),
				Attr:  attr,
				Time:  parseTime(store[at+16 : at+32]),
				Data:  bytes.Clone(store[at+60+nameSize : end]),
			})
		}
		at = (end + 3) &^ 3
	}
	return vars, nil
}

func parseTime(b []byte) time.Time {
	year := binary.LittleEndian.Uint16(b)
	if year == 0 {
		return time.Time{}
	}
	return time.Date(int(year), time.Month(b[2]), int(b[3]), int(b[4]), int(b[5]), int(b[6]), int(binary.LittleEndian.Uint32(b[8:])), time.UTC)
}

// Certificates returns the X.509 certificates of a signature database
// variable's data (PK, KEK, db), in order; other signatures are skipped.
func Certificates(data []byte) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	for len(data) > 0 {
		if len(data) < 28 {
			return nil, errors.New("a truncated signature list")
		}
		typ := guidFrom(data)
		listSize := int(binary.LittleEndian.Uint32(data[16:]))
		headerSize := int(binary.LittleEndian.Uint32(data[20:]))
		sigSize := int(binary.LittleEndian.Uint32(data[24:]))
		if listSize < 28+headerSize || listSize > len(data) || sigSize < 16 || (listSize-28-headerSize)%sigSize != 0 {
			return nil, errors.New("a broken signature list")
		}
		if typ == certX509 {
			for at := 28 + headerSize; at < listSize; at += sigSize {
				c, err := x509.ParseCertificate(data[at+16 : at+sigSize])
				if err != nil {
					return nil, err
				}
				out = append(out, c)
			}
		}
		data = data[listSize:]
	}
	return out, nil
}

// SecureBootOn reports whether a store, as Parse read it, turns Secure
// Boot on with certs trusted: PK and KEK holding the first, db holding
// them all, SecureBootEnable set - what SecureBoot4M writes, or what
// virt-fw-vars does with the same certificates.
func SecureBootOn(vars []Variable, certs ...*x509.Certificate) error {
	get := func(name string) (Variable, bool) {
		i := slices.IndexFunc(vars, func(v Variable) bool { return v.Name == name })
		if i < 0 {
			return Variable{}, false
		}
		return vars[i], true
	}
	if len(certs) == 0 {
		return errors.New("no certificate")
	}
	for _, name := range []string{"PK", "KEK", "db"} {
		v, ok := get(name)
		if !ok {
			return fmt.Errorf("no %s", name)
		}
		got, err := Certificates(v.Data)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		want := certs
		if name != "db" {
			want = certs[:1]
		}
		if len(got) != len(want) {
			return fmt.Errorf("%s holds %d certificates, want %d", name, len(got), len(want))
		}
		for i := range got {
			if !got[i].Equal(want[i]) {
				return fmt.Errorf("%s holds %s, want %s", name, got[i].Subject, want[i].Subject)
			}
		}
	}
	if v, ok := get("SecureBootEnable"); !ok || !bytes.Equal(v.Data, []byte{1}) {
		return errors.New("SecureBootEnable isn't set")
	}
	return nil
}
