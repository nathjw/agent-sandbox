package e2e

import (
	"context"
	"errors"
	"strings"
	"testing"

	"asb/internal/virt"
)

// fakeProvider is a minimal in-memory virt.Provider for the harness tests:
// it knows a fixed set of VM names with per-name state+IP and records
// destroys. Only the methods the harness uses are functional; everything
// else refuses loudly (an unexpected call fails the test via the caller).
type fakeProvider struct {
	// vm name → info
	vms map[string]virt.VMInfo

	listErr   error
	snapErr   error
	destroyed []string
}

func (f *fakeProvider) ID() string                { return "fake" }
func (f *fakeProvider) GuestAgentPackage() string { return "" }
func (f *fakeProvider) DNSDomain() string         { return "" }
func (f *fakeProvider) MgmtNetworkName() string   { return "fake-mgmt" }
func (f *fakeProvider) PrivateNetworkName(id string) string {
	return "fake-priv-" + id
}
func (f *fakeProvider) Probe(ctx context.Context) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) GetVMState(ctx context.Context, name string) (virt.VMState, error) {
	return "", errors.New("fake: not exercised")
}
func (f *fakeProvider) StartVM(ctx context.Context, name string) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) StopVM(ctx context.Context, name string) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) TeardownSandbox(ctx context.Context, sandboxVM, gatewayVM, privateNetwork string, graceSeconds int) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) ApplySizing(ctx context.Context, vm string, cpus, memoryBytes int64, diskPath string, diskBytes int64) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) CreateVM(ctx context.Context, spec virt.VMSpec) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) EnsureNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) ReconcileHostNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) ApplyEgressPolicy(ctx context.Context, spec virt.EgressSpec) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) GetVMIP(ctx context.Context, name string) (string, error) {
	return "", errors.New("fake: not exercised")
}
func (f *fakeProvider) GetNicMAC(ctx context.Context, vm, network string) (string, error) {
	return "", errors.New("fake: not exercised")
}
func (f *fakeProvider) PrepareBaseDisk(ctx context.Context, src, dst string) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) EnsureWorkspaceDisk(ctx context.Context, vm, path string, sizeBytes int64) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) DiskInfo(ctx context.Context, paths ...string) (map[string]virt.DiskInfo, error) {
	return nil, errors.New("fake: not exercised")
}
func (f *fakeProvider) ResizeDisk(ctx context.Context, path string, sizeBytes int64) error {
	return errors.New("fake: not exercised")
}
func (f *fakeProvider) DeleteCloneDisk(ctx context.Context, clonePath, templateDir string) error {
	return errors.New("fake: not exercised")
}

func (f *fakeProvider) VMExists(ctx context.Context, name string) (bool, error) {
	_, ok := f.vms[name]
	return ok, nil
}

func (f *fakeProvider) ListVMs(ctx context.Context, prefix string) ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var names []string
	for name := range f.vms {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	return names, nil
}

func (f *fakeProvider) SnapshotVMs(ctx context.Context, names []string) (map[string]virt.VMInfo, error) {
	if f.snapErr != nil {
		return nil, f.snapErr
	}
	res := map[string]virt.VMInfo{}
	for _, n := range names {
		res[n] = f.vms[n] // absent → zero VMInfo (Found=false)
	}
	return res, nil
}

func (f *fakeProvider) DestroyVM(ctx context.Context, name string) error {
	f.destroyed = append(f.destroyed, name)
	return nil
}

const testFixtureID = "asb-e2e-core-12345"

// TestCleanOrphanVMsSweepsBothFamilies: the orphan sweep must destroy the
// sandbox AND gateway families of the fixture id, and nothing else.
func TestCleanOrphanVMsSweepsBothFamilies(t *testing.T) {
	fp := &fakeProvider{vms: map[string]virt.VMInfo{
		"asb-sbx-" + testFixtureID + "-ab12cd": {Found: true, State: virt.StateRunning},
		"asb-gw-" + testFixtureID + "-ab12cd":  {Found: true, State: virt.StateStopped},
		"asb-sbx-OTHER-99999-xyz":              {Found: true, State: virt.StateRunning},
		"asb-ct-aaa":                           {Found: true, State: virt.StateRunning},
	}}
	h := &Harness{Opts: Options{VV: true}, FixtureID: testFixtureID, vp: fp}
	h.cleanOrphanVMs(testFixtureID)
	if len(fp.destroyed) != 2 {
		t.Fatalf("destroyed %v, want exactly the fixture's two VMs", fp.destroyed)
	}
	for _, name := range fp.destroyed {
		if !strings.HasPrefix(name, "asb-sbx-"+testFixtureID) && !strings.HasPrefix(name, "asb-gw-"+testFixtureID) {
			t.Errorf("destroyed out-of-scope VM %s", name)
		}
	}
	if len(h.Failures()) != 0 {
		t.Errorf("sweep recorded failures: %v", h.Failures())
	}
}

// TestCleanOrphanVMsSurvivesListFailure: a failed listing is best-effort —
// no failure recorded, no destroys issued for that family.
func TestCleanOrphanVMsSurvivesListFailure(t *testing.T) {
	fp := &fakeProvider{
		vms:     map[string]virt.VMInfo{"asb-sbx-x": {Found: true}},
		listErr: errors.New("fake: listing failed"),
	}
	h := &Harness{Opts: Options{VV: true}, FixtureID: testFixtureID, vp: fp}
	h.cleanOrphanVMs(testFixtureID)
	if len(fp.destroyed) != 0 {
		t.Errorf("destroyed after a failed listing: %v", fp.destroyed)
	}
	if len(h.Failures()) != 0 {
		t.Errorf("best-effort sweep must not record failures: %v", h.Failures())
	}
}

// TestMgmtIPResolvesViaSnapshot: the resolver returns the snapshot's mgmt IP
// for the fixture's sandbox/gateway families.
func TestMgmtIPResolvesViaSnapshot(t *testing.T) {
	sbx := "asb-sbx-" + testFixtureID + "-ab12cd"
	gw := "asb-gw-" + testFixtureID + "-ab12cd"
	fp := &fakeProvider{vms: map[string]virt.VMInfo{
		sbx: {Found: true, State: virt.StateRunning, IP: "172.20.1.2"},
		gw:  {Found: true, State: virt.StateRunning, IP: "172.20.1.3"},
		// a decoy privnet-only VM matching neither family's prefix
		"asb-sbx-OTHER-1": {Found: true, IP: "10.42.5.10"},
	}}
	h := &Harness{FixtureID: testFixtureID, vp: fp}
	if got := h.SandboxMgmtIP(); got != "172.20.1.2" {
		t.Errorf("SandboxMgmtIP = %q, want 172.20.1.2", got)
	}
	if got := h.GatewayMgmtIP(); got != "172.20.1.3" {
		t.Errorf("GatewayMgmtIP = %q, want 172.20.1.3", got)
	}
}

// TestMgmtIPAbsentVMSilent: an absent VM (or one without a reported IP)
// yields "" WITHOUT recording a harness failure — the wildcard query's
// exact semantics (callers retry while cloud-init settles).
func TestMgmtIPAbsentVMSilent(t *testing.T) {
	cases := map[string]*fakeProvider{
		"no-vm":        {vms: map[string]virt.VMInfo{}},
		"vm-no-ip":     {vms: map[string]virt.VMInfo{"asb-sbx-" + testFixtureID + "-ab12cd": {Found: true, State: virt.StateRunning}}},
		"not-found":    {vms: map[string]virt.VMInfo{"asb-sbx-" + testFixtureID + "-ab12cd": {}}},
		"snapshot-err": {vms: map[string]virt.VMInfo{"asb-sbx-" + testFixtureID + "-ab12cd": {Found: true}}, snapErr: errors.New("boom")},
	}
	// snapshot-err DOES record (a provider failure is a harness failure);
	// the rest are silent.
	for name, fp := range cases {
		t.Run(name, func(t *testing.T) {
			h := &Harness{FixtureID: testFixtureID, vp: fp}
			if got := h.SandboxMgmtIP(); got != "" {
				t.Errorf("SandboxMgmtIP = %q, want \"\"", got)
			}
			if name != "snapshot-err" && len(h.Failures()) != 0 {
				t.Errorf("silent case recorded failures: %v", h.Failures())
			}
			if name == "snapshot-err" && len(h.Failures()) == 0 {
				t.Errorf("provider error must be recorded")
			}
		})
	}
}

// TestMgmtIPListFailureRecorded: a failed name scan is a recorded failure.
func TestMgmtIPListFailureRecorded(t *testing.T) {
	h := &Harness{FixtureID: testFixtureID, vp: &fakeProvider{listErr: errors.New("boom")}}
	if got := h.SandboxMgmtIP(); got != "" {
		t.Errorf("SandboxMgmtIP = %q, want \"\"", got)
	}
	if len(h.Failures()) != 1 {
		t.Errorf("list failure not recorded: %v", h.Failures())
	}
}
