// Package app wires the concrete implementations behind the CLI verbs
// (ASB-SPEC §17): state root resolution, elevation, Hyper-V probe, guest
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
	"time"

	asb "asb"
	"asb/internal/artifacts"
	"asb/internal/cli"
	"asb/internal/firstrun"
	"asb/internal/guest"
	"asb/internal/hyperv"
)

// Env is the resolved per-invocation environment.
type Env struct {
	StateRoot string
	Debug     bool
	Console   *cli.Console
}

// ResolveEnv applies the debug surface (§23): ASB_STATE_ROOT override,
// ASB_DEBUG=1, --debug flag.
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
	return &Env{StateRoot: root, Debug: debug, Console: c}
}

// GuardPlatform enforces Windows-only (§overview: every verb exits early,
// code 3).
func GuardPlatform() error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("%w (this host is %s)", cli.PlatformError, runtime.GOOS)
	}
	return nil
}

// SandboxDir / state paths (§constants configuration file names).
func (e *Env) SandboxDir(id string) string { return filepath.Join(e.StateRoot, "sandboxes", id) }
func (e *Env) WorkspaceVHDX(id string) string {
	return filepath.Join(e.StateRoot, "workspaces", id+".vhdx")
}
func (e *Env) CADir(id string) string { return filepath.Join(e.StateRoot, "ca", id) }

// ListSandboxIDs enumerates NON-recursively sandboxes/*/state.json (§host-layout:
// dot-dirs and .bak/.tmp never match).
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

// Elevated reports the Windows elevated token (§cli: OpenProcessToken +
// TokenElevation). Non-Windows returns false.
func Elevated() bool { return elevatedToken() }

// ProbeHyperV is the availability probe on the Env (exit 4 when unavailable).
func (e *Env) ProbeHyperV() error {
	// negative results re-probe every run (§vm-factory); a POSITIVE probe
	// persists the availability marker (§01: .hyperv-available.json) for
	// operators + the §22 skip-if-no-HyperV machinery
	if err := NewService(e).Probe(context.Background()); err != nil {
		_ = os.Remove(e.HypervMarkerPath())
		return err
	}
	marker := `{"probe":"ok","ts":"` + time.Now().UTC().Format(time.RFC3339) + "\"}\n"
	if err := os.WriteFile(e.HypervMarkerPath(), []byte(marker), 0o600); err != nil {
		_ = os.Remove(e.HypervMarkerPath())
	}
	return nil
}

// HypervMarkerPath is the Hyper-V availability marker (§01).
func (e *Env) HypervMarkerPath() string {
	return filepath.Join(e.StateRoot, ".hyperv-available.json")
}

// EnsureFirstRun performs the implicit first-run seeding (§23).
func (e *Env) EnsureFirstRun() error {
	return firstrun.Ensure(e.StateRoot, asbArtifacts())
}

// NewService wires the Hyper-V service + runner for this env.
func NewService(e *Env) *hyperv.Service {
	artifacts.SetFS(asbArtifacts())
	r := hyperv.NewRunner()
	if e.Debug {
		// §23 debug surface: PowerShell invocations logged (script + arg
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
	// through the SAME console sink the builder's Status uses (§10 build TUI:
	// percent lines drive the progress bar when a task is active).
	if cs := e.ConsoleStatus(); cs != nil {
		svc.Status = func(line string) { cs("%s", line) }
	}
	return svc
}

// asbArtifacts returns the embedded artifact tree (wired once).
var artifactsOnce sync.Once

func asbArtifacts() fs.FS {
	artifactsOnce.Do(func() { wiredFS = asb.ArtifactFS() })
	return wiredFS
}

var wiredFS fs.FS

// NewHyperVService is the env-scoped service (renamed wiring helper).
func (e *Env) NewHyperVService() *hyperv.Service { return NewService(e) }

// Artifacts exposes the embedded tree.
func Artifacts() fs.FS { return asbArtifacts() }

// EnsureHostKeyWired generates the CLI-managed key if absent (verb pre-step).
func (e *Env) EnsureHostKeyWired() error {
	_, err := guest.EnsureHostKey(e.StateRoot)
	return err
}

// ResolveVMIP returns a resolver closure bound to this env's Hyper-V service
// (§04: re-resolve the management IPv4 from KVP before every SSH attempt).
func (e *Env) ResolveVMIP() func(string) (string, error) {
	svc := e.NewHyperVService()
	return func(vm string) (string, error) { return svc.GetVMIP(context.Background(), vm) }
}

// ResolveVMIPSnapshot returns a cache-backed resolver for ONE VM (§15 hot
// path for standalone verbs: shell/exec/logs/diag dial repeatedly and each
// dial used to spawn its own Get-VMNetworkAdapter query; the first resolve
// takes one spawn, the rest hit the cache).
func (e *Env) ResolveVMIPSnapshot(vmName string) func(string) (string, error) {
	snap := NewVMSnapshot(context.Background(), e.NewHyperVService(), vmName)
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
// hashes only, §host-layout redaction invariant).
func Logf(format string, args ...any) {
	if l := invLogSink.Load(); l != nil {
		l.Line(format, args...)
	}
}
