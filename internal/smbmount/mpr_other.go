//go:build !windows

package smbmount

// Map/Unmap (non-Windows): the product is Windows-only; unit tests get stubs.
func Map(unc, drive, user, password string) (string, error) {
	return "", windows_only
}

var windows_only = errUnsupported

var errUnsupported = errMountUnsupported{}

type errMountUnsupported struct{}

func (errMountUnsupported) Error() string { return "SMB mount requires Windows" }

func Unmap(drive string) error { return errUnsupported }
