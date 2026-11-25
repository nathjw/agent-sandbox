//go:build !windows

package hostexec

import "os/exec"

// HideWindow is unnecessary on hosts without Windows console allocation.
func HideWindow(cmd *exec.Cmd) {}
