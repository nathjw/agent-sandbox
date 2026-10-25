package virttest

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/virt"
)

// fakeBackend is a minimally-correct in-memory virt.Provider: ONE scratch VM
// with one differencing clone of a virtual source disk. It exists to pin the
// SUITE's own expectations hermetically (a conforming backend passes; a
// mid-suite Fatal still triggers the no-orphans cleanup) — the real backends
// are proven by their env-gated wirings, not here.
type fakeBackend struct {
	sourceDisk string
	sourceSize int64

	// vm
	exists bool
	name   string
	state  virt.VMState

	// disks: path → info (the source pre-seeded, the clone added on create)
	disks     map[string]virt.DiskInfo
	cloneDisk string // the DiskPath of the last successful CreateVM

	destroyed []string
	deleted   []string

	// injected failures
	getVMStateErr error
}

func newFakeBackend(sourceDisk string) *fakeBackend {
	return &fakeBackend{
		sourceDisk: sourceDisk,
		sourceSize: int64(4) << 30,
		disks:      map[string]virt.DiskInfo{sourceDisk: {VirtualSize: int64(4) << 30}},
		state:      virt.StateRunning,
	}
}

func (f *fakeBackend) ID() string                { return "fake" }
func (f *fakeBackend) GuestAgentPackage() string { return "" }
func (f *fakeBackend) DNSDomain() string         { return "" }
func (f *fakeBackend) MgmtNetworkName() string   { return "fake-mgmt" }
func (f *fakeBackend) PrivateNetworkName(id string) string {
	return "fake-priv-" + id
}
func (f *fakeBackend) NestedVirtSupported(context.Context) (bool, error) { return false, nil }
func (f *fakeBackend) Probe(ctx context.Context) error {
	return nil
}
func (f *fakeBackend) TeardownSandbox(ctx context.Context, sandboxVM, gatewayVM, privateNetwork string, graceSeconds int) error {
	return errors.New("fake: not exercised by the suite")
}
func (f *fakeBackend) ApplySizing(ctx context.Context, vm string, cpus, memoryBytes int64, diskPath string, diskBytes int64) error {
	return errors.New("fake: not exercised by the suite")
}
func (f *fakeBackend) EnsureNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	return errors.New("fake: not exercised by the suite")
}
func (f *fakeBackend) EnsureNetworksActive(ctx context.Context, plan virt.NetworkPlan) error {
	return errors.New("fake: not exercised by the suite")
}
func (f *fakeBackend) ReconcileHostNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	return errors.New("fake: not exercised by the suite")
}
func (f *fakeBackend) ApplyEgressPolicy(ctx context.Context, spec virt.EgressSpec) error {
	return errors.New("fake: not exercised by the suite")
}
func (f *fakeBackend) GetNicMAC(ctx context.Context, vm, network string) (string, error) {
	return "", errors.New("fake: not exercised by the suite")
}
func (f *fakeBackend) PrepareBaseDisk(ctx context.Context, src, dst string) error {
	return errors.New("fake: not exercised by the suite")
}
func (f *fakeBackend) EnsureWorkspaceDisk(ctx context.Context, vm, path string, sizeBytes int64) error {
	return errors.New("fake: not exercised by the suite")
}

func (f *fakeBackend) VMExists(ctx context.Context, name string) (bool, error) {
	return f.exists && name == f.name, nil
}

func (f *fakeBackend) GetVMState(ctx context.Context, name string) (virt.VMState, error) {
	if f.getVMStateErr != nil {
		return "", f.getVMStateErr
	}
	if !f.exists || name != f.name {
		return "", errors.New("fake: VM not found")
	}
	return f.state, nil
}

func (f *fakeBackend) ListVMs(ctx context.Context, prefix string) ([]string, error) {
	if f.exists && strings.HasPrefix(f.name, prefix) {
		return []string{f.name}, nil
	}
	return nil, nil
}

func (f *fakeBackend) SnapshotVMs(ctx context.Context, names []string) (map[string]virt.VMInfo, error) {
	res := map[string]virt.VMInfo{}
	for _, n := range names {
		if f.exists && n == f.name {
			res[n] = virt.VMInfo{Name: n, Found: true, State: f.state}
		} else {
			res[n] = virt.VMInfo{Name: n}
		}
	}
	return res, nil
}

func (f *fakeBackend) GetVMIP(ctx context.Context, name string) (string, error) {
	// the fake base image ships no guest agent: unresolved, by error (the
	// Hyper-V shape — a lease-file backend would return "").
	return "", errors.New("fake: no IPv4 reported (no guest agent)")
}

func (f *fakeBackend) StartVM(ctx context.Context, name string) error {
	if !f.exists || name != f.name {
		return errors.New("fake: VM not found")
	}
	f.state = virt.StateRunning
	return nil
}

func (f *fakeBackend) StopVM(ctx context.Context, name string) error {
	if !f.exists || name != f.name {
		return errors.New("fake: VM not found")
	}
	f.state = virt.StateStopped
	return nil
}

func (f *fakeBackend) DestroyVM(ctx context.Context, name string) error {
	if f.exists && name == f.name {
		f.exists = false
		f.destroyed = append(f.destroyed, name)
	}
	return nil
}

func (f *fakeBackend) CreateVM(ctx context.Context, spec virt.VMSpec) error {
	if f.exists && spec.Name == f.name {
		// the contract: loud refusal, original untouched (create-vm.ps1's
		// guard shape — it throws BEFORE the disk is created, so no
		// scratch disk is left behind either)
		return errors.New("fake: a VM named '" + spec.Name + "' already exists")
	}
	f.name = spec.Name
	f.exists = true
	f.state = virt.StateRunning
	f.cloneDisk = spec.DiskPath
	f.disks[spec.DiskPath] = virt.DiskInfo{VirtualSize: spec.SourceDiskSize, Parent: spec.SourceDisk}
	return nil
}

func (f *fakeBackend) DiskInfo(ctx context.Context, paths ...string) (map[string]virt.DiskInfo, error) {
	res := map[string]virt.DiskInfo{}
	for _, p := range paths {
		if info, ok := f.disks[p]; ok {
			res[p] = info
		}
	}
	return res, nil
}

func (f *fakeBackend) ResizeDisk(ctx context.Context, path string, sizeBytes int64) error {
	info, ok := f.disks[path]
	if !ok {
		return errors.New("fake: path unresolvable")
	}
	if sizeBytes < info.VirtualSize {
		return errors.New("fake: refusing to shrink — disks are grow-only")
	}
	info.VirtualSize = sizeBytes
	f.disks[path] = info
	return nil
}

func (f *fakeBackend) DeleteCloneDisk(ctx context.Context, clonePath, templateDir string) error {
	info, ok := f.disks[clonePath]
	if !ok {
		return nil // missing disk: silent no-op (the real contract)
	}
	if info.Parent == "" || !strings.EqualFold(filepath.Clean(filepath.Dir(info.Parent)), filepath.Clean(templateDir)) {
		return errors.New("fake: refusing to delete — parent is not a template under " + templateDir)
	}
	delete(f.disks, clonePath)
	f.deleted = append(f.deleted, clonePath)
	return nil
}

// fatalToSkip converts run's Fatals into subtest skips WITHOUT failing the
// enclosing test: the subtest aborts, its cleanups still run, and the
// assertions after t.Run observe what the sweep destroyed. (A real Fatal
// would mark the parent failed and turn the package red — this is the only
// way to pin the fatal path inside a green suite.)
type fatalToSkip struct {
	testing.TB
	fatals int
}

func (f *fatalToSkip) Fatal(args ...any) {
	f.fatals++
	f.TB.Logf("fatal #%d: %v", f.fatals, args)
	f.TB.SkipNow()
}

func (f *fatalToSkip) Fatalf(format string, args ...any) {
	f.fatals++
	f.TB.Logf("fatal #%d: "+format, append([]any{f.fatals}, args...)...)
	f.TB.SkipNow()
}

func contractConfig(sourceDisk string) Config {
	return Config{
		SourceDisk: sourceDisk,
		Networks:   []string{"mgmt-net", "priv-net"},
	}
}

// TestRunHappyPathAgainstFake drives the whole scenario over a conforming
// fake backend: the suite must PASS and the no-orphans cleanup must still
// have swept the VM + clone disk afterwards.
func TestRunHappyPathAgainstFake(t *testing.T) {
	fb := newFakeBackend(`C:\fake\base\noble.vhdx`)
	t.Run("conforming-backend", func(t *testing.T) {
		run(t, fb, contractConfig(fb.sourceDisk))
	})
	if len(fb.destroyed) != 1 || fb.destroyed[0] != fb.name {
		t.Errorf("cleanup destroyed %v, want the scratch VM %s", fb.destroyed, fb.name)
	}
	if len(fb.deleted) != 1 || fb.deleted[0] != fb.cloneDisk {
		t.Errorf("cleanup deleted %v, want the clone disk %s", fb.deleted, fb.cloneDisk)
	}
	if fb.exists {
		t.Errorf("fake VM still exists after the run")
	}
}

// TestFatalStillDestroysScratchResources is the no-orphans guarantee: a
// contract violation MID-SUITE (after the VM exists) must still destroy the
// VM and the clone disk via the t.Cleanup sweep.
func TestFatalStillDestroysScratchResources(t *testing.T) {
	fb := newFakeBackend(`C:\fake\base\noble.vhdx`)
	fb.getVMStateErr = errors.New("fake: injected contract violation")
	rec := &fatalToSkip{TB: t}
	t.Run("aborted-mid-suite", func(t *testing.T) {
		rec.TB = t
		run(rec, fb, contractConfig(fb.sourceDisk))
	})
	if rec.fatals == 0 {
		t.Fatalf("Run completed without hitting its Fatal — the injected violation never fired")
	}
	if len(fb.destroyed) != 1 || fb.destroyed[0] != fb.name {
		t.Errorf("cleanup destroyed %v after the Fatal, want [%s] — scratch VM left behind", fb.destroyed, fb.name)
	}
	if len(fb.deleted) != 1 || fb.deleted[0] != fb.cloneDisk {
		t.Errorf("cleanup deleted %v after the Fatal, want [%s] — scratch disk left behind", fb.deleted, fb.cloneDisk)
	}
	if _, still := fb.disks[fb.cloneDisk]; still {
		t.Errorf("clone disk still tracked after the fatal-path cleanup: %v", fb.disks)
	}
}

// TestRunRejectsBadConfig: a mis-wired suite (missing source disk or
// networks) fatals before touching the backend.
func TestRunRejectsBadConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{"no-source-disk", Config{Networks: []string{"mgmt"}}},
		{"no-networks", Config{SourceDisk: `C:\fake\base\noble.vhdx`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fb := newFakeBackend(`C:\fake\base\noble.vhdx`)
			rec := &fatalToSkip{TB: t}
			t.Run("cfg", func(t *testing.T) {
				rec.TB = t
				run(rec, fb, tc.cfg)
			})
			if rec.fatals == 0 {
				t.Fatalf("bad config accepted (fatals=0)")
			}
			if len(fb.destroyed) != 0 {
				t.Errorf("backend touched despite the config error: destroyed %v", fb.destroyed)
			}
		})
	}
}

// TestCleanupSweepNeverTouchesUntouchedBackend: an early Fatal (probe
// failure) aborts before the sweep is even registered — the backend must
// see zero destroy/delete calls.
func TestCleanupSweepNeverTouchesUntouchedBackend(t *testing.T) {
	fb := newFakeBackend(`C:\fake\base\noble.vhdx`)
	rec := &fatalToSkip{TB: t}
	t.Run("never-created", func(t *testing.T) {
		rec.TB = t
		run(rec, probeFailer{fb}, contractConfig(fb.sourceDisk))
	})
	if rec.fatals == 0 {
		t.Fatalf("expected the probe failure to fatal")
	}
	if len(fb.destroyed) != 0 || len(fb.deleted) != 0 {
		t.Errorf("sweep touched a backend that never created anything: destroyed %v deleted %v", fb.destroyed, fb.deleted)
	}
}

// probeFailer flips only Probe (embeds the rest).
type probeFailer struct{ *fakeBackend }

func (probeFailer) Probe(ctx context.Context) error { return errors.New("fake: backend unavailable") }
