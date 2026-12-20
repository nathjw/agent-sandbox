package vmfactory

// Provider drift guard: the per-provider cloud-init
// fragments must keep the provider stories apart — the Hyper-V render bakes
// the KVP daemon (and NOTHING of the libvirt agent), the libvirt render bakes
// qemu-guest-agent (and NOTHING Hyper-V-specific) — and the Hyper-V render
// must stay BYTE-IDENTICAL to the pre-fragment-split output (pinned hashes:
// rendered user-data for Hyper-V must be byte-identical pre/post).

import (
	"fmt"
	"io/fs"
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
			// The shared diag-capture script is provider-NEUTRAL: it probes
			// both providers' guest-agent units (harmless when absent) and
			// names the Hyper-V kernel-tools paths as wedge markers. Exclude
			// that one artifact from the agent-story check — the drift this
			// guard owns is the per-provider packages/runcmd/write-files
			// fragments, not a shared diagnostic. The include expander
			// re-indents the body, so strip the indented form.
			scoped := stripIncludedArtifact(t, root, tpl, rendered, "scripts/guest/diag-capture.sh")
			for _, b := range want.banned {
				if strings.Contains(scoped, b) {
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

// stripIncludedArtifact removes one included artifact's body from a rendered
// template so a provider-drift check can ignore shared, provider-neutral
// content. The include expander re-indents every non-empty line with the
// directive's leading whitespace, so both raw and indented forms are removed.
// An artifact the template does not include is a no-op (not every template
// includes every shared fragment).
func stripIncludedArtifact(t *testing.T, root fs.FS, tpl, rendered, path string) string {
	t.Helper()
	raw, err := fs.ReadFile(root, path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	body := string(raw)
	if strings.HasSuffix(body, "\n") {
		body = body[:len(body)-1]
	}
	// The directive line in the template carries the indent.
	directive := fmt.Sprintf("{{include:%s}}", path)
	tplRaw, err := fs.ReadFile(root, tpl)
	if err != nil {
		t.Fatalf("read %s: %v", tpl, err)
	}
	indent := ""
	found := false
	for _, line := range strings.Split(string(tplRaw), "\n") {
		if strings.Contains(line, directive) {
			indent = line[:strings.Index(line, "{")]
			found = true
			break
		}
	}
	if !found {
		return rendered
	}
	candidates := []string{body}
	if indent != "" {
		indented := make([]string, 0, len(strings.Split(body, "\n")))
		for _, l := range strings.Split(body, "\n") {
			if l != "" {
				l = indent + l
			}
			indented = append(indented, l)
		}
		candidates = append(candidates, strings.Join(indented, "\n"))
	}
	for _, c := range candidates {
		if i := strings.Index(rendered, c); i >= 0 {
			return rendered[:i] + rendered[i+len(c):]
		}
	}
	return rendered
}

// hashes (byte-identical pre/post fragment split — the
// hash test is the permanent form of that proof). If one of these fails
// after a DELIBERATE template change, re-derive the hash with the same
// dummy key and update it consciously: the Hyper-V behaviour changed.
func TestExpandTemplatePinnedHyperVHashes(t *testing.T) {
	root := asb.ArtifactFS()
	for key, want := range map[string]string{
		state.ImageKeySandbox: "1b87cae8c7197042d007200d61e33530ca4c6f1f1b388d8cbac144fa190dcdbf",
		state.ImageKeyGateway: "caf9a67b22a413860dddbbb242ccbde7177add11485235410eebb33572e248b9",
	} {
		_, hash, err := ExpandTemplate(root, key, imageTemplates[key], proofPubkey, "hyperv")
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if hash != want {
			t.Errorf("%s hyperv content hash drifted:\n got %s\nwant %s\n(this is the byte-identity pin — if the Hyper-V render changed deliberately, re-derive with the fixed proof pubkey and update)", key, hash, want)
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
// hashes (the mirror of the Hyper-V pin: the libvirt backend's
// rendered user-data — including the net.ifnames=0 grub drop-in and the
// update-grub runcmd — must not drift silently). If one of these fails
// after a DELIBERATE template change, re-derive the hash with the same
// dummy key and update it consciously: the libvirt behaviour changed.
func TestExpandTemplatePinnedLibvirtHashes(t *testing.T) {
	root := asb.ArtifactFS()
	for key, want := range map[string]string{
		state.ImageKeySandbox: "689d9437b855193eeec4dd463d20a951a741a7ec329e88d1c7b4c5e9f15e46ea",
		state.ImageKeyGateway: "8d12e4e9f996a0e499d8b4511a088ff5c497a6703951f288b62549bb5c77d767",
	} {
		_, hash, err := ExpandTemplate(root, key, imageTemplates[key], proofPubkey, "libvirt")
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if hash != want {
			t.Errorf("%s libvirt content hash drifted:\n got %s\nwant %s\n(this is the byte-identity pin - if the libvirt render changed deliberately, re-derive with the fixed proof pubkey and update)", key, hash, want)
		}
	}
}

// The tabs launch attaches tmux inside the guest, so the sandbox template
// must install it: a sandbox has no package path at launch time (and the
// first tabs run must not depend on the gateway/apt path).
func TestSandboxTemplateBakesTmux(t *testing.T) {
	raw, err := fs.ReadFile(asb.ArtifactFS(), "sandbox-template.user-data.yaml.template")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\n  - tmux\n") {
		t.Error("sandbox template does not install tmux (required by the default tabs launch)")
	}
}

// The distro selection must change the render: Kali gets its own package +
// toolchain fragments, so it carries no Ubuntu-only repository or package and
// its hash differs from Ubuntu's (the template key already differs, but a
// same-body render would ship an unbuildable Kali template).
func TestKaliRenderUsesKaliFragments(t *testing.T) {
	root := asb.ArtifactFS()
	ubuntu, _, err := ExpandTemplate(root, state.ImageKeySandbox, "sandbox-template.user-data.yaml.template", proofPubkey, "hyperv")
	if err != nil {
		t.Fatal(err)
	}
	kali, _, err := ExpandTemplateFull(root, "sandbox-kali", "sandbox-template.user-data.yaml.template", proofPubkey, "hyperv", "kali", false, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hyperv-daemons", "download.docker.com/linux/debian", "apt.releases.hashicorp.com bookworm"} {
		if !strings.Contains(kali, want) {
			t.Errorf("kali render missing %q", want)
		}
	}
	for _, banned := range []string{"linux-cloud-tools-virtual", "download.docker.com/linux/ubuntu", "apt.releases.hashicorp.com resolute", "deb.nodesource.com/setup_"} {
		if strings.Contains(kali, banned) {
			t.Errorf("kali render carries Ubuntu-only content %q", banned)
		}
	}
	// the shared body is still there (same netplan/guard/diag artefacts)
	for _, want := range []string{"/etc/netplan/01-asb-sandbox.yaml", "asb-diag-capture.timer", "asb-guard.sh"} {
		if !strings.Contains(kali, want) {
			t.Errorf("kali render lost shared content %q", want)
		}
	}
	if ubuntu == kali {
		t.Error("ubuntu and kali renders are identical")
	}
}

// TestLibvirtFragmentNICNaming asserts the libvirt NIC-naming story end to
// end:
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

func TestExpandTemplatePinnedQEMUHashes(t *testing.T) {
	root := asb.ArtifactFS()
	for key, want := range map[string]string{
		state.ImageKeySandbox: "8bc653626cea5f8dc2b80dc374f7c7991fbfc2240f7db0fba63e3ef344920091",
		state.ImageKeyGateway: "700a9b276f7ce9481bf8d1b6f7828ac50eabad78fb3ca01024c3f1f2093dcae7",
	} {
		data, hash, err := ExpandTemplate(root, key, imageTemplates[key], proofPubkey, "qemu")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(data, "net.ifnames=0") || !strings.Contains(data, "update-grub") || strings.Contains(stripIncludedArtifact(t, root, imageTemplates[key], data, "scripts/guest/diag-capture.sh"), "qemu-guest-agent") {
			t.Fatalf("%s: missing native NIC setup or unexpected agent dependency", key)
		}
		if strings.Contains(data, "docker pull mcr.microsoft.com/mssql/") {
			t.Fatal("arm64 guests cannot run the x86 SQL Server image")
		}
		if hash != want {
			t.Errorf("%s qemu hash: %s", key, hash)
		}
	}
}
