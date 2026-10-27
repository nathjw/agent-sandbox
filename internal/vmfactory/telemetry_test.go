package vmfactory

import (
	"strings"
	"testing"

	asb "asb"
	"asb/internal/state"
)

// TestDotnetTelemetrySuppressedAtEveryLayer pins the telemetry-suppression
// story for the bake. The .NET SDK ships telemetry ON and posts to
// dc.services.visualstudio.com, which the egress policy never allows — so the
// fix has to be an opt-out baked into the template, never an allowlist entry.
// Three layers cover three execution shapes:
//
//  1. /etc/profile.d/asb-env.sh   — login shells (asb run, asb shell, sudo -iu agent)
//  2. /etc/security/pam_env.conf  — non-login sessions (`ssh asb-xyz dotnet build`)
//  3. the dotnet-install.sh runcmd — the installer's own one-shot telemetry entry,
//     which runs as root with no login shell and would be the only sender left.
//
// A regression in any one of them puts a blocked-egress line back on every build,
// so all three are asserted from the RENDERED template (not the source file).
func TestDotnetTelemetrySuppressedAtEveryLayer(t *testing.T) {
	root := asb.ArtifactFS()
	for _, provider := range []string{"hyperv", "libvirt"} {
		rendered, _, err := ExpandTemplate(root, state.ImageKeySandbox,
			"sandbox-template.user-data.yaml.template", proofPubkey, provider)
		if err != nil {
			t.Fatalf("%s: %v", provider, err)
		}
		for _, want := range []string{
			// login shells
			"export DOTNET_CLI_TELEMETRY_OPTOUT=1",
			"export DOTNET_NOLOGO=1",
			"export POWERSHELL_TELEMETRY_OPTOUT=1",
			"export DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE=1",
			// non-login sessions (pam_env syntax: VAR DEFAULT=value, no export)
			"DOTNET_CLI_TELEMETRY_OPTOUT DEFAULT=1",
			"DOTNET_NOLOGO DEFAULT=1",
			"POWERSHELL_TELEMETRY_OPTOUT DEFAULT=1",
			"DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE DEFAULT=1",
			// the installer's own entry, on the install command line (the
			// script is downloaded to a file first, then run with the opt-out)
			"DOTNET_CLI_TELEMETRY_OPTOUT=1 bash /tmp/dotnet-install.sh",
		} {
			if !strings.Contains(rendered, want) {
				t.Errorf("%s render missing %q", provider, want)
			}
		}
	}
}
