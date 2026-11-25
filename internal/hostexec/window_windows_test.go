//go:build windows

package hostexec

import (
	"context"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestHideWindowPreservesProcessAttributes(t *testing.T) {
	attrs := &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	cmd := &exec.Cmd{SysProcAttr: attrs}
	HideWindow(cmd)
	if cmd.SysProcAttr != attrs || !attrs.HideWindow || attrs.CreationFlags&windows.CREATE_NO_WINDOW == 0 || attrs.CreationFlags&windows.CREATE_NEW_PROCESS_GROUP == 0 {
		t.Fatalf("console suppression loses process attributes: %+v", cmd.SysProcAttr)
	}
}

func TestCapturedCommandWithoutConsole(t *testing.T) {
	cmd := CommandContext(context.Background(), "cmd.exe", "/d", "/c", "echo asb-background-command")
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatal("captured command allocates a console")
	}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "asb-background-command" {
		t.Fatalf("captured command: output=%q error=%v", out, err)
	}
}
