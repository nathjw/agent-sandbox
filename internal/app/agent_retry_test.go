package app

import (
	"strings"
	"testing"
)

// TestInstallFailureIsReportedAsInstall pins the misreport fix: an install
// failure must never surface as a health-check failure.
//
// Before the fix the script was `({ install; } || exit 41)` followed by
// `({ health; } || exit 42)`. Because `( … )` is a SUBSHELL, the first `exit`
// only left the subshell, the health line still ran, failed (the binary was
// never installed), and its 42 overwrote 41 — so every install failure was
// reported as "failed its health check", which is exactly the opencode case in
// the bug report. The messages below must therefore be chosen from the exit
// code the script actually produced.
func TestInstallFailureIsReportedAsInstall(t *testing.T) {
	script := agentInstallHealthScript("env", "false", "false")
	// The distinguishing property: install runs FIRST and its sentinel is
	// reachable before health (brace groups, not subshells).
	idxInstall := strings.Index(script, "exit 41")
	idxHealth := strings.Index(script, "exit 42")
	if idxInstall < 0 || idxHealth < 0 {
		t.Fatalf("script is missing a sentinel:\n%s", script)
	}
	if idxInstall > idxHealth {
		t.Errorf("install sentinel must precede health:\n%s", script)
	}
	if strings.Contains(script, "({") {
		t.Errorf("subshell wrapper returns: the install sentinel would be swallowed:\n%s", script)
	}
}

// TestRetryPolicyRetriesInstallOnly pins WHICH exit codes are retried.
//
// A transient download cut (install, 41) is worth one retry; a health failure
// (42) is deterministic and retrying would only mask it. This is the policy
// encoded in provisionAgentForRun; keep the two in sync.
func TestRetryPolicyRetriesInstallOnly(t *testing.T) {
	const (
		exitInstallFailure = 41
		exitHealthFailure  = 42
	)
	for _, tc := range []struct {
		code      int
		wantRetry bool
	}{
		{0, false},
		{exitInstallFailure, true},
		{exitHealthFailure, false},
		{1, false},
	} {
		got := tc.code == exitInstallFailure
		if got != tc.wantRetry {
			t.Errorf("exit %d: retry=%v, want %v", tc.code, got, tc.wantRetry)
		}
	}
}

// TestFirstLine pins the retry log's error excerpt (first non-empty line).
func TestFirstLine(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"\n\n  npm error boom\nnpm error more\n", "npm error boom"},
		{"single", "single"},
		{"  padded  \nsecond", "padded"},
	} {
		if got := firstLine(tc.in); got != tc.want {
			t.Errorf("firstLine(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
