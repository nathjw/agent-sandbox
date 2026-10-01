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

	asb "asb"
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
	return &Env{StateRoot: root, Debug: debug, Console: cli.NewConsole()}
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
	return NewService(e).ProbeHyperV(context.Background())
}

// EnsureFirstRun performs the implicit first-run seeding (§23).
func (e *Env) EnsureFirstRun() error {
	return firstrun.Ensure(e.StateRoot, asbArtifacts())
}

// NewService wires the Hyper-V service + runner for this env.
func NewService(e *Env) *hyperv.Service {
	hyperv.SetLoader(func(name string) ([]byte, error) {
		return fs.ReadFile(asbArtifacts(), name)
	})
	return hyperv.NewService(hyperv.NewRunner())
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

// globalEnvStateRoot is set by ResolveEnv (agent-seed helper reads it; the
// CLI is single-invocation so a package-level is safe).
var globalEnvStateRoot string
