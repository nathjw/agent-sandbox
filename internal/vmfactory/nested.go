package vmfactory

import (
	"strings"

	"asb/internal/artifacts"
)

// NestedPackagesToken marks where the nested-sandbox package block belongs in
// the sandbox template. It is expanded by the build (not by the artifact
// renderer) because the choice is a BUILD option, not a provider: a template
// built with --nested carries the KVM/libvirt userspace, and one built without
// it stays lean. Resolving it before the content hash makes --nested part of
// the template's identity — flipping the flag changes the hash, which is
// exactly the rebuild a different guest body requires.
const NestedPackagesToken = artifacts.NestedPackagesToken

// ExpandNestedTokenForRender is the exported form of expandNestedToken for
// non-build callers that need a renderable body (tplcheck). The build uses the
// unexported form so the token's resolution stays adjacent to the hash.
func ExpandNestedTokenForRender(body string, nested bool) string {
	return expandNestedToken(body, nested)
}

// expandNestedToken replaces the token with the nested package block (nested)
// or removes the line entirely (not nested). The token always sits on its own
// line: `packages:` is a block sequence, so a whole-line swap keeps the YAML
// valid, and removing the line leaves the surrounding list intact.
func expandNestedToken(body string, nested bool) string {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.Contains(line, NestedPackagesToken) {
			if nested {
				out = append(out, nestedPkgLines()...)
			}
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// nestedPkgLines is the nested package list, emitted as plain `packages:`
// entries. The build owns the list because the token lives in the template
// body; a test pins it against the artifact fragment so the two cannot drift.
func nestedPkgLines() []string {
	return []string{
		"  # --- nested-sandbox toolchain (--nested build) ---",
		"  # A nested sandbox runs asb itself, so it needs the KVM/libvirt",
		"  # userspace install.sh puts on a bare Ubuntu host. /dev/kvm itself",
		"  # comes from the HOST exposing virtualization extensions to this guest.",
		"  #",
		"  # qemu-system-x86, NOT qemu-kvm: qemu-kvm is a VIRTUAL package on noble",
		"  # (only a `Provides:` from qemu-system-x86), and cloud-init filters the",
		"  # package list against `apt-cache pkgnames` — an exact-NAME membership",
		"  # test. A virtual package therefore reads as \"unavailable\" and is never",
		"  # even attempted, which fails the WHOLE package module and aborts the",
		"  # template build. (install.sh can use qemu-kvm because apt resolves the",
		"  # Provides at install time; cloud-init's pre-check cannot.)",
		"  - qemu-system-x86",
		"  - libvirt-daemon-system",
		"  - virtinst",
		"  - qemu-utils",
		"  - bridge-utils",
		"  - dnsmasq-base",
	}
}
