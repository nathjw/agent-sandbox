//go:build windows

package app

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// wellKnownHyperVAdmins is the Hyper-V Administrators group SID
// (S-1-5-32-578, §cli: elevated verbs accept "elevation OR membership of the
// Hyper-V Administrators group, probed at pre-flight"). Membership grants
// implicit Hyper-V access via the root\virtualization\v2 WMI namespace ACE —
// no elevated token required.
const wellKnownHyperVAdmins = "S-1-5-32-578"

// elevatedToken: OpenProcessToken + TokenElevation, OR membership of the
// Hyper-V Administrators group (§cli elevation matrix).
func elevatedToken() bool {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return false
	}
	defer token.Close()
	if token.IsElevated() {
		return true
	}
	return inHyperVAdmins(token)
}

// inHyperVAdmins reports group membership via CheckTokenMembership
// (canonical: handles deny-only SIDs and enabled/disabled state correctly).
func inHyperVAdmins(token windows.Token) bool {
	sid, err := windows.StringToSid(wellKnownHyperVAdmins)
	if err != nil {
		return false
	}
	var isMember int32
	// CheckTokenMembership(tokenHandle, sidToCheck, &isMember); a NULL token
	// handle checks the caller's effective token — we pass our own handle.
	// CheckTokenMembership(NULL, ...) checks the caller EFFECTIVE token (the
	// canonical usage; OpenCurrentProcessToken returns a pseudo-handle that is
	// NOT valid for this API).
	r1, _, _ := procCheckTokenMembership.Call(0, uintptr(unsafe.Pointer(sid)), uintptr(unsafe.Pointer(&isMember)))
	return r1 != 0 && isMember != 0
}

var (
	advapi32                 = windows.NewLazySystemDLL("advapi32.dll")
	procCheckTokenMembership = advapi32.NewProc("CheckTokenMembership")
)
