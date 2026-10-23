package gateway

import (
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"
)

// PEM parse round-trip, subject/validity/extensions, fingerprint
// stability, key stored unencrypted PKCS#1.
func TestCAGeneration(t *testing.T) {
	ca, err := GenerateCA("my-sandbox")
	if err != nil {
		t.Fatal(err)
	}
	// PEM round-trip
	parsed, err := ParseCA(ca.CertPEM, ca.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Fingerprint() != ca.Fingerprint() {
		t.Error("fingerprint not stable across parse")
	}
	// block types
	if block, _ := pem.Decode([]byte(ca.KeyPEM)); block.Type != "RSA PRIVATE KEY" {
		t.Errorf("key block type = %s (PKCS#1 unencrypted)", block.Type)
	}
	if strings.Contains(ca.KeyPEM, "ENCRYPTED") {
		t.Error("key must be unencrypted")
	}
	// cert fields
	block, _ := pem.Decode([]byte(ca.CertPEM))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if cert.Subject.CommonName != "asb CA (my-sandbox)" {
		t.Errorf("CN = %q", cert.Subject.CommonName)
	}
	if len(cert.Subject.Organization) != 1 || cert.Subject.Organization[0] != "agent sandbox" {
		t.Errorf("O = %v", cert.Subject.Organization)
	}
	if cert.Subject.OrganizationalUnit[0] != "asb" {
		t.Errorf("OU = %v", cert.Subject.OrganizationalUnit)
	}
	// IsCA yes; pathlen UNBOUNDED (MaxPathLenZero false).
	//
	// pathlen:0 was the original shape and it broke NESTED topologies: it
	// forbids signing another CA, and an inner gateway re-mints leaves from its
	// own per-sandbox CA while the outer proxy is the chain's root — squid then
	// failed every accept with SQUID_TLS_ERR_ACCEPT (the sandbox CONNECTed 200
	// and then stalled on TLS). Unbounded is safe here: this CA signs only for
	// its own sandbox and only the sandbox holds the key.
	if !cert.IsCA {
		t.Error("CA must have IsCA set")
	}
	if cert.MaxPathLenZero {
		t.Errorf("basicConstraints: pathlen is zero (MaxPathLenZero=%v) — that forbids signing a sub-CA and breaks a nested gateway", cert.MaxPathLenZero)
	}
	if cert.KeyUsage&x509.KeyUsageCertSign == 0 || cert.KeyUsage&x509.KeyUsageCRLSign == 0 {
		t.Error("keyUsage must be keyCertSign|crlSign")
	}
	// validity ~365 days
	if d := cert.NotAfter.Sub(cert.NotBefore); d < 364*24*time.Hour || d > 366*24*time.Hour {
		t.Errorf("validity = %v, want ~365d", d)
	}
}

func TestCAMaterialHash(t *testing.T) {
	ca, err := GenerateCA("x")
	if err != nil {
		t.Fatal(err)
	}
	if ca.MaterialHash() == "" || len(ca.MaterialHash()) != 64 {
		t.Errorf("material hash shape: %s", ca.MaterialHash())
	}
	ca2, _ := GenerateCA("x")
	if ca.MaterialHash() == ca2.MaterialHash() {
		t.Error("different keys must hash differently")
	}
}

func TestCAExpiresSoon(t *testing.T) {
	ca, _ := GenerateCA("x")
	if ca.ExpiresSoon(30 * 24 * time.Hour) {
		t.Error("fresh CA must not be expiring within 30 days")
	}
	if !ca.ExpiresSoon(400 * 24 * time.Hour) {
		t.Error("beyond validity → expiring")
	}
}
