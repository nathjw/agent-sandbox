// Package cli: exit codes, id resolution, console UX, version.
package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Exit codes.
const (
	ExitOK          = 0 // success
	ExitFailure     = 1 // failure / no state
	ExitUsage       = 2 // conflicting usage
	ExitPlatform    = 3 // platform unsupported
	ExitNoVMRuntime = 4 // VM runtime not available (Hyper-V probe failed)
	ExitNotElevated = 5 // not elevated
)

// PlatformError is the exit-3 outcome when a hostos-marked verb (the
// Windows host-tooling axis, e.g. host diag/natfix) runs on a host OS
// that axis does not support. Callers append the current host OS.
var PlatformError = errors.New("this command requires the Windows host tooling")

// NoBackendError is the exit-3 outcome when the host OS has no asb
// VM-runtime backend at all (GuardPlatform's support matrix: the Windows
// Hyper-V backend and the Linux KVM/libvirt backend). Callers append the
// current host OS.
var NoBackendError = errors.New("no asb VM-runtime backend for this host; supported: windows, linux, darwin")

// SandboxIDRE is the id charset: [A-Za-z0-9._-]+, single segment.
var SandboxIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ReservedID is rejected as a sandbox id (secrets scope clash).
const ReservedID = "_global"

// windowsReservedDeviceNames are the DOS device names Windows cannot host as
// a path segment (SandboxDir("nul") misbehaves on the host).
// Case-insensitive, and reserved with ANY extension (nul.txt) — the stem is
// checked.
var windowsReservedDeviceNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

// isReservedWindowsDeviceName reports whether id is (or stems to, before any
// "." extension) a DOS device name.
func isReservedWindowsDeviceName(id string) bool {
	stem := strings.ToLower(id)
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	return windowsReservedDeviceNames[stem]
}

// ResolveID resolves the <id> positional: explicit
// positional wins; default = cwd basename; cannot-infer → error naming cwd;
// reserved + charset validation.
func ResolveID(explicit string) (string, error) {
	id := explicit
	if id == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("cannot infer sandbox id: %w", err)
		}
		base := filepath.Base(cwd)
		if base == "" || base == "." || base == string(filepath.Separator) {
			return "", fmt.Errorf("cannot infer sandbox id from cwd %q — pass the id explicitly", cwd)
		}
		id = base
	}
	if id == ReservedID {
		return "", fmt.Errorf("sandbox id %q is reserved", ReservedID)
	}
	if !SandboxIDRE.MatchString(id) {
		return "", fmt.Errorf("invalid sandbox id %q: must match [A-Za-z0-9._-]+", id)
	}
	// "." and ".." match the charset but resolve outside the sandbox dir
	// (path traversal into the state root; `vm delete .. --forget` would
	// remove the whole tree). Same rejection as workspace names.
	if id == "." || id == ".." {
		return "", fmt.Errorf("invalid sandbox id %q: must match [A-Za-z0-9._-]+", id)
	}
	// Windows DOS device names: the sandbox dir <stateRoot>/sandboxes/<id>
	// would be unusable on the host filesystem.
	if isReservedWindowsDeviceName(id) {
		return "", fmt.Errorf("invalid sandbox id %q: reserved Windows device name", id)
	}
	return id, nil
}

// ValidateConfigName validates a profile/agent definition name used as a
// single path segment under <stateRoot>/profiles|agents/: the
// SandboxIDRE charset, no "."/".." (path traversal out of the state root),
// and no Windows reserved device names (dir rules).
func ValidateConfigName(kind, name string) error {
	if name == "" {
		return fmt.Errorf("%s name is required", kind)
	}
	if !SandboxIDRE.MatchString(name) || name == "." || name == ".." {
		return fmt.Errorf("invalid %s name %q: must match [A-Za-z0-9._-]+", kind, name)
	}
	if isReservedWindowsDeviceName(name) {
		return fmt.Errorf("invalid %s name %q: reserved Windows device name", kind, name)
	}
	return nil
}

// ValidateWorkspaceName: [A-Za-z0-9._-]+, single segment, no "..".
func ValidateWorkspaceName(name string) error {
	if name == "" {
		return fmt.Errorf("workspace name is required (-w)")
	}
	if !SandboxIDRE.MatchString(name) || name == "." || name == ".." {
		return fmt.Errorf("invalid workspace name %q: must match [A-Za-z0-9._-]+", name)
	}
	return nil
}
