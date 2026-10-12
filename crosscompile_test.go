// Package asb (root): the P3 host-OS hard gate as an ordinary test.
//
// docs/plan-hypervisor-abstraction.md section P3 requires `GOOS=linux
// go build ./...` to stay green: the host-OS axis (C8/C10 — DPAPI secrets,
// SMB/MPR mount, elevation token, file lock, git plumbing, ssh discovery)
// is build-tagged, so every Windows-only service must carry a complete and
// honest non-windows counterpart. There is no CI config in this repo yet,
// so the gate lives where every dev machine already runs it: `go test ./...`
// (scripts/ci-crosscompile.ps1 is the standalone/CI entry point).
package asb

import (
	"os"
	"os/exec"
	"testing"
)

// TestCrossCompileLinuxBuild runs the real toolchain with GOOS=linux and
// asserts the whole module builds. Skipped under -short or when no `go`
// binary is on PATH; otherwise it runs on every host OS (linux→linux and
// darwin→linux builds are equally valid).
func TestCrossCompileLinuxBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: cross-compile gate skipped")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain on PATH")
	}

	cmd := exec.Command(goTool, "build", "./...")
	// GOOS/CGO_ENABLED last: a duplicate key's LAST occurrence wins, so a
	// stale GOOS — or an ambient CGO_ENABLED=1, which would demand a linux
	// C toolchain — cannot leak in from the invoking environment. The module
	// is pure Go, and CGO_ENABLED=0 is the standard cross-compile posture.
	// GOARCH stays the host default (amd64 vs arm64 is orthogonal to the
	// compile gate).
	cmd.Env = append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("GOOS=linux go build ./... failed:\n%s", string(out))
	}
}
