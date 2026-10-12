//go:build !windows

// Non-Windows counterparts for the Win32 MPR surface in mpr_windows.go.
// The SMB drive mount is a Windows host-OS feature (C10); these stubs exist
// so mount.go (the §16 flow) COMPILES on every GOOS and every call refuses
// with a clear error. MPRError/errBadNetName are mirrored so the
// errors.As/Is-based classification in mount.go (isTransientSMBError) keeps
// working unchanged.
package smbmount

import (
	"errors"
	"fmt"
)

// errMountUnsupported is every non-Windows entry point's verdict.
var errMountUnsupported = errors.New("SMB mount requires a Windows host (Win32 MPR is not available on this platform)")

// MPRError carries the raw MPR/Win32 code (mirrors mpr_windows.go so the
// type assertion in mount.go compiles everywhere). Never produced off
// Windows today — the stubs return errMountUnsupported instead.
type MPRError struct {
	Code    int
	Target  string
	Message string
}

func (e *MPRError) Error() string { return e.Message }

// errBadNetName mirrors mpr_windows.go's ERROR_NO_NET_OR_BAD_PATH (2250) so
// mount.go's transient-code check compiles unchanged.
const errBadNetName = 2250

// mprError mirrors mpr_windows.go's constructor (same contract: *MPRError
// carrying the raw code, with the code rendered into the message) so the
// errors.As classification contract holds — and is testable — on every GOOS.
func mprError(code int, target string) error {
	return &MPRError{
		Code:    code,
		Target:  target,
		Message: fmt.Sprintf("SMB failure for %s (MPR error %d)", target, code),
	}
}

// Map connects \\host\share → drive letter with user + password. Not
// supported off Windows.
func Map(unc, drive, user, password string) (string, error) {
	return "", errMountUnsupported
}

// Unmap disconnects a drive letter (fForce=true, §16). Not supported off
// Windows.
func Unmap(drive string) error {
	return UnmapFor("", drive)
}

// UnmapFor disconnects a drive plus (optionally) the deviceless connection
// to remote. Not supported off Windows.
func UnmapFor(remote, drive string) error { return errMountUnsupported }

// driveRemote asks MPR what a mapped letter points at. No mappings exist
// off Windows: report "not mapped" (error + empty, mirroring the windows
// WNetGetConnectionW failure shape for an unassigned letter).
func driveRemote(drive string) (string, error) {
	return "", fmt.Errorf("no mapping: %w", errMountUnsupported)
}

// ResolveDriveByRemote returns the local drive letter currently mapped to
// the given remote UNC. Empty — nothing is ever mapped off Windows.
func ResolveDriveByRemote(unc string) string { return "" }

// MappedOK probes whether an existing mapping is alive. False — nothing is
// ever mapped off Windows.
func MappedOK(drive string) bool { return false }
