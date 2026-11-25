//go:build !unix && !windows

package app

import "os/exec"

func detachOAuthWorker(cmd *exec.Cmd) {}
