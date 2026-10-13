//go:build windows

// Windows-side pins: the DPAPI mechanism name (the store's error-wrap text)
// and the empty-value convention.
package secrets

import (
	"testing"
)

func TestDPAPIMechanismName(t *testing.T) {
	if cryptoName != "dpapi" {
		t.Errorf("cryptoName = %q, want dpapi (error-wrap text regression)", cryptoName)
	}
}

// Empty input rides as nil (&plain[0] on an empty DataBlob would panic) —
// an explicit convention, matching unprotect and the age engine.
func TestDPAPIEmptyValueRidesAsNil(t *testing.T) {
	enc, err := protect("ignored-by-dpapi", nil)
	if err != nil || enc != nil {
		t.Errorf("protect(nil) = %v, %v; want nil, nil", enc, err)
	}
	plain, err := unprotect("ignored-by-dpapi", nil)
	if err != nil || plain != nil {
		t.Errorf("unprotect(nil) = %v, %v; want nil, nil", plain, err)
	}
}
