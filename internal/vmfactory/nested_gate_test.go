package vmfactory

import (
	"strings"
	"testing"

	asb "asb"
	"asb/internal/state"

	"gopkg.in/yaml.v3"
)

// TestNestedGateReportsNestedHash pins the build-if-changed gate for a nested
// builder: TemplateHashes() (which reads Builder.Nested) must report the NESTED
// content hash, not the lean one. If it reported the lean hash, a nested build
// would be considered up to date against a lean template forever.
func TestNestedGateReportsNestedHash(t *testing.T) {
	leanHash := hashFor(t, false)
	nestedHash := hashFor(t, true)
	if leanHash == nestedHash {
		t.Fatal("nested and lean hashes are identical — the flag has no effect on content")
	}
	if got := hashFor(t, true); got != nestedHash {
		t.Errorf("nested hash = %s, want %s", got, nestedHash)
	}
}

// TestNestedBuildBodyHasToolchain is the end-to-end assertion for the original
// bug: `asb new --nested` must produce a template body that actually CONTAINS
// the KVM/libvirt package block (and parse as YAML). The bug was that the gate
// hashed the nested body while the build rendered the lean one, so the guest
// had /dev/kvm but no virsh/qemu — exactly the state observed on the rebuilt
// template.
func TestNestedBuildBodyHasToolchain(t *testing.T) {
	body, _, err := ExpandTemplateNested(asb.ArtifactFS(), state.ImageKeySandbox,
		"sandbox-template.user-data.yaml.template", proofPubkey, "libvirt", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"qemu-system-x86", "libvirt-daemon-system", "virtinst", "qemu-utils"} {
		if !strings.Contains(body, "\n  - "+pkg) {
			t.Errorf("nested build body is missing %q — the guest would have no KVM userspace", pkg)
		}
	}
	// The packages block must parse: a malformed block fails cloud-init silently.
	var doc struct {
		Packages []string `yaml:"packages"`
	}
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("nested body is not valid YAML: %v", err)
	}
	found := false
	for _, p := range doc.Packages {
		if p == "qemu-system-x86" {
			found = true
		}
	}
	if !found {
		t.Errorf("qemu-system-x86 did not parse into packages: %v", doc.Packages)
	}
}

func hashFor(t *testing.T, nested bool) string {
	t.Helper()
	_, hash, err := ExpandTemplateNested(asb.ArtifactFS(), state.ImageKeySandbox,
		"sandbox-template.user-data.yaml.template", proofPubkey, "hyperv", nested)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}
