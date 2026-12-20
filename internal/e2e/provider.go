// Provider plumbing for the e2e harness. Provider RESOLUTION rides
// internal/app's matrix (app.ResolveProviderNameFor — the exported single
// source): the harness's hypervisor-facing helpers (orphan sweep, mgmt-IP
// resolution) route through the SAME backend the asb binary under test
// resolves — the ASB_PROVIDER override when set, else the host-OS default
// (windows → hyperv, linux → libvirt, darwin → qemu). Only the backend CONSTRUCTION stays
// local (newProviderFor): app's constructor wires CLI debug surfaces an
// *app.Env carries, which the harness does not have.
package e2e

import (
	"fmt"
	"os"
	"runtime"

	"asb/internal/app"
	"asb/internal/hyperv"
	"asb/internal/libvirt"
	"asb/internal/qemu"
	"asb/internal/virt"
)

// resolveProviderName resolves the VM runtime's provider name: the
// ASB_PROVIDER override when set, else the host-OS default (via app's
// exported pure resolver — the same matrix, one source).
func resolveProviderName() (string, error) {
	return app.ResolveProviderNameFor(runtime.GOOS, os.Getenv("ASB_PROVIDER"))
}

// newProviderFor constructs the named backend — the dispatch point (the
// same shape as app's constructProvider; both backends compile on both
// GOOSes, so the switch is build-tag-free). Constructing spawns nothing
// (all methods exec on demand), so this is safe on any host.
func newProviderFor(name, root string) (virt.Provider, error) {
	switch name {
	case "qemu":
		return qemu.New(root), nil
	case "hyperv":
		return hyperv.NewService(hyperv.NewRunner()), nil
	case "libvirt":
		return libvirt.NewService(libvirt.NewRunner()), nil
	default:
		return nil, fmt.Errorf("unknown provider %q", name)
	}
}

// asbBinaryName is the `go build` output name for the asb binary under the
// running host OS (windows suffixes its executables; everything else
// doesn't).
func asbBinaryName() string {
	return asbBinaryNameFor(runtime.GOOS)
}

// asbBinaryNameFor is the pure core (goos → the binary file name).
func asbBinaryNameFor(goos string) string {
	if goos == "windows" {
		return "asb.exe"
	}
	return "asb"
}

// SuiteSkipReason gates the Windows SMB and macOS SFTP mount tests.
func SuiteSkipReason(suite string) string {
	name, err := resolveProviderName()
	if err != nil {
		return "" // no skip: harness construction surfaces the real error
	}
	return suiteSkipReasonFor(runtime.GOOS, name, suite)
}

// suiteSkipReasonFor is the pure gating core (goos + resolved provider →
// reason), hermetic for tests.
func suiteSkipReasonFor(goos, provider, suite string) string {
	if suite != "mount" {
		return ""
	}
	if goos == "darwin" {
		return ""
	}
	if goos != "windows" {
		return "asb mount is available on macOS and Windows"
	}
	if provider != "hyperv" {
		return fmt.Sprintf("the host-side SMB mapping needs the Hyper-V backend (resolved provider %q)", provider)
	}
	return ""
}
