package guest

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestHostKeyWindowsPermissions(t *testing.T) {
	paths, err := EnsureHostKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	assertPrivate := func() {
		t.Helper()
		sd, err := windows.GetNamedSecurityInfo(paths.PrivateKey, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		flags, _, err := sd.Control()
		if err != nil || flags&windows.SE_DACL_PROTECTED == 0 {
			t.Fatalf("DACL allows inheritance: %s (%v)", sd.String(), err)
		}
		acl, _, err := sd.DACL()
		if err != nil || acl == nil || acl.AceCount != 1 {
			t.Fatalf("expected one access entry: %s (%v)", sd.String(), err)
		}
		var entry *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, 0, &entry); err != nil {
			t.Fatal(err)
		}
		// SidStart is the first word of the variable-length SID in the ACE.
		sid := (*windows.SID)(unsafe.Pointer(&entry.SidStart))
		if entry.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || entry.Header.AceFlags != 0 ||
			entry.Mask&windows.FILE_GENERIC_READ != windows.FILE_GENERIC_READ || !sid.Equals(user.User.Sid) {
			t.Fatalf("unexpected private key grant: %s", sd.String())
		}
	}
	assertPrivate()
	original, err := os.ReadFile(paths.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a legacy key with an additional group read grant.
	loose, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FR;;;BU)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := loose.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(paths.PrivateKey, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if err := ProtectHostKey(paths.PrivateKey); err != nil {
		t.Fatal(err)
	}
	assertPrivate()
	after, err := os.ReadFile(paths.PrivateKey)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatal("repair changed key material", err)
	}
	link := filepath.Join(filepath.Dir(paths.PrivateKey), "link")
	if err := os.Link(paths.PrivateKey, link); err != nil {
		t.Fatal(err)
	}
	if ProtectHostKey(link) == nil {
		t.Fatal("modified a hard-linked file")
	}
}
