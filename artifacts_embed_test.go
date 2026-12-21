package asb

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The GitHub owner shim is pushed to /usr/local/bin/gh by create/refresh. Pin
// the contract markers that make it safe: public placeholders only, and a
// delegation path that never resolves back to the shim.
func TestGitHubWrapperArtifact(t *testing.T) {
	b, err := fs.ReadFile(ArtifactFS(), "scripts/guest/asb-gh-wrapper.py")
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	for _, want := range []string{
		"#!/usr/bin/env python3",
		`PLACEHOLDER_PREFIX = "asb-gh-owner-"`,
		`DEFAULT_PLACEHOLDER = "asb-gh-default"`,
		`args[0] == "auth" and args[1] == "git-credential"`,
		"owner_from_graphql",
		"owner_from_api_endpoint",
		"GH_TOKEN",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("github wrapper missing %q", want)
		}
	}
	if strings.Contains(body, "github_pat_") || strings.Contains(body, "ghp_") {
		t.Error("github wrapper must not embed token material")
	}
}

// Guest-side artifacts run under Linux interpreters: a CR in the shebang line
// makes the kernel look for `python3\r`, and a CR anywhere else breaks bash.
// A Windows checkout with core.autocrlf only keeps these LF when
// .gitattributes pins them.
func TestGuestArtifactsHaveLFLineEndings(t *testing.T) {
	for _, dir := range []string{"scripts/guest", "shared"} {
		err := fs.WalkDir(ArtifactFS(), dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := fs.ReadFile(ArtifactFS(), path)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), "\r") {
				t.Errorf("%s contains CR line endings; add it to .gitattributes with eol=lf and re-checkout", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Flag values (`--limit 5`) are not the OWNER positional: a wrong owner
// selects a placeholder the gateway has no PAT for, and the call goes out
// unauthenticated.
func TestGitHubWrapperRepoOwnerSkipsFlagValues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shim runs in the Linux guest")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	b, err := fs.ReadFile(ArtifactFS(), "scripts/guest/asb-gh-wrapper.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	shim := filepath.Join(dir, "gh")
	fake := filepath.Join(dir, "real-gh")
	if err := os.WriteFile(shim, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf %s \"$GH_TOKEN\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"repo", "list", "OctopusDeploy", "--limit", "5"}, "asb-gh-owner-octopusdeploy"},
		{[]string{"repo", "list", "--limit", "5", "--visibility", "private", "nathjw"}, "asb-gh-owner-nathjw"},
		{[]string{"repo", "list", "--limit", "5"}, "asb-gh-default"},
		{[]string{"repo", "create", "--template", "OctopusDeploy/base", "nathjw/new"}, "asb-gh-owner-nathjw"},
		{[]string{"repo", "sync", "-s", "OctopusDeploy/upstream", "nathjw/fork"}, "asb-gh-owner-nathjw"},
	} {
		cmd := exec.Command(python, append([]string{shim}, tc.args...)...)
		cmd.Dir = dir // no git remote to fall back on
		cmd.Env = append(os.Environ(), "ASB_REAL_GH="+fake, "GH_TOKEN=", "GH_REPO=")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if got := string(out); got != tc.want {
			t.Errorf("%v: placeholder %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestSQLProfileKeepsStartupOutOfExecOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("profile runs in the Linux guest")
	}
	body, err := fs.ReadFile(ArtifactFS(), "shared/asb-sql.sh")
	if err != nil {
		t.Fatal(err)
	}
	// Keep workspace staging away from the host's /data disk.
	profile := strings.ReplaceAll(string(body), "/data/workspace", "./unused-workspace")
	const mock = `
docker() {
    echo "$1" >> calls
    case "$1" in
        info) echo "Docker diagnostics" ;;
        ps) return 0 ;;
        run)
            if [ "$state" = stopped ]; then
                echo "name already in use" >&2
                return 1
            fi
            echo container-id ;;
        start) echo "$2" ;;
    esac
}
`
	for _, tc := range []struct{ shell, state, calls string }{
		{"bash", "absent", "info\nps\nrun\n"},
		{"bash", "stopped", "info\nps\nrun\nstart\n"},
		{"sh", "stopped", "info\nps\nrun\nstart\n"},
	} {
		t.Run(tc.shell+"/"+tc.state, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(tc.shell, "-c", mock+profile+"\nsh -c pwd\nwait")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "state="+tc.state)
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != dir+"\n" {
				t.Errorf("exec pwd: %v, got %q, want only %q", err, out, dir+"\n")
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil || string(calls) != tc.calls {
				t.Errorf("docker calls: %v, got %q, want %q", err, calls, tc.calls)
			}
		})
	}
}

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
		"cloud-init/write-files.distro.ubuntu.yaml",
		"cloud-init/write-files.distro.kali.yaml",
		"cloud-init/toolchain.yaml",
		"scripts/guest/apply-egress-masquerade.sh",
		"scripts/guest/asb-gh-wrapper.py",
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
