package artifacts

import (
	"strings"
	"testing"
	"testing/fstest"
)

// P4 drift guard: {{ASB_PROVIDER}} selects include PATHS, so it must be
// substituted BEFORE Expand (the two-stage render). An unresolved token must
// fail LOUDLY — the same discipline as an unresolved include or pubkey
// (never silently empty, never shipped unresolved).

func TestSubstituteProvider(t *testing.T) {
	got := SubstituteProvider("x {{ASB_PROVIDER}} y", "hyperv")
	if got != "x hyperv y" {
		t.Errorf("SubstituteProvider = %q, want %q", got, "x hyperv y")
	}
	// empty id leaves the token in place → Render fails loudly downstream
	if kept := SubstituteProvider("x {{ASB_PROVIDER}} y", ""); kept != "x {{ASB_PROVIDER}} y" {
		t.Errorf("empty provider id must leave the token, got %q", kept)
	}
}

// A template whose include path carries an unresolved token → the include
// fails to resolve → Expand reports it loudly, naming the token path.
func TestRenderUnresolvedProviderTokenIsLoud(t *testing.T) {
	root := fstest.MapFS{} // no fragment resolves
	tpl := "packages:\n  {{include:cloud-init/packages.{{ASB_PROVIDER}}.yaml}}\n"
	_, err := Render(tpl, "ssh-ed25519 testkey", root)
	if err == nil {
		t.Fatal("expected loud error for unresolved provider token")
	}
	if !strings.Contains(err.Error(), "unresolved template includes") ||
		!strings.Contains(err.Error(), ProviderToken) {
		t.Errorf("error must name the unresolved include carrying the token, got: %v", err)
	}
}

// A token in a NON-include position (plain body) must also fail Render —
// the template cannot ship with a provider-agnostic guest agent.
func TestRenderSurvivingProviderTokenIsLoud(t *testing.T) {
	root := fstest.MapFS{
		"tpl.yaml.template": &fstest.MapFile{Data: []byte("packages:\n  - {{ASB_PROVIDER}}-agent\n")},
	}
	_, err := Render("packages:\n  - {{ASB_PROVIDER}}-agent\n", "ssh-ed25519 testkey", root)
	if err == nil {
		t.Fatal("expected loud error for a surviving provider token")
	}
	if !strings.Contains(err.Error(), "rendered template still contains "+ProviderToken) {
		t.Errorf("unexpected error: %v", err)
	}
}
