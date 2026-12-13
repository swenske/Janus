package pairing

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
	"github.com/swenske/Janus/internal/apicompat"
	"github.com/swenske/Janus/internal/pki"
)

// DefaultPort is the pairing window's port, next to the API's 9505.
const DefaultPort = "9506"

// leafValidity: a window lasts until it's closed or the node restarts.
const leafValidity = 365 * 24 * time.Hour

// NewLeaf is a window's certificate: a key made for the window, signed
// by the node's CA - served with the CA, which a client pins once the
// code named the certificate.
func NewLeaf(ca *pki.CA, hostname string, ips []net.IP) (tls.Certificate, error) {
	certPEM, keyPEM, err := ca.Issue(pki.IssueOptions{
		CommonName: "pairing " + hostname, DNSNames: []string{hostname}, IPAddresses: ips,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, Validity: leafValidity,
	})
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(append(certPEM, ca.CertPEM...), keyPEM)
}

// ServerTLS is the window's TLS: its certificate, no client certificate
// asked - the secret, checked by Pair, is the client's proof.
func ServerTLS(leaf tls.Certificate) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{leaf}, ClientAuth: tls.NoClientCert, MinVersion: tls.VersionTLS13}
}

// ServerTLSFrom is ServerTLS for a window whose certificate is renewed
// (Renewal): each handshake presents what current gives then.
func ServerTLSFrom(current func() *tls.Certificate) *tls.Config {
	return &tls.Config{
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return current(), nil },
		ClientAuth:     tls.NoClientCert, MinVersion: tls.VersionTLS13,
	}
}

// verifier checks a window's chain against a code - the leaf the code
// names, signed by the CA that follows it - and keeps that CA.
type verifier struct {
	code Code
	mu   sync.Mutex
	ca   *x509.Certificate
}

func (v *verifier) verify(raw [][]byte, _ [][]*x509.Certificate) error {
	if len(raw) < 2 {
		return errors.New("the node presents no CA with its pairing certificate")
	}
	if !v.code.Names(raw[0]) {
		return errors.New("the node's pairing certificate isn't the one its code names - another code (an open window's is renewed every hour - read it again on the node's console), or not that node")
	}
	leaf, err := x509.ParseCertificate(raw[0])
	if err != nil {
		return err
	}
	ca, err := x509.ParseCertificate(raw[1])
	if err != nil {
		return err
	}
	// Times aren't checked: a node's first boot may have no clock yet.
	if !ca.IsCA || leaf.CheckSignatureFrom(ca) != nil || ca.CheckSignatureFrom(ca) != nil {
		return errors.New("the node's pairing certificate isn't signed by its own CA")
	}
	v.mu.Lock()
	v.ca = ca
	v.mu.Unlock()
	return nil
}

// Pair gives the node at addr - its pairing window, host:9506 - the
// fleet of rootPEM and bundle, the window checked against code before
// anything is sent. It returns the node's answer and its CA, verified:
// what a client pins to reach the node's API from then on.
func Pair(ctx context.Context, addr, code string, rootPEM, bundle []byte, opts ...grpc.DialOption) (*janusv1beta1.PairResponse, *x509.Certificate, error) {
	c, conn, v, err := dial(addr, code, opts)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()
	resp, err := janusv1beta1.NewPairingServiceClient(conn).Pair(ctx, &janusv1beta1.PairRequest{Secret: c.SecretBytes(), RootCert: rootPEM, Bundle: bundle})
	if err != nil {
		return nil, nil, err
	}
	ca, err := v.answered(resp.GetCaCert())
	if err != nil {
		return nil, nil, err
	}
	return resp, ca, nil
}

// Rescue asks the rescue window at addr - a node started with a rescue
// volume - for an admin certificate of the node's own CA for pubPEM
// (PKIX), named rescue:<name>, the window checked against code before
// anything is sent. It returns the node's answer and its CA, verified.
func Rescue(ctx context.Context, addr, code string, pubPEM []byte, name string, opts ...grpc.DialOption) (*janusv1beta1.RescueResponse, *x509.Certificate, error) {
	c, conn, v, err := dial(addr, code, opts)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()
	resp, err := janusv1beta1.NewPairingServiceClient(conn).Rescue(ctx, &janusv1beta1.RescueRequest{Secret: c.SecretBytes(), PublicKey: pubPEM, Name: name})
	if err != nil {
		return nil, nil, err
	}
	ca, err := v.answered(resp.GetCaCert())
	if err != nil {
		return nil, nil, err
	}
	cert, err := parsePEM(resp.GetCert())
	if err != nil || cert.CheckSignatureFrom(ca) != nil {
		return nil, nil, errors.New("the node answered with a certificate its CA didn't sign")
	}
	return resp, ca, nil
}

// dial connects to a window, its certificate to be checked against code.
func dial(addr, code string, opts []grpc.DialOption) (Code, *grpc.ClientConn, *verifier, error) {
	c, err := ParseCode(code)
	if err != nil {
		return Code{}, nil, nil, err
	}
	v := &verifier{code: c}
	creds := credentials.NewTLS(&tls.Config{
		MinVersion:            tls.VersionTLS13,
		InsecureSkipVerify:    true,     //nolint:gosec // the code names the certificate: verify checks it, and its CA, before anything is sent
		VerifyPeerCertificate: v.verify, //nolint:gosec // G123: no ClientSessionCache, so no resumption - every connection presents its chain
	})
	conn, err := apicompat.NewClient(addr, append([]grpc.DialOption{grpc.WithTransportCredentials(creds)}, opts...)...)
	if err != nil {
		return Code{}, nil, nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	return c, conn, v, nil
}

// answered is the CA a window's certificate was checked against, once
// the node's answer names the same one.
func (v *verifier) answered(caPEM []byte) (*x509.Certificate, error) {
	v.mu.Lock()
	ca := v.ca
	v.mu.Unlock()
	if ca == nil {
		return nil, errors.New("the node's pairing certificate wasn't checked")
	}
	if got, err := parsePEM(caPEM); err != nil || !got.Equal(ca) {
		return nil, errors.New("the node answered with another CA than its pairing certificate's")
	}
	return ca, nil
}

func parsePEM(p []byte) (*x509.Certificate, error) {
	b, _ := pem.Decode(p)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("no PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}
