#!/usr/bin/env bash
#
# inspect-repo.sh — read the small set of guest-workspace facts the host→guest "push" needs to
# gate the mirror BEFORE it overwrites the sandbox working tree, and emit them as a marker +
# KEY=VALUE block on stdout.
#
# This collapses what used to be FIVE separate `multipass exec` one-liners (is-inside-work-tree,
# status --porcelain, remote get-url origin, rev-parse HEAD, symbolic-ref) into ONE round-trip.
# Every environment-specific value (the workspace dir, the metadata marker sentinel) arrives as a
# positional argument so the script carries NO hardcoded paths and can run anywhere (production
# guest OR a local test harness). The C# caller (GuestRepoBundleApplier) owns those constants as
# the single source of truth and parses the block back; this file owns only the mechanics.
#
# Positional arguments (all required):
#   $1  workspace_dir     — repo root to inspect (cd target)
#   $2  metadata_marker   — sentinel line printed before the KEY=VALUE block
#
# Emitted KEY=VALUE block (after the marker line):
#   is_git_repo=true|false   — whether the workspace is inside a git work tree
#   is_dirty=true|false      — whether the working tree has any tracked-or-untracked change
#   origin=<url-or-empty>    — the origin remote URL, or empty when there is no origin remote
#   head=<sha-or-empty>      — the current HEAD commit, or empty on an unborn HEAD
#   branch=<name-or-empty>   — the current branch, or empty on a detached HEAD
#
# CONTRACT: this script ALWAYS exits 0 once it can emit the block — the C# treats the PARSED block,
# not the exit code, as the contract. A totally broken exec (multipass failure) surfaces via a
# non-zero exit / a missing marker, which the C# maps to is_git_repo=false (fail-closed: a guest we
# cannot probe is treated as "not a repo" and the push refuses). `set -e` is deliberately NOT used —
# individual probes are expected to fail (detached HEAD, unborn HEAD, no origin) and each failure is
# mapped to a default rather than aborting the whole script.

workspace_dir="$1"
metadata_marker="$2"

# --- Step 1: confirm the workspace is inside a git work tree --------------------------
# A failed `cd` (missing dir), a non-git directory, or a missing git binary all mean "not a repo".
# In every one of those cases we emit is_git_repo=false and STOP (the other keys are absent) — the
# push then refuses with a clear message rather than overwriting a directory that was never a git
# work tree. The `cd ... || ...` guard fails CLOSED: if we cannot even enter the dir, it is not a
# repo. rev-parse --is-inside-work-tree must exit 0 AND print exactly "true".
emit_not_a_repo() {
  echo "$metadata_marker"
  echo "is_git_repo=false"
  exit 0
}

cd "$workspace_dir" 2>/dev/null || emit_not_a_repo

is_inside="$(git rev-parse --is-inside-work-tree 2>/dev/null || true)"
if [ "$is_inside" != "true" ]; then
  emit_not_a_repo
fi

# --- Step 2: dirtiness (fail CLOSED) --------------------------------------------------
# `git status --porcelain` prints one line per tracked-or-untracked change and nothing at all for a
# clean tree, so a non-empty (post-capture) stdout means dirty. A NON-ZERO status exit also fails
# CLOSED as dirty (the most restrictive case — the push then refuses without --force rather than
# silently overwriting). We capture stdout and the exit separately to distinguish the two.
status_output="$(git status --porcelain 2>/dev/null)"
status_exit=$?
if [ "$status_exit" -ne 0 ] || [ -n "$status_output" ]; then
  is_dirty="true"
else
  is_dirty="false"
fi

# --- Step 3: origin URL (no origin remote ⇒ empty) -----------------------------------
origin="$(git remote get-url origin 2>/dev/null || true)"

# --- Step 4: current HEAD commit (unborn HEAD ⇒ empty) -------------------------------
# This is the DESTINATION tip the divergence gate compares against the source head before the
# destructive checkout. A repo with no commits (unborn HEAD) ⇒ empty, which the gate treats as "no
# divergence possible" (there is no destination commit that could be orphaned). `--verify --quiet`
# is REQUIRED (not a plain `git rev-parse HEAD`): on an unborn HEAD a plain rev-parse echoes the
# literal "HEAD" back on stdout AND exits non-zero, so `… || true` would capture "HEAD" as a bogus
# SHA. `--verify --quiet` instead prints nothing and exits non-zero on an unborn HEAD, so the
# captured value is correctly empty — matching the old C#'s exit-code-gated null mapping.
head="$(git rev-parse --verify --quiet HEAD 2>/dev/null || true)"

# --- Step 5: current branch (detached HEAD ⇒ empty) ----------------------------------
# symbolic-ref --quiet exits non-zero on a detached HEAD ⇒ empty branch. The push-direction noop
# short-circuit needs this to confirm the source and destination branches match before declaring the
# two sides in sync.
branch="$(git symbolic-ref --quiet --short HEAD 2>/dev/null || true)"

# --- Emit the machine-parseable metadata block ---------------------------------------
# The marker lets the parser skip any earlier incidental stdout the git commands may emit.
echo "$metadata_marker"
echo "is_git_repo=true"
echo "is_dirty=$is_dirty"
echo "origin=$origin"
echo "head=$head"
echo "branch=$branch"
