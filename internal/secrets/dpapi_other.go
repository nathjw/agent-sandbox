//go:build !windows && !linux && !darwin

package secrets

import "errors"

// protect/unprotect (exotic GOOS): the two real backends are Windows DPAPI
// and the Linux age keyfile. Anything else refuses LOUDLY instead of
// silently storing PLAINTEXT under a .bin extension. Empty-input parity with
// the Windows side is preserved (missing values ride as nil without touching
// the crypto).
const cryptoName = "secret-at-rest"

var errNoPlatformCrypto = errors.New("value encryption requires a Windows (DPAPI) or Linux or macOS (age) host; this platform has no at-rest crypto")

func protect(_ string, plain []byte) ([]byte, error) {
	return nil, errNoPlatformCrypto
}

func unprotect(_ string, enc []byte) ([]byte, error) {
	if len(enc) == 0 {
		return nil, nil
	}
	return nil, errNoPlatformCrypto
}
