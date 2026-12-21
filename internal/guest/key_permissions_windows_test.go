package guest

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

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
		want := "D:P(A;;FA;;;" + user.User.Sid.String() + ")"
		if sd.String() != want {
			t.Fatalf("got %s, want %s", sd.String(), want)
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
