// The age at-rest engine: pure-Go encrypt/decrypt against the host's
// age identity keyfile, plus the load-or-generate for it. UNTAGGED so the
// round-trip tests run on every GOOS — the OS wiring lives in the tagged
// files (dpapi_windows.go / crypto_linux.go / dpapi_other.go). The keyfile
// is the STANDARD age format age-keygen writes, at
// <stateRoot>/keys/age.key (= ~/.asb/keys/age.key on a real host, 0600,
// generated at firstrun):
//
//	# created: 2026-10-12T10:00:00Z
//	# public key: age1…
//	AGE-SECRET-KEY-…
//
// Fail-closed: a missing or corrupt keyfile is a LOUD error — there is never
// a plaintext fallback (the reviewed at-rest rule; same stance as the DPAPI
// stub). Empty payloads are valid age files and encrypt like any other —
// the DPAPI empty-input panic is explicitly NOT replicated.
package secrets

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"filippo.io/age"
)

// AgeKeyPath returns the age identity keyfile for a state root
// (~/.asb/keys/age.key — the state root IS ~/.asb on a real host).
func AgeKeyPath(stateRoot string) string {
	return filepath.Join(stateRoot, "keys", "age.key")
}

// EnsureAgeKey loads the age identity keyfile, generating it on first use.
// A present keyfile is NEVER overwritten — the identity is the only way to
// decrypt the store, and regenerating would orphan every existing .bin —
// but its permissions are tightened to 0600 if looser. Returns the
// recipient public key (age1…) for diagnostics.
func EnsureAgeKey(stateRoot string) (string, error) {
	keyPath := AgeKeyPath(stateRoot)
	raw, err := os.ReadFile(keyPath)
	if err == nil {
		id, perr := parseAgeKeyfile(raw, keyPath)
		if perr != nil {
			return "", perr
		}
		tightenKeyfilePerms(keyPath)
		return id.Recipient().String(), nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	id, err := age.GenerateX25519Identity()
	if err != nil {
		return "", fmt.Errorf("age key generation: %w", err)
	}
	body := fmt.Sprintf("# created: %s\n# public key: %s\n%s\n",
		time.Now().UTC().Format(time.RFC3339), id.Recipient().String(), id)
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return "", err
	}
	if err := writeFileAtomic(keyPath, []byte(body), 0o600); err != nil {
		return "", err
	}
	return id.Recipient().String(), nil
}

// parseAgeKeyfile parses a standard age keyfile (comment lines + identity
// lines). The FIRST identity is the store identity; the store generates a
// single-X25519 file, and an ssh/plugin identity first line is refused with
// that named — the recipient reporting and encrypt path need X25519.
func parseAgeKeyfile(raw []byte, keyPath string) (*age.X25519Identity, error) {
	ids, err := age.ParseIdentities(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("age identity keyfile %s unparseable: %w (restore it from backup — regenerating would orphan every stored secret)", keyPath, err)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("age identity keyfile %s contains no identity", keyPath)
	}
	id, ok := ids[0].(*age.X25519Identity)
	if !ok {
		return nil, fmt.Errorf("age identity keyfile %s: first identity is not an X25519 age key", keyPath)
	}
	return id, nil
}

// loadAgeIdentities reads every identity in the keyfile — decrypt accepts
// them all, so a hand-added identity widens who can decrypt (visible in the
// file, never silent in code).
func loadAgeIdentities(keyPath string) ([]age.Identity, error) {
	raw, err := os.ReadFile(keyPath)
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("age identity keyfile %s not found: it is generated at first run — restore it from backup, secrets cannot be encrypted or decrypted without it", keyPath)
	}
	if err != nil {
		return nil, err
	}
	ids, err := age.ParseIdentities(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("age identity keyfile %s unparseable: %w (restore it from backup — regenerating would orphan every stored secret)", keyPath, err)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("age identity keyfile %s contains no identity", keyPath)
	}
	return ids, nil
}

// ageEncrypt seals plain to the keyfile's first identity — the .bin is a
// standard age file. An empty payload encrypts like any other.
func ageEncrypt(keyPath string, plain []byte) ([]byte, error) {
	ids, err := loadAgeIdentities(keyPath)
	if err != nil {
		return nil, err
	}
	id, ok := ids[0].(*age.X25519Identity)
	if !ok {
		return nil, fmt.Errorf("age identity keyfile %s: first identity is not an X25519 age key", keyPath)
	}
	out := &bytes.Buffer{}
	w, err := age.Encrypt(out, id.Recipient())
	if err != nil {
		return nil, fmt.Errorf("age encrypt: %w", err)
	}
	if _, err := w.Write(plain); err != nil {
		return nil, fmt.Errorf("age encrypt: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("age encrypt: %w", err)
	}
	return out.Bytes(), nil
}

// ageDecrypt opens the age file with the keyfile's identities. An empty
// ciphertext rides as nil — parity with the DPAPI side, where a missing
// value rides as nil without touching the crypto.
func ageDecrypt(keyPath string, enc []byte) ([]byte, error) {
	if len(enc) == 0 {
		return nil, nil
	}
	ids, err := loadAgeIdentities(keyPath)
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(bytes.NewReader(enc), ids...)
	if err != nil {
		return nil, fmt.Errorf("age decrypt: %w (wrong keyfile? the identity that encrypted the value must still be at this path)", err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("age decrypt: %w", err)
	}
	return plain, nil
}

// tightenKeyfilePerms enforces 0600 on an existing keyfile without
// touching content. A no-op where the mode is advisory (Windows).
func tightenKeyfilePerms(keyPath string) {
	if fi, err := os.Stat(keyPath); err == nil && fi.Mode().Perm() != 0o600 {
		_ = os.Chmod(keyPath, 0o600)
	}
}

// writeFileAtomic rewrites path crash-safely: write a private temporary
// file then rename over the target. The keyfile is the
// ONLY copy of the identity, and a truncate-then-write crash would orphan
// every stored secret. perm applies to newly created files.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".asb-secret-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(perm); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
