package ovmfvars

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5" //nolint:gosec // G501: compared with the blank template's published md5sum, not a security check
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/swenske/Janus/internal/releasetrust"
)

// The blank store is OVMF_VARS_4M.fd, byte for byte: Debian 13's ovmf
// 2025.02 and Proxmox VE 9.2's pve-edk2-firmware ship the same file.
func TestBlankIsOVMFsTemplate(t *testing.T) {
	sum := md5.Sum(Blank4M()) //nolint:gosec // G401: see the import
	if got := hex.EncodeToString(sum[:]); got != "173134c7c1593bad9cd101dc10bef49b" {
		t.Fatalf("blank store md5 %s, OVMF_VARS_4M.fd's is 173134c7c1593bad9cd101dc10bef49b", got)
	}
	vars, err := Parse(Blank4M())
	if err != nil || len(vars) != 0 {
		t.Fatalf("a blank store: %v, %v", vars, err)
	}
}

func releaseCerts(t *testing.T) []*x509.Certificate {
	t.Helper()
	certs, err := releasetrust.Trusted()
	if err != nil {
		t.Fatal(err)
	}
	return certs
}

// The release certificate's store is what virt-fw-vars writes from
// OVMF_VARS_4M.fd with --set-pk, --add-kek and --add-db of that
// certificate under Owner, and --secure-boot: the box compared them byte
// for byte, and hack/qemu-secureboot-test.sh does at every image build
// with its test key; this sum is that file's.
func TestSecureBootStoreOfTheReleaseCertificate(t *testing.T) {
	certs := releaseCerts(t)
	store, err := SecureBoot4M(certs...)
	if err != nil {
		t.Fatal(err)
	}
	if len(store) != Size4M {
		t.Fatalf("%d bytes", len(store))
	}
	sum := sha256.Sum256(store)
	const want = "dc67bf18fdb3e78c4c56e159c7182784922a0200739684a5b386ea9ed9ad0fbb"
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Errorf("the release certificate's store has sha256 %s, want %s (virt-fw-vars')", got, want)
	}
	vars, err := Parse(store)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, v := range vars {
		names = append(names, v.Name)
	}
	if got := strings.Join(names, " "); got != "CustomMode KEK PK SecureBootEnable db dbx" {
		t.Errorf("variables %s", got)
	}
	if err := SecureBootOn(vars, certs...); err != nil {
		t.Errorf("SecureBootOn: %v", err)
	}
	// Written again from what was read: the same bytes.
	again, err := Write4M(vars)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, store) {
		t.Error("Write4M(Parse(store)) differs from store")
	}
}

func testCert(t *testing.T, cn string, notBefore time.Time) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn}, NotBefore: notBefore, NotAfter: notBefore.AddDate(1, 0, 0)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSecureBootOnRefusesOtherKeys(t *testing.T) {
	a := testCert(t, "a", time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC))
	b := testCert(t, "b", time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC))
	store, err := SecureBoot4M(a, b)
	if err != nil {
		t.Fatal(err)
	}
	vars, err := Parse(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := SecureBootOn(vars, a, b); err != nil {
		t.Fatalf("both certificates: %v", err)
	}
	for _, v := range vars {
		switch v.Name {
		case "PK", "KEK":
			if !v.Time.Equal(a.NotBefore) {
				t.Errorf("%s's time %s, want the first certificate's %s", v.Name, v.Time, a.NotBefore)
			}
		case "db":
			if !v.Time.Equal(b.NotBefore) {
				t.Errorf("db's time %s, want the newest certificate's %s", v.Time, b.NotBefore)
			}
		case "dbx":
			if !v.Time.Equal(initialTime) {
				t.Errorf("dbx's time %s", v.Time)
			}
		}
	}
	if err := SecureBootOn(vars, b, a); err == nil {
		t.Error("another platform key was accepted")
	}
	if err := SecureBootOn(vars, a); err == nil {
		t.Error("a db with one more certificate was accepted")
	}
	blank, _ := Parse(Blank4M())
	if err := SecureBootOn(blank, a); err == nil {
		t.Error("a blank store turns Secure Boot on")
	}
	if _, err := SecureBoot4M(); err == nil {
		t.Error("a store without a certificate")
	}
	if _, err := Parse(store[:Size4M-1]); err == nil {
		t.Error("a short store was read")
	}
	bad := bytes.Clone(store)
	bad[0x30] ^= 1
	if _, err := Parse(bad); err == nil {
		t.Error("a store with another header was read")
	}
}

func TestGUIDs(t *testing.T) {
	if got := Owner.String(); got != "49962684-302f-4dd7-8daf-c2f3024d00ea" {
		t.Errorf("Owner %s", got)
	}
	if g := guidFrom(globalVariable.bytes()); g != globalVariable {
		t.Errorf("round trip %s", g)
	}
	// EFI_GLOBAL_VARIABLE as UEFI stores it.
	if got := hex.EncodeToString(globalVariable.bytes()); got != "61dfe48bca93d211aa0d00e098032b8c" {
		t.Errorf("bytes %s", got)
	}
}
