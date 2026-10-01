package app

import (
	"strings"

	"asb/internal/gateway"
)

// Small aliases to keep the app-facing types coherent across files.

// syncMetadata is the app-side metadata shape (mirrors the §12 block contract).
type syncMetadata struct {
	isGitRepo bool
	dirty     bool
	branch    string
	head      string
	origin    string
}

func (m *syncMetadata) IsGitRepo() bool { return m.isGitRepo }
func (m *syncMetadata) IsDirty() bool   { return m.dirty }
func (m *syncMetadata) Branch() string  { return m.branch }
func (m *syncMetadata) Head() string    { return m.head }
func (m *syncMetadata) Origin() string  { return m.origin }

// parseSyncMetadata parses the ASB_SYNC_METADATA block (§12 contract):
// lines before the marker ignored; missing marker → is_git_repo=false;
// partial keys → defaults; parse the BLOCK, not the exit code.
func parseSyncMetadata(stdout string) *syncMetadata {
	m := &syncMetadata{}
	seen := false
	for _, line := range strings.Split(stdout, "\n") {
		t := strings.TrimSpace(line)
		if t == "ASB_SYNC_METADATA" {
			seen = true
			continue
		}
		if !seen {
			continue
		}
		k, v, ok := strings.Cut(t, "=")
		if !ok {
			continue
		}
		switch k {
		case "is_git_repo":
			m.isGitRepo = v == "true"
		case "is_dirty":
			m.dirty = v == "true"
		case "branch":
			m.branch = v
		case "head":
			m.head = v
		case "origin":
			m.origin = v
		}
	}
	return m
}

// repoMeta is the gate-evaluation view (both host and guest metadata satisfy it).
type repoMeta interface {
	IsGitRepo() bool
	IsDirty() bool
	Branch() string
	Head() string
	Origin() string
}

// SyncGates evaluates the §12 gate table: --full implies --force and bypasses
// the in-sync check; in-sync fires under --force too; dirty destination /
// divergence / origin mismatch refuse without --force.
func SyncGates(src, dst repoMeta, force, full bool) (bool, bool, string) {
	if full {
		return true, false, ""
	}
	if src.IsGitRepo() && dst.IsGitRepo() &&
		src.Branch() == dst.Branch() && src.Head() == dst.Head() &&
		!dst.IsDirty() {
		return true, true, "already in sync"
	}
	if dst.IsDirty() && !force {
		return false, false, "destination has uncommitted changes"
	}
	if src.IsGitRepo() && dst.IsGitRepo() && src.Origin() != "" &&
		dst.Origin() != "" && src.Origin() != dst.Origin() && !force {
		return false, false, "origin mismatch"
	}
	return true, false, ""
}

// readinessCheckAlias aliases the gateway check type for RunCheck.
type readinessCheckAlias = gateway.ReadinessCheck

// timeoutSeconds is the verb-boundary duration type (seconds; 0 = unbounded).
type timeoutSeconds = int64
