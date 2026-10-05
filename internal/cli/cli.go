// Package cli: exit codes, id resolution, console UX, version (ASB-SPEC §cli,
// §constants, §first-run-and-outputs).
package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// Exit codes (§constants).
const (
	ExitOK          = 0 // success
	ExitFailure     = 1 // failure / no state
	ExitUsage       = 2 // conflicting usage
	ExitPlatform    = 3 // platform unsupported
	ExitNoVMRuntime = 4 // VM runtime not available (Hyper-V probe failed)
	ExitNotElevated = 5 // not elevated
)

// PlatformError is the exit-3 guard outcome (§overview: every verb exits
// early on non-Windows hosts).
var PlatformError = errors.New("asb runs on Windows 11 + Hyper-V only")

// SandboxIDRE is the id charset: [A-Za-z0-9._-]+, single segment (§host-layout).
var SandboxIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ReservedID is rejected as a sandbox id (secrets scope clash, §host-layout).
const ReservedID = "_global"

// ResolveID resolves the <id> positional (§cli id resolution): explicit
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
	return id, nil
}

// ValidateWorkspaceName: [A-Za-z0-9._-]+, single segment, no ".." (§repo-sync).
func ValidateWorkspaceName(name string) error {
	if name == "" {
		return fmt.Errorf("workspace name is required (-w)")
	}
	if !SandboxIDRE.MatchString(name) || name == "." || name == ".." {
		return fmt.Errorf("invalid workspace name %q: must match [A-Za-z0-9._-]+", name)
	}
	return nil
}
