//go:build !windows

package secrets

import "errors"

// protect/unprotect (non-Windows): the product is Windows-only; unit tests on
// other platforms get a pass-through so the store logic stays testable.
func protect(plain []byte) ([]byte, error) {
	return append([]byte(nil), plain...), nil
}

func unprotect(enc []byte) ([]byte, error) {
	return append([]byte(nil), enc...), nil
}

var _ = errors.New
