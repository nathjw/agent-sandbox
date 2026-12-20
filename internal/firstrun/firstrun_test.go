package firstrun

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"filippo.io/age"

	"asb/internal/secrets"
)

func TestEnsureLeavesConfigurationEmptyAndPreservesExistingFiles(t *testing.T) {
	root := t.TempDir()
	if err := Ensure(root); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"profiles", "agents", "harnesses", "logs"} {
		path := filepath.Join(root, dir)
		entries, err := os.ReadDir(path)
		if err != nil || len(entries) != 0 {
			t.Fatalf("expected empty %s, got %v (%v)", dir, entries, err)
		}
	}
	for _, file := range []string{"profiles/default/ports.json", "agents/claude/agent.json", "harnesses/dsh/harness.json"} {
		path := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("custom"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := Ensure(root); err != nil {
			t.Fatal(err)
		}
		if body, err := os.ReadFile(path); err != nil || string(body) != "custom" {
			t.Fatalf("%s changed: %q (%v)", file, body, err)
		}
	}
}

// First run ensures the age identity keyfile (0600) BEFORE the store is
// ever used — every command's prerun runs Ensure, and the store fails loudly
// without the key. Windows behavior: no keyfile, no keys/ dir.
func TestEnsureAgeKeyAtFirstRun(t *testing.T) {
	root := t.TempDir()
	if err := Ensure(root); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if _, err := os.Stat(secrets.AgeKeyPath(root)); !os.IsNotExist(err) {
			t.Errorf("non-linux first run must not create the age keyfile: %v", err)
		}
		return
	}
	keyPath := secrets.AgeKeyPath(root)
	raw1, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("firstrun did not generate the age keyfile: %v", err)
	}
	ids, err := age.ParseIdentities(bytes.NewReader(raw1))
	if err != nil || len(ids) != 1 {
		t.Fatalf("generated keyfile does not parse: %v (%d identities)", err, len(ids))
	}
	if st, err := os.Stat(keyPath); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("keyfile perms = %v, want 0600 (err=%v)", st.Mode().Perm(), err)
	}
	// idempotent: a second first run never regenerates
	if err := Ensure(root); err != nil {
		t.Fatal(err)
	}
	raw2, _ := os.ReadFile(keyPath)
	if !bytes.Equal(raw1, raw2) {
		t.Error("second first run regenerated the keyfile")
	}
}
