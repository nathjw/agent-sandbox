package vmfactory

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"asb/internal/distro"
)

func TestParseSHA256Sums(t *testing.T) {
	raw := []byte(`e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855 *resolute-server-cloudimg-amd64.img
0000000000000000000000000000000000000000000000000000000000000000  SHA256SUMS
`)
	sums := parseSHA256Sums(raw)
	if got, want := sums["resolute-server-cloudimg-amd64.img"], "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if _, ok := sums["no-such-file"]; ok {
		t.Fatal("unexpected entry")
	}
	if len(parseSHA256Sums([]byte("\n\n"))) != 0 {
		t.Fatal("expected an empty map")
	}
}

// Each distro selects its own entry: Ubuntu by exact name, Kali by suffix
// (its file name carries the release version).
func TestDistroMatchSums(t *testing.T) {
	sums := map[string]string{
		"resolute-server-cloudimg-amd64.img":                    "aaaa",
		"kali-linux-2026.3-cloud-genericcloud-amd64.tar.xz":     "bbbb",
		"kali-linux-2026.3-cloud-genericcloud-arm64.tar.xz":     "cccc",
		"kali-linux-2026.3-cloud-genericcloud-amd64.tar.xz.tor": "dddd",
	}
	name, sum, ok := distro.Ubuntu.MatchSums(sums)
	if !ok || name != "resolute-server-cloudimg-amd64.img" || sum != "aaaa" {
		t.Errorf("ubuntu match = %q %q %v", name, sum, ok)
	}
	name, sum, ok = distro.Kali.MatchSums(sums)
	if !ok || name != "kali-linux-2026.3-cloud-genericcloud-amd64.tar.xz" || sum != "bbbb" {
		t.Errorf("kali match = %q %q %v", name, sum, ok)
	}
	if _, _, ok := distro.Kali.MatchSums(map[string]string{"other": "x"}); ok {
		t.Error("kali must not match an unrelated entry")
	}
}

// TestDownloadCompletePartPromoted pins the download loop: a part
// whose size already equals the remote must be detected via the 416 + HEAD
// arbitration and PROMOTED — never deleted or re-downloaded (deleting the
// finished 596 MiB part and restarting would loop forever).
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
