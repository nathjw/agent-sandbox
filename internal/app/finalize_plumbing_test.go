package app

// P4 drift guard (d): the finalize guest-agent assertion is provider-
// parameterized end to end — Builder resolves virt.Provider.GuestAgentPackage,
// GuestAdapter forwards it as the script's argv[1], and finalize-template.sh
// asserts the passed package (defaulting to the historical Hyper-V semantics
// when the arg is absent, skipping on an explicit empty arg). The seedless-
// clone invariant (cloud-init clean --logs --machine-id) stays untouched.

import (
	"io/fs"
	"strings"
	"testing"

	asb "asb"
	"asb/internal/virt"
	"asb/internal/vmfactory"
)

func TestFinalizeInvocationPlumbsAgentPackage(t *testing.T) {
	body := "#!/usr/bin/env bash\nset -euo pipefail\n"
	if got := finalizeInvocation(body, "hv-kvp-daemon"); !strings.Contains(got, "sudo bash /tmp/asb-finalize.sh 'hv-kvp-daemon'") {
		t.Errorf("hyperv package must reach the script as argv[1], got: %q", got)
	}
	if got := finalizeInvocation(body, "qemu-guest-agent"); !strings.Contains(got, "sudo bash /tmp/asb-finalize.sh 'qemu-guest-agent'") {
		t.Errorf("libvirt package must reach the script as argv[1], got: %q", got)
	}
	// "" = explicit empty arg → the script skips the assertion (never asserts
	// a package the guest cannot have)
	if got := finalizeInvocation(body, ""); !strings.Contains(got, "sudo bash /tmp/asb-finalize.sh ''") {
		t.Errorf("empty package must forward an explicit empty arg, got: %q", got)
	}
	// the staged-script heredoc shape is untouched
	if got := finalizeInvocation(body, "hv-kvp-daemon"); !strings.HasPrefix(got, "cat > /tmp/asb-finalize.sh <<'ASB_EOF'\n") {
		t.Errorf("staged heredoc shape changed: %q", got)
	}
}

// Builder resolves both provider properties nil-safely ("" = unresolved token
// / skipped assertion — Render then fails loudly on the unresolved token).
type idOnlyProvider struct{ virt.Provider }

func (idOnlyProvider) ID() string                { return "hyperv" }
func (idOnlyProvider) GuestAgentPackage() string { return "hv-kvp-daemon" }

func TestBuilderResolvesProviderProperties(t *testing.T) {
	// nil Hyperv field (not a nil Builder — methods are on the pointer)
	noProvider := &vmfactory.Builder{}
	if got := noProvider.ProviderID(); got != "" {
		t.Errorf("nil provider ID = %q, want \"\"", got)
	}
	if got := noProvider.GuestAgentPackage(); got != "" {
		t.Errorf("nil provider GuestAgentPackage = %q, want \"\"", got)
	}
	b := &vmfactory.Builder{Hyperv: idOnlyProvider{}}
	if got := b.ProviderID(); got != "hyperv" {
		t.Errorf("ProviderID = %q, want hyperv", got)
	}
	if got := b.GuestAgentPackage(); got != "hv-kvp-daemon" {
		t.Errorf("GuestAgentPackage = %q, want hv-kvp-daemon", got)
	}
}

// The finalizer contract: parameterized assertion + untouched seedless-clone
// invariant.
func TestFinalizeTemplateScriptContract(t *testing.T) {
	b, err := fs.ReadFile(asb.ArtifactFS(), "scripts/guest/finalize-template.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	for _, want := range []string{
		`AGENT_PACKAGE="hv-kvp-daemon"`,                        // absent arg keeps Hyper-V semantics
		`if [ $# -ge 1 ]; then`,                                // parameterized via argv[1]
		`systemctl is-active --quiet "$AGENT_PACKAGE.service"`, // the assert
		"cloud-init clean --logs --machine-id",                 // §03 3g invariant
	} {
		if !strings.Contains(script, want) {
			t.Errorf("finalize-template.sh missing %q", want)
		}
	}
	// an explicit empty arg must SKIP the assertion (never assert a package
	// the guest cannot have) — the -n guard must gate the is-active call
	if !strings.Contains(script, `if [ -n "$AGENT_PACKAGE" ]`) {
		t.Errorf("finalize-template.sh missing the empty-package skip guard")
	}
	// the old hardcoded assertion must be gone
	if strings.Contains(script, "systemctl is-active --quiet hv-kvp-daemon.service") {
		t.Errorf("finalize-template.sh still hardcodes the hv-kvp-daemon assertion")
	}
}
