//go:build windows

package secrets

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// DPAPI CurrentUser protection over the secret bytes (§secrets:
// CryptProtectData via golang.org/x/sys/windows; encrypted at rest —
// the .bin file is never plaintext).
func protect(plain []byte) ([]byte, error) {
	in := &windows.DataBlob{Size: uint32(len(plain)), Data: &plain[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafePointer(out.Data)))
	b := make([]byte, out.Size)
	copy(b, unsafeSlice(out.Data, out.Size))
	return b, nil
}

func unprotect(enc []byte) ([]byte, error) {
	if len(enc) == 0 {
		return nil, nil
	}
	in := &windows.DataBlob{Size: uint32(len(enc)), Data: &enc[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafePointer(out.Data)))
	b := make([]byte, out.Size)
	copy(b, unsafeSlice(out.Data, out.Size))
	return b, nil
}

// unsafeSlice / unsafePointer keep the unsafe import scoped here.
func unsafeSlice(p *byte, n uint32) []byte { return unsafe.Slice(p, int(n)) }
func unsafePointer(p *byte) unsafe.Pointer { return unsafe.Pointer(p) }
