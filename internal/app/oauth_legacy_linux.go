//go:build linux

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

func stopLegacyOAuthWorker(ctx context.Context, env *Env, status OAuthWorkerStatus) error {
	fd, err := unix.PidfdOpen(status.PID, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	proc := filepath.Join("/proc", strconv.Itoa(status.PID))
	exe, err := os.Readlink(filepath.Join(proc, "exe"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !isOAuthWorkerExecutable(env.StateRoot, exe) {
		return fmt.Errorf("process %d is not this state's OAuth worker", status.PID)
	}
	command, err := os.ReadFile(filepath.Join(proc, "cmdline"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	args := bytes.Split(bytes.TrimRight(command, "\x00"), []byte{0})
	if len(args) != 4 || string(args[1]) != "__oauth-worker" {
		return fmt.Errorf("process %d is not running the OAuth worker command", status.PID)
	}
	root := string(args[2])
	if !filepath.IsAbs(root) {
		cwd, err := os.Readlink(filepath.Join(proc, "cwd"))
		if err != nil {
			return err
		}
		root = filepath.Join(cwd, root)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	expected, err := filepath.Abs(env.StateRoot)
	if err != nil {
		return err
	}
	expected, err = filepath.EvalSymlinks(expected)
	if err != nil {
		return err
	}
	if root != expected {
		return fmt.Errorf("process %d belongs to another OAuth state root", status.PID)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The pidfd pins the verified process even if its numeric PID is reused.
	err = unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	return err
}
