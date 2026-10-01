//go:build !windows

package state

import "os"

// acquireLock (non-Windows): the product is Windows-only; unit tests still
// run on any OS, so fall back to an os-open exclusive-ish lock.
func acquireLock(path string) (release func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		// stale lock from a killed run: best-effort steal after timeout is
		// not needed for tests; surface as timeout
		return nil, ErrLockTimeout
	}
	return func() {
		_ = f.Close()
		_ = os.Remove(path)
	}, nil
}
