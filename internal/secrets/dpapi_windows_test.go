//go:build windows

// Windows-side pins: the DPAPI mechanism name (the store's error-wrap text is
// byte-identical to the pre-Linux wording) and the empty-value convention.
package secrets

import (
	"testing"
)

func TestDPAPIMechanismName(t *testing.T) {
	if cryptoName != "dpapi" {
		t.Errorf("cryptoName = %q, want dpapi (error-wrap text regression)", cryptoName)
	}
}

// The pre-existing empty-input panic (&plain[0] on an empty DataBlob) is now
// an explicit ride-as-nil, matching unprotect and the age engine.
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
