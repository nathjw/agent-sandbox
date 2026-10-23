package vmfactory

import (
	"strings"
	"testing"

	asb "asb"
	"asb/internal/state"
)

// TestNestedTokenGatedByBuildFlag pins the nested-package gate: a normal build
// must NOT ship the KVM/libvirt toolchain (it is ~1 GB of disk a plain sandbox
// never uses), and a --nested build must ship it. The token has to disappear
// in BOTH cases — a surviving {{ASB_NESTED_PKGS}} would be a literal YAML key.
func TestNestedTokenGatedByBuildFlag(t *testing.T) {
	root := asb.ArtifactFS()
	lean, _, err := ExpandTemplateNested(root, state.ImageKeySandbox,
		"sandbox-template.user-data.yaml.template", proofPubkey, "hyperv", false)
	if err != nil {
		t.Fatalf("lean render: %v", err)
	}
	nested, _, err := ExpandTemplateNested(root, state.ImageKeySandbox,
		"sandbox-template.user-data.yaml.template", proofPubkey, "hyperv", true)
	if err != nil {
		t.Fatalf("nested render: %v", err)
	}
	for name, body := range map[string]string{"lean": lean, "nested": nested} {
		if strings.Contains(body, NestedPackagesToken) {
			t.Errorf("%s render still contains %s", name, NestedPackagesToken)
		}
	}
	for _, pkg := range []string{"qemu-kvm", "libvirt-daemon-system", "virtinst", "qemu-utils"} {
		if !strings.Contains(nested, "\n  - "+pkg) {
			t.Errorf("nested render missing package %q", pkg)
		}
		if strings.Contains(lean, "\n  - "+pkg) {
			t.Errorf("lean render must not carry nested package %q", pkg)
		}
	}
	if lean == nested {
		t.Fatal("nested and lean renders are identical — the flag has no effect")
	}
}

// TestNestedFlagChangesContentHash pins the rebuild trigger: flipping --nested
// must change the template's content hash, otherwise `asb new --nested` would
// reuse the lean template and the guest would have no KVM userspace.
func TestNestedFlagChangesContentHash(t *testing.T) {
	root := asb.ArtifactFS()
	_, leanHash, err := ExpandTemplateNested(root, state.ImageKeySandbox,
		"sandbox-template.user-data.yaml.template", proofPubkey, "hyperv", false)
	if err != nil {
		t.Fatalf("lean: %v", err)
	}
	_, nestedHash, err := ExpandTemplateNested(root, state.ImageKeySandbox,
		"sandbox-template.user-data.yaml.template", proofPubkey, "hyperv", true)
	if err != nil {
		t.Fatalf("nested: %v", err)
	}
	if leanHash == nestedHash {
		t.Fatal("content hash identical across the nested flag — build-if-changed would miss the rebuild")
	}
}
