// Package sync: repo-sync metadata parsing and gate decisions (ASB-SPEC §12).
// Pure logic only — no transport, no git, no state: the guest scripts emit a
// marker + KEY=VALUE block that ParseMetadataBlock consumes, and the push/pull
// gates (§12 steps 3–6) that EvaluateGates decides. The package name
// deliberately shadows the stdlib `sync`; never import that package here.
package sync

import "strings"

// Marker is the sentinel line each guest script prints immediately before its
// KEY=VALUE metadata block (§12 metadata contract). It arrives as a positional
// argument to the scripts; this constant is the single source of truth the
// callers pass in and this parser looks for.
const Marker = "ASB_SYNC_METADATA"

// Metadata is one parsed metadata block. Missing keys read as zero values via
// the accessors; the raw map is also directly indexable for the export block's
// extra keys (snapshot, repo, bundle).
type Metadata map[string]string

// IsGitRepo reports whether the probed side is inside a git work tree.
// Missing/false both read false — fail-closed (§12: a missing marker maps to
// is_git_repo=false; a side we cannot probe is treated as "not a repo").
func (m Metadata) IsGitRepo() bool { return m["is_git_repo"] == "true" }

// IsDirty reports whether the working tree has any tracked-or-untracked
// change. Source-side dirtiness is FINE — it is the WIP being synced (the
// snapshot); only the DESTINATION must be clean (EvaluateGates).
func (m Metadata) IsDirty() bool { return m["is_dirty"] == "true" }

// Origin is the origin remote URL, or "" when there is none.
func (m Metadata) Origin() string { return m["origin"] }

// Head is the current HEAD commit SHA, or "" (unborn HEAD maps to empty at
// emission; here a missing key simply reads zero).
func (m Metadata) Head() string { return m["head"] }

// Branch is the current branch name, or "" on a detached HEAD.
func (m Metadata) Branch() string { return m["branch"] }

// ParseMetadataBlock parses the BLOCK, not the exit code (§12): lines before
// the Marker are ignored (log noise), then KEY=VALUE lines are consumed until
// the first non-matching line. A missing marker fails CLOSED to
// Metadata{"is_git_repo":"false"} — a side we cannot parse is treated as "not
// a repo" and the sync refuses. The scripts always exit 0 once they can emit
// the block, so there is no exit-code signal to key off; individual probes
// (detached HEAD, unborn HEAD, no origin) were already mapped to defaults at
// emission time. An empty VALUE is valid (e.g. "origin=" — no origin remote).
func ParseMetadataBlock(stdout string) Metadata {
	lines := strings.Split(stdout, "\n")
	for i, raw := range lines {
		if strings.TrimSuffix(raw, "\r") == Marker {
			return parseBlock(lines[i+1:])
		}
	}
	return Metadata{"is_git_repo": "false"}
}

// parseBlock consumes KEY=VALUE lines up to the first line without a
// non-empty key before '=' (that line and everything after it is ignored).
func parseBlock(lines []string) Metadata {
	m := Metadata{}
	for _, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		eq := strings.Index(line, "=")
		if eq <= 0 {
			break
		}
		m[line[:eq]] = line[eq+1:]
	}
	return m
}

// ShouldThin reports whether the export must create a thin (prerequisite)
// bundle: a peer HEAD was supplied (§12 export: thin bundle when a peer HEAD
// is supplied; complete bundle for --full). "" → complete bundle.
func ShouldThin(peerHead string) bool { return peerHead != "" }

// EvaluateGates decides §12 steps 3–6 for one sync direction. src/dst are the
// two sides' parsed inspect blocks (a side probed with host `git` directly may
// be mapped into a Metadata by the caller; a zero-valued Metadata simply reads
// as detached/unborn/no-origin). dstDirty (destination has uncommitted
// changes), dstDiverged (destination has commits the source lacks) and
// originMismatch (the two sides' origin URLs differ) are caller-computed and
// authoritative. forceFlag is --force; fullFlag is --full. Returns allow
// (proceed to export → transfer → install), inSync (no transfer needed;
// reason "already in sync") and a refusal reason ("" when allowed).
//
// Source-side dirtiness is NOT a gate: it is the thing being synced (the WIP
// snapshot). Only the DESTINATION must be clean.
func EvaluateGates(src Metadata, dst Metadata, dstDirty, dstDiverged, originMismatch bool, forceFlag, fullFlag bool) (allow bool, inSync bool, reason string) {
	force := forceFlag || fullFlag // --full implies --force (§12 step 6)

	// Step 3 — gates (refuse without --force), in spec listing order.
	if !force {
		switch {
		case dstDirty:
			return false, false, "destination is dirty (uncommitted changes); pass --force to overwrite"
		case dstDiverged:
			return false, false, "destination has diverged (commits the source lacks); pass --force to overwrite"
		case originMismatch:
			return false, false, "origin mismatch (source and destination origins differ); pass --force to overwrite"
		}
	}

	// Step 4 — already-in-sync: same branch+HEAD, no source WIP, clean
	// destination. Fires under --force too; BYPASSED by --full (which must
	// transfer regardless of state).
	if !fullFlag &&
		src.Branch() == dst.Branch() &&
		src.Head() == dst.Head() &&
		!src.IsDirty() && !dstDirty {
		return true, true, "already in sync"
	}

	return true, false, ""
}
