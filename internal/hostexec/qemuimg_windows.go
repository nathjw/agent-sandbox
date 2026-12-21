package hostexec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
)

// QEMUImg honors PATH first. The Windows installer can put QEMU under
// Program Files without adding it to the desktop's inherited PATH.
func QEMUImg() (string, error) {
	if exe, err := exec.LookPath("qemu-img"); err == nil {
		return exe, nil
	}
	for _, name := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		root := os.Getenv(name)
		if !filepath.IsAbs(root) {
			continue
		}
		exe := filepath.Join(root, "qemu", "qemu-img.exe")
		if info, err := os.Stat(exe); err == nil && info.Mode().IsRegular() {
			return exe, nil
		}
	}
	return "", errors.New("qemu-img.exe was not found on PATH or in the QEMU folder under Program Files. Install QEMU with 'winget install SoftwareFreedomConservancy.QEMU' or add the folder containing qemu-img.exe to PATH and restart Agent Sandbox or your terminal")
}
