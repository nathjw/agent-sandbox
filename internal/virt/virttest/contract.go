// Package virttest is the provider contract suite (hypervisor-abstraction
// plan §3.6 — the drift guard): a backend-agnostic interface-conformance
// harness that every virt.Provider implementation runs against a LIVE
// hypervisor. Both the Hyper-V backend today and any future backend
// (libvirt) must pass the same scenario; it is what keeps the two backends
// honest over time and doubles as the Linux port's acceptance harness.
//
// SCOPE — provider-level conformance only. The suite creates ONE uniquely
// named scratch VM from a differencing clone of cfg.SourceDisk and asserts
// the lifecycle, disk and inventory contracts of the Provider interface
// (create/exists/state/snapshot/stop/start/destroy, DiskInfo + grow-only
// ResizeDisk + the DeleteCloneDisk parent guard, ListVMs prefix scan, and
// the loud duplicate-create refusal). It never opens a guest channel: the
// egress *behaviour* assertions (dropped dig @8.8.8.8, allowlisted DNS OK,
// NXDOMAIN elsewhere, proxy 403/200 — from INSIDE the guest) live in the
// e2e network suite over the SSH channel, which needs a fully provisioned
// sandbox pair. THE SEAM: virttest proves the INTERFACE is honest; the e2e
// network suite proves the POLICY holds on a real deployment. Do not grow a
// parallel e2e here — a provider that passes this suite but ships no guest
// agent will pass virttest and fail e2e, and that split is the point.
//
// GATING — the suite runs only when the ASB_CONTRACT_TEST env var is "1"
// (EnvGate) and otherwise skips silently, so the default hermetic
// `go test ./...` never touches a hypervisor. A backend wires it from an
// env-gated test (Hyper-V: internal/hyperv/contract_live_test.go) that
// supplies the Config.
//
// NETWORKS ARE THE WIRING'S JOB — the suite never creates, inspects or
// destroys host networking: cfg.Networks names provider-scoped networks the
// WIRING guarantees to exist and cleans up itself. This keeps virttest free
// of backend vocabulary AND keeps host mutation minimal (a backend's bulk
// EnsureNetwork contract builds the whole production NAT stack — far more
// than a conformance run wants). Networks[0] must be the backend's
// MANAGEMENT network (the one SnapshotVMs/GetVMIP resolve against);
// Networks[1], if present, is a second (private) network — at most two
// NICs are exercised, mirroring the sandbox/gateway topology.
//
// NO ORPHANS — every scratch resource carries cfg.Prefix (DefaultPrefix +
// 6 random characters) and a blanket sweep is registered with t.Cleanup
// BEFORE anything exists: Go runs those cleanups on every exit path
// INCLUDING t.Fatal, so a mid-suite contract violation still destroys the
// VM and the clone disk. DestroyVM on a missing VM and DeleteCloneDisk on
// a missing disk are no-ops by contract, so the sweep is safe at any point
// of the lifecycle. contract_test.go pins the fatal-path behaviour
// hermetically with a fake provider.
package virttest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"asb/internal/virt"
)

// EnvGate is the environment variable that arms the suite ("1"). Anything
// else (including unset) skips silently — the default `go test ./...` run
// stays hermetic.
const EnvGate = "ASB_CONTRACT_TEST"

// DefaultPrefix is the scratch-resource name prefix. Contract-suite litter
// is ALWAYS recognisable by it, so a wiring may sweep stale 'prefix*'
// resources from a crashed run before starting.
const DefaultPrefix = "asb-ct-"

// Suite defaults. Every default is overridable via Config.
const (
	// DefaultMemoryBytes is the scratch VM's fixed startup memory (1 GiB —
	// enough for a stock cloud image to boot; the suite never logs in).
	DefaultMemoryBytes = int64(1) << 30
	// DefaultCPUs is the scratch VM's virtual processor count.
	DefaultCPUs = int64(1)
	// DefaultDiskGrowBytes is how much LARGER than the source disk's
	// virtual size the clone is created (and grown again for the resize
	// contract). 1 GiB.
	DefaultDiskGrowBytes = int64(1) << 30
	// DefaultStartTimeout bounds the CreateVM start phase (the caller-side
	// budget of virt.VMSpec; backends keep their internal waits).
	DefaultStartTimeout = 5 * time.Minute
)

// Config parameterises one conformance run. Zero values take the package
// defaults; SourceDisk and Networks are required.
type Config struct {
	// SourceDisk is the base/template disk the scratch VM's clone is
	// differenced from. Required; must exist and be resolvable by the
	// backend. It is NEVER modified: the suite only grows its own clone
	// (the DeleteCloneDisk guard test needs the source's DIRECTORY, and
	// the cleanup reuses the guard against it — the source itself is only
	// ever read).
	SourceDisk string

	// Networks are provider-scoped network names for the scratch VM's
	// NICs, in order: Networks[0] is the management network (the one IP
	// resolution works against), Networks[1] if present is a private
	// network. Required: at least one, at most two. The suite does NOT
	// provision or tear down networks — the wiring owns their lifecycle
	// (see the package doc). Hyper-V wiring: ["Default Switch", <scratch
	// internal switch>].
	Networks []string

	// Prefix is the scratch-resource name prefix; the suite appends 6
	// random characters. Default DefaultPrefix ("asb-ct-").
	Prefix string

	// MemoryBytes sizes the scratch VM (fixed startup memory). Default
	// DefaultMemoryBytes.
	MemoryBytes int64
	// CPUs is the scratch VM's processor count. Default DefaultCPUs.
	CPUs int64
	// DiskGrowBytes is the clone's extra virtual size over the source
	// disk's current size, and the second grow step for the resize
	// contract. Default DefaultDiskGrowBytes.
	DiskGrowBytes int64
	// StartTimeout bounds the CreateVM start phase (virt.VMSpec). Default
	// DefaultStartTimeout.
	StartTimeout time.Duration

	// WorkDir is the scratch directory for the clone disk (parent dirs
	// must exist). Default: a suite-owned temp dir removed on every exit.
	// Override when a backend needs the disk in a specific location; the
	// sweep still deletes every file the suite created inside it.
	WorkDir string
}

// fill validates the config and applies defaults (Fatal on config errors —
// a mis-wired suite is a test bug, not a backend failure).
func (c *Config) fill(tb testing.TB) {
	tb.Helper()
	if strings.TrimSpace(c.SourceDisk) == "" {
		tb.Fatal("virttest.Config.SourceDisk is required: the scratch VM is a differencing clone of it")
	}
	if len(c.Networks) == 0 {
		tb.Fatal("virttest.Config.Networks needs at least the management network (index 0); the wiring owns network lifecycle")
	}
	if len(c.Networks) > 2 {
		tb.Fatal("virttest.Config.Networks: at most two NICs are exercised (management + private)")
	}
	if c.Prefix == "" {
		c.Prefix = DefaultPrefix
	}
	if c.MemoryBytes == 0 {
		c.MemoryBytes = DefaultMemoryBytes
	}
	if c.CPUs == 0 {
		c.CPUs = DefaultCPUs
	}
	if c.DiskGrowBytes == 0 {
		c.DiskGrowBytes = DefaultDiskGrowBytes
	}
	if c.StartTimeout == 0 {
		c.StartTimeout = DefaultStartTimeout
	}
}

// Run executes the full conformance scenario against p, gated by EnvGate.
// All scratch resources are destroyed on every exit path (see the package
// doc). The signature is *testing.T per the wiring convention; the body is
// the testing.TB-core run so contract_test.go can drive it hermetically.
func Run(t *testing.T, p virt.Provider, cfg Config) {
	t.Helper()
	if os.Getenv(EnvGate) != "1" {
		t.Skipf("provider contract suite skipped (set %s=1 to run against a live backend)", EnvGate)
	}
	run(t, p, cfg)
}

// run is the gate-less suite body. testing.TB (not *testing.T) exists ONLY
// so the hermetic self-test can intercept Fatal and observe the cleanup
// path — production wirings always go through Run.
func run(tb testing.TB, p virt.Provider, cfg Config) {
	tb.Helper()
	cfg.fill(tb)

	ctx := context.Background()

	// Static contracts first: a backend without an identity cannot drive
	// template fragment selection (plan §3.4).
	if id := strings.TrimSpace(p.ID()); id == "" {
		tb.Fatalf("Provider.ID() = %q: every backend needs a stable identifier", id)
	}
	// Availability precondition with a loud message — a probe failure here
	// means the WIRING is wrong (wrong host, no elevation), not a contract
	// violation.
	if err := p.Probe(ctx); err != nil {
		tb.Fatalf("backend probe failed: %v", err)
	}

	name := cfg.Prefix + randSuffix()
	workDir := cfg.WorkDir
	if workDir == "" {
		workDir = tb.TempDir()
	}
	// The clone rides the SOURCE disk's own extension: VMSpec.DiskPath is the
	// caller's choice under the Provider contract, so the suite must not
	// hardcode one backend's disk-format suffix (a libvirt source is .qcow2).
	// The parent's family is the only neutral signal available here.
	ext := filepath.Ext(cfg.SourceDisk)
	diskPath := filepath.Join(workDir, name+ext)
	dupDiskPath := filepath.Join(workDir, name+"-dup"+ext)
	sourceDir := filepath.Dir(cfg.SourceDisk)

	// The no-orphans sweep (registered before anything exists — see the
	// package doc). DeleteCloneDisk reuses the parent guard against the
	// source's own directory: the clone's parent IS the source disk, so
	// the guard passes for exactly the disk this suite created and refuses
	// anything else. wrongDir (the guard-refusal fixture below) is part of
	// the same contract: with a persistent cfg.WorkDir a leftover
	// <name>-no-templates dir would be litter, so the sweep removes it too
	// (it is empty — only MkdirAll ever touched it).
	wrongDir := filepath.Join(workDir, name+"-no-templates")
	tb.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := p.DestroyVM(cctx, name); err != nil {
			tb.Logf("cleanup: destroy %s: %v", name, err)
		}
		if err := p.DeleteCloneDisk(cctx, diskPath, sourceDir); err != nil {
			tb.Logf("cleanup: delete clone %s: %v", diskPath, err)
		}
		if err := os.Remove(dupDiskPath); err != nil && !os.IsNotExist(err) {
			tb.Logf("cleanup: remove duplicate-create scratch disk %s: %v", dupDiskPath, err)
		}
		if err := os.Remove(wrongDir); err != nil && !os.IsNotExist(err) {
			tb.Logf("cleanup: remove guard-test dir %s: %v", wrongDir, err)
		}
	})

	tb.Logf("contract suite: backend=%s vm=%s clone=%s source=%s networks=%v memory=%d cpus=%d",
		p.ID(), name, diskPath, cfg.SourceDisk, cfg.Networks, cfg.MemoryBytes, cfg.CPUs)

	// --- precondition: the scratch name is free ---------------------------
	if exists, err := p.VMExists(ctx, name); err != nil {
		tb.Fatalf("VMExists precondition: %v", err)
	} else if exists {
		tb.Fatalf("scratch name %s already exists: prefix collision (stale run?), refusing to proceed", name)
	}

	// --- source disk resolvable + sized -----------------------------------
	infos, err := p.DiskInfo(ctx, cfg.SourceDisk)
	if err != nil {
		tb.Fatalf("DiskInfo(%s): %v", cfg.SourceDisk, err)
	}
	srcInfo, ok := infos[cfg.SourceDisk]
	if !ok {
		tb.Fatalf("DiskInfo(%s): absent from the reply — the backend cannot resolve the source disk (contract: unresolvable paths are absent, but the SOURCE must resolve)", cfg.SourceDisk)
	}
	if srcInfo.VirtualSize <= 0 {
		tb.Fatalf("DiskInfo(%s).VirtualSize = %d: the source disk must report a positive virtual size", cfg.SourceDisk, srcInfo.VirtualSize)
	}
	cloneSize := srcInfo.VirtualSize + cfg.DiskGrowBytes

	// --- creation (differencing clone, 1-2 NICs, fixed sizing) ------------
	var nics []virt.NICSpec
	for i, n := range cfg.Networks {
		if i == 2 {
			break
		}
		nics = append(nics, virt.NICSpec{Network: n})
	}
	if err := p.CreateVM(ctx, virt.VMSpec{
		Name:           name,
		DiskPath:       diskPath,
		SourceDisk:     cfg.SourceDisk,
		SourceDiskSize: cloneSize,
		MemoryBytes:    cfg.MemoryBytes,
		CPUs:           cfg.CPUs,
		NICs:           nics,
		StartTimeout:   cfg.StartTimeout,
	}); err != nil {
		tb.Fatalf("CreateVM %s: %v", name, err)
	}

	// --- presence + inventory while alive ---------------------------------
	if exists, err := p.VMExists(ctx, name); err != nil {
		tb.Fatalf("VMExists after create: %v", err)
	} else if !exists {
		tb.Fatalf("CreateVM %s succeeded but VMExists reports false", name)
	}
	names, err := p.ListVMs(ctx, cfg.Prefix)
	if err != nil {
		tb.Fatalf("ListVMs(%q): %v", cfg.Prefix, err)
	}
	if !contains(names, name) {
		tb.Fatalf("ListVMs(%q) = %v: the freshly created %s is missing (prefix scan contract)", cfg.Prefix, names, name)
	}

	snap, err := p.SnapshotVMs(ctx, []string{name})
	if err != nil {
		tb.Fatalf("SnapshotVMs([%s]): %v", name, err)
	}
	info, ok := snap[name]
	if !ok {
		tb.Fatalf("SnapshotVMs([%s]): the name is absent from the reply map (contract: every requested name is present, Found=false when missing)", name)
	}
	if !info.Found {
		tb.Fatalf("SnapshotVMs([%s]).Found = false right after a successful CreateVM", name)
	}
	if info.State != virt.StateRunning {
		tb.Fatalf("SnapshotVMs(%s).State = %q, want %q (CreateVM returns a RUNNING vm)", name, info.State, virt.StateRunning)
	}
	assertIPOrUnresolved(tb, "SnapshotVMs", info.IP, nil)

	// GetVMIP: the per-dial resolver. Unresolved (error or "") is
	// ACCEPTABLE at provider level — a generic base image ships no guest
	// agent, so KVP/lease reporting may legitimately be silent (the e2e
	// network suite proves real resolution over a provisioned template).
	// But a RESOLVED value must be an IPv4, never junk.
	ip, err := p.GetVMIP(ctx, name)
	assertIPOrUnresolved(tb, "GetVMIP", ip, err)

	if state, err := p.GetVMState(ctx, name); err != nil {
		tb.Fatalf("GetVMState(%s): %v", name, err)
	} else if state != virt.StateRunning {
		tb.Fatalf("GetVMState(%s) = %q, want %q", name, state, virt.StateRunning)
	}

	// --- negative: duplicate create fails loudly --------------------------
	// CONTRACT (virt.Provider): CreateVM is called ONCE per VM — a name
	// collision must be a loud error, never a silent reuse. The VM is
	// alive at this point; a fresh DiskPath makes the collision
	// unambiguously the NAME (not the disk file).
	dupSpec := virt.VMSpec{
		Name:           name,
		DiskPath:       dupDiskPath,
		SourceDisk:     cfg.SourceDisk,
		SourceDiskSize: cloneSize,
		MemoryBytes:    cfg.MemoryBytes,
		CPUs:           cfg.CPUs,
		NICs:           nics,
		StartTimeout:   cfg.StartTimeout,
	}
	if err := p.CreateVM(ctx, dupSpec); err == nil {
		tb.Fatalf("CreateVM with an already-existing name %s succeeded: the contract demands a loud failure (no silent reuse)", name)
	} else {
		tb.Logf("duplicate CreateVM refused loudly: %v", err)
	}
	if exists, err := p.VMExists(ctx, name); err != nil || !exists {
		tb.Fatalf("after the refused duplicate create, VMExists(%s) = (%v, %v): the original must be untouched", name, exists, err)
	}

	// --- stop / start cycle ------------------------------------------------
	if err := p.StopVM(ctx, name); err != nil {
		tb.Fatalf("StopVM(%s): %v", name, err)
	}
	if state, err := p.GetVMState(ctx, name); err != nil {
		tb.Fatalf("GetVMState after StopVM: %v", err)
	} else if state != virt.StateStopped {
		tb.Fatalf("GetVMState(%s) = %q after StopVM, want %q", name, state, virt.StateStopped)
	}
	if err := p.StartVM(ctx, name); err != nil {
		tb.Fatalf("StartVM(%s): %v", name, err)
	}
	if state, err := p.GetVMState(ctx, name); err != nil {
		tb.Fatalf("GetVMState after StartVM: %v", err)
	} else if state != virt.StateRunning {
		tb.Fatalf("GetVMState(%s) = %q after StartVM, want %q", name, state, virt.StateRunning)
	}

	// --- destroy ------------------------------------------------------------
	if err := p.DestroyVM(ctx, name); err != nil {
		tb.Fatalf("DestroyVM(%s): %v", name, err)
	}
	if exists, err := p.VMExists(ctx, name); err != nil {
		tb.Fatalf("VMExists after destroy: %v", err)
	} else if exists {
		tb.Fatalf("DestroyVM %s succeeded but VMExists reports true", name)
	}

	// --- disks (the clone is detached now) ----------------------------------
	infos, err = p.DiskInfo(ctx, diskPath)
	if err != nil {
		tb.Fatalf("DiskInfo(clone): %v", err)
	}
	cloneInfo, ok := infos[diskPath]
	if !ok {
		tb.Fatalf("DiskInfo(%s): the created clone is absent from the reply", diskPath)
	}
	if cloneInfo.VirtualSize != cloneSize {
		tb.Fatalf("clone virtual size = %d, want %d (VMSpec.SourceDiskSize is the contract)", cloneInfo.VirtualSize, cloneSize)
	}
	if !pathsEqual(cloneInfo.Parent, cfg.SourceDisk) {
		tb.Fatalf("clone parent = %q, want the source disk %q (differencing contract)", cloneInfo.Parent, cfg.SourceDisk)
	}

	// Grow: contract-legal, and the new size must be observable.
	growTo := cloneSize + cfg.DiskGrowBytes
	if err := p.ResizeDisk(ctx, diskPath, growTo); err != nil {
		tb.Fatalf("ResizeDisk grow to %d: %v", growTo, err)
	}
	if infos, err := p.DiskInfo(ctx, diskPath); err != nil {
		tb.Fatalf("DiskInfo after grow: %v", err)
	} else if got, present := infos[diskPath]; !present || got.VirtualSize != growTo {
		tb.Fatalf("clone virtual size after grow = %v, want %d", got.VirtualSize, growTo)
	}

	// Shrink: grow-only contract — a refused shrink must ERROR and leave
	// the size unchanged (Resize-VHD itself WOULD shrink; the guard is the
	// backend's job).
	if err := p.ResizeDisk(ctx, diskPath, cloneSize); err == nil {
		tb.Fatalf("ResizeDisk shrink to %d succeeded: disks are grow-only, a shrink must error", cloneSize)
	} else {
		tb.Logf("shrink refused loudly: %v", err)
	}
	if infos, err := p.DiskInfo(ctx, diskPath); err != nil {
		tb.Fatalf("DiskInfo after refused shrink: %v", err)
	} else if got, present := infos[diskPath]; !present || got.VirtualSize != growTo {
		tb.Fatalf("clone size changed after a REFUSED shrink: %v, want %d", got.VirtualSize, growTo)
	}

	// DeleteCloneDisk guard: the parent is a clone of the source, so a
	// template dir that does not contain the parent must be REFUSED and
	// the disk must survive. (wrongDir is precomputed above the cleanup —
	// the sweep removes it on every exit path.)
	if err := os.MkdirAll(wrongDir, 0o755); err != nil {
		tb.Fatalf("create wrong-dir: %v", err)
	}
	if err := p.DeleteCloneDisk(ctx, diskPath, wrongDir); err == nil {
		tb.Fatalf("DeleteCloneDisk with a template dir that does not hold the parent succeeded: the parent guard is missing")
	} else {
		tb.Logf("wrong-templateDir delete refused loudly: %v", err)
	}
	if infos, err := p.DiskInfo(ctx, diskPath); err != nil {
		tb.Fatalf("DiskInfo after refused delete: %v", err)
	} else if _, still := infos[diskPath]; !still {
		tb.Fatalf("the clone vanished after a REFUSED DeleteCloneDisk")
	}

	// Correct template dir: the guard passes and the disk is gone. The
	// blanket cleanup's own DeleteCloneDisk is then a no-op (missing disk
	// = silent no-op by contract) — this call IS the no-orphans path.
	if err := p.DeleteCloneDisk(ctx, diskPath, sourceDir); err != nil {
		tb.Fatalf("DeleteCloneDisk with the correct template dir: %v", err)
	}
	if infos, err := p.DiskInfo(ctx, diskPath); err != nil {
		tb.Fatalf("DiskInfo after delete: %v", err)
	} else if _, still := infos[diskPath]; still {
		tb.Fatalf("DiskInfo still reports the clone after a successful DeleteCloneDisk (contract: unresolvable paths are ABSENT)")
	}

	tb.Logf("contract suite: PASS (vm %s lifecycle + disk contracts hold)", name)
}

// assertIPOrUnresolved accepts the three shapes the resolver contracts allow
// for an unresolved IP (error, or "") — but a RESOLVED value must be IPv4.
func assertIPOrUnresolved(tb testing.TB, what, ip string, err error) {
	tb.Helper()
	switch {
	case err != nil:
		tb.Logf("%s: mgmt IP unresolved (%v) — acceptable for a generic base image with no guest agent", what, err)
	case ip == "":
		tb.Logf("%s: mgmt IP empty — acceptable (unresolved by contract)", what)
	default:
		parsed := net.ParseIP(strings.TrimSpace(ip))
		if parsed == nil || parsed.To4() == nil {
			tb.Fatalf("%s reported %q: not an IPv4 address", what, ip)
		}
		tb.Logf("%s: mgmt IP %s", what, ip)
	}
}

// pathsEqual compares two host paths the way the DeleteCloneDisk guard and
// DiskInfo parent must match: byte-equal modulo path separators and
// Windows case-insensitivity.
func pathsEqual(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func contains(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// randSuffix is the 6-random-character discriminator (crypto/rand — a
// collision with a live scratch resource would false-fail the precondition).
func randSuffix() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("virttest: crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}
