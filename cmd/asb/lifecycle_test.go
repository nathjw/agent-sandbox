// Delete/resize lifecycle tests (§15): the delete --force gate sentinel
// distinction + the gateway-diag timeout unit (F-23 regression guards).
package main

import (
	"errors"
	"fmt"
	"testing"

	"asb/internal/state"
)

// F-23: resolveExistingID must return DISTINGUISHABLE error kinds — an
// invalid id (cli.ResolveID rejection) wraps errInvalidSandboxID and carries
// NO usable id; a valid id with no state wraps errNoSandboxState and carries
// the id (orphan cleanup may proceed under --force).
func TestResolveExistingIDSentinelKinds(t *testing.T) {
	env := testEnv(t)

	// invalid ids: traversal, reserved, charset — always errInvalidSandboxID,
	// never errNoSandboxState, never a usable id
	for _, id := range []string{"..", ".", "_global", "a/b", "sp ace"} {
		got, err := resolveExistingID(env, id)
		if got != "" {
			t.Errorf("resolveExistingID(%q) returned id %q, want \"\"", id, got)
		}
		if !errors.Is(err, errInvalidSandboxID) {
			t.Errorf("resolveExistingID(%q) err = %v, want errInvalidSandboxID wrap", id, err)
		}
		if errors.Is(err, errNoSandboxState) {
			t.Errorf("resolveExistingID(%q) err must NOT be the no-state kind", id)
		}
	}

	// valid id, no state: errNoSandboxState WITH the id (delete --force
	// proceeds to the §15 orphan path for a REAL id)
	got, err := resolveExistingID(env, "ghost")
	if got != "ghost" {
		t.Errorf("no-state id = %q, want ghost", got)
	}
	if !errors.Is(err, errNoSandboxState) {
		t.Errorf("no-state err = %v, want errNoSandboxState wrap", err)
	}
	if errors.Is(err, errInvalidSandboxID) {
		t.Errorf("no-state err must NOT be the invalid-id kind")
	}

	// valid id WITH state: no error
	if err := state.NewStore(env.SandboxDir("sbx")).Save(&state.State{SchemaVersion: state.SchemaVersion, ID: "sbx"}); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveExistingID(env, "sbx"); err != nil {
		t.Errorf("existing-state resolve failed: %v", err)
	}
}

// F-23: the delete gate matrix. --force tolerates ONLY the
// valid-id-but-no-state case; an invalid id hard-fails even with --force
// (proceeding would hand DeleteSandbox an id resolving to the state root).
func TestDeleteGateMatrix(t *testing.T) {
	invalid := fmt.Errorf("%w: bad", errInvalidSandboxID)
	noState := fmt.Errorf("%w 'ghost'", errNoSandboxState)
	other := errors.New("unrelated failure")
	cases := []struct {
		name  string
		err   error
		force bool
		want  bool
	}{
		{"no error no force", nil, false, false},
		{"no error force", nil, true, false},
		{"no-state no force blocks", noState, false, true},
		{"no-state force ALLOWS (orphan path)", noState, true, false},
		{"invalid id force still blocks", invalid, true, true},
		{"invalid id no force blocks", invalid, false, true},
		{"unrelated error force blocks", other, true, true},
	}
	for _, tc := range cases {
		if got := deleteBlocked(tc.err, tc.force); got != tc.want {
			t.Errorf("%s: deleteBlocked = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The gateway-diag timeout is SECONDS (GuestAdapter.ExecCaptured multiplies
// by time.Second): the old 120_000_000_000 literal produced a ~380-year
// timeout — an effectively unbounded hang.
func TestGatewayDiagTimeoutIsSeconds(t *testing.T) {
	if gatewayDiagTimeoutSecs != 120 {
		t.Errorf("gatewayDiagTimeoutSecs = %d, want 120 (unit is seconds, not ns)", gatewayDiagTimeoutSecs)
	}
	if gatewayDiagTimeoutSecs > 1<<20 {
		t.Errorf("gatewayDiagTimeoutSecs = %d: implausibly large for a seconds unit", gatewayDiagTimeoutSecs)
	}
}
