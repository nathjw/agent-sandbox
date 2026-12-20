// Package e2e implements the tier-3 harness: a suite-scoped fixture
// (vm new ONCE per suite), the real asb binary driven via asb-invocation
// runner with logging, and assertion helpers.
package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"asb/internal/app"
	"asb/internal/configrepo"
	"asb/internal/testconfig"
	"asb/internal/virt"
)

// Options configures one harness run.
type Options struct {
	Suite string // core|network|sync|lifecycle|secrets|mount|full
	Keep  bool   // retain fixtures for debugging
	VV    bool   // stream asb output to stderr
	Asb   string // binary under test ("" = build a fresh one)
	Root  string // per-fixture ASB_STATE_ROOT ("" = temp dir)
	// DiskRoot is the per-fixture ASB_DISK_ROOT ("" = ride the state root —
	// the single-root layout, byte-identical on windows in that layout).
	// Resolution: this field > the ASB_DISK_ROOT env (the same override the
	// asb binary under test honors) > Root.
	DiskRoot string
	// SetCacheRoot pins the template-cache source (runAll pins it to the
	// shared root after the first suite: re-copying the cache onto a running
	// fixture's parent VHDXs corrupts the clones).
	SetCacheRoot string
	// SetCacheDiskRoot pins the template cache's DISK side (where base/ and
	// sandboxes/.templates are copied FROM). "" = the E2E_TEMPLATE_DISK_CACHE
	// env, else the platform default (the cache root resolved as an asb state
	// root would be: the libvirt pool on linux, the cache root itself
	// elsewhere). runAll pins it alongside SetCacheRoot after the first suite.
	SetCacheDiskRoot string
	// Provider is the VM runtime the harness's hypervisor-facing helpers
	// route through (orphan sweep, mgmt-IP resolution). Nil = the resolved
	// default (provider.go: the ASB_PROVIDER override, else the host-OS
	// default — hyperv on windows, libvirt on linux), constructed here so
	// cmd/asb-e2e needs no wiring; a test pins a fake via this field
	// (e2e_test.go's fakeProvider).
	Provider virt.Provider
}

// Harness is one suite run.
type Harness struct {
	Opts Options
	Root string // ASB_STATE_ROOT in effect
	// DiskRoot is the ASB_DISK_ROOT in effect (the DISK side: base/,
	// sandboxes/.templates/, sandboxes/<id> clone disks, workspaces/). Equals
	// Root in the single-root layout (windows default), where DiskJoin is a
	// plain filepath join.
	DiskRoot string
	// pinnedRoot records that Root came from an explicit pin (-root flag or
	// the ASB_STATE_ROOT env) rather than being harness-GENERATED — pinned
	// roots are never auto-removed by Teardown (the operator chose them; a
	// generated root is the harness's own scratch).
	pinnedRoot bool
	// Chained = one suite inside the -suite=all sweep: the fixture RIDES to
	// later suites, so fixture-destroying tails must use a throwaway id.
	Chained   bool
	FixtureID string
	KeyPath   string
	// vp is the resolved provider (Opts.Provider or the default backend).
	vp       virt.Provider
	logDir   string
	failures []string
	fatal    bool
	started  time.Time
}

// New builds a fresh asb binary under the harness temp dir (unless -asb
// given; the name follows the host OS — asb.exe on windows, asb elsewhere).
func New(opts Options) (*Harness, error) {
	h := &Harness{Opts: opts, started: time.Now()}
	if opts.Root != "" {
		h.Root = opts.Root
		h.pinnedRoot = true
	} else if env := strings.TrimSpace(os.Getenv("ASB_STATE_ROOT")); env != "" {
		// the harness honors the SAME state-root override the asb binary
		// under test does (symmetric two-root ergonomics: ASB_STATE_ROOT +
		// ASB_DISK_ROOT describe one e2e run). Pinned → never auto-removed.
		h.Root = env
		h.pinnedRoot = true
	} else {
		root, err := DefaultRoot()
		if err != nil {
			return nil, err
		}
		h.Root = root
	}
	h.vp = opts.Provider
	if h.vp == nil {
		// resolve the backend the same way the asb-under-test does
		// (provider.go: ASB_PROVIDER override, else the host-OS default) so
		// the harness's helper routing matches the binary's own
		name, err := resolveProviderName()
		if err != nil {
			return nil, err
		}
		p, err := newProviderFor(name, h.Root)
		if err != nil {
			return nil, err
		}
		h.vp = p
	}
	// Disk-root resolution (two-root layout): explicit option > the
	// ASB_DISK_ROOT env (the SAME override the spawned asb honors) > the
	// state root itself. The fallback keeps the single-root layout
	// byte-identical (windows default: no env, no option → DiskRoot==Root).
	h.DiskRoot = opts.DiskRoot
	if h.DiskRoot == "" {
		h.DiskRoot = strings.TrimSpace(os.Getenv("ASB_DISK_ROOT"))
	}
	if h.DiskRoot == "" {
		h.DiskRoot = h.Root
	}
	if err := h.wireTemplateCache(); err != nil {
		return nil, err
	}
	if opts.Asb == "" {
		bin := filepath.Join(h.Root, asbBinaryName())
		build := exec.Command("go", "build", "-o", bin, "./cmd/asb")
		build.Dir = repoRoot()
		out, err := build.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("build asb: %v: %s", err, out)
		}
		h.Opts.Asb = bin
	}
	h.logDir = filepath.Join(h.Root, "e2e-logs")
	_ = os.MkdirAll(h.logDir, 0o755)
	return h, nil
}

// DefaultRoot is the harness-generated state root (repo-local .e2e-state):
// the -suite=all chain pins it explicitly so the fixture survives across
// suites.
func DefaultRoot() (string, error) {
	// under the repo (NOT the process temp): the harness commonly runs
	// elevated (sudo) whose temp is a different profile; a repo-local
	// root is easy to locate, inspect and clean.
	root := filepath.Join(repoRoot(), ".e2e-state")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	return root, nil
}

// repoRoot walks up to the directory containing go.mod.
func repoRoot() string {
	dir, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "."
		}
		dir = parent
	}
}

// RunResult captures one asb invocation.
type RunResult struct {
	Exit    int
	Stdout  string
	Stderr  string
	Elapsed time.Duration
}

// Run executes the asb binary with args (cwd = workDir when given) and logs
// argv+exit+duration to <root>/e2e-logs/<name>.log.
func (h *Harness) Run(name, workDir string, args ...string) RunResult {
	return h.run(name, workDir, "", false, nil, args...)
}

// RunWithEnv executes asb with EXTRA env merged over os.Environ() (later
// entries win, so a PATH override here takes effect). Used for
// host-independent assertions that must control process lookup (the
// `vm code` presence gate must not depend on the operator's own VS Code
// install).
func (h *Harness) RunWithEnv(name, workDir string, extraEnv []string, args ...string) RunResult {
	return h.run(name, workDir, "", false, extraEnv, args...)
}

// RunWithStdin executes one asb invocation with stdin fed from a string
// (secret add reads the value from stdin — never argv).
func (h *Harness) RunWithStdin(name, workDir, stdin string, args ...string) RunResult {
	return h.run(name, workDir, stdin, true, nil, args...)
}

// run is the shared invocation core: env assembly, optional stdin, VV logging,
// exit-code handling, and the per-invocation log file.
func (h *Harness) run(name, workDir, stdin string, stdinFed bool, extraEnv []string, args ...string) RunResult {
	start := time.Now()
	cmd := exec.Command(h.Opts.Asb, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = append(os.Environ(), "ASB_STATE_ROOT="+h.Root)
	// two-root layout: when the fixture's disk side is split off the state
	// root, spawned asb children MUST resolve the same disk root (the app's
	// ResolveDiskRootFor honors ASB_DISK_ROOT on every platform). In the
	// single-root layout nothing is added — the env stays byte-identical.
	if h.DiskRoot != h.Root {
		cmd.Env = append(cmd.Env, "ASB_DISK_ROOT="+h.DiskRoot)
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(cmd.Env, extraEnv...)
	}
	if stdinFed {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if h.Opts.VV {
		if stdinFed {
			fmt.Fprintf(os.Stderr, "[e2e] asb %s (stdin %d bytes)\n", strings.Join(args, " "), len(stdin))
		} else {
			fmt.Fprintf(os.Stderr, "[e2e] asb %s\n", strings.Join(args, " "))
		}
	}
	err := cmd.Run()
	res := RunResult{
		Stdout:  stdout.String(),
		Stderr:  stderr.String(),
		Elapsed: time.Since(start),
	}
	if ee, ok := err.(*exec.ExitError); ok {
		res.Exit = ee.ExitCode()
	} else if err != nil {
		res.Exit = -1
		res.Stderr += fmt.Sprintf("\nharness exec error: %v", err)
	}
	argv := strings.Join(args, " ")
	if stdinFed {
		argv += " (stdin-fed)"
	}
	logName := strings.ReplaceAll(name, " ", "_") + ".log"
	_ = os.WriteFile(filepath.Join(h.logDir, logName), []byte(fmt.Sprintf(
		"argv: asb %s\nexit: %d\nduration: %s\n--- stdout ---\n%s\n--- stderr ---\n%s\n",
		argv, res.Exit, res.Elapsed, res.Stdout, res.Stderr)), 0o600)
	return res
}

// Failf records a failure (suites continue; the harness reports at the end).
func (h *Harness) Failf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	h.failures = append(h.failures, msg)
	fmt.Fprintf(os.Stderr, "FAIL: %s\n", msg)
}

// Failures returns the collected failure list.
func (h *Harness) Failures() []string { return h.failures }

// Fatalf records + panics (setup-only failures).
func (h *Harness) Fatalf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	h.fatal = true // Teardown must retain the root (logs survive)
	fmt.Fprintf(os.Stderr, "SETUP FAIL: %s\n", msg)
	panic("e2e setup failed: " + msg)
}

// ExpectExit asserts the exit code.
func (h *Harness) ExpectExit(res RunResult, want int, what string) RunResult {
	if res.Exit != want {
		h.Failf("%s: exit %d, want %d (stderr: %s)", what, res.Exit, want, oneLine(res.Stderr))
	}
	return res
}

// ExpectOut asserts stdout contains a substring.
func (h *Harness) ExpectOut(res RunResult, substr, what string) RunResult {
	if !strings.Contains(res.Stdout, substr) {
		h.Failf("%s: stdout missing %q (got: %s)", what, substr, oneLine(res.Stdout))
	}
	return res
}

// ExpectErr asserts stderr contains a substring.
func (h *Harness) ExpectErr(res RunResult, substr, what string) RunResult {
	if !strings.Contains(res.Stderr, substr) {
		h.Failf("%s: stderr missing %q (got: %s)", what, substr, oneLine(res.Stderr))
	}
	return res
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return strings.ReplaceAll(s, "\n", " | ")
}

// configureFixture supplies a local Git source for a fresh test root.
// A pinned root with a configured repo keeps the operator's selection.
func (h *Harness) configureFixture() {
	cfg, err := configrepo.Load(h.Root)
	if err != nil {
		h.Fatalf("fixture config: %v", err)
	}
	// The network and secrets suites edit the mirrored ports.json without
	// advancing Git. Only force a pull for the exact repo we created here.
	marker := filepath.Join(h.Root, ".e2e-config-source")
	if cfg != nil {
		source, err := os.ReadFile(marker)
		if err != nil && !os.IsNotExist(err) {
			h.Fatalf("fixture config marker: %v", err)
		}
		if cfg.URL == string(source) {
			if res := h.Run("fixture-refresh", "", "config", "pull"); res.Exit != 0 {
				h.Fatalf("fixture config pull: %s", oneLine(res.Stderr))
			}
		}
		return
	}
	repo, err := os.MkdirTemp(h.Root, "e2e-config-")
	if err != nil {
		h.Fatalf("fixture config: %v", err)
	}
	repo, err = filepath.Abs(repo)
	if err != nil {
		h.Fatalf("fixture config: %v", err)
	}
	if err := testconfig.Write(repo); err != nil {
		h.Fatalf("fixture config: %v", err)
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=e2e", "-c", "user.email=e2e@asb", "commit", "-m", "fixture"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			h.Fatalf("fixture config git %v: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(marker, []byte(repo), 0o600); err != nil {
		h.Fatalf("fixture config marker: %v", err)
	}
	if res := h.Run("fixture-config", "", "config", "set", repo); res.Exit != 0 {
		h.Fatalf("fixture config set: %s", oneLine(res.Stderr))
	}
}

// Fixture creates the suite sandbox (vm new ONCE per suite).
func (h *Harness) Fixture() {
	h.configureFixture()
	id := "asb-e2e-" + h.Opts.Suite + "-" + fmt.Sprintf("%d", time.Now().Unix()%100000)
	h.FixtureID = id
	h.cleanOrphanVMs(id)
	// 2G keeps the fixture inside a shared host's RAM budget.
	// RAM-failure retry: the host may be running other suites' VMs; one
	// retry after cleanup gives a clean window.
	res := h.Run("fixture-new", "", "new", "--profile", "default", "--agent", "claude",
		"--name", id, "--memory", "2G")
	if res.Exit != 0 && (strings.Contains(res.Stderr, "Insufficient system resources") || strings.Contains(res.Stderr, "Not enough memory")) {
		fmt.Fprintf(os.Stderr, "[e2e] fixture create hit RAM limits; cleaning orphans + retrying once\n")
		h.cleanOrphanVMs(id)
		// a just-stopped template VM (vm build ran moments before) holds its
		// memory grant briefly — wait it out before the retry
		time.Sleep(60 * time.Second)
		res = h.Run("fixture-new-retry", "", "new", "--profile", "default", "--agent", "claude",
			"--name", id, "--memory", "2G")
	}
	if res.Exit != 0 {
		h.TeardownVMs()
		h.Fatalf("fixture vm new %s failed (exit %d): %s", id, res.Exit, oneLine(res.Stderr))
	}
}

// cleanOrphanVMs removes any VMs left by a previous crashed harness run for
// this fixture id (name-scoped; never touches other sandboxes). Provider-
// routed: a prefix scan per VM family + DestroyVM, which is force-stop +
// remove with vanished-VM-is-no-op semantics — best-effort, and written
// against the provider interface so a second backend sweeps through the
// same code.
func (h *Harness) cleanOrphanVMs(id string) {
	ctx := context.Background()
	for _, prefix := range []string{"asb-sbx-" + id, "asb-gw-" + id} {
		names, err := h.vp.ListVMs(ctx, prefix)
		if err != nil {
			// the sweep is best-effort: a failed listing must not break
			// fixture setup (the vm new below surfaces real errors)
			if h.Opts.VV {
				fmt.Fprintf(os.Stderr, "[e2e] orphan sweep %s*: %v\n", prefix, err)
			}
			continue
		}
		for _, name := range names {
			_ = h.vp.DestroyVM(ctx, name)
		}
	}
}

// TeardownVMs removes the fixture's VM pair (used before Fatalf so a failed
// setup does not leave orphans).
func (h *Harness) TeardownVMs() {
	if h.FixtureID == "" {
		return
	}
	h.Run("fixture-teardown-vms", "", "delete", h.FixtureID, "--force", "--delete-disk")
}

// Teardown removes the fixture (delete --force --delete-disk unless -keep).
func (h *Harness) Teardown() {
	if h.FixtureID == "" {
		return
	}
	if h.Opts.Keep {
		fmt.Fprintf(os.Stderr, "[e2e] -keep: fixture %s retained (state root %s)\n", h.FixtureID, h.Root)
		return
	}
	h.Run("fixture-delete", "", "delete", h.FixtureID, "--force", "--delete-disk")
	// a failed run RETAINS the state root (logs are the debugging surface);
	// -keep retains it on success too. A PINNED root (-root flag or the
	// ASB_STATE_ROOT/ASB_DISK_ROOT envs — the operator's own directories) is
	// never auto-removed; only the harness-GENERATED root is.
	if !h.pinnedRoot && len(h.failures) == 0 && !h.fatal {
		_ = os.RemoveAll(h.Root)
	}
}

// ExecIn runs a captured command in the fixture's sandbox via `vm exec`
// (workspace default). Returns the RunResult.
func (h *Harness) ExecIn(cmdline string) RunResult {
	return h.Run("exec", "", "exec", h.FixtureID, "--", cmdline)
}

// StateJSON reads the fixture's state.json (raw).
func (h *Harness) StateJSON() []byte {
	raw, err := os.ReadFile(filepath.Join(h.Root, "sandboxes", h.FixtureID, "state.json"))
	if err != nil {
		h.Failf("read state.json: %v", err)
		return nil
	}
	return raw
}

// DiskJoin resolves a path under the fixture's DISK root (two-root aware).
// Disk artefacts (workspaces/, sandboxes/<id> clone disks, base/,
// .templates/) live under DiskRoot, which equals Root in the single-root
// layout — there DiskJoin is a plain filepath join.
func (h *Harness) DiskJoin(elem ...string) string {
	return filepath.Join(h.DiskRoot, filepath.Join(elem...))
}

// SandboxMgmtIP resolves the sandbox VM's mgmt IPv4 through the provider's
// snapshot contract. The sandbox has TWO NICs (mgmt + privnet 10.42.x.x):
// the provider resolves the MGMT IP by contract — the Hyper-V backend
// filters the Default-Switch adapter, because adapter enumeration order is
// not stable across a stop/start cycle and an unfiltered [0] can return the
// host-UNREACHABLE privnet address, failing every clock probe.
//
// Semantics: "" when the VM (or its IP) is not reported yet — callers
// retry; a provider failure is recorded as a harness failure. The backend
// keeps its wildcard (the exact VM name is unknown to the harness —
// orphan-tolerant), so this is a ListVMs scan + one batched snapshot.
func (h *Harness) SandboxMgmtIP() string { return h.mgmtIP("asb-sbx-") }

// GatewayMgmtIP is SandboxMgmtIP for the fixture's gateway VM (same
// mgmt-by-contract resolver; an unfiltered adapter [0] can yield the
// host-unreachable privnet address, so the backend filters by switch).
func (h *Harness) GatewayMgmtIP() string { return h.mgmtIP("asb-gw-") }

func (h *Harness) mgmtIP(prefix string) string {
	names, err := h.vp.ListVMs(context.Background(), prefix+h.FixtureID)
	if err != nil {
		h.Failf("resolve %s%s VM name: %v", prefix, h.FixtureID, err)
		return ""
	}
	if len(names) == 0 {
		return "" // VM absent: silent "" — callers retry
	}
	snap, err := h.vp.SnapshotVMs(context.Background(), names)
	if err != nil {
		h.Failf("snapshot %v: %v", names, err)
		return ""
	}
	for _, n := range names {
		if info := snap[n]; info.Found && info.IP != "" {
			address, err := virt.SSHAddress(h.vp, n, info.IP)
			if err != nil {
				h.Failf("management endpoint for %s: %v", n, err)
			}
			return address
		}
	}
	return ""
}

// SleepCtx is a bounded sleep respecting the harness lifetime.
func SleepCtx(d time.Duration) {
	time.Sleep(d)
}

// wireTemplateCache shares the template cache with the fixture state root
// (the harness must NOT rebuild templates per suite). The cache root
// (E2E_TEMPLATE_CACHE, default ~/.asb) is treated as an ASB STATE ROOT and
// split against the fixture's two roots:
//
//	STATE side (cache) → h.Root:      .build-info.json, ssh/ (CLI-managed keys)
//	DISK side (cache disk) → h.DiskRoot: base/, sandboxes/.templates/
//
// The cache's DISK side resolves like the app's own: the
// E2E_TEMPLATE_DISK_CACHE env / SetCacheDiskRoot option when pinned, else
// app.ResolveDiskRootFor(goos, cache, "") — the libvirt pool on linux (where
// `asb build` put the disks), the cache root itself on windows (single-root,
// byte-identical). Template disks are referenced by build-info names — copy
// the FILES so the fixture root is self-consistent; the template VMs
// themselves are host-global provider objects referenced by name.
func (h *Harness) wireTemplateCache() error {
	cache := h.Opts.SetCacheRoot
	if cache == "" {
		cache = os.Getenv("E2E_TEMPLATE_CACHE")
	}
	if cache == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		cache = filepath.Join(home, ".asb")
	}
	cacheDisk := h.Opts.SetCacheDiskRoot
	if cacheDisk == "" {
		cacheDisk = strings.TrimSpace(os.Getenv("E2E_TEMPLATE_DISK_CACHE"))
	}
	if cacheDisk == "" {
		cacheDisk = app.ResolveDiskRootFor(runtime.GOOS, cache, "")
	}
	// --- STATE side: build-info + the CLI-managed SSH key ---
	if cache != h.Root {
		// build-info (state metadata — ALWAYS the state root, both layouts)
		if err := copyTree(filepath.Join(cache, ".build-info.json"), filepath.Join(h.Root, ".build-info.json")); err != nil {
			return fmt.Errorf("share build-info: %w", err)
		}
		// CLI-managed SSH key (the templates' authorized_keys was rendered
		// from THIS pubkey — the fixture must present the same key).
		// Plain-Go copy on ALL platforms (no Copy-Item / icacls in the
		// harness); afterwards the private key is tightened per host OS —
		// OpenSSH refuses a too-open private key on every platform, only the
		// mechanism differs (Windows OpenSSH rejects world-readable keys
		// with "Bad permissions", so the ACL is re-scoped to the current
		// user via icacls; unix mode bits ARE the ACL — 0600 chmod). The
		// tighten is NOT optional: a freshly created file inherits the
		// DESTINATION dir's mode/ACL (on windows, the repo root's with
		// BUILTIN\Users + orphaned SIDs — the same shape the Copy-Item this
		// replaced produced), not the source's.
		sshDir := filepath.Join(h.Root, "ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			return err
		}
		for _, name := range []string{"id_ed25519", "id_ed25519.pub"} {
			src := filepath.Join(cache, "ssh", name)
			if _, err := os.Stat(src); err != nil {
				return fmt.Errorf("share ssh key: %w", err)
			}
			dst := filepath.Join(sshDir, name)
			// Plain-Go copy on every platform (no shell-outs in internal/e2e);
			// 0600 at creation on every platform (the .pub is tightened too
			// — harmless there, and ssh keys off the private mode alone).
			raw, err := os.ReadFile(src)
			if err != nil {
				return fmt.Errorf("share ssh key %s: %w", name, err)
			}
			if err := os.WriteFile(dst, raw, 0o600); err != nil {
				return fmt.Errorf("share ssh key %s: %w", name, err)
			}
			tightenSSHACL(dst)
		}
	}
	// --- DISK side: the base image + template disks (and seed ISOs) ---
	// Skipped when the fixture disk root IS the cache's disk side — the
	// runAll chain pins both after the first suite (re-copying disks onto a
	// running fixture's parent VHDXs corrupts the clones — VMMS drops them
	// to Unknown).
	if cacheDisk != h.DiskRoot {
		if err := copyTree(filepath.Join(cacheDisk, "base"), filepath.Join(h.DiskRoot, "base")); err != nil {
			return fmt.Errorf("share base image: %w", err)
		}
		if err := copyTree(filepath.Join(cacheDisk, "sandboxes", ".templates"), filepath.Join(h.DiskRoot, "sandboxes", ".templates")); err != nil {
			return fmt.Errorf("share templates: %w", err)
		}
	}
	return nil
}

// tightenSSHACL restricts the ssh key's permissions to its owner, per host
// OS — OpenSSH's "Permissions are too open" check fires on every platform;
// only the mechanism differs:
//   - windows: icacls /inheritance:r /grant:r <whoami>:F (sudo/elevated
//     contexts resolve the user via `whoami` — USERNAME may differ from the
//     token's account).
//   - everything else: chmod 0600 (the unix permission bits ARE the ACL;
//     the copy above wrote 0600 already — re-applied idempotently in case
//     the destination pre-existed with looser mode).
func tightenSSHACL(path string) {
	if runtime.GOOS != "windows" {
		_ = os.Chmod(path, 0o600)
		return
	}
	user, err := exec.Command("cmd", "/c", "whoami").Output()
	if err != nil || len(user) == 0 {
		user = []byte(os.Getenv("USERNAME"))
	}
	_ = exec.Command("icacls", path, "/inheritance:r", "/grant:r",
		strings.TrimSpace(string(user))+":F").Run()
}

// copyTree copies one file or a directory tree (dst created; best-effort
// permissions preserved via os.Create mode propagation).
func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if os.IsNotExist(err) {
		return fmt.Errorf("%s missing from the template cache (run 'asb build' once in ~/.asb first)", src)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		raw, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, raw, info.Mode().Perm())
	}
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, info.Mode().Perm())
	})
}
