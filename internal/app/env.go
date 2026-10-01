// Package app wires the concrete implementations behind the CLI verbs
// (ASB-SPEC §17): state root resolution, elevation, Hyper-V probe, guest
// adapters, and the verb implementations.
package app

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"asb/internal/cli"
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
