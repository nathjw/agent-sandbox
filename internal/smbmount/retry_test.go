package smbmount

import (
	"errors"
	"strings"
	"testing"
)

// isTransientSMBError must classify netpath/name blips as retryable and
// auth/param verdicts as definitive.
func TestIsTransientSMBError(t *testing.T) {
	transient := []int{2250, 53, 67, 121, 1231}
	for _, code := range transient {
		err := &MPRError{Code: code, Message: "x"}
		if !isTransientSMBError(err) {
			t.Errorf("code %d should be transient", code)
		}
	}
	definitive := []int{86, 1326, 85, 1219, 5}
	for _, code := range definitive {
		err := &MPRError{Code: code, Message: "x"}
		if isTransientSMBError(err) {
			t.Errorf("code %d should NOT be transient", code)
		}
	}
	// non-MPRError → not transient (auth errors from the 1326/86 path come
	// wrapped as MPRError; plain errors must not spin retries)
	if isTransientSMBError(errors.New("plain")) {
		t.Error("plain error must not classify as transient")
	}
}

// MPRError round-trips through errors.As (the classification contract).
func TestMPRErrorAsRoundTrip(t *testing.T) {
	err := mprError(67, `\\sandbox\data`)
	var me *MPRError
	if !errors.As(err, &me) {
		t.Fatalf("mprError(67) does not unwrap to *MPRError")
	}
	if me.Code != 67 {
		t.Errorf("Code = %d, want 67", me.Code)
	}
	if !strings.Contains(me.Message, "67") {
		t.Errorf("Message %q should mention the code", me.Message)
	}
}
