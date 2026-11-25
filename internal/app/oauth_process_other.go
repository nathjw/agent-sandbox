//go:build !unix && !windows

package app

import (
	"os/exec"
)

func detachOAuthWorker(cmd *exec.Cmd) {}

func sameOAuthWorkerDirectory(a, b string) bool { return a == b }
