//go:build windows || linux || darwin

package app

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/oauth"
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
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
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
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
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
	for sandbox, want := range map[string]string{"personal": "PERSONAL_PAT", "other": "ORG_PAT"} {
		src, _, err := r.mergedSecrets(&state.State{ID: sandbox}, profile)
		if err != nil {
			t.Fatalf("mergedSecrets(%s): %v", sandbox, err)
		}
		values := map[string]string{}
		for _, s := range src {
			if s.Binding.LogicalName == "github-token" {
				values[s.Binding.TargetHostPattern] = s.Value
			}
		}
		for _, host := range []string{"api.github.com", "uploads.github.com"} {
			if got := values[host]; got != want {
				t.Errorf("%s value for %s = %q, want %q", sandbox, host, got, want)
			}
		}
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

// A sandbox preset without uploads inherits only that binding from global.
// Each token rotation must refresh the gateway, including with OAuth enabled.
func TestGitHubInheritedUploads(t *testing.T) {
	for _, preset := range []string{"gh", "gh:acme"} {
		t.Run(preset, func(t *testing.T) {
			root := t.TempDir()
			if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
				if _, err := secrets.EnsureAgeKey(root); err != nil {
					t.Fatal(err)
				}
			}
			store := secrets.NewStore(root)
			logical, bindings, _ := secrets.PresetFor(preset)
			var legacy []state.BindingRecord
			for _, b := range bindings {
				if b.TargetHostPattern != "uploads.github.com" {
					legacy = append(legacy, b)
				}
			}
			env := &Env{StateRoot: root}
			o := &CreateOrchestrator{Env: env, Console: &consoleAdapter{c: &fakeConsoleI{}}}
			r := &RunFlow{Env: env, Console: &fakeConsoleI{}}
			st := &state.State{ID: "sbx"}
			in := &CreateInput{ID: st.ID, Profile: &config.Profile{InjectGitCredentials: true}}
			const ip = "10.42.5.10"
			check := func(local, global string) string {
				t.Helper()
				if err := store.Set(st.ID, logical, secrets.NewSecret(local), legacy); err != nil {
					t.Fatal(err)
				}
				if err := store.Set(secrets.GlobalScope, logical, secrets.NewSecret(global), bindings); err != nil {
					t.Fatal(err)
				}
				created, createHash, err := o.mergedSecrets(in, st, ip)
				if err != nil {
					t.Fatal(err)
				}
				warm, hash, err := r.mergedSecrets(st, in.Profile)
				if err != nil {
					t.Fatal(err)
				}
				body, _, err := gateway.RenderSecretInclude(warm, ip)
				if err != nil {
					t.Fatal(err)
				}
				createBody, _, err := (&createGatewayDeps{}).RenderSecretInclude(created, ip)
				if err != nil || createHash != hash || createBody != body {
					t.Fatalf("create and warm secrets disagree: %v", err)
				}
				api, uploads := "inject_api_github_com_authorization_", "inject_uploads_github_com_authorization_"
				if preset == "gh:acme" {
					api, uploads = "gh_api gh_owner_acme_", "gh_uploads gh_owner_acme_"
					if !strings.Contains(body, `Authorization "token `+global+`" gh_uploads gh_ph_acme_`) {
						t.Error("uploads placeholder must use the global token")
					}
				}
				if !strings.Contains(body, `Authorization "token `+local+`" `+api) ||
					!strings.Contains(body, `Authorization "token `+global+`" `+uploads) {
					t.Errorf("want sandbox API and global uploads tokens in %s", preset)
				}
				return hash
			}
			before := check("local", "global")
			if before == check("local", "rotated") {
				t.Error("global rotation leaves the refresh hash unchanged")
			}
			manager := oauth.Manager{Root: root, Provider: oauth.Claude()}
			if err := manager.Save(oauth.Token{
				AccessToken: "oauth", RefreshToken: "refresh",
				Scopes: manager.Provider.Scopes, ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
			}); err != nil {
				t.Fatal(err)
			}
			before = check("local", "global")
			if before == check("local", "rotated") {
				t.Error("OAuth refresh hash misses global token rotation")
			}
			if before == check("rotated", "global") {
				t.Error("OAuth refresh hash misses sandbox token rotation")
			}
		})
	}
}
