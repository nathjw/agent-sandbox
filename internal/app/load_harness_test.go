package app

import (
	"net"
	"testing"
)

// extractDSHWebURL takes the LAST `dsh web:` line (restarts append; the
// newest is the live one) and captures pure \S+ — no trimming, whatever
// the process printed after the label IS the URL.
func TestExtractDSHWebURL(t *testing.T) {
	cases := []struct {
		name string
		log  string
		want string
	}{
		{"no match", "starting dsh...\nready on port\n", ""},
		{"single", "boot log\ndsh web: http://127.0.0.1:3080/?token=abc123\n", "http://127.0.0.1:3080/?token=abc123"},
		{"multiple takes last", "dsh web: http://127.0.0.1:3080/?token=old\ndsh web: http://127.0.0.1:3080/?token=new\n", "http://127.0.0.1:3080/?token=new"},
		{"pure \\S+ capture, punctuation rides", "dsh web: http://127.0.0.1:3080/.", "http://127.0.0.1:3080/."},
		{"whitespace before url", "dsh web:   http://127.0.0.1:3080/?token=t", "http://127.0.0.1:3080/?token=t"},
	}
	for _, tc := range cases {
		if got := extractDSHWebURL(tc.log); got != tc.want {
			t.Errorf("%s: extractDSHWebURL(%q) = %q, want %q", tc.name, tc.log, got, tc.want)
		}
	}
}

// redactDSHWebURLs blanks every `dsh web: <url>` occurrence — the diag
// excerpt surface (web.log tail / journal) may carry the tokenized line.
func TestRedactDSHWebURLs(t *testing.T) {
	in := "boot ok\ndsh web: http://127.0.0.1:3080/?token=abc\ncrash\nanother dsh web: http://127.0.0.1:3080/?token=xyz tail text\nplain line\n"
	want := "boot ok\ndsh web: [redacted]\ncrash\nanother dsh web: [redacted] tail text\nplain line\n"
	if got := redactDSHWebURLs(in); got != want {
		t.Errorf("redactDSHWebURLs = %q, want %q", got, want)
	}
	if got := redactDSHWebURLs("no url here"); got != "no url here" {
		t.Errorf("redactDSHWebURLs without match = %q, want unchanged", got)
	}
}

// rewriteURLHostPort: same port keeps the raw bytes (token query intact);
// a different port rewrites only the host endpoint; malformed URLs error.
func TestRewriteURLHostPort(t *testing.T) {
	// same port → byte-identical raw
	raw := "http://127.0.0.1:3080/?token=abc&x=1"
	got, err := rewriteURLHostPort(raw, 3080, 3080)
	if err != nil {
		t.Fatalf("same-port rewrite: %v", err)
	}
	if got != raw {
		t.Errorf("same-port rewrite = %q, want byte-identical %q", got, raw)
	}
	// different port → rewritten, token query intact
	got, err = rewriteURLHostPort("http://127.0.0.1:3080/w/path?token=tk", 14333, 3080)
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	want := "http://127.0.0.1:14333/w/path?token=tk"
	if got != want {
		t.Errorf("rewrite = %q, want %q", got, want)
	}
	// malformed input → error
	if _, err := rewriteURLHostPort("http://[::1", 14333, 3080); err == nil {
		t.Errorf("malformed URL must error, got nil")
	}
}

// pickHostPort: a free preferred port is returned as-is; an occupied
// preferred port falls through to the next free one in the window.
func TestPickHostPort(t *testing.T) {
	// claim a guaranteed-free port from the kernel, release, use as preferred
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe listen: %v", err)
	}
	free := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatalf("probe close: %v", err)
	}
	got, err := pickHostPort(free)
	if err != nil {
		t.Fatalf("pickHostPort(free=%d): %v", free, err)
	}
	if got != free {
		t.Errorf("pickHostPort(free=%d) = %d, want the free preferred port", free, got)
	}
	// occupied preferred → next free inside the window (the neighbor port
	// itself could be raced by another process, so assert the window, and
	// the specific next port when it lands there)
	l2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy listen: %v", err)
	}
	defer l2.Close()
	occupied := l2.Addr().(*net.TCPAddr).Port
	got, err = pickHostPort(occupied)
	if err != nil {
		t.Fatalf("pickHostPort(occupied=%d): %v", occupied, err)
	}
	if got == occupied || got < occupied+1 || got > occupied+19 {
		t.Errorf("pickHostPort(occupied=%d) = %d, want a different port in %d..%d", occupied, got, occupied+1, occupied+19)
	}
	if got != occupied+1 {
		t.Logf("note: next port %d was taken (expected %d) — window scan used %d", got, occupied+1, got)
	}
}
