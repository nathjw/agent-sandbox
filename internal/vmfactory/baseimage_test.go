package vmfactory

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestParseSHA256Sums(t *testing.T) {
	raw := []byte(`e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855 *noble-server-cloudimg-amd64.img
0000000000000000000000000000000000000000000000000000000000000000  SHA256SUMS
`)
	got, ok := parseSHA256Sums(raw)
	if !ok {
		t.Fatal("expected the .img entry to be found")
	}
	if want := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if _, ok := parseSHA256Sums([]byte("no relevant lines\n")); ok {
		t.Fatal("expected ok=false when the entry is missing")
	}
}

func TestLastProgressLine(t *testing.T) {
	in := "(0.00/100%)\r(50.00/100%)\r(100.00/100%)\r"
	if got := lastProgressLine(in); got != "(100.00/100%)" {
		t.Fatalf("got %q", got)
	}
	if got := lastProgressLine(""); got != "" {
		t.Fatalf("empty input: got %q", got)
	}
}

// TestDownloadCompletePartPromoted pins the 2026-10-05 download loop: a part
// whose size already equals the remote must be detected via the 416 + HEAD
// arbitration and PROMOTED — never deleted or re-downloaded (the first cut
// deleted the finished 596 MiB part and restarted the fetch forever).
func TestDownloadCompletePartPromoted(t *testing.T) {
	body := []byte("0123456789abcdef")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "16")
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Header.Get("Range") != "" {
			// offset == size → beyond EOF → the real server's 416
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Write(body)
	}))
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "img.part")
	if err := os.WriteFile(part, body, 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "img")
	if err := downloadResumable(context.Background(), srv.URL, dst, func(string) {}); err != nil {
		t.Fatalf("downloadResumable: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("promoted dst: %v", err)
	}
	if string(got) != string(body) {
		t.Fatalf("promoted content mismatch")
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatalf("part should be gone after promotion")
	}
}

// TestDownloadPartialPartResumes pins the resume path: a short part is
// extended from its offset (206), not restarted.
func TestDownloadPartialPartResumes(t *testing.T) {
	full := []byte("0123456789abcdef")
	half := full[:8]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		if rng == "bytes=8-" {
			w.Header().Set("Content-Range", "bytes 8-15/16")
			w.Header().Set("Content-Length", "8")
			w.WriteHeader(http.StatusPartialContent)
			w.Write(full[8:])
			return
		}
		w.Write(full)
	}))
	defer srv.Close()

	dir := t.TempDir()
	part := filepath.Join(dir, "img.part")
	if err := os.WriteFile(part, half, 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "img")
	if err := downloadResumable(context.Background(), srv.URL, dst, func(string) {}); err != nil {
		t.Fatalf("downloadResumable: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(full) {
		t.Fatalf("resumed content mismatch: got %q", got)
	}
}
