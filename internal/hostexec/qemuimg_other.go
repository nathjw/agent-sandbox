//go:build !windows

package hostexec

import "os/exec"

// QEMUImg finds the host's disk image converter.
func QEMUImg() (string, error) {
	return exec.LookPath("qemu-img")
}
