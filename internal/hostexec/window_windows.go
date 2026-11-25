//go:build windows

package hostexec

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// HideWindow suppresses console allocation for a captured child process.
func HideWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}
