//go:build linux

// Launch options pinned with LITERALS for the Linux host: PATH ssh, the
// /dev/null known-hosts sink, and the ServerAliveInterval keepalive.
package app

import (
	"slices"
	"testing"
)

func TestSSHInteractiveOptsLinux(t *testing.T) {
	opts := SSHInteractiveOpts()
	want := []string{
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR",
		"-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=6",
	}
	if !slices.Equal(opts, want) {
		t.Errorf("SSHInteractiveOpts() = %v, want %v", opts, want)
	}
	if nullDevice() != "/dev/null" {
		t.Errorf("nullDevice() = %q, want /dev/null", nullDevice())
	}
	if ssh := findSSHExe(); ssh != "ssh" {
		t.Errorf("findSSHExe() = %q, want PATH ssh", ssh)
	}
}
