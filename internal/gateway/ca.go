package gateway

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"time"
)

// CA holds the generated per-sandbox CA material: RSA 2048,
// SHA-256, self-signed, CN="asb CA (<id>)", O=agent sandbox, OU=asb; 365 days;
// basicConstraints CA:true with an UNBOUNDED path length (critical); keyUsage
// keyCertSign|crlSign (critical); SKI. Key stored UNENCRYPTED PKCS#1.
//
// Why pathlen is unbounded (it was 0): pathlen:0 means "may sign end-entity
// certificates but NOT another CA", and squid's ssl_bump needs the latter in a
// nested topology. An inner gateway is a TLS CLIENT of the outer proxy; it
// mints its own leaves from its own per-sandbox CA, and when that CA presents
// its own chain upward the pathlen:0 constraint fails verification — squid then
// aborts with SQUID_TLS_ERR_ACCEPT on every accept (observed live: the sandbox
// CONNECTed 200 and then stalled on TLS forever). Unbounded keeps the CA valid
// for both roles with no security loss here: this CA only ever signs for ONE
// sandbox's own traffic, and the sandbox is the only holder of its key.
type CA struct {
	CertDER []byte
	KeyDER  []byte
	CertPEM string
	KeyPEM  string
}

// GenerateCA creates the CA for sandbox id.
func GenerateCA(id string) (*CA, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	subject := pkix.Name{
		CommonName:         "asb CA (" + id + ")",
		Organization:       []string{"agent sandbox"},
		OrganizationalUnit: []string{"asb"},
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               subject,
		NotBefore:             time.Now().Add(-time.Hour).UTC(),
		NotAfter:              time.Now().AddDate(0, 0, 365).UTC(),
		BasicConstraintsValid: true,
		IsCA:                  true,
		// MaxPathLenZero must stay FALSE: it is the flag that WRITES pathlen:0
		// into the certificate. Leaving MaxPathLen at its zero value with
		// MaxPathLenZero false omits the constraint entirely (see the type doc).
		MaxPathLenZero: false,
		KeyUsage:       x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		SubjectKeyId:   nil, // computed by CreateCertificate when nil
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("create CA cert: %w", err)
	}
	keyDER := x509.MarshalPKCS1PrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: keyDER})
	return &CA{
		CertDER: der,
		KeyDER:  keyDER,
		CertPEM: string(certPEM),
		KeyPEM:  string(keyPEM),
	}, nil
}

// Fingerprint is the SHA-256 fingerprint (hex, colon-free) of the cert DER.
func (c *CA) Fingerprint() string {
	sum := sha256.Sum256(c.CertDER)
	return hex.EncodeToString(sum[:])
}

// MaterialHash is the warm-refresh gate: sha256(certPem + "\n" + keyPem).
func (c *CA) MaterialHash() string {
	sum := sha256.Sum256([]byte(c.CertPEM + "\n" + c.KeyPEM))
	return hex.EncodeToString(sum[:])
}

// ParseCA loads CA material back from PEM (round-trip: PEM parse
// round-trip, subject/validity/extensions, fingerprint stability).
func ParseCA(certPEM, keyPEM string) (*CA, error) {
	cBlock, _ := pem.Decode([]byte(certPEM))
	if cBlock == nil || cBlock.Type != "CERTIFICATE" {
		return nil, errors.New("CA cert PEM missing CERTIFICATE block")
	}
	kBlock, _ := pem.Decode([]byte(keyPEM))
	if kBlock == nil || kBlock.Type != "RSA PRIVATE KEY" {
		return nil, errors.New("CA key PEM missing RSA PRIVATE KEY block")
	}
	cert, err := x509.ParseCertificate(cBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse CA cert: %w", err)
	}
	if !cert.IsCA {
		return nil, errors.New("CA cert is not a CA")
	}
	if _, err := x509.ParsePKCS1PrivateKey(kBlock.Bytes); err != nil {
		return nil, fmt.Errorf("parse CA key: %w", err) // key sanity, propagated
	}
	return &CA{
		CertDER: cBlock.Bytes,
		KeyDER:  kBlock.Bytes,
		CertPEM: certPEM,
		KeyPEM:  keyPEM,
	}, nil
}

// ExpiresSoon reports whether the cert expires within d (the 30-day
// drift advisory window) or is already expired.
func (c *CA) ExpiresSoon(d time.Duration) bool {
	cert, err := x509.ParseCertificate(c.CertDER)
	if err != nil {
		return true // unreadable = treat as expiring
	}
	return time.Until(cert.NotAfter) < d
}
