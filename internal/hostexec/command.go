// Package hostexec configures captured host commands for background execution.
package hostexec

import (
	"context"
	"os/exec"
)

// CommandContext creates a host command without a visible console window.
// Callers own its input, output, environment, and lifetime.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	HideWindow(cmd)
	return cmd
}
