//go:build !darwin

package qemu

import "os/exec"

func detach(cmd *exec.Cmd) {}
