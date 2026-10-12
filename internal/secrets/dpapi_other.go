//go:build !windows

package secrets

import "errors"

// protect/unprotect (non-Windows): DPAPI has no POSIX counterpart. The real
// at-rest crypto (age) arrives with the Linux plan — until then these refuse
// loudly instead of silently storing PLAINTEXT under a .bin extension.
// Empty-input parity with the Windows side is preserved (missing values ride
// as nil without touching the crypto).
var errNoPlatformCrypto = errors.New("secret-at-rest encryption requires a Windows host (DPAPI); Linux support arrives with the Linux plan")

func protect(plain []byte) ([]byte, error) {
	return nil, errNoPlatformCrypto
}

func unprotect(enc []byte) ([]byte, error) {
	if len(enc) == 0 {
		return nil, nil
	}
	return nil, errNoPlatformCrypto
}
