//go:build windows

package state

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"time"
)

// acquireLock: <path>.lock opened with GENERIC_READ|WRITE and NO sharing
// (exclusive, §host-layout); poll 100 ms; timeout 30 s.
func acquireLock(path string) (release func(), err error) {
	deadline := time.Now().Add(LockTimeout)
	_ = os.MkdirAll(filepathDir(path), 0o755)
	for {
		h, e := windows.CreateFile(
			windows.StringToUTF16Ptr(path),
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			0, // no sharing = exclusive
			nil,
			windows.OPEN_ALWAYS,
			windows.FILE_ATTRIBUTE_NORMAL,
			0,
		)
		if e == nil {
			// NEVER delete the lock file on release (F-1: a waiter opening the
			// lock during the delete-pending window gets ERROR_ACCESS_DENIED,
			// which this loop treats as fatal — spurious "open state lock:
			// Access is denied"). The empty lock file stays; CreateFile opens
			// it for the next waiter.
			return func() {
				_ = windows.CloseHandle(h)
			}, nil
		}
		if e != windows.ERROR_SHARING_VIOLATION {
			return nil, fmt.Errorf("open state lock %s: %w", path, e)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w (%s)", ErrLockTimeout, path)
		}
		time.Sleep(LockPollInterval)
	}
}

func filepathDir(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '\\' || p[i] == '/' {
			return p[:i]
		}
	}
	return "."
}
