// Interactive launch ssh-path pins (§6 row: PATH `ssh` on Linux,
// null known-hosts file, ServerAliveInterval 30 — the stateful-ACL keepalive
// that now serves nwfilter conntrack entries). GOOS-aware here; exact argv
// literals pinned per-GOOS in launch_linux_test.go.
package app

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// SSHInteractiveOpts carries every §6 option, pairwise (-o, value).
func TestSSHInteractiveOpts(t *testing.T) {
	opts := SSHInteractiveOpts()
	want := []string{
		"StrictHostKeyChecking=no",
		"UserKnownHostsFile=" + nullDevice(),
		"LogLevel=ERROR",
		"ServerAliveInterval=30",
		"ServerAliveCountMax=6",
	}
	for _, w := range want {
		if !slices.Contains(opts, w) {
			t.Errorf("ssh opts missing %q: %v", w, opts)
		}
	}
	for i := 0; i+1 < len(opts); i += 2 {
		if opts[i] != "-o" {
			t.Errorf("opts[%d] = %q, want -o (pairwise shape)", i, opts[i])
		}
	}
	if len(opts)%2 != 0 {
		t.Errorf("opts not pairwise: %v", opts)
	}
}

func TestNullDevice(t *testing.T) {
	// Windows behavior is byte-identical to the pre-P3 literal "NUL".
	if runtime.GOOS == "windows" {
		if nullDevice() != "NUL" {
			t.Errorf("nullDevice() = %q, want NUL", nullDevice())
		}
		return
	}
	if nullDevice() != "/dev/null" {
		t.Errorf("nullDevice() = %q, want /dev/null", nullDevice())
	}
}

func TestFindSSHExe(t *testing.T) {
	ssh := findSSHExe()
	if runtime.GOOS != "windows" {
		// §6: plain PATH ssh — exec reports the missing binary if absent.
		if ssh != "ssh" {
			t.Errorf("findSSHExe() = %q, want the PATH literal \"ssh\"", ssh)
		}
		return
	}
	if base := filepath.Base(ssh); base != "ssh.exe" && base != "ssh" {
		t.Errorf("findSSHExe() = %q, want an ssh binary", ssh)
	}
	if !strings.Contains(strings.ToLower(ssh), "ssh") {
		t.Errorf("findSSHExe() = %q is not ssh", ssh)
	}
}
