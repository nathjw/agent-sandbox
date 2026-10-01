package sync

import (
	"strings"
	"testing"
)

// ParseMetadataBlock (§12 metadata contract). Marker line then KEY=VALUE lines.
func TestParseMetadataBlockBasic(t *testing.T) {
	got := ParseMetadataBlock(strings.Join([]string{
		"ASB_SYNC_METADATA",
		"is_git_repo=true",
		"is_dirty=false",
		"origin=git@github.com:me/repo.git",
		"head=abc123",
		"branch=main",
		"",
	}, "\n"))
	if !got.IsGitRepo() {
		t.Error("is_git_repo=true must parse true")
	}
	if got.IsDirty() {
		t.Error("is_dirty=false must parse false")
	}
	if got.Origin() != "git@github.com:me/repo.git" {
		t.Errorf("origin = %q", got.Origin())
	}
	if got.Head() != "abc123" {
		t.Errorf("head = %q", got.Head())
	}
	if got.Branch() != "main" {
		t.Errorf("branch = %q", got.Branch())
	}
}

// Lines before the marker are ignored (log noise) — the block is found
// wherever the marker sits.
func TestParseMetadataBlockMarkerPosition(t *testing.T) {
	stdout := strings.Join([]string{
		"some pre-existing log noise",
		"warning: something or other",
		"key=value noise without marker",
		"ASB_SYNC_METADATA",
		"is_git_repo=true",
		"head=deadbeef",
	}, "\n")
	got := ParseMetadataBlock(stdout)
	if !got.IsGitRepo() || got.Head() != "deadbeef" {
		t.Errorf("noise before marker must be skipped: %+v", got)
	}
	if got.Branch() != "" || got.Origin() != "" {
		t.Errorf("keys absent after marker must read zero: %+v", got)
	}
}

// Missing marker = fail-closed is_git_repo=false (§12: a totally broken exec
// maps to "not a repo"; the push refuses).
func TestParseMetadataBlockMissingMarker(t *testing.T) {
	for _, name := range []string{"empty", "noise only", "not a repo emission"} {
		var out string
		switch name {
		case "empty":
			out = ""
		case "noise only":
			out = "random line\nanother line\n"
		case "not a repo emission":
			out = "ASB_NOPE\nis_git_repo=false\n"
		}
		got := ParseMetadataBlock(out)
		if got.IsGitRepo() {
			t.Errorf("%s: missing marker must fail closed is_git_repo=false", name)
		}
		if got["is_git_repo"] != "false" {
			t.Errorf("%s: want explicit is_git_repo=false, got %+v", name, got)
		}
	}
}

// The script's own "not a repo" emission (marker + is_git_repo=false only).
func TestParseMetadataBlockNotARepo(t *testing.T) {
	got := ParseMetadataBlock("ASB_SYNC_METADATA\nis_git_repo=false\n")
	if got.IsGitRepo() {
		t.Error("emitted is_git_repo=false must parse false")
	}
	if got.Head() != "" || got.Branch() != "" || got.Origin() != "" {
		t.Errorf("absent keys must default zero: %+v", got)
	}
}

// Partial keys → defaults; values may be empty (origin= with no remote;
// empty VALUE is valid and parses as "").
func TestParseMetadataBlockPartialKeysAndEmptyValues(t *testing.T) {
	got := ParseMetadataBlock(strings.Join([]string{
		"ASB_SYNC_METADATA",
		"is_git_repo=true",
		"origin=",
		"head=",
	}, "\n"))
	if !got.IsGitRepo() {
		t.Error("is_git_repo=true must parse true")
	}
	if got.Origin() != "" || got.Head() != "" {
		t.Errorf("empty values must parse as \"\": %+v", got)
	}
	if got.Branch() != "" || got.IsDirty() {
		t.Errorf("missing keys must default zero: %+v", got)
	}
}

// Parse stops at the first non KEY=VALUE line — trailing noise after the
// block is not absorbed.
func TestParseMetadataBlockStopsAtNonPair(t *testing.T) {
	got := ParseMetadataBlock(strings.Join([]string{
		"ASB_SYNC_METADATA",
		"is_git_repo=true",
		"head=abc",
		"fatal: something went wrong",
		"branch=should-not-parse",
	}, "\n"))
	if got.Head() != "abc" {
		t.Errorf("head = %q", got.Head())
	}
	if _, ok := got["branch"]; ok {
		t.Errorf("line after the block must not be absorbed: %+v", got)
	}
}

// inspect-repo.sh and export-repo-bundle.sh carry CRLF on Windows test
// harnesses; \r must not pollute values.
func TestParseMetadataBlockCRLF(t *testing.T) {
	got := ParseMetadataBlock("ASB_SYNC_METADATA\r\nis_git_repo=true\r\nbranch=main\r\n")
	if got.Branch() != "main" || !got.IsGitRepo() {
		t.Errorf("CRLF block: %+v", got)
	}
}

// Export block (export-repo-bundle.sh): extra keys surface via the raw map.
func TestParseMetadataBlockExportBlock(t *testing.T) {
	got := ParseMetadataBlock(strings.Join([]string{
		"ASB_SYNC_METADATA",
		"branch=main",
		"head=abc",
		"snapshot=def",
		"origin=",
		"repo=myrepo",
		"bundle=/tmp/asb-sync.bundle",
	}, "\n"))
	if got["snapshot"] != "def" || got["repo"] != "myrepo" || got["bundle"] != "/tmp/asb-sync.bundle" {
		t.Errorf("export keys missing: %+v", got)
	}
	if got.Head() != "abc" || got.Branch() != "main" {
		t.Errorf("shared keys: %+v", got)
	}
}

// ShouldThin: a peer HEAD → thin (prerequisite) bundle; none → complete.
func TestShouldThin(t *testing.T) {
	if !ShouldThin("abc123") {
		t.Error("peerHead supplied → thin bundle")
	}
	if ShouldThin("") {
		t.Error("empty peerHead → complete bundle")
	}
}

// ---- EvaluateGates (§12 steps 3–6) ----

// helpers
var (
	srcClean = Metadata{"is_git_repo": "true", "is_dirty": "false", "origin": "o", "head": "h1", "branch": "main"}
	srcWIP   = Metadata{"is_git_repo": "true", "is_dirty": "true", "origin": "o", "head": "h1", "branch": "main"}
	dstClean = Metadata{"is_git_repo": "true", "is_dirty": "false", "origin": "o", "head": "h1", "branch": "main"}
	dstDirty = Metadata{"is_git_repo": "true", "is_dirty": "true", "origin": "o", "head": "h1", "branch": "main"}
	// dstDiverged: dst has commits src lacks → necessarily a different dst HEAD.
	dstDiverged = Metadata{"is_git_repo": "true", "is_dirty": "false", "origin": "o", "head": "h2", "branch": "main"}
)

// The full gate matrix: each refusal condition × {no flag, --force, --full}.
func TestEvaluateGatesMatrix(t *testing.T) {
	cases := []struct {
		name        string
		src         Metadata
		dst         Metadata
		dstDirty    bool
		dstDiverged bool
		originMis   bool
		force       bool
		full        bool
		wantAllow   bool
		wantInSync  bool
		wantReason  string // substring match; "" when allow
	}{
		// Clean identical sides, no flags.
		{"clean in sync no flags", srcClean, dstClean, false, false, false, false, false, true, true, "already in sync"},
		// Dirty destination refused without force; allowed under --force; --full implies.
		{"dirty dst refused", srcClean, dstDirty, true, false, false, false, false, false, false, "dirty"},
		{"dirty dst force", srcClean, dstDirty, true, false, false, true, false, true, false, ""},
		{"dirty dst full implies force", srcClean, dstDirty, true, false, false, false, true, true, false, ""},
		// Divergence (dst has commits src lacks → necessarily a different dst HEAD).
		// Divergence refused without force.
		{"diverged refused", srcClean, dstDiverged, false, true, false, false, false, false, false, "diverged"},
		{"diverged force", srcClean, dstDiverged, false, true, false, true, false, true, false, ""},
		{"diverged full implies force", srcClean, dstDiverged, false, true, false, false, true, true, false, ""},
		// Origin mismatch refused without force. Under --force the §12 step 4
		// in-sync definition (branch+head+WIP+clean only) still fires: two
		// clones of the same repo at the same commit with different remotes
		// no-op as "already in sync" even on a fork URL — spec-literal.
		{"origin mismatch refused", srcClean, dstClean, false, false, true, false, false, false, false, "origin"},
		{"origin mismatch force", srcClean, dstClean, false, false, true, true, false, true, true, "already in sync"},
		{"origin mismatch full implies force", srcClean, dstClean, false, false, true, false, true, true, false, ""},
		// All three gates at once, refused; one reason (first per spec order).
		{"all gates refused", srcClean, dstDirty, true, true, true, false, false, false, false, "dirty"},
		{"all gates force", srcClean, dstDirty, true, true, true, true, false, true, false, ""},
		// Source WIP (the thing being synced) is NOT a gate: sides differ only by
		// source dirtiness → proceeds (dirty source, clean dst, same head).
		{"source WIP not a gate", srcWIP, dstClean, false, false, false, false, false, true, false, ""},
		{"source WIP force", srcWIP, dstClean, false, false, false, true, false, true, false, ""},
		// Full bypasses the already-in-sync no-op: identical clean sides must still transfer.
		{"full bypasses in-sync", srcClean, dstClean, false, false, false, false, true, true, false, ""},
		// Force does NOT bypass in-sync (fires under --force too).
		{"force keeps in-sync", srcClean, dstClean, false, false, false, true, false, true, true, "already in sync"},
		// Out-of-sync baseline: different branch, nothing gated → proceed.
		{"out of sync proceeds", srcClean,
			Metadata{"is_git_repo": "true", "is_dirty": "false", "origin": "o", "head": "h2", "branch": "dev"},
			false, false, false, false, false, true, false, ""},
	}
	for _, tc := range cases {
		allow, inSync, reason := EvaluateGates(tc.src, tc.dst, tc.dstDirty, tc.dstDiverged, tc.originMis, tc.force, tc.full)
		if allow != tc.wantAllow {
			t.Errorf("%s: allow = %v, want %v (reason %q)", tc.name, allow, tc.wantAllow, reason)
		}
		if inSync != tc.wantInSync {
			t.Errorf("%s: inSync = %v, want %v", tc.name, inSync, tc.wantInSync)
		}
		if tc.wantReason == "" {
			if reason != "" {
				t.Errorf("%s: reason = %q, want \"\"", tc.name, reason)
			}
		} else if !strings.Contains(reason, tc.wantReason) {
			t.Errorf("%s: reason = %q, want substring %q", tc.name, reason, tc.wantReason)
		}
		if !tc.wantAllow && !strings.Contains(reason, "--force") {
			t.Errorf("%s: refusal must hint --force: %q", tc.name, reason)
		}
	}
}

// Reason naming: each refusal must NAME its gate so the CLI message is clear.
func TestEvaluateGatesReasonNames(t *testing.T) {
	refusals := []struct {
		name       string
		dstDirty   bool
		dstDiverge bool
		originMis  bool
		wantSub    string
	}{
		{"dirty", true, false, false, "dirty"},
		{"diverged", false, true, false, "diverged"},
		{"origin", false, false, true, "origin"},
	}
	for _, r := range refusals {
		_, _, reason := EvaluateGates(srcClean, dstClean, r.dstDirty, r.dstDiverge, r.originMis, false, false)
		if reason == "" || !strings.Contains(strings.ToLower(reason), r.wantSub) {
			t.Errorf("%s: reason %q must name the gate (%s)", r.name, reason, r.wantSub)
		}
		if !strings.Contains(reason, "--force") {
			t.Errorf("%s: refusal must hint --force: %q", r.name, reason)
		}
	}
}

// Already-in-sync requires ALL of: same branch + same head, no source WIP,
// clean destination. Each partial match must NOT count as in-sync.
func TestEvaluateGatesInSyncConditions(t *testing.T) {
	cases := []struct {
		name      string
		src       Metadata
		dst       Metadata
		dstDrt    bool
		force     bool
		wantAllow bool
	}{
		{"branch differs", srcClean, Metadata{"is_git_repo": "true", "is_dirty": "false", "origin": "o", "head": "h1", "branch": "dev"}, false, false, true},
		{"head differs", srcClean, Metadata{"is_git_repo": "true", "is_dirty": "false", "origin": "o", "head": "h2", "branch": "main"}, false, false, true},
		{"source WIP", srcWIP, dstClean, false, false, true},
		{"destination dirty no force", srcClean, dstClean, true, false, false},
		{"destination dirty force", srcClean, dstClean, true, true, true},
	}
	for _, tc := range cases {
		allow, inSync, reason := EvaluateGates(tc.src, tc.dst, tc.dstDrt, false, false, tc.force, false)
		if inSync {
			t.Errorf("%s: must not count as in-sync (reason %q)", tc.name, reason)
		}
		if allow != tc.wantAllow {
			t.Errorf("%s: allow = %v, want %v (reason %q)", tc.name, allow, tc.wantAllow, reason)
		}
		if allow && reason != "" {
			t.Errorf("%s: allowed but reason non-empty: %q", tc.name, reason)
		}
	}
}
