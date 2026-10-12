//go:build integration

package artifacts

import (
	"io/fs"
	"strings"
	"testing"

	asb "asb"
)

// §22 tier 2a: real embedded templates × real expander → render both
// templates; assert include resolution + no unresolved tokens; the
// PoC-critical template features exist.
func TestIntegrationRenderBothTemplates(t *testing.T) {
	root := asb.ArtifactFS()
	// a plausible pubkey body for substitution
	pubkey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest asb testhost"
	for _, tpl := range []string{
		"sandbox-template.user-data.yaml.template",
		"gateway-template.user-data.yaml.template",
	} {
		raw, err := fs.ReadFile(root, tpl)
		if err != nil {
			t.Fatal(err)
		}
		// P4 two-stage: the provider token is substituted BEFORE Render (the
		// same sequence ExpandTemplate runs); hyperv is the pinned backend.
		rendered, err := Render(SubstituteProvider(string(raw), "hyperv"), pubkey, root)
		if err != nil {
			t.Fatalf("%s: %v", tpl, err)
		}
		if strings.Contains(rendered, "{{include:") {
			t.Errorf("%s: unresolved includes", tpl)
		}
		if strings.Contains(rendered, "{{ASB_HOST_SSH_PUBKEY}}") {
			t.Errorf("%s: unresolved pubkey token", tpl)
		}
		if !strings.Contains(rendered, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest") {
			t.Errorf("%s: pubkey not substituted", tpl)
		}
		switch tpl {
		case "sandbox-template.user-data.yaml.template":
			// stable name-matched mgmt netplan + cloud-init network disable +
			// running-kernel KVP setup (§21 PoC fixes)
			for _, want := range []string{
				"01-asb-sandbox.yaml",
				"99-asb-disable-network-config.cfg",
				"linux-cloud-tools-$(uname -r)",
				"hv-kvp-daemon",
			} {
				if !strings.Contains(rendered, want) {
					t.Errorf("sandbox template missing %q", want)
				}
			}
			// no `cloud-init clean` in runcmd (finalizer owns it)
			if strings.Contains(rendered, "cloud-init clean") {
				t.Errorf("sandbox template must not clean cloud-init in runcmd")
			}
			// setup-sql.sh include resolved (the mis-rename bug fix, §21)
			for _, want := range []string{"setup-sql.sh", "workspace-CLAUDE.md", "asb-sql.sh"} {
				if !strings.Contains(rendered, want) {
					t.Errorf("sandbox template missing shared %q", want)
				}
			}
		case "gateway-template.user-data.yaml.template":
			for _, want := range []string{
				"01-asb-gateway.yaml",
				"ssl-bump",
				"host.agent-sbx.internal",
				"asbnohdr",
				"sslcrtd_program",
				"99-asb-disable-network-config.cfg",
			} {
				if !strings.Contains(rendered, want) {
					t.Errorf("gateway template missing %q", want)
				}
			}
		}
	}
}

// finalize-template.sh resolves as an embedded artifact (§03 3g).
func TestIntegrationFinalizerResolves(t *testing.T) {
	b, err := fs.ReadFile(asb.ArtifactFS(), "scripts/guest/finalize-template.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "50-cloud-init.yaml") {
		t.Errorf("finalizer must remove the template-MAC netplan")
	}
}
