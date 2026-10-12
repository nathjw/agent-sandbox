// Provider plumbing for the e2e harness. The RESOLUTION MATRIX is
// internal/app's (app.ResolveProviderNameFor — the exported single source
// since T5b; the harness used to replicate it byte-for-byte, error strings
// and all): the harness's hypervisor-facing helpers (orphan sweep, mgmt-IP
// resolution) route through the SAME backend the asb binary under test
// resolves — the ASB_PROVIDER override when set, else the host-OS default
// (windows → hyperv, linux → libvirt). Only the backend CONSTRUCTION stays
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
func newProviderFor(name string) (virt.Provider, error) {
	switch name {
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

// SuiteSkipReason reports why a suite cannot run on this host, or "" when it
// can. Only HOST-OS-bound suites are gated — every suite body's assertions
// are provider-neutral (plan §8: only the harness plumbing is portable).
// Today that is exactly mount: its host-side mapping is the Windows SMB/MPR
// client (plan §6 keeps `asb mount` unsupported on Linux by design), so it
// runs only under the Hyper-V backend on windows. cmd/asb-e2e prints the
// reason as a SKIP (never a failure) for both -suite=mount and the
// -suite=all sweep.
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
	if goos != "windows" {
		return "asb mount rides the Windows SMB/MPR host client and is unsupported on this host by design (plan §6)"
	}
	if provider != "hyperv" {
		return fmt.Sprintf("the host-side SMB mapping needs the Hyper-V backend (resolved provider %q)", provider)
	}
	return ""
}
