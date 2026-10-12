// §6 engine tests — run on EVERY GOOS (the engine is untagged); the per-GOOS
// wiring is pinned in store_linux_test.go / dpapi_windows_test.go.
package secrets

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

// ensureKeyDir seeds a valid keyfile the way age-keygen would (the adoption
// case: a user restores a backup BEFORE first run).
func writeKeyfile(t *testing.T, root string, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(AgeKeyPath(root), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newAgeKeyRoot(t *testing.T) (root, keyPath string) {
	t.Helper()
	root = t.TempDir()
	if _, err := EnsureAgeKey(root); err != nil {
		t.Fatalf("EnsureAgeKey: %v", err)
	}
	return root, AgeKeyPath(root)
}

// Generation: standard keyfile format, 0600 (where the mode is real),
// recipient reported, and IDEMPOTENT — the key is never regenerated.
func TestAgeKeyGenerateFormatAndIdempotency(t *testing.T) {
	root := t.TempDir()
	rcpt, err := EnsureAgeKey(root)
	if err != nil {
		t.Fatalf("EnsureAgeKey: %v", err)
	}
	if !strings.HasPrefix(rcpt, "age1") {
		t.Errorf("recipient %q is not an age1 public key", rcpt)
	}
	raw, err := os.ReadFile(AgeKeyPath(root))
	if err != nil {
		t.Fatal(err)
	}
	// the standard age keyfile: created comment, public-key comment, secret line
	if !strings.HasPrefix(string(raw), "# created: ") {
		t.Errorf("keyfile missing created comment:\n%s", raw)
	}
	if !strings.Contains(string(raw), "# public key: "+rcpt) {
		t.Errorf("keyfile missing public-key comment for %s:\n%s", rcpt, raw)
	}
	if !strings.Contains(string(raw), "AGE-SECRET-KEY-") {
		t.Errorf("keyfile missing AGE-SECRET-KEY line:\n%s", raw)
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimPrefix(strings.SplitN(string(raw), "\n", 2)[0], "# created: ")); err != nil {
		t.Errorf("created comment is not RFC3339: %v", err)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(AgeKeyPath(root)); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("keyfile perms = %v, want 0600 (err=%v)", st.Mode().Perm(), err)
		}
	}
	// idempotent: second call adopts, never regenerates
	raw2, err := os.ReadFile(AgeKeyPath(root))
	if err != nil {
		t.Fatal(err)
	}
	rcpt2, err := EnsureAgeKey(root)
	if err != nil {
		t.Fatalf("second EnsureAgeKey: %v", err)
	}
	if rcpt2 != rcpt {
		t.Errorf("recipient changed: %s -> %s", rcpt, rcpt2)
	}
	raw3, _ := os.ReadFile(AgeKeyPath(root))
	if !bytes.Equal(raw2, raw3) {
		t.Error("keyfile rewritten by second EnsureAgeKey")
	}
}

// A hand-restored keyfile (the backup case) is ADOPTED, not overwritten; a
// corrupt one is refused loudly (never regenerated over — that would orphan
// every stored secret).
func TestAgeKeyAdoptAndRefuseOverwrite(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	body := fmt.Sprintf("# created: %s\n# public key: %s\n%s\n",
		time.Now().UTC().Format(time.RFC3339), id.Recipient().String(), id)
	writeKeyfile(t, root, body)
	rcpt, err := EnsureAgeKey(root)
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if rcpt != id.Recipient().String() {
		t.Errorf("adopted recipient = %s, want %s", rcpt, id.Recipient().String())
	}
	raw, _ := os.ReadFile(AgeKeyPath(root))
	if string(raw) != body {
		t.Error("adopted keyfile was rewritten")
	}
	// corrupt keyfile: loud error, content untouched
	writeKeyfile(t, root, "not a key at all\n")
	if _, err := EnsureAgeKey(root); err == nil || !strings.Contains(err.Error(), "unparseable") {
		t.Errorf("corrupt keyfile: err=%v, want unparseable", err)
	}
	raw2, _ := os.ReadFile(AgeKeyPath(root))
	if string(raw2) != "not a key at all\n" {
		t.Error("corrupt keyfile was regenerated over")
	}
}

// Round trips: simple, EMPTY, unicode and a 1 MiB value — every .bin is a
// real age file and decrypts to the original bytes.
func TestAgeRoundTrip(t *testing.T) {
	_, keyPath := newAgeKeyRoot(t)
	values := []struct {
		name string
		val  []byte
	}{
		{"simple", []byte("ghp_supersecretvalue")},
		{"empty", nil},
		{"unicode", []byte("pässwörd ✓→🙂 Ј҃ѱ")},
		{"large", bytes.Repeat([]byte("a8Kz"), 256*1024)}, // 1 MiB
	}
	for _, tc := range values {
		t.Run(tc.name, func(t *testing.T) {
			enc, err := ageEncrypt(keyPath, tc.val)
			if err != nil {
				t.Fatalf("encrypt: %v", err)
			}
			if !bytes.HasPrefix(enc, []byte("age-encryption.org/v1")) {
				t.Errorf("ciphertext is not an age file: %q…", enc[:32])
			}
			if len(tc.val) > 0 && len(tc.val) < 1024 && bytes.Contains(enc, tc.val) {
				t.Error("plaintext visible in ciphertext")
			}
			got, err := ageDecrypt(keyPath, enc)
			if err != nil {
				t.Fatalf("decrypt: %v", err)
			}
			if !bytes.Equal(got, tc.val) {
				t.Errorf("round trip: got %d bytes, want %d", len(got), len(tc.val))
			}
		})
	}
}

// Fail-closed: a missing keyfile is a LOUD, actionable error at encrypt AND
// decrypt time — never a plaintext fallback.
func TestAgeMissingKeyLoud(t *testing.T) {
	root := t.TempDir()
	keyPath := AgeKeyPath(root)
	if _, err := ageEncrypt(keyPath, []byte("x")); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("encrypt without key: err=%v", err)
	}
	if _, err := ageDecrypt(keyPath, []byte("age-encryption.org/v1-junk")); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("decrypt without key: err=%v", err)
	}
}

func TestAgeCorruptKeyfileLoud(t *testing.T) {
	root := t.TempDir()
	writeKeyfile(t, root, "# only a comment\n")
	if _, err := ageEncrypt(AgeKeyPath(root), []byte("x")); err == nil || !strings.Contains(err.Error(), "unparseable") {
		t.Errorf("encrypt with comment-only keyfile: err=%v", err)
	}
}

// Wrong key: the value was sealed to identity A, the keyfile now holds B —
// decrypt fails loudly (the store surfaces it as "age unprotect <scope>").
func TestAgeWrongKeyLoud(t *testing.T) {
	root, keyPath := newAgeKeyRoot(t)
	enc, err := ageEncrypt(keyPath, []byte("sealed under A"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	writeKeyfile(t, root, fmt.Sprintf("# created: now\n# public key: %s\n%s\n", id.Recipient().String(), id))
	if _, err := ageDecrypt(keyPath, enc); err == nil || !strings.Contains(err.Error(), "wrong keyfile") {
		t.Errorf("decrypt under wrong key: err=%v", err)
	}
}
