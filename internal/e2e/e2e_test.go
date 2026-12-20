package e2e

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/configrepo"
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
func (f *fakeProvider) NestedVirtSupported(context.Context) (bool, error) { return false, nil }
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
func (f *fakeProvider) EnsureNetworksActive(ctx context.Context, plan virt.NetworkPlan) error {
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

// seedFakeCache writes a valid template cache (state side + optional disk
// side) under dir. Returns the cache root.
func seedFakeCache(t *testing.T, stateDir, diskDir string) string {
	t.Helper()
	for _, rel := range []string{
		"ssh/id_ed25519", "ssh/id_ed25519.pub",
		filepath.Join(".build-info.json"),
		filepath.Join("base", "noble-server-cloudimg-amd64.vhdx"),
		filepath.Join("sandboxes", ".templates", "asb-sbx-template.vhdx"),
	} {
		p := filepath.Join(stateDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("payload:"+rel), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if diskDir != "" {
		for _, rel := range []string{
			filepath.Join("base", "noble-server-cloudimg-amd64.vhdx"),
			filepath.Join("sandboxes", ".templates", "asb-sbx-template.vhdx"),
		} {
			p := filepath.Join(diskDir, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("disk-payload:"+rel), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return stateDir
}

// TestWireTemplateCacheTwoRoots pins the two-root split: state-ish
// payloads (.build-info.json, ssh keys) land in the STATE root; disk-ish
// payloads (base/, sandboxes/.templates/) land in the DISK root — sourced
// from the cache's own two sides. Neither side leaks into the other root.
func TestWireTemplateCacheTwoRoots(t *testing.T) {
	cacheState := seedFakeCache(t, t.TempDir(), "")
	cacheDisk := t.TempDir() // a SPLIT cache: disks live apart from state
	seedFakeCache(t, cacheDisk, cacheDisk)
	root := t.TempDir()
	disk := t.TempDir()
	h := &Harness{
		Opts: Options{SetCacheRoot: cacheState, SetCacheDiskRoot: cacheDisk},
		Root: root, DiskRoot: disk,
	}
	if err := h.wireTemplateCache(); err != nil {
		t.Fatalf("wireTemplateCache: %v", err)
	}
	// state side in the state root
	for _, p := range []string{".build-info.json", filepath.Join("ssh", "id_ed25519"), filepath.Join("ssh", "id_ed25519.pub")} {
		if raw, err := os.ReadFile(filepath.Join(root, p)); err != nil || !strings.Contains(string(raw), "payload") {
			t.Errorf("state payload %s missing from the state root (err %v)", p, err)
		}
	}
	// disk side in the disk root
	for _, p := range []string{filepath.Join("base", "noble-server-cloudimg-amd64.vhdx"), filepath.Join("sandboxes", ".templates", "asb-sbx-template.vhdx")} {
		if raw, err := os.ReadFile(filepath.Join(disk, p)); err != nil || !strings.Contains(string(raw), "disk-payload") {
			t.Errorf("disk payload %s missing from the disk root (err %v)", p, err)
		}
	}
	// no cross-contamination
	if _, err := os.Stat(filepath.Join(root, "base")); !os.IsNotExist(err) {
		t.Errorf("base/ leaked into the state root")
	}
	if _, err := os.Stat(filepath.Join(disk, ".build-info.json")); !os.IsNotExist(err) {
		t.Errorf(".build-info.json leaked into the disk root")
	}
	if _, err := os.Stat(filepath.Join(disk, "ssh")); !os.IsNotExist(err) {
		t.Errorf("ssh/ leaked into the disk root")
	}
}

// TestWireTemplateCacheSingleRootByteIdentical: when the cache root equals
// the fixture root (runAll's chained pin, and any single-root run), NOTHING
// is copied — the fixture root is the cache.
func TestWireTemplateCacheSingleRootByteIdentical(t *testing.T) {
	root := t.TempDir()
	h := &Harness{
		Opts: Options{SetCacheRoot: root, SetCacheDiskRoot: root},
		Root: root, DiskRoot: root,
	}
	if err := h.wireTemplateCache(); err != nil {
		t.Fatalf("wireTemplateCache: %v", err)
	}
	for _, p := range []string{"base", ".build-info.json", "ssh", filepath.Join("sandboxes", ".templates")} {
		if _, err := os.Stat(filepath.Join(root, p)); !os.IsNotExist(err) {
			t.Errorf("%s was copied although cache==root (the short-circuit must skip)", p)
		}
	}
}

// TestWireTemplateCacheSplitFixtureSingleCache: a two-root FIXTURE with a
// single-root cache (the windows cache shape) — both sides are sourced from
// the one cache root and land in their respective fixture roots. The disk
// side rides DiskJoin-equivalent paths only when DiskRoot is split.
func TestWireTemplateCacheSplitFixtureSingleCache(t *testing.T) {
	cache := seedFakeCache(t, t.TempDir(), "")
	root := t.TempDir()
	disk := t.TempDir()
	h := &Harness{
		Opts: Options{SetCacheRoot: cache, SetCacheDiskRoot: cache},
		Root: root, DiskRoot: disk,
	}
	if err := h.wireTemplateCache(); err != nil {
		t.Fatalf("wireTemplateCache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".build-info.json")); err != nil {
		t.Errorf("build-info not shared into the state root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(disk, "base")); err != nil {
		t.Errorf("base image not shared into the disk root: %v", err)
	}
}

// TestNewResolvesTwoRootsFromEnv: New honors the SAME envs the asb binary
// under test does — ASB_STATE_ROOT for the state side and ASB_DISK_ROOT for
// the disk side — without explicit options (the documented live-run shape).
func TestNewResolvesTwoRootsFromEnv(t *testing.T) {
	cacheState := seedFakeCache(t, t.TempDir(), "")
	cacheDisk := t.TempDir()
	seedFakeCache(t, cacheDisk, cacheDisk)
	envRoot := t.TempDir()
	envDisk := t.TempDir()
	t.Setenv("ASB_STATE_ROOT", envRoot)
	t.Setenv("ASB_DISK_ROOT", envDisk)
	h, err := New(Options{
		Asb:              "fake-asb", // no build; the fake never spawns
		Provider:         &fakeProvider{},
		SetCacheRoot:     cacheState,
		SetCacheDiskRoot: cacheDisk,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if h.Root != envRoot {
		t.Errorf("Root = %q, want the ASB_STATE_ROOT env %q", h.Root, envRoot)
	}
	if h.DiskRoot != envDisk {
		t.Errorf("DiskRoot = %q, want the ASB_DISK_ROOT env %q", h.DiskRoot, envDisk)
	}
	if !h.pinnedRoot {
		t.Errorf("an env-pinned root must be marked pinned (never auto-removed)")
	}
	// the cache payloads were wired to the two env roots
	if _, err := os.Stat(filepath.Join(envRoot, ".build-info.json")); err != nil {
		t.Errorf("build-info not wired into the env state root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(envDisk, "base")); err != nil {
		t.Errorf("base not wired into the env disk root: %v", err)
	}
}

func TestConfigureFixtureReusedRoot(t *testing.T) {
	root := t.TempDir()
	opts := Options{Root: root, DiskRoot: root, SetCacheRoot: root, SetCacheDiskRoot: root, Provider: &fakeProvider{}}
	setup := func() *Harness {
		t.Helper()
		h, err := New(opts)
		if err != nil {
			t.Fatal(err)
		}
		opts.Asb = h.Opts.Asb
		h.configureFixture()
		return h
	}
	h := setup()
	path := filepath.Join(root, "profiles", "default", "ports.json")
	read := func() string {
		t.Helper()
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	original := read()
	if !strings.Contains(original, `"github.com"`) {
		t.Fatal("fixture lacks github.com")
	}
	const edited = `{"networkAllow":{},"hostServices":[{"name":"sink","port":1234}]}`
	if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	setup()
	if got := read(); got != original {
		t.Fatalf("second setup left a modified fixture profile: %s", got)
	}

	// An operator can switch to their own repo in the same state root.
	cfg, err := configrepo.Load(root)
	if err != nil || cfg == nil {
		t.Fatalf("fixture config: %v, %v", cfg, err)
	}
	own := filepath.Join(root, "e2e-config-personal")
	if out, err := exec.Command("git", "clone", cfg.URL, own).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	if res := h.Run("operator-config", "", "config", "set", own); res.Exit != 0 {
		t.Fatal(res.Stderr)
	}
	if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	setup()
	if read() != edited {
		t.Fatal("setup overwrote operator edits")
	}
}
