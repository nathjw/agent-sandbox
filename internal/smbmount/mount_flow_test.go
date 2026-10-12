package smbmount

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// ---- fakes ----

type fakeGuest struct {
	execCalls int
	pushCalls int
}

func (f *fakeGuest) ExecRoot(ctx context.Context, body string, timeout time.Duration) (int, string, string, error) {
	f.execCalls++
	return 0, "", "", nil
}
func (f *fakeGuest) PushText(ctx context.Context, content []byte, finalPath, mode, owner string) error {
	f.pushCalls++
	return nil
}

type fakeStore struct{ pw map[string]string }

func (f *fakeStore) GetSMB(k string) (string, bool) { v, ok := f.pw[k]; return v, ok }
func (f *fakeStore) SetSMB(k, v string) error       { f.pw[k] = v; return nil }

func newTestFlow(guest *fakeGuest, store *fakeStore) *MountFlow {
	return &MountFlow{
		Guest:     guest,
		VMName:    "asb-sbx-x-aaa",
		SandboxIP: "10.42.2.10",
		DNSSuffix: ".mshome.net", // the provider-passed suffix (C7)
		Store:     store,
	}
}

// seam snapshot/restore
func withSeams(t *testing.T, mapFn func(unc, drive, user, pw string) (string, error), resolvable bool, resolve func(string) string, ok func(string) bool) {
	t.Helper()
	oldMap, oldRes, oldResolve, oldOK := mapFunc, nameResolvableFunc, ResolveDriveByRemoteFunc, MappedOKFunc
	oldWaits := retryWaits
	mapFunc = mapFn
	nameResolvableFunc = func(string) bool { return resolvable }
	ResolveDriveByRemoteFunc = resolve
	MappedOKFunc = ok
	retryWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond} // collapse sleeps: the COUNT is the contract
	t.Cleanup(func() {
		mapFunc, nameResolvableFunc, ResolveDriveByRemoteFunc, MappedOKFunc = oldMap, oldRes, oldResolve, oldOK
		retryWaits = oldWaits
	})
}

// ---- the 2026-10-10 mount-change contracts ----

// The DNS gate: an unresolvable name-UNC is SKIPPED (zero Map attempts on it)
// and the IP candidate still wins.
func TestMountSkipsUnresolvableName(t *testing.T) {
	withSeams(t,
		func(unc, drive, user, pw string) (string, error) {
			if strings.Contains(unc, "10.42.2.10") {
				return "Z:", nil
			}
			return "", &MPRError{Code: 67, Message: "netpath"}
		},
		false, // name does NOT resolve
		func(string) string { return "" },
		func(string) bool { return false },
	)
	f := newTestFlow(&fakeGuest{}, &fakeStore{pw: map[string]string{"__smb": strings.Repeat("x", 24)}})
	used, kind, err := f.Mount(context.Background())
	if err != nil {
		t.Fatalf("Mount: %v", err)
	}
	if used != "Z:" || kind != "ip" {
		t.Errorf("used=%q kind=%q, want Z:/ip", used, kind)
	}
}

// The retry budget: transient failures get 4 attempts per candidate
// (initial + 3 waits) before moving to the next candidate.
func TestMountRetryBudget(t *testing.T) {
	nameAttempts, ipAttempts := 0, 0
	withSeams(t,
		func(unc, drive, user, pw string) (string, error) {
			if strings.Contains(unc, "mshome") {
				nameAttempts++
			} else {
				ipAttempts++
				return "Y:", nil
			}
			return "", &MPRError{Code: 67, Message: "netpath"}
		},
		true, // name resolves (so it IS retried)
		func(string) string { return "" },
		func(string) bool { return false },
	)
	f := newTestFlow(&fakeGuest{}, &fakeStore{pw: map[string]string{"__smb": strings.Repeat("x", 24)}})
	f.Status = func(string, ...any) {} // silence status lines
	used, kind, err := f.Mount(context.Background())
	if err != nil {
		t.Fatalf("Mount: %v", err)
	}
	if nameAttempts != 4 {
		t.Errorf("name attempts = %d, want 4 (initial + 3 waits)", nameAttempts)
	}
	if ipAttempts != 1 {
		t.Errorf("ip attempts = %d, want 1 (first-try success)", ipAttempts)
	}
	if used != "Y:" || kind != "ip" {
		t.Errorf("used=%q kind=%q", used, kind)
	}
}

// All candidates failing transiently → the last error surfaces.
func TestMountAllFail(t *testing.T) {
	withSeams(t,
		func(unc, drive, user, pw string) (string, error) {
			return "", &MPRError{Code: 67, Message: "netpath gone"}
		},
		true,
		func(string) string { return "" },
		func(string) bool { return false },
	)
	f := newTestFlow(&fakeGuest{}, &fakeStore{pw: map[string]string{"__smb": strings.Repeat("x", 24)}})
	f.Status = func(string, ...any) {}
	_, _, err := f.Mount(context.Background())
	if err == nil {
		t.Fatal("expected error after all candidates exhausted")
	}
	var me *MPRError
	if !errors.As(err, &me) {
		t.Errorf("error should be MPRError, got %T: %v", err, err)
	}
}

// DEFINITIVE auth failures do NOT burn retries: a 1326 on the name candidate
// moves straight to the IP candidate.
func TestMountDefinitiveFailureNoRetry(t *testing.T) {
	nameAttempts := 0
	withSeams(t,
		func(unc, drive, user, pw string) (string, error) {
			if strings.Contains(unc, "mshome") {
				nameAttempts++
			}
			return "", &MPRError{Code: 1326, Message: "logon failed"}
		},
		true,
		func(string) string { return "" },
		func(string) bool { return false },
	)
	f := newTestFlow(&fakeGuest{}, &fakeStore{pw: map[string]string{"__smb": strings.Repeat("x", 24)}})
	f.Status = func(string, ...any) {}
	_, _, _ = f.Mount(context.Background())
	if nameAttempts != 1 {
		t.Errorf("name attempts = %d, want 1 (1326 is definitive - no retry)", nameAttempts)
	}
}

// Idempotency: an ALIVE existing mapping short-circuits before any guest
// work (zero exec/push dials) and returns the existing letter.
func TestMountIdempotentFastPath(t *testing.T) {
	guest := &fakeGuest{}
	withSeams(t,
		func(unc, drive, user, pw string) (string, error) {
			return "", fmt.Errorf("Map must not be called on the fast path")
		},
		true,
		func(unc string) string {
			if strings.Contains(unc, "mshome") {
				return "Z:"
			}
			return ""
		},
		func(string) bool { return true }, // mapping is alive
	)
	f := newTestFlow(guest, &fakeStore{pw: map[string]string{"__smb": strings.Repeat("x", 24)}})
	used, kind, err := f.Mount(context.Background())
	if err != nil {
		t.Fatalf("Mount: %v", err)
	}
	if used != "Z:" || kind != "name" {
		t.Errorf("used=%q kind=%q, want Z:/name", used, kind)
	}
	if guest.execCalls != 0 || guest.pushCalls != 0 {
		t.Errorf("fast path must skip guest work: exec=%d push=%d", guest.execCalls, guest.pushCalls)
	}
}

// A STALE mapping (exists but not alive) is disconnected and remounted.
func TestMountStaleMappingReconnects(t *testing.T) {
	guest := &fakeGuest{}
	mapCalled := false
	withSeams(t,
		func(unc, drive, user, pw string) (string, error) {
			mapCalled = true
			return "Z:", nil
		},
		true,
		func(unc string) string {
			if strings.Contains(unc, "mshome") {
				return "Z:"
			}
			return ""
		},
		func(string) bool { return false }, // stale: lists but does not serve
	)
	f := newTestFlow(guest, &fakeStore{pw: map[string]string{"__smb": strings.Repeat("x", 24)}})
	used, kind, err := f.Mount(context.Background())
	if err != nil {
		t.Fatalf("Mount: %v", err)
	}
	if !mapCalled {
		t.Error("stale mapping must be remounted (Map called)")
	}
	if used != "Z:" || kind != "name" {
		t.Errorf("used=%q kind=%q", used, kind)
	}
}
