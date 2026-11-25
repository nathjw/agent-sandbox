//go:build unix

package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

func tryAcquireLock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open state lock %s: %w", path, err)
	}
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		return func() { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN); _ = f.Close() }, nil
	}
	_ = f.Close()
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EINTR) {
		return nil, nil
	}
	return nil, fmt.Errorf("flock state lock %s: %w", path, err)
}

// acquireLock (POSIX): flock(2) LOCK_EX on the lock file — the kernel owns
// the lock, so a killed holder releases automatically and no stale-file
// steal is ever needed. Same 30 s timeout / 100 ms poll budget as the
// Windows CreateFile loop (<path>.lock, exclusive).
func acquireLock(path string) (release func(), err error) {
	deadline := time.Now().Add(LockTimeout)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open state lock %s: %w", path, err)
		}
		flErr := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if flErr == nil {
			// NEVER delete the lock file on release — the Windows-side
			// rationale applies verbatim: a waiter racing the delete
			// opens a fresh inode and two holders result. Unlock + close
			// leaves the (empty) file in place for the next waiter.
			return func() {
				_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		// EWOULDBLOCK (held elsewhere) and EINTR (signal) are retryable;
		// anything else is fatal NOW with its real cause — the Windows side
		// fails fast on every non-contention CreateFile error too, and
		// spinning 30 s into ErrLockTimeout would mask e.g. a filesystem
		// without lock support.
		if !errors.Is(flErr, unix.EWOULDBLOCK) && !errors.Is(flErr, unix.EINTR) {
			_ = f.Close()
			return nil, fmt.Errorf("flock state lock %s: %w", path, flErr)
		}
		_ = f.Close()
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w (%s)", ErrLockTimeout, path)
		}
		time.Sleep(LockPollInterval)
	}
}
