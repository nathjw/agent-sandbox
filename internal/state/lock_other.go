//go:build !windows && !unix

package state

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func tryAcquireLock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		return func() { _ = f.Close(); _ = os.Remove(path) }, nil
	}
	if os.IsExist(err) {
		return nil, nil
	}
	return nil, fmt.Errorf("open state lock %s: %w", path, err)
}

// acquireLock (generic fallback for GOOS values with neither Windows
// CreateFile semantics nor flock — js/wasip1, plan9): an O_EXCL create is
// the only exclusive primitive available. The Linux gate targets flock
// (lock_unix.go); this keeps the exotic builds honest rather than absent.
func acquireLock(path string) (release func(), err error) {
	deadline := time.Now().Add(LockTimeout)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			// Release = close + UNLINK. Unlike flock, here the O_EXCL file IS
			// the lock: without the unlink the next acquire spins EEXIST into
			// a guaranteed 30 s timeout and the store is bricked after one
			// operation. The unlink is safe (no delete-pending window like
			// the Windows side): a
			// waiter's create fails cleanly with EEXIST while the file
			// exists and succeeds the moment it doesn't — no fatal error and
			// no two-holder race, because O_EXCL lets exactly one creator
			// win. Known limit: a killed holder leaves the file behind and
			// every waiter times out (self-healing is
			// the flock platforms' job).
			return func() {
				_ = f.Close()
				_ = os.Remove(path)
			}, nil
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("open state lock %s: %w", path, err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w (%s)", ErrLockTimeout, path)
		}
		time.Sleep(LockPollInterval)
	}
}
