// Archive extraction: Kali publishes its generic-cloud disk as a single-member
// tar.xz, so acquisition unpacks it before the backend converts it.
package vmfactory

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/ulikunitz/xz"
)

// makeTarXZ builds a tar.xz carrying the given members.
func makeTarXZ(t *testing.T, members map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	xw, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(xw)
	for name, body := range members {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := xw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "image.tar.xz")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExtractArchiveSingleMember(t *testing.T) {
	archive := makeTarXZ(t, map[string]string{"disk.raw": "RAW-DISK-BYTES"})
	dst := filepath.Join(t.TempDir(), "disk.raw")
	if err := ExtractArchive(archive, "tar.xz", dst); err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "RAW-DISK-BYTES" {
		t.Errorf("extracted %q", got)
	}
}

// Zero or several regular members are refused: silently picking one could
// convert the wrong image.
func TestExtractArchiveRejectsAmbiguousLayout(t *testing.T) {
	empty := makeTarXZ(t, map[string]string{})
	if err := ExtractArchive(empty, "tar.xz", filepath.Join(t.TempDir(), "out")); err == nil {
		t.Error("empty archive must be refused")
	}
	multi := makeTarXZ(t, map[string]string{"disk.raw": "a", "other.raw": "b"})
	if err := ExtractArchive(multi, "tar.xz", filepath.Join(t.TempDir(), "out")); err == nil {
		t.Error("multi-member archive must be refused")
	}
	if err := ExtractArchive(empty, "zip", filepath.Join(t.TempDir(), "out")); err == nil {
		t.Error("unsupported format must be refused")
	}
}

// writeSparse writes non-zero chunks at their offsets and leaves all-zero
// chunks as filesystem holes: the logical content and size must survive a
// round-trip (Kali's disk.raw is a 25 GiB sparse member).
func TestWriteSparsePreservesContent(t *testing.T) {
	const chunk = 1 << 20
	head := bytes.Repeat([]byte{0xAA}, chunk)
	hole := make([]byte, 3*chunk)
	tail := bytes.Repeat([]byte{0xBB}, chunk)
	logical := append(append(append([]byte{}, head...), hole...), tail...)

	dst := filepath.Join(t.TempDir(), "disk.raw")
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSparse(out, bytes.NewReader(logical)); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != int64(len(logical)) {
		t.Fatalf("size = %d, want %d (trailing/embedded holes must extend the file)", fi.Size(), len(logical))
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, logical) {
		t.Error("content mismatch after sparse write")
	}
}

// A truncated/corrupt archive fails loudly and leaves no partial output.
func TestExtractArchiveCorrupt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bad.tar.xz")
	if err := os.WriteFile(p, []byte("not an xz archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if err := ExtractArchive(p, "tar.xz", dst); err == nil {
		t.Fatal("corrupt archive must fail")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("partial output left behind (err=%v)", err)
	}
}
