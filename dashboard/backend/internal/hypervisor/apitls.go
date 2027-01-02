package hypervisor

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// How the Controller trusts a hypervisor's HTTPS API (Proxmox VE,
// external): by its certificate's fingerprint, confirmed by the
// operator, or by the CA that signs it.

// APITLS is the TLS configuration for an API at host, trusted by its
// pinned fingerprint or by caCert (PEM); neither: an error.
func APITLS(host, fingerprint, caCert string) (*tls.Config, error) {
	switch {
	case caCert != "":
		ca, err := ParseCACert(caCert)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		pool.AddCert(ca)
		return &tls.Config{RootCAs: pool, ServerName: host, MinVersion: tls.VersionTLS12}, nil
	case fingerprint != "":
		want := NormalizeFingerprint(fingerprint)
		return &tls.Config{
			MinVersion: tls.VersionTLS12,
			// The pinned certificate is the trust: no CA, no name.
			InsecureSkipVerify: true, //nolint:gosec // checked below
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error { //nolint:gosec // G123: no ClientSessionCache, so no resumption - every connection presents its chain
				if len(raw) == 0 {
					return errors.New("the API presented no certificate")
				}
				if got := CertificateFingerprint(raw[0]); got != want {
					return fmt.Errorf("the API presents the certificate %s, not the trusted %s", got, want)
				}
				return nil
			},
		}, nil
	}
	return nil, errors.New("the API's certificate isn't trusted yet")
}

// CertificateFingerprint is a DER certificate's SHA-256, "AA:BB:...".
func CertificateFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

// ProbeAPICertificate reads the certificate the API at address presents -
// trusting nothing yet: what the operator compares with the API's own.
func ProbeAPICertificate(ctx context.Context, address string) (*x509.Certificate, error) {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // only read, never trusted
	conn, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return nil, errors.New("the API presented no certificate")
	}
	return certs[0], nil
}
