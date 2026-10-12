// Hermetic tests for the host-bound suite gate (the mount SKIP is a
// HOST-OS property, not a provider matrix — the provider RESOLUTION matrix
// lives in internal/app's env_resolution_test.go since T5b; the harness
// routes through app.ResolveProviderNameFor and carries no replica).
package e2e

import (
	"runtime"
	"testing"

	"asb/internal/app"
)

// TestSuiteSkipReasonFor: mount is the only host-bound suite — SKIPped
// everywhere except the Hyper-V backend on windows; every other suite runs
// unmodified on both backends (assertions are provider-neutral, plan §8).
func TestSuiteSkipReasonFor(t *testing.T) {
	for _, suite := range []string{"core", "network", "sync", "lifecycle", "secrets", "config"} {
		if reason := suiteSkipReasonFor("linux", "libvirt", suite); reason != "" {
			t.Errorf("%s gated on linux: %q", suite, reason)
		}
		if reason := suiteSkipReasonFor("windows", "hyperv", suite); reason != "" {
			t.Errorf("%s gated on windows: %q", suite, reason)
		}
	}
	if reason := suiteSkipReasonFor("windows", "hyperv", "mount"); reason != "" {
		t.Errorf("mount must run on the windows/Hyper-V harness: %q", reason)
	}
	if reason := suiteSkipReasonFor("linux", "libvirt", "mount"); reason == "" {
		t.Error("mount must SKIP on linux (plan §6: asb mount unsupported by design)")
	}
	if reason := suiteSkipReasonFor("windows", "libvirt", "mount"); reason == "" {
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

// TestHarnessResolverMatchesApp: the harness resolves through app's
// exported matrix (one source — a drift here would route the harness's
// helpers through a DIFFERENT backend than the binary under test).
func TestHarnessResolverMatchesApp(t *testing.T) {
	for _, c := range []struct{ goos, override, want string }{
		{"windows", "", "hyperv"},
		{"linux", "", "libvirt"},
		{"linux", "  LIBVIRT ", "libvirt"},
	} {
		got, err := app.ResolveProviderNameFor(c.goos, c.override)
		if err != nil {
			t.Fatalf("resolve(%q,%q): %v", c.goos, c.override, err)
		}
		if got != c.want {
			t.Fatalf("resolve(%q,%q) = %q, want %q", c.goos, c.override, got, c.want)
		}
	}
}

// ...and the package-local resolver must DELEGATE to it (a re-introduced
// local replica would compile green but route the harness differently than
// the binary under test). Compared for the live host: the host-OS default
// AND the override path (error identity included — the rejection text is
// app's, not a copy).
func TestHarnessResolverDelegates(t *testing.T) {
	t.Setenv("ASB_PROVIDER", "")
	got, err := resolveProviderName()
	want, wantErr := app.ResolveProviderNameFor(runtime.GOOS, "")
	if err != nil || wantErr != nil {
		t.Fatalf("host default: (%q, %v) vs app (%q, %v)", got, err, want, wantErr)
	}
	if got != want {
		t.Fatalf("harness resolveProviderName() = %q, want app's %q", got, want)
	}
	t.Setenv("ASB_PROVIDER", "virtualbox")
	_, err = resolveProviderName()
	_, wantErr = app.ResolveProviderNameFor(runtime.GOOS, "virtualbox")
	if err == nil || wantErr == nil || err.Error() != wantErr.Error() {
		t.Fatalf("override rejection: harness %v, want app's %v", err, wantErr)
	}
}
