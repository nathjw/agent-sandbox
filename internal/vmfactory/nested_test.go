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
	for _, pkg := range []string{"qemu-system-x86", "libvirt-daemon-system", "virtinst", "qemu-utils"} {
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

// TestNestedPackagesAvoidVirtualNames pins the specific bug that broke the
// first --nested build: qemu-kvm is a VIRTUAL package on noble (only a
// Provides from qemu-system-x86), and cloud-init's apt manager filters the
// package list against `apt-cache pkgnames` (an exact-NAME test). A virtual
// package is therefore marked unavailable, never attempted, and fails the
// whole package module — aborting the template build with a message that looks
// like an apt failure.
//
// The real requirement is qemu-system-x86 (which actually Provides qemu-kvm);
// this test pins that substitution so a future "tidy-up" cannot reintroduce
// the virtual name.
func TestNestedPackagesAvoidVirtualNames(t *testing.T) {
	block := strings.Join(nestedPkgLines(), "\n")
	if strings.Contains(block, "\n  - qemu-kvm") {
		t.Fatal("nested package block lists qemu-kvm — a virtual package cloud-init refuses (see comment in nestedPkgLines)")
	}
	if !strings.Contains(block, "\n  - qemu-system-x86") {
		t.Fatal("nested package block is missing qemu-system-x86 (the real package providing qemu-kvm)")
	}
}
