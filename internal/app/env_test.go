//go:build windows

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/hyperv"
)

// Provider resolution (hypervisor-abstraction plan §3.4/P2): ASB_PROVIDER
// overrides the host-OS default, an unknown value or unsupported host takes
// the probe-failure path (exit 4 semantics preserved at the CLI layer), and
// the marker is .vmruntime.json {"provider":...} — written on a positive
// probe, deleted on a failed one. A legacy .hyperv-available.json is never
// read and never touched. Tests run against the stub-pwsh seam
// (hyperv.SetRunnerBinaryForTests, vmsnapshot_test.go pattern).

func TestProviderResolutionOverrideAndUnsupported(t *testing.T) {
	stateRoot := t.TempDir()
	// DiskRoot is ALWAYS explicit (T5b): ResolveEnv declares it (== StateRoot
	// on windows); the unconditional disk-root check below needs it too.
	env := &Env{StateRoot: stateRoot, DiskRoot: stateRoot}
	reset := hyperv.SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)

	// ASB_PROVIDER=hyperv → resolves; the probe succeeds against the stub
	t.Setenv("ASB_PROVIDER", "hyperv")
	if err := env.ProbeVMRuntime(); err != nil {
		t.Fatalf("probe with override: %v", err)
	}
	raw, err := os.ReadFile(env.VMRuntimeMarkerPath())
	if err != nil {
		t.Fatalf("marker not written: %v", err)
	}
	if !strings.Contains(string(raw), `"provider":"hyperv"`) {
		t.Errorf("marker content = %q, want the provider shape", string(raw))
	}
	if p := env.VMRuntime(); p == nil {
		t.Fatal("VMRuntime returned nil with a resolvable provider")
	}

	// unknown value → probe-failure path: error + marker deleted
	t.Setenv("ASB_PROVIDER", "virtualbox")
	if err := env.ProbeVMRuntime(); err == nil {
		t.Fatal("unknown ASB_PROVIDER must fail the probe (exit 4 path)")
	}
	if _, err := os.Stat(env.VMRuntimeMarkerPath()); !os.IsNotExist(err) {
		t.Errorf("failed probe must delete the marker: %v", err)
	}
	// VMRuntime degrades to a failing provider (never nil — gate-free verbs
	// like list/status must render Unknown states, not panic)
	p := env.VMRuntime()
	if p == nil {
		t.Fatal("VMRuntime returned nil for an unsupported provider")
	}
	if err := p.Probe(t.Context()); err == nil {
		t.Error("the no-runtime stand-in must error on every call")
	}
}

// T5b: the disk-root check is UNCONDITIONAL (both backends) — a missing
// root self-heals via MkdirAll and the probe dot-file is removed after the
// check. On windows the root IS the state root; the path identity is what
// the check exists to guarantee.
func TestProbeDiskRootCheckSelfHeals(t *testing.T) {
	stateRoot := t.TempDir()
	diskRoot := filepath.Join(stateRoot, "disk") // deliberately missing
	env := &Env{StateRoot: stateRoot, DiskRoot: diskRoot}
	reset := hyperv.SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	t.Setenv("ASB_PROVIDER", "hyperv")
	if err := env.ProbeVMRuntime(); err != nil {
		t.Fatalf("probe with a missing disk root must self-heal (create it): %v", err)
	}
	if fi, err := os.Stat(diskRoot); err != nil || !fi.IsDir() {
		t.Fatalf("disk root not created by the probe check: %v", err)
	}
	if _, err := os.Stat(filepath.Join(diskRoot, ".asb-probe")); !os.IsNotExist(err) {
		t.Errorf("the probe dot-file must be removed after the check: %v", err)
	}
}

// The self-heal must not MASK a real failure: a disk root that cannot be
// created (a parent path component is a file — the linux pool when a stale
// file squats the path) fails the probe LOUDLY with the actionable pointer,
// and no marker is written (the provider probe passed, the disk check
// didn't — the probe verdict stays negative).
func TestProbeDiskRootCheckFailureIsLoud(t *testing.T) {
	stateRoot := t.TempDir()
	blocker := filepath.Join(stateRoot, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := &Env{StateRoot: stateRoot, DiskRoot: filepath.Join(blocker, "sub")}
	reset := hyperv.SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	t.Setenv("ASB_PROVIDER", "hyperv")
	err := env.ProbeVMRuntime()
	if err == nil {
		t.Fatal("an un-creatable disk root must fail the probe")
	}
	for _, want := range []string{"asb disk root", "mkdir failed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("probe error %q missing %q (the actionable pointer)", err.Error(), want)
		}
	}
	if _, err := os.Stat(env.VMRuntimeMarkerPath()); !os.IsNotExist(err) {
		t.Errorf("a failed disk-root check must not write the marker: %v", err)
	}
}

// An empty ASB_PROVIDER falls back to the host-OS default (Windows → hyperv).
func TestProviderResolutionHostDefault(t *testing.T) {
	t.Setenv("ASB_PROVIDER", "")
	name, err := resolveProviderName()
	if err != nil {
		t.Fatalf("host default: %v", err)
	}
	if name != "hyperv" {
		t.Errorf("resolved provider = %q, want hyperv (Windows default)", name)
	}
}

// A failed probe deletes a STALE positive marker (negative results re-probe
// every run, §vm-factory).
func TestProbeFailureDeletesStaleMarker(t *testing.T) {
	env := &Env{StateRoot: t.TempDir()}
	if err := os.WriteFile(env.VMRuntimeMarkerPath(), []byte(`{"provider":"hyperv"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASB_PROVIDER", "nope")
	if err := env.ProbeVMRuntime(); err == nil {
		t.Fatal("expected probe failure")
	}
	if _, err := os.Stat(env.VMRuntimeMarkerPath()); !os.IsNotExist(err) {
		t.Errorf("stale marker must be deleted on a failed probe: %v", err)
	}
}

// The legacy .hyperv-available.json marker may remain on disk — it is
// ignored (never read) and never managed by the new marker path.
func TestLegacyMarkerIgnored(t *testing.T) {
	env := &Env{StateRoot: t.TempDir()}
	legacy := filepath.Join(env.StateRoot, ".hyperv-available.json")
	if err := os.WriteFile(legacy, []byte(`{"probe":"ok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASB_PROVIDER", "nope")
	if err := env.ProbeVMRuntime(); err == nil {
		t.Fatal("expected probe failure")
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Errorf("legacy marker must not be touched: %v", err)
	}
}

// vmRunningStates (the former hyperv.VMsRunning thin wrapper, folded into
// app in P2): one batch spawn over N names; every REPORTED name maps to
// State==Running, unreported names are absent from the map.
func TestVMRunningStatesMapping(t *testing.T) {
	reset := hyperv.SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	env := &Env{StateRoot: t.TempDir()}
	snapFile := filepath.Join(t.TempDir(), "snap")
	if err := writeFile664(snapFile, []byte("gw|Running|\nsbx|Off|\n")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASB_TEST_SNAP", snapFile) // the app stub's canned-snapshot seam
	running, err := vmRunningStates(t.Context(), env.VMRuntime(), []string{"gw", "sbx", "ghost"})
	if err != nil {
		t.Fatalf("vmRunningStates: %v", err)
	}
	if !running["gw"] {
		t.Errorf("gw should be running: %+v", running)
	}
	if running["sbx"] {
		t.Errorf("sbx should not be running: %+v", running)
	}
	if _, ok := running["ghost"]; ok {
		t.Errorf("unreported VM must be absent (caller treats absence as not-found)")
	}
}
