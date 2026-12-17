//go:build windows

// Regression: the create-side and warm-side secret
// canonical hashes must be byte-identical for the same secret set —
// including a MISSING value. A create path that stored sha256("<missing>")
// via the orMissing wrapper while the warm path omits the key would make
// SecretCanonicalHash disagree and every fresh create would pay one spurious
// secret re-push on its first warm run.
package app

import (
	"os"
	"path/filepath"
	"testing"

	"asb/internal/config"
	"asb/internal/secrets"
	"asb/internal/state"
)

func TestCreateAndWarmSecretHashAgree(t *testing.T) {
	root := t.TempDir()
	store := secrets.NewStore(root)
	present := state.BindingRecord{
		LogicalName: "gh-token", HeaderName: "Authorization",
		TargetHostPattern: "api.github.com", Scheme: "token",
	}
	missing := state.BindingRecord{
		LogicalName: "dead-token", HeaderName: "Authorization",
		TargetHostPattern: "api.example.com", Scheme: "bearer",
	}
	if err := store.Set(secrets.GlobalScope, "gh-token", secrets.NewSecret("s3cret"), []state.BindingRecord{present}); err != nil {
		t.Skipf("DPAPI unavailable: %v", err)
	}
	// a sidecar WITHOUT a value file: List sees the binding, Get returns nil
	// (the missing-value case)
	if err := store.Set(secrets.GlobalScope, "dead-token", secrets.NewSecret("tmp"), []state.BindingRecord{missing}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "secrets", "_global", "dead-token.bin")); err != nil {
		t.Fatal(err)
	}

	// create-side hash (pipeline path)
	o := &CreateOrchestrator{Env: &Env{StateRoot: root}, Console: &consoleAdapter{c: &fakeConsoleI{}}}
	in := &CreateInput{ID: "sbx", Profile: &config.Profile{InjectGitCredentials: true}}
	_, createHash, err := o.mergedSecrets(in, &state.State{ID: "sbx"}, "10.42.5.10")
	if err != nil {
		t.Fatalf("create mergedSecrets: %v", err)
	}

	// warm-side hash (warm-refresh path)
	r := &RunFlow{Env: &Env{StateRoot: root}, Console: &fakeConsoleI{}}
	_, warmHash, err := r.mergedSecrets(&state.State{ID: "sbx"}, in.Profile)
	if err != nil {
		t.Fatalf("warm mergedSecrets: %v", err)
	}

	if createHash != warmHash {
		t.Errorf("create hash %q != warm hash %q — one spurious secret re-push per fresh create", createHash, warmHash)
	}
	// and both are the canonical form with the missing key OMITTED
	want := state.SecretCanonicalHash([]state.BindingRecord{present, missing}, map[state.BindingRecord]string{present: "s3cret"})
	if createHash != want {
		t.Errorf("create hash = %q, want the omit-key canonical form %q", createHash, want)
	}
	// regression direction: the old sha256("<missing>")-as-value form must
	// NOT be produced anymore
	stale := state.SecretCanonicalHash([]state.BindingRecord{present, missing},
		map[state.BindingRecord]string{present: "s3cret", missing: "<missing>"})
	if stale == createHash {
		t.Error("the old <missing>-as-value form is still produced")
	}
}
