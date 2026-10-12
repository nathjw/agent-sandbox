package guest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gossh "golang.org/x/crypto/ssh"
)

// writeFileAtomic: target rewritten, no tmp leftover (§host-layout — the
// host private key / ssh config are the only copies; a truncate-then-write
// crash would destroy them).
func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config")
	if err := os.WriteFile(p, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(p, []byte("updated"), 0o600); err != nil {
		t.Fatalf("writeFileAtomic: %v", err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "updated" {
		t.Errorf("content = %q", got)
	}
	if _, err := os.Stat(p + ".asb-tmp"); !os.IsNotExist(err) {
		t.Error("tmp file left behind")
	}
}

// migrateToOpenSSHFormat: a legacy PKCS#8 ed25519 key re-marshals to the
// OpenSSH container with the SAME key material (authorized_keys on the VMs
// keeps working), leaves no tmp file behind, and is idempotent.
func TestMigrateToOpenSSHFormat(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	p8 := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	p := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(p, p8, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrateToOpenSSHFormat(p); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	raw, _ := os.ReadFile(p)
	if !isOpenSSHPEM(raw) {
		t.Fatalf("not OpenSSH format: %.40s", raw)
	}
	k, err := gossh.ParseRawPrivateKey(raw)
	if err != nil {
		t.Fatalf("parse migrated: %v", err)
	}
	// ParseRawPrivateKey returns the OpenSSH container as *ed25519.PrivateKey
	// (PKCS#8 arrives as a value — see derivePubOpenSSH).
	var ed ed25519.PrivateKey
	switch pk := k.(type) {
	case ed25519.PrivateKey:
		ed = pk
	case *ed25519.PrivateKey:
		ed = *pk
	default:
		t.Fatalf("migrated key type %T, want ed25519", k)
	}
	if !ed.Equal(priv) {
		t.Fatal("key material changed by migration")
	}
	if _, err := os.Stat(p + ".asb-tmp"); !os.IsNotExist(err) {
		t.Error("tmp leftover after migration")
	}
	// idempotent: an OpenSSH file is left untouched (no rewrite, no error)
	if err := migrateToOpenSSHFormat(p); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	raw2, _ := os.ReadFile(p)
	if string(raw) != string(raw2) {
		t.Error("idempotent migrate rewrote the file")
	}
}

// Upsert/Prune rewrite ~/.ssh/config atomically (§09): neighbors survive,
// no tmp file is left behind.
func TestUpsertPruneSSHBlockAtomic(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfg, []byte("Host other\n    HostName other.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	block := RenderSSHBlock("sbx", "vm-sbx", `C:\k`, ".mshome.net")
	if err := UpsertSSHBlock(cfg, block); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	raw, _ := os.ReadFile(cfg)
	if !strings.Contains(string(raw), "Host sbx") || !strings.Contains(string(raw), "Host other") {
		t.Errorf("upsert lost content:\n%s", raw)
	}
	if err := PruneSSHBlock(cfg, "sbx"); err != nil {
		t.Fatalf("prune: %v", err)
	}
	raw, _ = os.ReadFile(cfg)
	if strings.Contains(string(raw), "Host sbx") || !strings.Contains(string(raw), "Host other") {
		t.Errorf("prune mangled config:\n%s", raw)
	}
	if _, err := os.Stat(cfg + ".asb-tmp"); !os.IsNotExist(err) {
		t.Error("tmp file left behind")
	}
}
