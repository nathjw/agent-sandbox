package vmfactory

// P4 drift guard (hypervisor-abstraction plan): the per-provider cloud-init
// fragments must keep the provider stories apart — the Hyper-V render bakes
// the KVP daemon (and NOTHING of the libvirt agent), the libvirt render bakes
// qemu-guest-agent (and NOTHING Hyper-V-specific) — and the Hyper-V render
// must stay BYTE-IDENTICAL to the pre-fragment-split output (pinned hashes,
// plan P4 acceptance: "rendered user-data for Hyper-V must be byte-identical
// pre/post").

import (
	"strings"
	"testing"

	asb "asb"
	"asb/internal/state"

	"gopkg.in/yaml.v3"
)

// proofPubkey is the FIXED dummy key the byte-identity proof renders with
// (the render embeds the substituted key, so hashes are only comparable
// under one key).
const proofPubkey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIplaceholder-for-tplcheck placeholder@asb"

// providerExpectation is one provider's guest-agent story.
type providerExpectation struct {
	provider  string
	wantAgent string
	banned    []string
}

// providerExpectations: the Hyper-V render must carry the KVP daemon story
// and no libvirt agent; the libvirt render the reverse (bans include the
// kernel-tools packages only Hyper-V needs).
var providerExpectations = []providerExpectation{
	{provider: "hyperv", wantAgent: "hv-kvp-daemon", banned: []string{"qemu-guest-agent"}},
	{provider: "libvirt", wantAgent: "qemu-guest-agent", banned: []string{"hv-kvp-daemon", "hypervkvpd", "linux-cloud-tools"}},
}

// TestProviderFragmentDriftGuard renders BOTH templates for BOTH providers
// and asserts each render carries ONLY its provider's guest-agent story
// (drift guard (a)+(b)), and that every render is valid YAML at the
// fragment slots.
func TestProviderFragmentDriftGuard(t *testing.T) {
	root := asb.ArtifactFS()
	for key, tpl := range map[string]string{
		state.ImageKeySandbox: "sandbox-template.user-data.yaml.template",
		state.ImageKeyGateway: "gateway-template.user-data.yaml.template",
	} {
		for _, want := range providerExpectations {
			rendered, _, err := ExpandTemplate(root, key, tpl, proofPubkey, want.provider)
			if err != nil {
				t.Fatalf("%s[%s]: %v", tpl, want.provider, err)
			}
			if !strings.Contains(rendered, want.wantAgent) {
				t.Errorf("%s[%s]: missing guest agent %q", tpl, want.provider, want.wantAgent)
			}
			for _, b := range want.banned {
				if strings.Contains(rendered, b) {
					t.Errorf("%s[%s]: must NOT contain %q", tpl, want.provider, b)
				}
			}
			if strings.Contains(rendered, "{{ASB_PROVIDER}}") {
				t.Errorf("%s[%s]: unresolved provider token survived Render", tpl, want.provider)
			}
			// the fragment slices must land at valid YAML slots
			var doc map[string]any
			if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
				t.Errorf("%s[%s]: render is not valid YAML: %v", tpl, want.provider, err)
			}
		}
	}
}

// TestExpandTemplatePinnedHyperVHashes pins the Hyper-V renders' content
// hashes (plan P4 acceptance: byte-identical pre/post fragment split — the
// hash test is the permanent form of that proof). If one of these fails
// after a DELIBERATE template change, re-derive the hash with the same
// dummy key and update it consciously: the Hyper-V behaviour changed.
func TestExpandTemplatePinnedHyperVHashes(t *testing.T) {
	root := asb.ArtifactFS()
	for key, want := range map[string]string{
		state.ImageKeySandbox: "6d65564af7a11755f88d5884e1cac65c01a5ab81babf6c41d998c924430d117d",
		state.ImageKeyGateway: "c4a7d66fe3c41051d72b66f70b0166d064f8efe898dc54aa7bcf2e25558736c6",
	} {
		_, hash, err := ExpandTemplate(root, key, imageTemplates[key], proofPubkey, "hyperv")
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if hash != want {
			t.Errorf("%s hyperv content hash drifted:\n got %s\nwant %s\n(this is the P4 byte-identity pin — if the Hyper-V render changed deliberately, re-derive with the fixed proof pubkey and update)", key, hash, want)
		}
	}
}

// TestExpandTemplateUnresolvedProviderIsLoud: no provider wired → the token
// survives the two-stage render → loud error (never a silent provider-
// neutral render).
func TestExpandTemplateUnresolvedProviderIsLoud(t *testing.T) {
	root := asb.ArtifactFS()
	_, _, err := ExpandTemplate(root, state.ImageKeySandbox, imageTemplates[state.ImageKeySandbox], proofPubkey, "")
	if err == nil {
		t.Fatal("expected loud error rendering without a provider id")
	}
	if !strings.Contains(err.Error(), "unresolved template includes") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestExpandTemplatePinnedLibvirtHashes pins the libvirt renders' content
// hashes (the T5 mirror of the Hyper-V pin: the linux-kvm backend's
// rendered user-data — including the net.ifnames=0 grub drop-in and the
// update-grub runcmd — must not drift silently). If one of these fails
// after a DELIBERATE template change, re-derive the hash with the same
// dummy key and update it consciously: the libvirt behaviour changed.
func TestExpandTemplatePinnedLibvirtHashes(t *testing.T) {
	root := asb.ArtifactFS()
	for key, want := range map[string]string{
		state.ImageKeySandbox: "5d6c76196c95a072dac4e9371501727828454fcd2c7760771f9a112dd2d1b8f0",
		state.ImageKeyGateway: "20c59e6db608e675eebab9c239db37b09d3e96bf851cb19e3a0ea5005461e13f",
	} {
		_, hash, err := ExpandTemplate(root, key, imageTemplates[key], proofPubkey, "libvirt")
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if hash != want {
			t.Errorf("%s libvirt content hash drifted:\n got %s\nwant %s\n(this is the T5 byte-identity pin - if the libvirt render changed deliberately, re-derive with the fixed proof pubkey and update)", key, hash, want)
		}
	}
}

// TestLibvirtFragmentNICNaming asserts the T5 NIC-naming story end to end:
// the libvirt render bakes the net.ifnames=0 grub drop-in (write_files) AND
// the update-grub regeneration (runcmd) — the pair that pins ethN guest
// naming so the clone-stable netplan (matched by name "eth0") applies —
// while the HYPER-V render carries NEITHER (the fragments are
// provider-scoped includes; hv_netvsc is eth0 by construction).
func TestLibvirtFragmentNICNaming(t *testing.T) {
	root := asb.ArtifactFS()
	for key, tpl := range map[string]string{
		state.ImageKeySandbox: "sandbox-template.user-data.yaml.template",
		state.ImageKeyGateway: "gateway-template.user-data.yaml.template",
	} {
		libvirtRendered, _, err := ExpandTemplate(root, key, tpl, proofPubkey, "libvirt")
		if err != nil {
			t.Fatalf("%s[libvirt]: %v", tpl, err)
		}
		for _, want := range []string{
			"/etc/default/grub.d/99-asb-eth-name.cfg",
			"net.ifnames=0",
			"update-grub",
		} {
			if !strings.Contains(libvirtRendered, want) {
				t.Errorf("%s[libvirt]: missing NIC-naming content %q", tpl, want)
			}
		}
		hypervRendered, _, err := ExpandTemplate(root, key, tpl, proofPubkey, "hyperv")
		if err != nil {
			t.Fatalf("%s[hyperv]: %v", tpl, err)
		}
		for _, banned := range []string{"net.ifnames=0", "99-asb-eth-name.cfg", "update-grub"} {
			if strings.Contains(hypervRendered, banned) {
				t.Errorf("%s[hyperv]: must NOT contain libvirt NIC-naming content %q", tpl, banned)
			}
		}
	}
}
