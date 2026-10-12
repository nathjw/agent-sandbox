// Provider resolution for the e2e harness — a deliberate mirror of
// internal/app's provider matrix (env.go, hypervisor-abstraction §3.4/P2).
// internal/app's resolver is unexported and the harness must not drag the
// whole app package in, so the tiny matrix is replicated here: the harness's
// hypervisor-facing helpers (orphan sweep, mgmt-IP resolution) route through
// the SAME backend the asb binary under test resolves — the ASB_PROVIDER
// override when set, else the host-OS default (windows → hyperv, linux →
// libvirt). An unknown override, or a known one on the wrong host OS, fails
// harness construction with the same message shape as the CLI (the exit-4
// path upstream).
package e2e

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"asb/internal/hyperv"
	"asb/internal/libvirt"
	"asb/internal/virt"
)

const (
	// providerHyperv is the Hyper-V backend's provider name (the host-OS
	// default on windows).
	providerHyperv = "hyperv"

	// providerLibvirt is the KVM/libvirt backend's provider name (the
	// host-OS default on linux; the linux-kvm plan's second backend).
	providerLibvirt = "libvirt"
)

// providerHostOS records which host OS each backend supports (§3.4: an
// override is validated against BOTH the known names and the host OS).
var providerHostOS = map[string][]string{
	providerHyperv:  {"windows"},
	providerLibvirt: {"linux"},
}

// resolveProviderName resolves the VM runtime's provider name: the
// ASB_PROVIDER override when set, else the host-OS default.
func resolveProviderName() (string, error) {
	return resolveProviderNameFor(runtime.GOOS, os.Getenv("ASB_PROVIDER"))
}

// resolveProviderNameFor is the pure resolution core: goos + the raw override
// string → the provider name. Build-tag-free and env-free so the resolution
// matrix is testable for BOTH host OSes from any test host (the
// env_resolution_test.go pattern).
func resolveProviderNameFor(goos, override string) (string, error) {
	if v := strings.ToLower(strings.TrimSpace(override)); v != "" {
		supported, known := providerHostOS[v]
		if !known {
			return "", fmt.Errorf("unknown ASB_PROVIDER %q (supported: %s, %s)",
				override, providerHyperv, providerLibvirt)
		}
		if !osSupported(supported, goos) {
			return "", fmt.Errorf("ASB_PROVIDER=%s cannot run on host OS %q — %s is only supported on %s (clear ASB_PROVIDER to use the host default)",
				v, goos, v, strings.Join(supported, ", "))
		}
		return v, nil
	}
	switch goos {
	case "windows":
		return providerHyperv, nil
	case "linux":
		return providerLibvirt, nil
	default:
		return "", fmt.Errorf("no VM runtime supports host OS %q", goos)
	}
}

func osSupported(supported []string, goos string) bool {
	for _, s := range supported {
		if s == goos {
			return true
		}
	}
	return false
}

// newProviderFor constructs the named backend — the dispatch point (the
// same shape as internal/app's constructProvider; both backends compile on
// both GOOSes, so the switch is build-tag-free). Constructing spawns
// nothing (all methods exec on demand), so this is safe on any host.
func newProviderFor(name string) (virt.Provider, error) {
	switch name {
	case providerHyperv:
		return hyperv.NewService(hyperv.NewRunner()), nil
	case providerLibvirt:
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
	if provider != providerHyperv {
		return fmt.Sprintf("the host-side SMB mapping needs the Hyper-V backend (resolved provider %q)", provider)
	}
	return ""
}
