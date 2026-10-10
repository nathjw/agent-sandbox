// Package smbmount: SMB drive mapping via Win32 MPR (ASB-SPEC §16).
// WNetUseConnectionW / WNetCancelConnection2W from mpr.dll — NOT
// New-SmbMapping (CIM-managed; Explorer doesn't enumerate it) and not a
// `net use` subprocess. Non-persistent; Explorer picks it up via MPR.
package smbmount

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// NETRESOURCE for a disk connection (dwType=RESOURCETYPE_DISK).
type netresource struct {
	Scope       uint32
	Type        uint32
	DisplayType uint32
	Usage       uint32
	LocalName   *uint16
	RemoteName  *uint16
	Provider    *uint16
}

const (
	resourcetypeDisk = 1
	// CONNECT_UPDATE_PROFILE is intentionally NOT set (non-persistent, §16).
	connectInteractive = 0
)

var (
	modmpr                       = windows.NewLazySystemDLL("mpr.dll")
	procWNetUseConnectionW       = modmpr.NewProc("WNetUseConnectionW")
	procWNetAddConnection2W      = modmpr.NewProc("WNetAddConnection2W")
	procWNetCancelConn2W         = modmpr.NewProc("WNetCancelConnection2W")
	procWNetGetLastErrorW        = modmpr.NewProc("WNetGetLastErrorW")
)

// Map connects \\host\share → drive letter with user + password.
// Returns the drive letter actually used (when lpLocalName was empty, MPR
// picks one; errors carry the Win32/MPR code).
func Map(unc, drive, user, password string) (string, error) {
	local, err := windows.UTF16PtrFromString(drive)
	if err != nil {
		return "", err
	}
	remote, err := windows.UTF16PtrFromString(unc)
	if err != nil {
		return "", err
	}
	userPtr, err := windows.UTF16PtrFromString(user)
	if err != nil {
		return "", err
	}
	pwPtr, err := windows.UTF16PtrFromString(password)
	if err != nil {
		return "", err
	}
	nr := netresource{
		Type:       resourcetypeDisk,
		LocalName:  local,
		RemoteName: remote,
	}
	var bufSize uint32 = 1024
	buf := make([]uint16, bufSize)
	var outFlags uint32

	// WNetUseConnectionW(hwndOwner, lpResource, lpPassword, lpUserID, dwFlags,
	//                   lpAccessName, lpBufferSize, lpResult)
	ret, _, _ := procWNetUseConnectionW.Call(
		0,
		uintptr(unsafe.Pointer(&nr)),
		uintptr(unsafe.Pointer(pwPtr)),
		uintptr(unsafe.Pointer(userPtr)),
		uintptr(connectInteractive),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufSize)),
		uintptr(unsafe.Pointer(&outFlags)),
	)
	if ret != 0 {
		// WNetUseConnectionW can mis-handle explicit credentials on some
		// Windows builds (observed: 1326/86 with valid credentials that
		// `net use` and WNetAddConnection2W accept). Fall back to
		// WNetAddConnection2W before reporting failure (§16 host side).
		if ret == errLogonFailure || ret == errInvalidPass {
			ret2, _, _ := procWNetAddConnection2W.Call(
				uintptr(unsafe.Pointer(&nr)),
				uintptr(unsafe.Pointer(pwPtr)),
				uintptr(unsafe.Pointer(userPtr)),
				uintptr(connectInteractive),
			)
			if ret2 == 0 {
				return windows.UTF16ToString(buf[:bufSize]), nil
			}
			ret = ret2
		}
		// A stale mapping on the target letter (e.g. a disconnected prior
		// mount) surfaces as ERROR_ALREADY_ASSIGNED (85). Disconnect the
		// letter and retry once so `mount` is self-healing (§16).
		if ret == errAlreadyAssignD && drive != "" {
			if Unmap(drive) == nil {
				ret, _, _ = procWNetUseConnectionW.Call(
					0,
					uintptr(unsafe.Pointer(&nr)),
					uintptr(unsafe.Pointer(pwPtr)),
					uintptr(unsafe.Pointer(userPtr)),
					uintptr(connectInteractive),
					uintptr(unsafe.Pointer(&buf[0])),
					uintptr(unsafe.Pointer(&bufSize)),
					uintptr(unsafe.Pointer(&outFlags)),
				)
				if ret == 0 {
					return windows.UTF16ToString(buf[:bufSize]), nil
				}
			}
		}
		return "", mprError(int(ret), unc)
	}
	return windows.UTF16ToString(buf[:bufSize]), nil
}
// Unmap disconnects a drive letter (fForce=true, §16).
func Unmap(drive string) error {
	name, err := windows.UTF16PtrFromString(drive)
	if err != nil {
		return err
	}
	ret, _, _ := procWNetCancelConn2W.Call(
		uintptr(unsafe.Pointer(name)),
		0, // dwFlags
		1, // fForce: true
	)
	if ret != 0 {
		return mprError(int(ret), drive)
	}
	return nil
}

// MPR error codes of interest (§16: 1219 → credential-conflict message).
const (
	errBadNetName     = 2250 // ERROR_NO_NET_OR_BAD_PATH
	errCredConflict   = 1219 // ERROR_SESSION_CREDENTIAL_CONFLICT
	errAlreadyMapped  = 1219 // same code surface for a conflicting drive
	errLogonFailure   = 1326 // ERROR_LOGON_FAILURE (bad user/password)
	errInvalidPass    = 86   // ERROR_INVALID_PASSWORD (LANMAN range)
	errAlreadyAssignD = 85   // ERROR_ALREADY_ASSIGNED (stale mapping on letter)
)

func mprError(code int, target string) error {
	var msg string
	switch code {
	case errCredConflict:
		msg = fmt.Sprintf("credentials conflict for %s - disconnect with 'net use \\\\%s /delete' and retry", target, hostOf(uncOf(target)))
	case errBadNetName, 53, 67, 121, 1231:
		// netpath/name-resolution family - transient candidates (§16 retry)
		msg = fmt.Sprintf("network path not found: %s (MPR error %d; is the sandbox running with smbd enabled?)", target, code)
	case errLogonFailure, errInvalidPass:
		msg = fmt.Sprintf("SMB authentication rejected for %s (MPR error %d) - mount re-applies the guest smbpasswd; delete stale credentials with 'net use \\\\%s /delete' and retry", target, code, hostOf(uncOf(target)))
	default:
		msg = fmt.Sprintf("SMB connect failed (MPR error %d)", code)
	}
	return &MPRError{Code: code, Target: target, Message: msg}
}

// MPRError carries the raw MPR/Win32 code so callers can classify failures
// (transient netpath blips vs definitive auth) without parsing strings.
type MPRError struct {
	Code    int
	Target  string
	Message string
}

func (e *MPRError) Error() string { return e.Message }

func hostOf(unc string) string {
	for i := 0; i < len(unc); i++ {
		if unc[i] == '\\' {
			continue
		}
		return unc[i:]
	}
	return unc
}

func uncOf(s string) string { return s }
