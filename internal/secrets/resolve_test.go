package secrets

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"asb/internal/state"
)

// testStore builds a store with a usable at-rest mechanism: the age keyfile
// on linux, DPAPI on windows. It returns the state root too (tests remove a
// value file to model a missing value).
func testStore(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if _, err := EnsureAgeKey(root); err != nil {
			t.Fatalf("EnsureAgeKey: %v", err)
		}
	}
	return NewStore(root), root
}

func findBinding(t *testing.T, out []ResolvedBinding, logical string) ResolvedBinding {
	t.Helper()
	for _, rb := range out {
		if rb.Binding.LogicalName == logical {
			return rb
		}
	}
	t.Fatalf("binding %q absent from %+v", logical, out)
	return ResolvedBinding{}
}

// The sandbox binding wins the merge per triple, and the value lookup follows
// the same precedence.
func TestResolveEffectiveSandboxOverGlobal(t *testing.T) {
	store, _ := testStore(t)
	global := state.BindingRecord{
		LogicalName: "gh-token", HeaderName: "Authorization",
		TargetHostPattern: "api.github.com", Scheme: "token",
	}
	sandbox := global
	sandbox.Scheme = "raw"
	if err := store.Set(GlobalScope, "gh-token", NewSecret("GLOBALVAL"), []state.BindingRecord{global}); err != nil {
		t.Skipf("crypto unavailable: %v", err)
	}
	if err := store.Set("sbx", "gh-token", NewSecret("SANDBOXVAL"), []state.BindingRecord{sandbox}); err != nil {
		t.Fatal(err)
	}
	out, warns, _, err := ResolveEffective(store, "sbx", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 0 {
		t.Errorf("warnings: %v", warns)
	}
	if len(out) != 1 {
		t.Fatalf("merged set = %+v, want one triple", out)
	}
	got := findBinding(t, out, "gh-token")
	if got.Binding.Scheme != "raw" {
		t.Errorf("scheme = %q, want the sandbox override raw", got.Binding.Scheme)
	}
	if got.Value != "SANDBOXVAL" || got.Missing {
		t.Errorf("value = %q missing=%v, want SANDBOXVAL present", got.Value, got.Missing)
	}
}

// A sandbox with no override resolves the global value.
func TestResolveEffectiveGlobalValueFallback(t *testing.T) {
	store, _ := testStore(t)
	b := state.BindingRecord{
		LogicalName: "gh-token", HeaderName: "Authorization",
		TargetHostPattern: "api.github.com", Scheme: "token",
	}
	if err := store.Set(GlobalScope, "gh-token", NewSecret("GLOBALVAL"), []state.BindingRecord{b}); err != nil {
		t.Skipf("crypto unavailable: %v", err)
	}
	out, _, hash, err := ResolveEffective(store, "other", true)
	if err != nil {
		t.Fatal(err)
	}
	got := findBinding(t, out, "gh-token")
	if got.Value != "GLOBALVAL" || got.Missing {
		t.Errorf("value = %q missing=%v, want the global fallback", got.Value, got.Missing)
	}
	want := state.SecretCanonicalHash([]state.BindingRecord{b}, map[state.BindingRecord]string{b: "GLOBALVAL"})
	if hash != want {
		t.Errorf("hash = %q, want %q", hash, want)
	}
}

// A binding whose value file is absent resolves as Missing and hashes with
// the key omitted ("<missing>" marker), never with a literal marker value.
func TestResolveEffectiveMissingValue(t *testing.T) {
	store, root := testStore(t)
	b := state.BindingRecord{
		LogicalName: "dead-token", HeaderName: "Authorization",
		TargetHostPattern: "api.example.com", Scheme: "bearer",
	}
	if err := store.Set(GlobalScope, "dead-token", NewSecret("tmp"), []state.BindingRecord{b}); err != nil {
		t.Skipf("crypto unavailable: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "secrets", "_global", "dead-token.bin")); err != nil {
		t.Fatal(err)
	}
	out, _, hash, err := ResolveEffective(store, "sbx", true)
	if err != nil {
		t.Fatal(err)
	}
	got := findBinding(t, out, "dead-token")
	if !got.Missing || got.Value != "" {
		t.Errorf("missing = %v value = %q, want missing with no value", got.Missing, got.Value)
	}
	want := state.SecretCanonicalHash([]state.BindingRecord{b}, nil)
	if hash != want {
		t.Errorf("hash = %q, want the omit-key canonical form %q", hash, want)
	}
	stale := state.SecretCanonicalHash([]state.BindingRecord{b}, map[state.BindingRecord]string{b: "<missing>"})
	if hash == stale {
		t.Error("hash used the <missing> marker as a value")
	}
}

// injectGitCredentials=false drops github-token and reports the warning; the
// hash covers only the surviving bindings.
func TestResolveEffectiveDropsGitHubTokenWithoutInjection(t *testing.T) {
	store, _ := testStore(t)
	gh := state.BindingRecord{
		LogicalName: "github-token", HeaderName: "Authorization",
		TargetHostPattern: "api.github.com", Scheme: "token",
	}
	other := state.BindingRecord{
		LogicalName: "other", HeaderName: "X-A",
		TargetHostPattern: "a.com", Scheme: "raw",
	}
	if err := store.Set(GlobalScope, "github-token", NewSecret("PAT"), []state.BindingRecord{gh}); err != nil {
		t.Skipf("crypto unavailable: %v", err)
	}
	if err := store.Set(GlobalScope, "other", NewSecret("OTHER"), []state.BindingRecord{other}); err != nil {
		t.Fatal(err)
	}
	out, warns, hash, err := ResolveEffective(store, "sbx", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "injectGitCredentials=false") {
		t.Errorf("warnings = %v, want the drop warning", warns)
	}
	if len(out) != 1 || out[0].Binding.LogicalName != "other" {
		t.Fatalf("effective set = %+v, want only other", out)
	}
	want := state.SecretCanonicalHash([]state.BindingRecord{other}, map[state.BindingRecord]string{other: "OTHER"})
	if hash != want {
		t.Errorf("hash = %q, want the filtered canonical form %q", hash, want)
	}
}

func TestResolveEffectiveRejectsUnreadableBindings(t *testing.T) {
	for _, scope := range []string{GlobalScope, "demo"} {
		t.Run(scope, func(t *testing.T) {
			store := NewStore(t.TempDir())
			assertRejected := func(reason string) {
				t.Helper()
				got, _, hash, err := ResolveEffective(store, "demo", true)
				if err == nil || got != nil || hash != "" {
					t.Errorf("accepted %s", reason)
				}
			}
			if err := os.MkdirAll(store.root, 0700); err != nil {
				t.Fatal(err)
			}
			dir := scopeDir(store.root, scope)
			if err := os.WriteFile(dir, nil, 0600); err != nil {
				t.Fatal(err)
			}
			assertRejected("file in place of scope directory")
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			sidecar := filepath.Join(dir, "token.json")
			if err := os.MkdirAll(sidecar, 0700); err != nil {
				t.Fatal(err)
			}
			assertRejected("directory in place of binding metadata")
			if err := os.Remove(sidecar); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sidecar, []byte("invalid"), 0600); err != nil {
				t.Fatal(err)
			}
			assertRejected("malformed binding metadata")
		})
	}
}

func TestResolveEffectiveDistinguishesAbsentAndDanglingScope(t *testing.T) {
	store := NewStore(t.TempDir())
	if _, _, _, err := ResolveEffective(store, "demo", true); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store.root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", scopeDir(store.root, "demo")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, _, err := ResolveEffective(store, "demo", true); err == nil {
		t.Fatal("accepted dangling sandbox scope")
	}
}
