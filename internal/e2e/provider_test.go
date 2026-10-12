// Hermetic tests for the harness's replicated provider matrix and the
// host-bound suite gate (the env_resolution_test.go pattern: the pure cores
// carry the logic, so BOTH host OSes are testable from any test host).
package e2e

import (
	"runtime"
	"strings"
	"testing"
)

// TestResolveProviderNameFor: the ASB_PROVIDER override + host-OS default
// matrix must match internal/app's (env.go) — the harness's helper routing
// and the asb-under-test's own resolution must never disagree.
func TestResolveProviderNameFor(t *testing.T) {
	cases := []struct {
		name     string
		goos     string
		override string
		want     string
		wantErr  string
	}{
		{"windows default", "windows", "", providerHyperv, ""},
		{"linux default", "linux", "", providerLibvirt, ""},
		{"override hyperv on windows", "windows", "hyperv", providerHyperv, ""},
		{"override libvirt on linux", "linux", "libvirt", providerLibvirt, ""},
		{"override is case/blank tolerant", "linux", "  LIBVIRT ", providerLibvirt, ""},
		{"override hyperv on linux", "linux", "hyperv", "", "cannot run on host OS"},
		{"override libvirt on windows", "windows", "libvirt", "", "cannot run on host OS"},
		{"unknown provider", "linux", "virtualbox", "", "unknown ASB_PROVIDER"},
		{"unsupported host OS", "darwin", "", "", "no VM runtime supports host OS"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := resolveProviderNameFor(c.goos, c.override)
			if c.wantErr != "" {
				if err == nil || !contains(err.Error(), c.wantErr) {
					t.Fatalf("resolveProviderNameFor(%q,%q) err = %v, want containing %q", c.goos, c.override, err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveProviderNameFor(%q,%q): %v", c.goos, c.override, err)
			}
			if got != c.want {
				t.Fatalf("resolveProviderNameFor(%q,%q) = %q, want %q", c.goos, c.override, got, c.want)
			}
		})
	}
}

// TestSuiteSkipReasonFor: mount is the only host-bound suite — SKIPped
// everywhere except the Hyper-V backend on windows; every other suite runs
// unmodified on both backends (assertions are provider-neutral, plan §8).
func TestSuiteSkipReasonFor(t *testing.T) {
	for _, suite := range []string{"core", "network", "sync", "lifecycle", "secrets", "config"} {
		if reason := suiteSkipReasonFor("linux", providerLibvirt, suite); reason != "" {
			t.Errorf("%s gated on linux: %q", suite, reason)
		}
		if reason := suiteSkipReasonFor("windows", providerHyperv, suite); reason != "" {
			t.Errorf("%s gated on windows: %q", suite, reason)
		}
	}
	if reason := suiteSkipReasonFor("windows", providerHyperv, "mount"); reason != "" {
		t.Errorf("mount must run on the windows/Hyper-V harness: %q", reason)
	}
	if reason := suiteSkipReasonFor("linux", providerLibvirt, "mount"); reason == "" {
		t.Error("mount must SKIP on linux (plan §6: asb mount unsupported by design)")
	}
	if reason := suiteSkipReasonFor("windows", providerLibvirt, "mount"); reason == "" {
		t.Error("mount must SKIP under a non-hyperv provider even on windows")
	}
}

// TestAsbBinaryName: the go build output name follows the host OS.
func TestAsbBinaryName(t *testing.T) {
	if got := asbBinaryName(); got != asbBinaryNameFor(runtime.GOOS) {
		t.Errorf("asbBinaryName() = %q, want the host-OS name %q", got, asbBinaryNameFor(runtime.GOOS))
	}
	if asbBinaryNameFor("windows") != "asb.exe" || asbBinaryNameFor("linux") != "asb" {
		t.Error(`asbBinaryNameFor: want "asb.exe" on windows, "asb" on linux`)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
