//go:build linux || darwin

// Age wiring: on Linux the store's .bin is an AGE file sealed to the firstrun
// keyfile, errors name the mechanism, and a missing keyfile fails LOUDLY
// (fail-closed — the reviewed rule: no plaintext fallback).
package secrets

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxStoreUsesAge(t *testing.T) {
	root := t.TempDir()
	if _, err := EnsureAgeKey(root); err != nil {
		t.Fatal(err)
	}
	s := NewStore(root)
	if s.keyPath != AgeKeyPath(root) {
		t.Errorf("store keyPath = %s, want %s", s.keyPath, AgeKeyPath(root))
	}
	if err := s.Set(GlobalScope, "gh-token", NewSecret("s3cret"), nil); err != nil {
		t.Fatalf("set: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "secrets", "_global", "gh-token.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte("age-encryption.org/v1")) {
		t.Errorf(".bin is not an age file: %q…", raw[:32])
	}
	if bytes.Contains(raw, []byte("s3cret")) {
		t.Error("value stored in plaintext")
	}
	got, err := s.Get(GlobalScope, "gh-token")
	if err != nil || got == nil {
		t.Fatalf("get: %v", err)
	}
	if got.Reveal() != "s3cret" {
		t.Errorf("round-trip: %q", got.Reveal())
	}
	// the mechanism name rides in the error wrap ("age unprotect …")
	if err := os.WriteFile(s.valuePath(GlobalScope, "gh-token"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(GlobalScope, "gh-token"); err == nil || !strings.Contains(err.Error(), "age unprotect") {
		t.Errorf("corrupt .bin: err=%v, want age unprotect", err)
	}
	// fail-closed: keyfile gone → loud, actionable error (NOT nil, NOT plaintext)
	if err := os.Remove(AgeKeyPath(root)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(GlobalScope, "gh-token"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing keyfile: err=%v", err)
	}
	if _, err := ageEncrypt(AgeKeyPath(root), []byte("x")); err == nil {
		t.Error("encrypt without keyfile must fail")
	}
}
