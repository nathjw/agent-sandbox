//go:build unix

package app

import (
	"os/exec"
	"syscall"
)

func detachOAuthWorker(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func sameOAuthWorkerDirectory(a, b string) bool { return a == b }
