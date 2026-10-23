//go:build windows || linux

package app

import (
	"runtime"
	"testing"

	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/secrets"
	"asb/internal/state"
)

// The merged-render VALUE lookup must prefer the SANDBOX scope (per-sandbox
// bindings override global on the triple). The merge already
// prefers sandbox BINDINGS; a global-first VALUE lookup would render the
// global value for a per-sandbox override of a globally-known logical name.
// Covers BOTH lookup sites: the warm-run mergedSecrets (this file) — the
// create-path twin shares the same order via the same fix.
func TestMergedSecretsSandboxValueOverridesGlobal(t *testing.T) {
	root := t.TempDir()
	if runtime.GOOS == "linux" {
		// firstrun does this in production; the age store fails loudly
		// without the keyfile.
		if _, err := secrets.EnsureAgeKey(root); err != nil {
			t.Fatalf("EnsureAgeKey: %v", err)
		}
	}
	store := secrets.NewStore(root)
	binding := state.BindingRecord{
		LogicalName: "gh-token", HeaderName: "Authorization",
		TargetHostPattern: "api.github.com", Scheme: "token",
	}
	if err := store.Set(secrets.GlobalScope, "gh-token", secrets.NewSecret("GLOBALVAL"), []state.BindingRecord{binding}); err != nil {
		t.Skipf("DPAPI unavailable: %v", err)
	}
	if err := store.Set("sbx", "gh-token", secrets.NewSecret("SANDBOXVAL"), []state.BindingRecord{binding}); err != nil {
		t.Fatal(err)
	}
	r := &RunFlow{Env: &Env{StateRoot: root}, Console: &fakeConsoleI{}}
	st := &state.State{ID: "sbx"}
	profile := &config.Profile{InjectGitCredentials: true}
	src, hash, err := r.mergedSecrets(st, profile)
	if err != nil {
		t.Fatalf("mergedSecrets: %v", err)
	}
	if len(src) == 0 {
		t.Fatal("no sources")
	}
	found := false
	for _, s := range src {
		if s.Binding.LogicalName == "gh-token" {
			found = true
			if s.Value != "SANDBOXVAL" {
				t.Errorf("value = %q, want sandbox override SANDBOXVAL (global first = shadowing)", s.Value)
			}
		}
	}
	if !found {
		t.Errorf("gh-token binding missing from merged sources: %+v", src)
	}
	if hash == "" {
		t.Error("empty canonical hash")
	}
	// and a sandbox with NO override still resolves the global value
	st2 := &state.State{ID: "other"}
	src2, _, err := r.mergedSecrets(st2, profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range src2 {
		if s.Binding.LogicalName == "gh-token" && s.Value != "GLOBALVAL" {
			t.Errorf("fallback value = %q, want GLOBALVAL", s.Value)
		}
	}
}

// The user's driving case: one global PAT (org repos) and a per-sandbox PAT
// (personal repos) for the same logical name. The effective set must render
// the LOCAL value for that sandbox and the GLOBAL value for another.
func TestMergedSecretsOrgGlobalPersonalLocal(t *testing.T) {
	root := t.TempDir()
	if runtime.GOOS == "linux" {
		if _, err := secrets.EnsureAgeKey(root); err != nil {
			t.Fatalf("EnsureAgeKey: %v", err)
		}
	}
	store := secrets.NewStore(root)
	_, bindings := secrets.PresetGH()
	if err := store.Set(secrets.GlobalScope, "github-token", secrets.NewSecret("ORG_PAT"), bindings); err != nil {
		t.Skipf("crypto unavailable: %v", err)
	}
	if err := store.Set("personal", "github-token", secrets.NewSecret("PERSONAL_PAT"), bindings); err != nil {
		t.Fatal(err)
	}
	r := &RunFlow{Env: &Env{StateRoot: root}, Console: &fakeConsoleI{}}
	profile := &config.Profile{InjectGitCredentials: true}
	valueFor := func(sandbox string) string {
		src, _, err := r.mergedSecrets(&state.State{ID: sandbox}, profile)
		if err != nil {
			t.Fatalf("mergedSecrets(%s): %v", sandbox, err)
		}
		for _, s := range src {
			if s.Binding.LogicalName == "github-token" && s.Binding.TargetHostPattern == "api.github.com" {
				return s.Value
			}
		}
		return "<absent>"
	}
	if got := valueFor("personal"); got != "PERSONAL_PAT" {
		t.Errorf("personal sandbox value = %q, want PERSONAL_PAT", got)
	}
	if got := valueFor("other"); got != "ORG_PAT" {
		t.Errorf("other sandbox value = %q, want ORG_PAT (global fallback)", got)
	}
}

// The rendered include must carry the override too (the warm path re-renders
// from these sources; assert one gateway render round-trip).
func TestSecretSourceRendersOverride(t *testing.T) {
	b := state.BindingRecord{
		LogicalName: "gh-token", HeaderName: "Authorization",
		TargetHostPattern: "api.github.com", Scheme: "token",
	}
	body, warns, err := gateway.RenderSecretInclude(
		[]gateway.SecretSource{{Binding: b, Value: "SANDBOXVAL"}}, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 0 {
		t.Errorf("warnings: %v", warns)
	}
	if !contains(body, "SANDBOXVAL") {
		t.Errorf("override value not rendered:\n%s", body)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOfStr(s, sub) >= 0)
}

func indexOfStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// fakeConsoleI absorbs warns (ConsoleI surface, orchestrator.go).
type fakeConsoleI struct{}

func (fakeConsoleI) Step(string, string)    {}
func (fakeConsoleI) Info(string, ...any)    {}
func (fakeConsoleI) Warn(string, ...any)    {}
func (fakeConsoleI) Success(string, ...any) {}
