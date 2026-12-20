//go:build linux || darwin

package secrets

// protect/unprotect (Linux and macOS): age file encryption against the host
// identity keyfile (<stateRoot>/keys/age.key, 0600, generated at firstrun).
//
// Trust model: DPAPI binds ciphertext to the WINDOWS USER; the age
// keyfile binds it to whoever can READ the file — acceptable parity,
// documented; optional gnome-keyring/systemd-creds hardening later.
const cryptoName = "age"

func protect(keyPath string, plain []byte) ([]byte, error) {
	return ageEncrypt(keyPath, plain)
}

func unprotect(keyPath string, enc []byte) ([]byte, error) {
	return ageDecrypt(keyPath, enc)
}
