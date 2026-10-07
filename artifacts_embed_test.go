package asb

import (
	"io/fs"
	"strings"
	"testing"
)

// Parity: the embedded tree carries every pinned artifact (§overview).
func TestEmbeddedArtifactTree(t *testing.T) {
	root := ArtifactFS()
	want := []string{
		"sandbox-template.user-data.yaml.template",
		"gateway-template.user-data.yaml.template",
		"scripts/guest/apply-egress-masquerade.sh",
		"scripts/guest/checkout-host-state.sh",
		"scripts/guest/export-repo-bundle.sh",
		"scripts/guest/finalize-template.sh",
		"scripts/guest/inspect-repo.sh",
		"scripts/guest/install-repo-bundle.sh",
		"scripts/guest/prepare-workspace-disk.sh",
		"scripts/hyperv/apply-firewall.ps1",
		"scripts/hyperv/build-template.ps1",
		"scripts/hyperv/connect-nic-to-switch.ps1",
		"scripts/hyperv/create-vm.ps1",
		"scripts/hyperv/ensure-network.ps1",
		"scripts/hyperv/ensure-workspace-disk.ps1",
		"scripts/hyperv/get-default-switch-host-ip.ps1",
		"scripts/hyperv/get-nic-mac-address.ps1",
		"scripts/hyperv/reconcile-host-nat.ps1",
		"scripts/hyperv/teardown-sandbox.ps1",
		"scripts/windows/free-drive-letter.ps1",
		"scripts/windows/resolve-local-path.ps1",
		"shared/asb-guard.sh",
		"shared/asb-sql.sh",
		"shared/setup-sql.sh",
		"shared/workspace-CLAUDE.md",
	}
	for _, name := range want {
		b, err := fs.ReadFile(root, name)
		if err != nil {
			t.Errorf("missing embedded artifact %q: %v", name, err)
			continue
		}
		if len(b) == 0 {
			t.Errorf("empty embedded artifact %q", name)
		}
	}
	// LF endings pinned by .gitattributes — a CRLF worktree would reintroduce
	// the observed $'\r' bash failures (§21 PoC note)
	for _, name := range want {
		if strings.HasSuffix(name, ".sh") {
			b, _ := fs.ReadFile(root, name)
			if strings.Contains(string(b), "\r\n") {
				t.Errorf("%s contains CRLF", name)
			}
		}
	}
}
