package asb

import (
	"io/fs"
	"strings"
	"testing"
)

// Parity: the embedded tree carries every pinned artifact.
func TestEmbeddedArtifactTree(t *testing.T) {
	root := ArtifactFS()
	want := []string{
		"sandbox-template.user-data.yaml.template",
		"gateway-template.user-data.yaml.template",
		// Per-provider cloud-init fragments: one packages/
		// write_files/runcmd slice per role × provider.
		"cloud-init/packages.sandbox.ubuntu.hyperv.yaml",
		"cloud-init/packages.sandbox.ubuntu.libvirt.yaml",
		"cloud-init/packages.sandbox.kali.hyperv.yaml",
		"cloud-init/packages.sandbox.kali.libvirt.yaml",
		"cloud-init/packages.gateway.hyperv.yaml",
		"cloud-init/packages.gateway.libvirt.yaml",
		"cloud-init/write-files.sandbox.hyperv.yaml",
		"cloud-init/write-files.sandbox.libvirt.yaml",
		"cloud-init/write-files.gateway.hyperv.yaml",
		"cloud-init/write-files.gateway.libvirt.yaml",
		"cloud-init/runcmd.sandbox.ubuntu.hyperv.yaml",
		"cloud-init/runcmd.sandbox.ubuntu.libvirt.yaml",
		"cloud-init/runcmd.sandbox.kali.hyperv.yaml",
		"cloud-init/runcmd.sandbox.kali.libvirt.yaml",
		"cloud-init/runcmd.gateway.hyperv.yaml",
		"cloud-init/runcmd.gateway.libvirt.yaml",
		"cloud-init/bootcmd.distro.ubuntu.yaml",
		"cloud-init/bootcmd.distro.kali.yaml",
		"cloud-init/write-files.distro.ubuntu.yaml",
		"cloud-init/write-files.distro.kali.yaml",
		"cloud-init/toolchain.ubuntu.yaml",
		"cloud-init/toolchain.kali.yaml",
		"scripts/guest/apply-egress-masquerade.sh",
		"scripts/guest/checkout-host-state.sh",
		"scripts/guest/diag-capture.sh",
		"scripts/guest/export-repo-bundle.sh",
		"scripts/guest/finalize-template.sh",
		"scripts/guest/inspect-repo.sh",
		"scripts/guest/install-repo-bundle.sh",
		"scripts/guest/prepare-disks.sh",
		"scripts/hyperv/apply-firewall.ps1",
		"scripts/hyperv/build-template.ps1",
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
	// the observed $'\r' bash failures. The cloud-init
	// fragments ride the PINNED template render: CRLF there would drift
	// the content hashes and spuriously trigger a rebuild.
	for _, name := range want {
		if strings.HasSuffix(name, ".sh") || strings.HasPrefix(name, "cloud-init/") {
			b, _ := fs.ReadFile(root, name)
			if strings.Contains(string(b), "\r\n") {
				t.Errorf("%s contains CRLF", name)
			}
		}
	}
}
