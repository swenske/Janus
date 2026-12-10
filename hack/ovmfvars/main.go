// Command ovmfvars writes an OVMF 4 MiB variable store with Secure Boot
// on and only the given certificates trusted (internal/ovmfvars) - what
// the Controller gives a machine it turns Secure Boot on for -, or checks
// one.
//
// Usage:
//
//	go run ./hack/ovmfvars OUT.fd CERT.pem [CERT.pem...]
//	go run ./hack/ovmfvars -check STORE.fd CERT.pem [CERT.pem...]
//
// The first certificate becomes the platform key and the key exchange
// key; every one goes into db. -check exits 1 unless STORE.fd turns
// Secure Boot on with exactly those (PK, KEK, db, SecureBootEnable).
package main

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"

	"github.com/swenske/Janus/internal/ovmfvars"
)

func main() {
	args := os.Args[1:]
	check := len(args) > 0 && args[0] == "-check"
	if check {
		args = args[1:]
	}
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: ovmfvars OUT.fd CERT.pem... | ovmfvars -check STORE.fd CERT.pem...")
		os.Exit(2)
	}
	var certs []*x509.Certificate
	for _, f := range args[1:] {
		c, err := readCert(f)
		if err != nil {
			fail(err)
		}
		certs = append(certs, c)
	}
	if check {
		store, err := os.ReadFile(args[0])
		if err != nil {
			fail(err)
		}
		vars, err := ovmfvars.Parse(store)
		if err != nil {
			fail(err)
		}
		if err := ovmfvars.SecureBootOn(vars, certs...); err != nil {
			fail(fmt.Errorf("%s: %w", args[0], err))
		}
		fmt.Printf("%s: Secure Boot on, %d certificate(s) trusted\n", args[0], len(certs))
		return
	}
	store, err := ovmfvars.SecureBoot4M(certs...)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(args[0], store, 0o644); err != nil { //nolint:gosec // G306: a variable store holds certificates, nothing secret
		fail(err)
	}
}

func readCert(path string) (*x509.Certificate, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: a path the caller names
	if err != nil {
		return nil, err
	}
	if blk, _ := pem.Decode(b); blk != nil {
		b = blk.Bytes
	}
	c, err := x509.ParseCertificate(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "ovmfvars:", err)
	os.Exit(1)
}
