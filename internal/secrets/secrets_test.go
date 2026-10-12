package secrets

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"asb/internal/state"
)

// Preset builders (§22): claude = 1 binding; gh = 3 bindings with exact
// hosts/schemes/username.
func TestPresets(t *testing.T) {
	logical, bindings := PresetClaude()
	if logical != "anthropic-auth-token" || len(bindings) != 1 {
		t.Fatalf("claude preset: %s %+v", logical, bindings)
	}
	if bindings[0].TargetHostPattern != "api.anthropic.com" || bindings[0].HeaderName != "Authorization" || bindings[0].Scheme != "bearer" {
		t.Errorf("claude binding: %+v", bindings[0])
	}
	logical, bindings = PresetGH()
	if logical != "github-token" || len(bindings) != 3 {
		t.Fatalf("gh preset: %s %+v", logical, bindings)
	}
	want := []struct{ host, scheme, user string }{
		{"api.github.com", "token", ""},
		{"github.com", "basic", "x-access-token"},
		{"codeload.github.com", "basic", "x-access-token"},
	}
	for i, w := range want {
		if bindings[i].TargetHostPattern != w.host || bindings[i].Scheme != w.scheme || bindings[i].BasicUsername != w.user {
			t.Errorf("gh binding[%d]: %+v", i, bindings[i])
		}
	}
}

// Merge (sandbox-over-global per triple) + profile filter hard-block (§22).
func TestMergeAndFilter(t *testing.T) {
	g := []state.BindingRecord{
		{LogicalName: "github-token", HeaderName: "Authorization", TargetHostPattern: "api.github.com", Scheme: "token"},
		{LogicalName: "other", HeaderName: "X-A", TargetHostPattern: "a.com", Scheme: "raw"},
	}
	sb := []state.BindingRecord{
		{LogicalName: "github-token", HeaderName: "Authorization", TargetHostPattern: "api.github.com", Scheme: "raw"}, // override
	}
	merged := MergeBindings(sb, g)
	if len(merged) != 2 {
		t.Fatalf("merge: %+v", merged)
	}
	for _, b := range merged {
		if b.LogicalName == "github-token" && b.Scheme != "raw" {
			t.Errorf("sandbox must win per triple: %+v", b)
		}
	}
	// filter drops github-token + warns
	out, warns := FilterForProfile(merged, false)
	if len(out) != 1 || out[0].LogicalName != "other" {
		t.Errorf("filter: %+v", out)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "injectGitCredentials=false") {
		t.Errorf("warn: %v", warns)
	}
	// injectGitCredentials=true keeps everything
	out, warns = FilterForProfile(merged, true)
	if len(out) != 2 || len(warns) != 0 {
		t.Errorf("no-filter: %+v %v", out, warns)
	}
}

// DPAPI store (§22 tier 2a Windows) / age store (§6 Linux): set/get
// round-trip; file not plaintext.
func TestStoreRoundTrip(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root)
	if runtime.GOOS == "linux" {
		// firstrun does this in production (§6); the store itself fails
		// loudly without the keyfile.
		if _, err := EnsureAgeKey(root); err != nil {
			t.Fatal(err)
		}
	}
	val := "ghp_supersecretvalue"
	_, bindings := PresetGH()
	if err := s.Set(GlobalScope, "github-token", NewSecret(val), bindings); err != nil {
		t.Skipf("DPAPI unavailable: %v", err)
	}
	got, err := s.Get(GlobalScope, "github-token")
	if err != nil || got == nil {
		t.Fatalf("get: %v", err)
	}
	if got.Reveal() != val {
		t.Errorf("round-trip mismatch")
	}
	// file on disk is NOT plaintext (§22)
	raw, _ := os.ReadFile(filepath.Join(root, "secrets", "_global", "github-token.bin"))
	if len(raw) == 0 || strings.Contains(string(raw), val) {
		t.Errorf("value stored in plaintext (len=%d)", len(raw))
	}
	// metadata sidecar present
	names, err := s.List(GlobalScope)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, b := range names {
		if b.LogicalName == "github-token" {
			found++
		}
	}
	if found != 3 {
		t.Errorf("sidecar bindings = %d, want 3", found)
	}
	// remove deletes BOTH files
	if err := s.Remove(GlobalScope, "github-token"); err != nil {
		t.Fatal(err)
	}
	gotAfter, err := s.Get(GlobalScope, "github-token")
	if err != nil {
		t.Errorf("get after remove: %v", err)
	}
	if gotAfter != nil {
		t.Errorf("expected nil secret after remove")
	}
	gone, _ := s.List(GlobalScope)
	if len(gone) != 0 {
		t.Errorf("sidecar not removed: %+v", gone)
	}
}

// Missing secret = nil, no error (renderers skip, §gateway).
func TestStoreMissingIsNil(t *testing.T) {
	s := NewStore(t.TempDir())
	got, err := s.Get(GlobalScope, "nope")
	if err != nil || got != nil {
		t.Errorf("missing: %v %v", got, err)
	}
}

// Empty values ride through the store as empty (ValidateSecretValue accepts
// them): Set must NOT panic — the DPAPI DataBlob path used to on &plain[0] —
// and Get must round-trip "". Skips where the platform has no at-rest crypto.
func TestStoreEmptyValue(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root)
	if runtime.GOOS == "linux" {
		if _, err := EnsureAgeKey(root); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Set(GlobalScope, "empty", NewSecret(""), nil); err != nil {
		t.Skipf("platform crypto unavailable: %v", err)
	}
	got, err := s.Get(GlobalScope, "empty")
	if err != nil || got == nil {
		t.Fatalf("get empty: %v %v", got, err)
	}
	if got.Reveal() != "" {
		t.Errorf("empty round-trip: %q", got.Reveal())
	}
}

func TestFingerprintForm(t *testing.T) {
	f := NewSecret("value").Fingerprint()
	if !strings.HasPrefix(f, "len=5 sha256_8=") {
		t.Errorf("fingerprint: %s", f)
	}
}
