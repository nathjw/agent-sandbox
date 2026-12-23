package app

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestHarnessSeedCheckRetriesPartialPush(t *testing.T) {
	home := t.TempDir()
	files := []string{"compose.yml", "install.sh", "start.sh"}
	if err := os.WriteFile(filepath.Join(home, files[0]), []byte("compose"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func() string {
		out, err := exec.Command("bash", "-c", harnessSeedCheck(home, files)).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := check(); got != "absent" {
		t.Fatalf("partial seed = %q, want absent", got)
	}
	for _, file := range files[1:] {
		if err := os.WriteFile(filepath.Join(home, file), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := check(); got != "present" {
		t.Errorf("complete seed = %q, want present", got)
	}
}

func TestEstablishedSeedPreservesEditedFirstFile(t *testing.T) {
	home := t.TempDir()
	files := []string{".env", "later.yml"}
	first := filepath.Join(home, files[0])
	if err := os.WriteFile(first, []byte("CUSTOM=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, files[1])); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("later seed file should be missing: %v", err)
	}
	out, err := exec.Command("bash", "-c", harnessSeedCheck(home, files[:1])).Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "present" {
		t.Errorf("established seed with missing later file should be preserved: %q", out)
	}
	content, err := os.ReadFile(first)
	if err != nil || string(content) != "CUSTOM=1\n" {
		t.Errorf("edited first file changed: %q, %v", content, err)
	}
}

func TestFirstBootTimeoutRestoresSeedAndRetries(t *testing.T) {
	home := t.TempDir()
	marker := harnessFirstBootMarker(home)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	seedFile := filepath.Join(home, "compose.yml")
	if err := os.WriteFile(seedFile, []byte("rewritten"), 0o600); err != nil {
		t.Fatal(err)
	}
	stopped, restored, cleared := false, false, false
	stop := func(context.Context) error { stopped = true; return nil }
	restore := func(context.Context) error {
		restored = true
		return os.WriteFile(seedFile, []byte("seed"), 0o600)
	}
	clear := func(context.Context) error {
		cleared = true
		return os.Remove(marker)
	}
	if err := finishHarnessFirstBoot(context.Background(), context.DeadlineExceeded, stop, restore, clear); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed-out first boot = %v", err)
	}
	if !stopped || !restored || cleared {
		t.Fatalf("timeout cleanup: stopped=%v restored=%v cleared=%v", stopped, restored, cleared)
	}
	content, err := os.ReadFile(seedFile)
	if err != nil || string(content) != "seed" {
		t.Fatalf("config after timeout = %q, %v", content, err)
	}
	check := func() string {
		out, err := exec.Command("bash", "-c", harnessSeedCheck(home, []string{"compose.yml"})).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := check(); got != "absent" {
		t.Fatalf("retry seed status = %q, want absent", got)
	}
	if err := finishHarnessFirstBoot(context.Background(), nil, stop, restore, clear); err != nil {
		t.Fatal(err)
	}
	if got := check(); got != "present" {
		t.Errorf("completed retry seed status = %q, want present", got)
	}
}

func TestFirstBootWaitsForDelayedHealth(t *testing.T) {
	probes := 0
	err := pollHarnessUntil(context.Background(), time.Now().Add(3*time.Second), func(context.Context, time.Duration) (bool, error) {
		probes++
		return probes == 2, nil
	})
	if err != nil || probes != 2 {
		t.Errorf("delayed health: probes=%d error=%v", probes, err)
	}
}

func TestPollHarnessUntilRejectsLateProbe(t *testing.T) {
	err := pollHarnessUntil(context.Background(), time.Now().Add(10*time.Millisecond), func(context.Context, time.Duration) (bool, error) {
		time.Sleep(25 * time.Millisecond)
		return true, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("late successful probe = %v, want deadline exceeded", err)
	}
}

func TestPollHarnessUntilCancelsStalledConnection(t *testing.T) {
	start := time.Now()
	err := pollHarnessUntil(context.Background(), start.Add(30*time.Millisecond), func(probeCtx context.Context, _ time.Duration) (bool, error) {
		<-probeCtx.Done()
		return false, probeCtx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Errorf("stalled connection exceeded deadline: %v", err)
	}
}

func TestRedactHarnessDiagnosticFixedURL(t *testing.T) {
	fixedURL := "http://127.0.0.1:8787/?token=secret"
	diag := "startup\n" + fixedURL + "\nexited\n"
	got := redactHarnessDiagnostic(diag, fixedURL, nil, nil)
	if strings.Contains(got, "secret") || !strings.Contains(got, "[redacted]") {
		t.Errorf("fixed URL leaked in diagnostic: %q", got)
	}
}

func TestRedactHarnessDiagnosticOverlappingCredential(t *testing.T) {
	fixedURL := "http://127.0.0.1:8787/"
	credential := regexp.MustCompile(`http://127\.0\.0\.1:8787/\?token=(\S+)`)
	diag := "launch " + fixedURL + "?token=secret\n"
	got := redactHarnessDiagnostic(diag, fixedURL, nil, credential)
	if strings.Contains(got, "secret") || !strings.Contains(got, "[redacted]") {
		t.Errorf("overlapping credential leaked: %q", got)
	}
}

// extractHarnessURL takes the LAST match (restarts append; the newest is
// the live one): group 1 when the pattern carries a capture group, else
// the whole match.
func TestExtractHarnessURL(t *testing.T) {
	labeled := regexp.MustCompile(`dsh web:\s*(\S+)`)
	bare := regexp.MustCompile(`https://\S+`)
	cases := []struct {
		name string
		re   *regexp.Regexp
		log  string
		want string
	}{
		{"no match", labeled, "starting dsh...\nready on port\n", ""},
		{"single", labeled, "boot log\ndsh web: http://127.0.0.1:3080/?token=abc123\n", "http://127.0.0.1:3080/?token=abc123"},
		{"multiple takes last", labeled, "dsh web: http://127.0.0.1:3080/?token=old\ndsh web: http://127.0.0.1:3080/?token=new\n", "http://127.0.0.1:3080/?token=new"},
		{"pure \\S+ capture, punctuation rides", labeled, "dsh web: http://127.0.0.1:3080/.", "http://127.0.0.1:3080/."},
		{"whitespace before url", labeled, "dsh web:   http://127.0.0.1:3080/?token=t", "http://127.0.0.1:3080/?token=t"},
		{"trailing junk after the last match", labeled, "dsh web: http://127.0.0.1:3080/?t=1\ncrash: panic\n", "http://127.0.0.1:3080/?t=1"},
		{"no capture group takes the whole match", bare, "boot\nurl: https://h:1/p?token=x more\n", "https://h:1/p?token=x"},
		{"no capture group, no match", bare, "nothing here\n", ""},
	}
	for _, tc := range cases {
		if got := extractHarnessURL(tc.log, tc.re); got != tc.want {
			t.Errorf("%s: extractHarnessURL(%q) = %q, want %q", tc.name, tc.log, got, tc.want)
		}
	}
}

// redactURLs blanks every match's URL span — the label text around it is
// preserved (the diag excerpt surface may carry the tokenized line).
func TestRedactURLs(t *testing.T) {
	re := regexp.MustCompile(`dsh web:\s*(\S+)`)
	in := "boot ok\ndsh web: http://127.0.0.1:3080/?token=abc\ncrash\nanother dsh web: http://127.0.0.1:3080/?token=xyz tail text\nplain line\n"
	want := "boot ok\ndsh web: [redacted]\ncrash\nanother dsh web: [redacted] tail text\nplain line\n"
	if got := redactURLs(in, re); got != want {
		t.Errorf("redactURLs = %q, want %q", got, want)
	}
	if got := redactURLs("no url here", re); got != "no url here" {
		t.Errorf("redactURLs without match = %q, want unchanged", got)
	}
	// a groupless pattern blanks the whole match — the label IS the match
	gless := regexp.MustCompile(`token=\S+`)
	if got := redactURLs("leak token=abc here", gless); got != "leak [redacted] here" {
		t.Errorf("groupless redact = %q, want %q", got, "leak [redacted] here")
	}
}

// extractHarnessCredential takes the LAST credential match (pairing
// code/password), mirroring the URL's last-wins rule.
func TestExtractHarnessCredential(t *testing.T) {
	re := regexp.MustCompile(`Pairing code:\s*(\S+)`)
	cases := []struct {
		name string
		log  string
		want string
	}{
		{"no match", "Address: http://127.0.0.1:3011\n", ""},
		{"single", "Address: http://127.0.0.1:3011\nPairing code: ABC123\n", "ABC123"},
		{"multiple takes last", "Pairing code: OLD\nPairing code: NEW\n", "NEW"},
		{"whitespace before code", "Pairing code:   XYZ789\n", "XYZ789"},
	}
	for _, tc := range cases {
		if got := extractHarnessCredential(tc.log, re); got != tc.want {
			t.Errorf("%s: extractHarnessCredential(%q) = %q, want %q", tc.name, tc.log, got, tc.want)
		}
	}
}

// The credential regex rides the same redaction pass as the URL: the label
// survives, the secret does not.
func TestRedactCredential(t *testing.T) {
	re := regexp.MustCompile(`Pairing code:\s*(\S+)`)
	in := "Address: http://127.0.0.1:3011\nPairing code: SECRET1\nretry\nPairing code: SECRET2 tail\n"
	want := "Address: http://127.0.0.1:3011\nPairing code: [redacted]\nretry\nPairing code: [redacted] tail\n"
	if got := redactURLs(in, re); got != want {
		t.Errorf("credential redaction = %q, want %q", got, want)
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

func TestPreferredHarnessPort(t *testing.T) {
	a := preferredHarnessPort("demo", orchestrator, 3011, true)
	if a < 16000 || a >= 32000 || a != preferredHarnessPort("demo", orchestrator, 3011, true) ||
		a == preferredHarnessPort("other", orchestrator, 3011, true) {
		t.Fatalf("unexpected preferred port %d", a)
	}
	if preferredHarnessPort("demo", orchestrator, 3011, false) != 3011 ||
		preferredHarnessPort("demo", "dsh", 3080, true) != 3080 {
		t.Fatal("unrelated tunnels should retain the configured port")
	}
}
