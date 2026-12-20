// Package app wires the concrete implementations behind the CLI verbs:
// state root resolution, elevation, VM-runtime probe, guest
// adapters, and the verb implementations.
package app

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	asb "asb"
	"asb/internal/artifacts"
	"asb/internal/cli"
	"asb/internal/firstrun"
	"asb/internal/guest"
	"asb/internal/hyperv"
	"asb/internal/libvirt"
	"asb/internal/virt"
)

// Env is the resolved per-invocation environment.
type Env struct {
	StateRoot string
	// DiskRoot is where DISK bytes live — ALWAYS explicit (no ""
	// =StateRoot default, both backends declare it). Hyper-V/Windows: the
	// state root itself (~/.asb — the legacy layout, byte-identical);
	// libvirt/Linux: the dir-pool root hosting base/, sandboxes/<id>/ clone
	// disks and workspaces/ — state/
	// secrets/CA/build-info stay in StateRoot on BOTH platforms. ResolveEnv
	// is the single resolution point.
	DiskRoot string
	Debug    bool
	Console  *cli.Console
	// testProvider overrides VMRuntime() when set (app-package tests
	// injecting fakes; production code never sets it).
	testProvider    virt.Provider
	testOAuthWorker func(context.Context) error
}

// ResolveEnv applies the debug surface: ASB_STATE_ROOT override,
// ASB_DISK_ROOT override, ASB_DEBUG=1, --debug flag.
func ResolveEnv(debugFlag bool) *Env {
	root := os.Getenv("ASB_STATE_ROOT")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			home = "."
		}
		root = filepath.Join(home, ".asb")
	}
	debug := debugFlag || os.Getenv("ASB_DEBUG") == "1"
	globalEnvStateRoot = root
	c := cli.NewConsole()
	c.SetDebug(debug)
	// Disk-root resolution — the SINGLE resolution point,
	// both backends populate it (no ""-default). Hyper-V/Windows: disks
	// ride the state root (the ~/.asb layout, byte-identical). libvirt/Linux:
	// the asb dir pool (AppArmor's virt-aa-helper denies home-dir disk paths).
	// Linux has exactly one backend (resolveProviderName), so the
	// host OS alone decides this — a platform-axis branch like GuardPlatform,
	// not a provider-name switch. An explicit ASB_DISK_ROOT overrides the
	// platform default on ANY host (e2e isolation: the tier-3 harness pins a
	// per-run disk root; exotic layouts) — empty keeps the platform default.
	diskRoot := ResolveDiskRootFor(runtime.GOOS, root, os.Getenv("ASB_DISK_ROOT"))
	return &Env{StateRoot: root, DiskRoot: diskRoot, Debug: debug, Console: c}
}

// ResolveDiskRootFor is the pure disk-root resolution core (goos + state
// root + the raw ASB_DISK_ROOT value → the disk root), build-tag-free so
// the resolution matrix is testable for BOTH host OSes from any test host.
// Explicit ASB_DISK_ROOT wins on every platform; empty (or blank) falls
// through to the platform default (linux: the libvirt dir pool; windows/
// other: the state root itself — the legacy ~/.asb layout, byte-identical).
func ResolveDiskRootFor(goos, stateRoot, envDiskRoot string) string {
	if v := strings.TrimSpace(envDiskRoot); v != "" {
		return v
	}
	if goos == "linux" {
		return libvirt.PoolRoot
	}
	return stateRoot
}

// GuardPlatform enforces the host-OS support matrix: Windows and the
// Linux (KVM/libvirt) backend share the verb surface. Any other host OS
// refuses with the platform exit code (cli.NoBackendError — there is no
// VM-runtime backend to probe).
func GuardPlatform() error {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		return fmt.Errorf("%w (this host is %s)", cli.NoBackendError, runtime.GOOS)
	}
	return nil
}

// SandboxDir / state paths (configuration file names).
// SandboxDir carries the sandbox's STATE (state.json) — on Windows the disks
// ride the same dir (DiskRoot == StateRoot there). SandboxDiskDir is the
// DISK-side directory: the pool's sandboxes/<id> on Linux, the same dir on
// Windows.
func (e *Env) SandboxDir(id string) string { return filepath.Join(e.StateRoot, "sandboxes", id) }
func (e *Env) SandboxDiskDir(id string) string {
	return filepath.Join(e.DiskRoot, "sandboxes", id)
}
func (e *Env) WorkspaceVHDX(id string) string {
	return filepath.Join(e.DiskRoot, "workspaces", id+".vhdx")
}
func (e *Env) CADir(id string) string { return filepath.Join(e.StateRoot, "ca", id) }

// ListSandboxIDs enumerates NON-recursively sandboxes/*/state.json
// (dot-dirs and .bak/.tmp never match).
func (e *Env) ListSandboxIDs() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(e.StateRoot, "sandboxes"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, en := range entries {
		if !en.IsDir() || strings.HasPrefix(en.Name(), ".") {
			continue
		}
		if _, err := os.Stat(filepath.Join(e.StateRoot, "sandboxes", en.Name(), "state.json")); err == nil {
			ids = append(ids, en.Name())
		}
	}
	return ids, nil
}

// Elevated reports the Windows elevated token (OpenProcessToken +
// TokenElevation). Non-Windows returns false.
func Elevated() bool { return elevatedToken() }

// --- provider selection ---

// providerHyperv is the Hyper-V backend's provider name (the host-OS default
// on Windows).
const providerHyperv = "hyperv"

// providerLibvirt is the KVM/libvirt backend's provider name (the host-OS
// default on Linux).
const providerLibvirt = "libvirt"

// providerHostOS records which host OS each backend supports (an
// override is validated against BOTH the known names and the host OS).
var providerHostOS = map[string][]string{
	providerHyperv:  {"windows"},
	providerLibvirt: {"linux"},
}

// resolveProviderName resolves the VM runtime's provider name: the
// ASB_PROVIDER override when set, else the host-OS default (Windows →
// hyperv, Linux → libvirt). An unknown override value, or a known one on an
// unsupported host OS, errors — callers surface it on the probe-failure
// path (exit 4 semantics preserved at the CLI layer). Test seam: the pure
// ResolveProviderNameFor carries the logic (no env/GOOS reads).
func resolveProviderName() (string, error) {
	return ResolveProviderNameFor(runtime.GOOS, os.Getenv("ASB_PROVIDER"))
}

// ResolveProviderNameFor is the pure resolution core: goos + the override
// string (already the raw env value) → the provider name. Build-tag-free so
// the resolution matrix is testable for BOTH host OSes from any test host.
// EXPORTED single source: internal/e2e's harness routes through the
// SAME matrix the asb binary under test resolves.
func ResolveProviderNameFor(goos, override string) (string, error) {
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

// ProbeVMRuntime is the availability probe on the Env (exit 4 when
// unavailable). Negative results re-probe every run: a failed
// probe deletes the marker; a POSITIVE probe persists it
// (.vmruntime.json, {"provider": ...}) for operators + the e2e
// skip-if-no-VM-runtime machinery. A legacy .hyperv-available.json may
// remain on disk — it is ignored, never read.
func (e *Env) ProbeVMRuntime() error {
	name, err := resolveProviderName()
	if err != nil {
		_ = os.Remove(e.VMRuntimeMarkerPath())
		return err
	}
	if err := e.constructProvider(name).Probe(context.Background()); err != nil {
		_ = os.Remove(e.VMRuntimeMarkerPath())
		return err
	}
	// Disk-root first-use check (BOTH backends): the CLI itself creates template/clone/workspace files in the
	// disk root, so it must exist and be writable by the invoking user
	// (libvirt re-owns files for qemu AT START; on Windows the root is
	// ~/.asb). A missing root is created on the spot — pre-first-run Windows
	// reaches the probe before the first-run seeding (which runs after gating in
	// the CLI) and would create the state root moments later anyway — while
	// a root that CANNOT be created (the linux pool before install.sh ran)
	// fails the probe with the installer pointer.
	if err := os.MkdirAll(e.DiskRoot, 0o755); err != nil {
		_ = os.Remove(e.VMRuntimeMarkerPath())
		return fmt.Errorf("asb disk root %s is missing — run the installer (linux: install.sh creates the libvirt 'asb' dir pool) or create it with: sudo mkdir -p %s && sudo chown $(id -un): %s (mkdir failed: %w)",
			e.DiskRoot, e.DiskRoot, e.DiskRoot, err)
	}
	// writability probe: create+remove a dot-file (portable — the tree is
	// chowned to the invoking user; libvirt re-owns files for qemu at VM start)
	probe := filepath.Join(e.DiskRoot, ".asb-probe")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.Remove(e.VMRuntimeMarkerPath())
		return fmt.Errorf("asb disk root %s is not writable by the invoking user — chown the disk-root tree to your user (the VM runtime re-owns files for its VM processes at start): %w",
			e.DiskRoot, err)
	}
	_ = f.Close()
	_ = os.Remove(probe)
	marker := `{"provider":"` + name + "\"}\n"
	if err := os.WriteFile(e.VMRuntimeMarkerPath(), []byte(marker), 0o600); err != nil {
		_ = os.Remove(e.VMRuntimeMarkerPath())
	}
	return nil
}

// VMRuntimeMarkerPath is the VM-runtime availability marker.
func (e *Env) VMRuntimeMarkerPath() string {
	return filepath.Join(e.StateRoot, ".vmruntime.json")
}

// VMRuntime resolves this env's VM runtime provider: the host
// default (Windows → hyperv, Linux → libvirt) or the ASB_PROVIDER override.
// When nothing resolves (unknown ASB_PROVIDER / unsupported host OS — a
// state the gated verbs never reach because ProbeVMRuntime fails them with
// exit 4 first), the returned provider fails every call with the resolution
// error so the gate-free verbs (list/status) degrade to Unknown states
// instead of panicking on a nil provider.
func (e *Env) VMRuntime() virt.Provider {
	// testProvider, when set (app-package tests only; production never
	// sets it), overrides resolution so fakes can ride the real verb paths.
	if e.testProvider != nil {
		return e.testProvider
	}
	name, err := resolveProviderName()
	if err != nil {
		return failingProvider{err}
	}
	return e.constructProvider(name)
}

// constructProvider builds the named backend (the provider dispatch point).
// The switch is the ONLY place in app that knows the concrete backends.
func (e *Env) constructProvider(name string) virt.Provider {
	switch name {
	case providerHyperv:
		return newHypervService(e)
	case providerLibvirt:
		return newLibvirtService(e)
	default:
		return failingProvider{fmt.Errorf("unknown provider %q", name)}
	}
}

// failingProvider is the no-runtime stand-in: every method reports the
// resolution error (consumers treat provider errors as degraded service —
// e.g. VMSnapshot starts empty and the verb renders Unknown states).
type failingProvider struct{ err error }

func (f failingProvider) Probe(context.Context) error { return f.err }
func (f failingProvider) VMExists(context.Context, string) (bool, error) {
	return false, f.err
}
func (f failingProvider) GetVMState(context.Context, string) (virt.VMState, error) {
	return "", f.err
}
func (f failingProvider) ListVMs(context.Context, string) ([]string, error) {
	return nil, f.err
}
func (f failingProvider) SnapshotVMs(context.Context, []string) (map[string]virt.VMInfo, error) {
	return nil, f.err
}
func (f failingProvider) StartVM(context.Context, string) error   { return f.err }
func (f failingProvider) StopVM(context.Context, string) error    { return f.err }
func (f failingProvider) DestroyVM(context.Context, string) error { return f.err }
func (f failingProvider) TeardownSandbox(context.Context, string, string, string, int) error {
	return f.err
}
func (f failingProvider) ApplySizing(context.Context, string, int64, int64, string, int64) error {
	return f.err
}
func (f failingProvider) CreateVM(context.Context, virt.VMSpec) error { return f.err }
func (f failingProvider) EnsureNetwork(context.Context, virt.NetworkPlan) error {
	return f.err
}
func (f failingProvider) EnsureNetworksActive(context.Context, virt.NetworkPlan) error {
	return f.err
}
func (f failingProvider) ReconcileHostNetwork(context.Context, virt.NetworkPlan) error {
	return f.err
}
func (f failingProvider) ApplyEgressPolicy(context.Context, virt.EgressSpec) error {
	return f.err
}
func (f failingProvider) GetVMIP(context.Context, string) (string, error) {
	return "", f.err
}
func (f failingProvider) GetNicMAC(context.Context, string, string) (string, error) {
	return "", f.err
}
func (f failingProvider) DNSDomain() string { return "" }

// MgmtNetworkName / PrivateNetworkName return the host-default names on
// the stand-in: the gate-free paths never reach
// clone/network steps, so the values are never consumed — they only
// preserve the shape a state record would carry. The live vocabulary lives
// on the backends (virt.Provider).
func (f failingProvider) MgmtNetworkName() string { return "Default Switch" }
func (f failingProvider) PrivateNetworkName(id string) string {
	return "asb-net-" + id
}
func (f failingProvider) NestedVirtSupported(context.Context) (bool, error) {
	return false, f.err
}

// ID "" keeps the {{ASB_PROVIDER}} token unresolved → Render fails loudly if
// a template render is ever attempted without a provider.
func (f failingProvider) ID() string                { return "" }
func (f failingProvider) GuestAgentPackage() string { return "" }
func (f failingProvider) PrepareBaseDisk(context.Context, string, string) error {
	return f.err
}
func (f failingProvider) EnsureWorkspaceDisk(context.Context, string, string, int64) error {
	return f.err
}
func (f failingProvider) DiskInfo(context.Context, ...string) (map[string]virt.DiskInfo, error) {
	return nil, f.err
}
func (f failingProvider) ResizeDisk(context.Context, string, int64) error { return f.err }
func (f failingProvider) DeleteCloneDisk(context.Context, string, string) error {
	return f.err
}

// compile-time: the stand-in IS a provider.
var _ virt.Provider = failingProvider{}

// dnsSuffixOnce caches the management DNS suffix for the process (the CLI
// is single-invocation; the suffix is a static provider property).
var dnsSuffixOnce struct {
	sync.Once
	val string
}

// dnsSuffix returns the resolved provider's management DNS suffix: the
// provider is the single source of truth (Hyper-V: the Default-Switch
// suffix; libvirt: "" — IP-only). The value rides
// the provider dispatch (constructProvider) — NO provider-name switch here, the
// interface fact (DNSDomain) is read off the backend. Resolved lazily and
// once — free of side effects, no spawn. "" when nothing resolves (the
// dial/UNC name fallbacks then have no suffix; the resolver-wired hot paths
// never use the fallback anyway).
func dnsSuffix() string {
	dnsSuffixOnce.Do(func() {
		name, err := resolveProviderName()
		if err != nil {
			return
		}
		// constructing spawns nothing; a zero Env just skips the debug/status
		// wiring (the suffix is a static backend property).
		dnsSuffixOnce.val = (&Env{}).constructProvider(name).DNSDomain()
	})
	return dnsSuffixOnce.val
}

// DNSDomain exposes the management DNS suffix to callers that compose
// name-based dial targets / UNCs. "" when no provider resolves.
func (e *Env) DNSDomain() string { return dnsSuffix() }

// EnsureFirstRun performs the implicit first-run seeding.
func (e *Env) EnsureFirstRun() error {
	return firstrun.Ensure(e.StateRoot, asbArtifacts())
}

// newHypervService wires the Hyper-V service + runner for this env (the
// construction site of the provider dispatch — the only place in app that
// knows the concrete backend).
func newHypervService(e *Env) *hyperv.Service {
	artifacts.SetFS(asbArtifacts())
	r := hyperv.NewRunner()
	if e.Debug {
		// Debug surface: PowerShell invocations logged (script + arg
		// COUNT; values never logged — the redaction invariant holds because
		// the line carries no argv values at all) + TIMED: every spawn's
		// duration is logged and mirrored to the console (the pwsh spawn
		// cost dominates host-side steps; --debug must show it).
		r.DebugLog = func(line string) {
			invLogLine(e, line)
			if e.Console != nil && strings.HasPrefix(line, "powershell took=") {
				// full script on the console line too (%q-escaped: multiline
				// bodies show as \n so one line carries the whole query)
				e.Console.Info("[pwsh] %s", strings.TrimPrefix(line, "powershell took="))
			}
		}
	}
	svc := hyperv.NewService(r)
	// provider-side long operations (base-disk conversion progress) report
	// through the SAME console sink the builder's Status uses (build-TUI
	// percent lines drive the progress bar when a task is active).
	if cs := e.ConsoleStatus(); cs != nil {
		svc.Status = func(line string) { cs("%s", line) }
	}
	return svc
}

// newLibvirtService wires the libvirt service + runner for this env (the
// other construction site of the provider dispatch). The virsh invocation log
// rides the SAME file-log/debug surface as the hyperv runner's (one line per
// spawn: subcommand + arg COUNT, never values — the redaction shape).
func newLibvirtService(e *Env) *libvirt.Service {
	r := libvirt.NewRunner()
	if e.Debug {
		r.DebugLog = func(line string) {
			invLogLine(e, line)
			if e.Console != nil && strings.HasPrefix(line, "virsh took=") {
				e.Console.Info("[virsh] %s", strings.TrimPrefix(line, "virsh took="))
			}
		}
	}
	// the embedded-artifact loader (guest scripts: finalize-template.sh,
	// apply-egress-masquerade.sh, …) — the hyperv wiring sets it in
	// newHypervService; the libvirt path needs the same (a template build's
	// finalize runs the embedded script through the in-process channel).
	artifacts.SetFS(asbArtifacts())
	return libvirt.NewService(r)
}

// asbArtifacts returns the embedded artifact tree (wired once).
var artifactsOnce sync.Once

func asbArtifacts() fs.FS {
	artifactsOnce.Do(func() { wiredFS = asb.ArtifactFS() })
	return wiredFS
}

var wiredFS fs.FS

// Artifacts exposes the embedded tree.
func Artifacts() fs.FS { return asbArtifacts() }

// EnsureHostKeyWired generates the CLI-managed key if absent (verb pre-step).
func (e *Env) EnsureHostKeyWired() error {
	_, err := guest.EnsureHostKey(e.StateRoot)
	return err
}

// ResolveVMIP returns a resolver closure bound to this env's VM runtime
// provider (re-resolve the management IPv4 before every SSH attempt).
func (e *Env) ResolveVMIP() func(string) (string, error) {
	svc := e.VMRuntime()
	return func(vm string) (string, error) { return virt.ResolveSSH(context.Background(), svc, vm) }
}

// ResolveVMIPSnapshot returns a cache-backed resolver for ONE VM (hot
// path for standalone verbs: shell/exec/logs/diag dial repeatedly and
// each dial would otherwise spawn its own query; the first resolve takes
// one spawn, the rest hit the cache).
func (e *Env) ResolveVMIPSnapshot(vmName string) func(string) (string, error) {
	snap := NewVMSnapshot(context.Background(), e.VMRuntime(), vmName)
	return snap.ResolveIP()
}

// ConsoleStatus returns a safe status-line callback for sub-step progress
// (nil when no console is wired - flows stay test-friendly).
func (e *Env) ConsoleStatus() func(format string, args ...any) {
	if e.Console == nil {
		return nil
	}
	return e.Console.Info
}

// globalEnvStateRoot is set by ResolveEnv (agent-seed helper reads it; the
// CLI is single-invocation so a package-level is safe).
var globalEnvStateRoot string

// invLogLine appends one line to the invocation's file log (the main wiring
// opens one per invocation; lines arrive via hyperv runner debug hooks).
var invLogSink atomic.Pointer[firstrun.InvLog]

// SetInvLog wires the per-invocation log sink (main calls this after
// OpenInvLog; nil = the sink is off).
func SetInvLog(l *firstrun.InvLog) { invLogSink.Store(l) }

// debugConsoleSink mirrors --debug timing/diagnostic lines to the console.
// Wired once by the CLI when --debug is on (nil = silent; the file log is
// unaffected). Exec/pwsh timing lines ride this: host-side spawns and guest
// SSH round-trips are where hot-path time goes, and --debug must show them
// without trawling the invocation log.
var debugConsoleSink atomic.Pointer[func(format string, args ...any)]

// SetDebugConsole wires the --debug console mirror (nil disables).
func SetDebugConsole(f func(format string, args ...any)) {
	if f == nil {
		debugConsoleSink.Store(nil)
		return
	}
	debugConsoleSink.Store(&f)
}

// debugConsolef emits one debug line to the console mirror (no-op unset).
func debugConsolef(format string, args ...any) {
	if f := debugConsoleSink.Load(); f != nil {
		(*f)(format, args...)
	}
}

func invLogLine(e *Env, line string) {
	if l := invLogSink.Load(); l != nil {
		l.Line("%s", line)
	}
}

// Logf appends a diagnostic line to the invocation's file log (ALWAYS on —
// the file log is the primary diagnostic surface; console feedback is the
// user-facing subset). Callers must never log secret values (fingerprints/
// hashes only — the redaction invariant).
func Logf(format string, args ...any) {
	if l := invLogSink.Load(); l != nil {
		l.Line(format, args...)
	}
}
