//go:build windows

package app

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func detachOAuthWorker(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS, HideWindow: true}
}

func sameOAuthWorkerDirectory(a, b string) bool { return strings.EqualFold(a, b) }

func stopLegacyOAuthWorker(ctx context.Context, env *Env, status OAuthWorkerStatus) error {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(status.PID))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	name := make([]uint16, 32768)
	size := uint32(len(name))
	if err := windows.QueryFullProcessImageName(h, 0, &name[0], &size); err != nil {
		return err
	}
	if !isOAuthWorkerExecutable(env.StateRoot, windows.UTF16ToString(name[:size])) {
		return fmt.Errorf("process %d is not this state's OAuth worker", status.PID)
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return err
	}
	if status.Heartbeat.IsZero() || time.Unix(0, created.Nanoseconds()).After(status.Heartbeat) {
		return fmt.Errorf("OAuth worker PID %d belongs to a newer process", status.PID)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Detached legacy workers have no console control channel. The caller
	// holds the credential lock, so termination cannot interrupt rotation.
	if err := windows.TerminateProcess(h, 0); err != nil {
		return err
	}
	for {
		result, err := windows.WaitForSingleObject(h, 100)
		if err != nil {
			return err
		}
		if result == windows.WAIT_OBJECT_0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}
