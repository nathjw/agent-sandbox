package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveIDDefaultsToCwdBasename(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "my-project")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	old, _ := os.Getwd()
	defer os.Chdir(old)
	if err := os.Chdir(sub); err != nil {
		t.Fatal(err)
	}
	id, err := ResolveID("")
	if err != nil || id != "my-project" {
		t.Errorf("ResolveID() = %q, %v", id, err)
	}
	// explicit wins
	id, err = ResolveID("other")
	if err != nil || id != "other" {
		t.Errorf("explicit: %q, %v", id, err)
	}
}

func TestResolveIDRejections(t *testing.T) {
	if _, err := ResolveID("_global"); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("reserved: %v", err)
	}
	if _, err := ResolveID("a/b"); err == nil {
		t.Error("charset: expected error")
	}
	if _, err := ResolveID("has space"); err == nil {
		t.Error("charset space: expected error")
	}
	// traversal ids: charset-legal but resolve outside the sandbox dir
	// (`vm delete .. --forget` would remove the whole state root).
	for _, bad := range []string{".", ".."} {
		if _, err := ResolveID(bad); err == nil {
			t.Errorf("traversal id %q: expected error", bad)
		}
	}
	// Windows DOS device names (SandboxDir("nul") misbehaves
	// on the host): case-insensitive, reserved with ANY extension.
	for _, bad := range []string{
		"nul", "NUL", "nul.txt", "con", "Con", "con.tar.gz",
		"aux", "prn", "com1", "COM5", "com9", "lpt1", "LPT9",
	} {
		if _, err := ResolveID(bad); err == nil {
			t.Errorf("reserved device name %q: expected error", bad)
		}
	}
	// names CONTAINING the stems (and com10) stay legal
	for _, ok := range []string{"nulx", "console", "companion", "com10", "lpt12"} {
		if _, err := ResolveID(ok); err != nil {
			t.Errorf("%q must stay legal: %v", ok, err)
		}
	}
	// dot-bearing ids that are NOT traversal stay legal
	if _, err := ResolveID("..."); err != nil {
		t.Errorf("plain dot-id: %v", err)
	}
}

func TestWorkspaceNames(t *testing.T) {
	for _, ok := range []string{"default", "feature-x", "w.1"} {
		if err := ValidateWorkspaceName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "..", "a/b", "a b"} {
		if err := ValidateWorkspaceName(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestPlatformGuardMessages(t *testing.T) {
	// Two distinct exit-3 outcomes: a hostos-marked verb on a foreign host
	// OS (the Windows host-tooling axis) vs a host OS with no VM-runtime
	// backend at all (GuardPlatform). Both append "(this host is …)" at the
	// call site; neither may claim a single-platform product.
	if got := PlatformError.Error(); got != "this command requires the Windows host tooling" {
		t.Errorf("PlatformError = %q", got)
	}
	if got := NoBackendError.Error(); got != "no asb VM-runtime backend for this host; supported: windows, linux, darwin" {
		t.Errorf("NoBackendError = %q", got)
	}
}

func TestExitCodeConstants(t *testing.T) {
	// exit-code mapping table: 0/1/2/3/4/5
	if ExitOK != 0 || ExitFailure != 1 || ExitUsage != 2 ||
		ExitPlatform != 3 || ExitNoVMRuntime != 4 || ExitNotElevated != 5 {
		t.Fatal("exit code values drifted from the documented mapping")
	}
}

func TestVersion(t *testing.T) {
	SetVersion("1.2.3")
	defer SetVersion("")
	if v := Version(); !strings.HasPrefix(v, "1.2.3") {
		t.Errorf("Version() = %q", v)
	}
}
