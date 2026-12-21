//go:build !windows

package guest

// ProtectHostKey needs no additional ACL on systems that honor mode 0600.
func ProtectHostKey(path string) error { return nil }
