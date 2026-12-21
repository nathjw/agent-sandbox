// Scope semantics for secrets: the bare preset form is LOCAL to the current
// sandbox; `global` targets every sandbox; a sandbox id targets that sandbox.
// Local overrides global for the same binding triple + logical name.
package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"asb/internal/cli"
	"asb/internal/secrets"
	"asb/internal/state"

	"github.com/spf13/cobra"
)

// seedSandbox creates a ready state record for id under the test env, so the
// local-scope resolver (which requires a state record) accepts it.
func seedSandbox(t *testing.T, id string) {
	t.Helper()
	st := &state.State{SchemaVersion: state.SchemaVersion, ID: id, Status: state.StatusReady}
	if err := state.NewStore(env.SandboxDir(id)).Save(st); err != nil {
		t.Fatalf("seed state for %s: %v", id, err)
	}
}

// chdir moves the test into dir (restored on cleanup) — the bare preset form
// infers the sandbox from the cwd basename.
func chdir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
}

// ensureStoreKey makes the linux age store usable (firstrun does this in
// production).
func ensureStoreKey(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if _, err := secrets.EnsureAgeKey(env.StateRoot); err != nil {
			t.Fatalf("EnsureAgeKey: %v", err)
		}
	}
}

// storedNames lists the logical names present in a scope (via sidecars).
func storedNames(t *testing.T, scope string) []string {
	t.Helper()
	bs, err := secrets.NewStore(env.StateRoot).List(scope)
	if err != nil {
		t.Fatalf("list %s: %v", scope, err)
	}
	seen := map[string]bool{}
	var out []string
	for _, b := range bs {
		if !seen[b.LogicalName] {
			seen[b.LogicalName] = true
			out = append(out, b.LogicalName)
		}
	}
	return out
}

// hasName reports whether the scope carries the logical name.
func hasName(t *testing.T, scope, name string) bool {
	t.Helper()
	for _, n := range storedNames(t, scope) {
		if n == name {
			return true
		}
	}
	return false
}

func TestSecretPresetBareIsLocal(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	seedSandbox(t, "mybox")
	proj := filepath.Join(t.TempDir(), "mybox")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	chdir(t, proj)

	add := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, add, "ghp_test", "gh")); got != cli.ExitOK {
		t.Fatalf("add gh (bare) exit = %d, want 0", got)
	}
	if !hasName(t, "mybox", "github-token") {
		t.Fatalf("bare `add gh` must write the sandbox scope; mybox has %v", storedNames(t, "mybox"))
	}
	if hasName(t, secrets.GlobalScope, "github-token") {
		t.Errorf("bare `add gh` must NOT write the global scope")
	}
}

func TestSecretPresetGlobalScope(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	add := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, add, "ghp_test", "global", "gh")); got != cli.ExitOK {
		t.Fatalf("add global gh exit = %d, want 0", got)
	}
	if !hasName(t, secrets.GlobalScope, "github-token") {
		t.Errorf("`add global gh` must write the global scope")
	}
}

func TestSecretPresetExplicitSandboxScope(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	seedSandbox(t, "other")
	add := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, add, "ghp_test", "other", "gh")); got != cli.ExitOK {
		t.Fatalf("add other gh exit = %d, want 0", got)
	}
	if !hasName(t, "other", "github-token") || hasName(t, secrets.GlobalScope, "github-token") {
		t.Errorf("`add <id> gh` must write only that sandbox scope")
	}
}

func TestSecretGitHubOwnerPreset(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	add := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, add, "github_pat_personal", "global", "gh:nathjw")); got != cli.ExitOK {
		t.Fatalf("add global gh:nathjw exit = %d, want 0", got)
	}
	if got := mapExit(runWithValue(t, add, "github_pat_org", "global", "gh:OctopusDeploy")); got != cli.ExitOK {
		t.Fatalf("add global gh:OctopusDeploy exit = %d, want 0", got)
	}
	if !hasName(t, secrets.GlobalScope, "github-token-nathjw") {
		t.Errorf("owner preset must store github-token-nathjw; got %v", storedNames(t, secrets.GlobalScope))
	}
	if !hasName(t, secrets.GlobalScope, "github-token-octopusdeploy") {
		t.Errorf("owner preset must lowercase the logical name; got %v", storedNames(t, secrets.GlobalScope))
	}
	list := findChild(t, newSecretCmd(), "list")
	list.SetOut(os.Stdout)
	got := captureList(t, list)
	if !strings.Contains(got, "owner=nathjw") || !strings.Contains(got, "owner=octopusdeploy") {
		t.Errorf("list must label owner-scoped bindings:\n%s", got)
	}
	rm := findChild(t, newSecretCmd(), "remove")
	if got := mapExit(runLeaf(t, rm, "global", "gh:nathjw")); got != cli.ExitOK {
		t.Fatalf("remove global gh:nathjw exit = %d, want 0", got)
	}
	if hasName(t, secrets.GlobalScope, "github-token-nathjw") {
		t.Errorf("remove gh:nathjw must delete the owner logical")
	}
}

func TestSecretGitHubOwnerInvalid(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	add := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, add, "github_pat", "global", "gh:bad/owner")); got != cli.ExitUsage {
		t.Errorf("add gh:bad/owner exit = %d, want %d", got, cli.ExitUsage)
	}
	rm := findChild(t, newSecretCmd(), "remove")
	if got := mapExit(runLeaf(t, rm, "global", "gh:")); got != cli.ExitUsage {
		t.Errorf("remove gh: exit = %d, want %d", got, cli.ExitUsage)
	}
}

// A bare preset from a directory with no sandbox state must FAIL rather than
// silently create an orphan scope named after an unrelated cwd.
func TestSecretPresetBareRequiresSandboxState(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	proj := filepath.Join(t.TempDir(), "not-a-sandbox")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	chdir(t, proj)
	add := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, add, "ghp_test", "gh")); got != cli.ExitFailure {
		t.Errorf("bare add gh with no sandbox state exit = %d, want %d", got, cli.ExitFailure)
	}
	if hasName(t, "not-a-sandbox", "github-token") {
		t.Errorf("must not create an orphan scope")
	}
}

// Local wins over global: the effective view must carry the local value.
func TestSecretLocalOverridesGlobal(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	seedSandbox(t, "mybox")
	add := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, add, "ghp_test", "global", "gh")); got != cli.ExitOK {
		t.Fatalf("add global gh: %d", got)
	}
	if got := mapExit(runWithValue(t, add, "ghp_test", "mybox", "gh")); got != cli.ExitOK {
		t.Fatalf("add mybox gh: %d", got)
	}
	proj := filepath.Join(t.TempDir(), "mybox")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	chdir(t, proj)

	list := findChild(t, newSecretCmd(), "list")
	list.SetOut(os.Stdout)
	// The effective view prints each binding labelled with its source; the
	// local one must win for every GitHub binding.
	got := captureList(t, list)
	if !strings.Contains(got, "github-token (4 bindings)") {
		t.Fatalf("effective list shape: %q", got)
	}
	if strings.Contains(got, "(global)") {
		t.Errorf("local must win every triple when both scopes carry the preset:\n%s", got)
	}
	if strings.Count(got, "(sandbox)") != 4 || !strings.Contains(got, "Authorization → uploads.github.com [token] (sandbox)") {
		t.Errorf("want 4 sandbox-sourced bindings including uploads:\n%s", got)
	}
}

// The effective view still shows globals that the sandbox lacks.
func TestSecretEffectiveViewIncludesGlobals(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	seedSandbox(t, "mybox")
	add := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, add, "ghp_test", "global", "gh")); got != cli.ExitOK {
		t.Fatalf("add global gh: %d", got)
	}
	proj := filepath.Join(t.TempDir(), "mybox")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	chdir(t, proj)
	list := findChild(t, newSecretCmd(), "list")
	list.SetOut(os.Stdout)
	got := captureList(t, list)
	if strings.Count(got, "(global)") != 4 || !strings.Contains(got, "Authorization → uploads.github.com [token] (global)") {
		t.Errorf("want the 4 global bindings including uploads in the effective view:\n%s", got)
	}
}

// remove <preset> maps to the stored logical name, not the token.
func TestSecretRemovePresetMapsLogical(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	seedSandbox(t, "mybox")
	add := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, add, "ghp_test", "mybox", "gh")); got != cli.ExitOK {
		t.Fatalf("add mybox gh: %d", got)
	}
	rm := findChild(t, newSecretCmd(), "remove")
	if got := mapExit(runLeaf(t, rm, "global", "gh")); got != cli.ExitOK {
		t.Fatalf("remove global gh (absent) exit = %d, want 0 (idempotent)", got)
	}
	if got := mapExit(runLeaf(t, rm, "mybox", "gh")); got != cli.ExitOK {
		t.Fatalf("remove mybox gh exit = %d, want 0", got)
	}
	if hasName(t, "mybox", "github-token") {
		t.Errorf("remove gh must delete github-token from the sandbox scope")
	}
}

// A custom secret literally named "gh" stays reachable through the generic
// form (a preset token only resolves when no --host/--service is given).
func TestSecretGenericNameCollidingWithPreset(t *testing.T) {
	withEnv(t, testEnv(t))
	ensureStoreKey(t)
	seedSandbox(t, "mybox")
	add := findChild(t, newSecretCmd(), "add")
	if err := add.ParseFlags([]string{"--host", "example.com"}); err != nil {
		t.Fatal(err)
	}
	if got := mapExit(runWithValue(t, add, "ghp_test", "mybox", "gh")); got != cli.ExitOK {
		t.Fatalf("generic add named gh exit = %d, want 0", got)
	}
	if !hasName(t, "mybox", "gh") {
		t.Errorf("generic form must store the literal name 'gh' (got %v)", storedNames(t, "mybox"))
	}
	preset := findChild(t, newSecretCmd(), "add")
	if got := mapExit(runWithValue(t, preset, "ghp_other", "mybox", "gh")); got != cli.ExitOK {
		t.Fatalf("preset add: %d", got)
	}
	rm := findChild(t, newSecretCmd(), "remove")
	if err := rm.ParseFlags([]string{"--literal"}); err != nil {
		t.Fatal(err)
	}
	if got := mapExit(runLeaf(t, rm, "mybox", "gh")); got != cli.ExitOK || hasName(t, "mybox", "gh") || !hasName(t, "mybox", "github-token") {
		t.Fatalf("literal removal must preserve the preset: %v", storedNames(t, "mybox"))
	}

}

// runWithValue executes a verb with a piped secret value on stdin (the
// production contract: values never ride argv).
func runWithValue(t *testing.T, c *cobra.Command, value string, args ...string) error {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(value + "\n"); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old; _ = r.Close() })
	c.SetOut(nil)
	return c.RunE(c, args)
}

// captureList runs the list verb with the console's Out swapped to a buffer.
func captureList(t *testing.T, list *cobra.Command) string {
	t.Helper()
	var buf bytes.Buffer
	old := env.Console.Out
	env.Console.Out = &buf
	t.Cleanup(func() { env.Console.Out = old })
	if got := mapExit(runLeaf(t, list)); got != cli.ExitOK {
		t.Fatalf("list exit = %d, want 0", got)
	}
	return buf.String()
}
