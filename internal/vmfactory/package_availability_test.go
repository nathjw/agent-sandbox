package vmfactory

import (
	"os/exec"
	"sort"
	"strings"
	"testing"

	asb "asb"
	"asb/internal/state"
)

// TestTemplatePackagesAreRealNames guards against VIRTUAL packages in the
// template's `packages:` list.
//
// cloud-init's apt manager filters the requested list against
// `apt-cache pkgnames` — an exact-NAME membership test — before it hands
// anything to apt (cloudinit/distros/package_management/apt.py:
// get_unavailable_packages). A VIRTUAL package (one that exists only as a
// `Provides:` of another package) is therefore classified "unavailable", is
// never attempted, and FAILS THE WHOLE PACKAGE MODULE — aborting the template
// build with an error that names the virtual package and looks like an apt
// failure.
//
// That is exactly what `qemu-kvm` did: on noble it is a Provides of
// qemu-system-x86, so `asb build --nested` died with
// `Failed to install the following packages: {'qemu-kvm'}` even though apt can
// install it fine from a shell (install.sh does). The guard resolves every
// requested name and asserts it is a REAL package name.
//
// Skipped when apt-cache is unavailable (the cross-OS build hosts).
func TestTemplatePackagesAreRealNames(t *testing.T) {
	if _, err := exec.LookPath("apt-cache"); err != nil {
		t.Skip("apt-cache not on PATH (non-apt host)")
	}
	root := asb.ArtifactFS()
	for _, nested := range []bool{false, true} {
		body, _, err := ExpandTemplateNested(root, state.ImageKeySandbox,
			"sandbox-template.user-data.yaml.template", proofPubkey, "libvirt", nested)
		if err != nil {
			t.Fatalf("nested=%v render: %v", nested, err)
		}
		// `packages:` is a block sequence directly under the key; collect the
		// `  - name` entries until the next top-level key.
		pkgs := packageNames(body)
		if len(pkgs) == 0 {
			t.Fatalf("nested=%v: no packages parsed out of the template", nested)
		}
		real := aptPkgnames(t)
		var virtual []string
		for _, p := range pkgs {
			if !real[p] {
				virtual = append(virtual, p)
			}
		}
		if len(virtual) > 0 {
			sort.Strings(virtual)
			t.Errorf("nested=%v: template requests packages that are not real apt names (cloud-init will mark the WHOLE install failed and abort the build): %v", nested, virtual)
		}
	}
}

// packageNames extracts the `packages:` block-sequence entries.
func packageNames(body string) []string {
	lines := strings.Split(body, "\n")
	inPkgs := false
	var out []string
	for _, line := range lines {
		if !inPkgs {
			if strings.HasPrefix(line, "packages:") {
				inPkgs = true
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		// A non-indented, non-empty line ends the block (next top-level key).
		if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			break
		}
		if strings.HasPrefix(trimmed, "- ") {
			name := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			if name == "" || strings.HasPrefix(name, "#") {
				continue
			}
			out = append(out, name)
		}
	}
	return out
}

// aptPkgnames returns the set of REAL package names on this host.
func aptPkgnames(t *testing.T) map[string]bool {
	t.Helper()
	out, err := exec.Command("apt-cache", "pkgnames").Output()
	if err != nil {
		t.Skipf("apt-cache pkgnames failed: %v", err)
	}
	set := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if n := strings.TrimSpace(line); n != "" {
			set[n] = true
		}
	}
	return set
}
