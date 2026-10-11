package vmfactory

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// hashFileSHA256 streams the file (O(1) memory — the base cloud image is
// ~600 MB) but the digest must equal the one-shot Sum256.
func TestHashFileSHA256(t *testing.T) {
	p := filepath.Join(t.TempDir(), "blob.bin")
	content := make([]byte, 1<<20+7) // crosses internal buffer boundaries
	for i := range content {
		content[i] = byte(i)
	}
	if err := os.WriteFile(p, content, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := hashFileSHA256(p)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(content)
	if got != hex.EncodeToString(want[:]) {
		t.Errorf("digest mismatch: %s", got)
	}
	if _, err := hashFileSHA256(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("missing file: expected error")
	}
}
