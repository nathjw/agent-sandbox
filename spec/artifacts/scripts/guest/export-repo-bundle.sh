#!/usr/bin/env bash
#
# export-repo-bundle.sh — snapshot the guest repo's working state and emit a thin git
# bundle plus a machine-parseable metadata block on stdout.
#
# This is the mirror image of the host-side push: it captures the guest repo
# (committed + staged + unstaged + untracked) as a `git bundle` the host can fetch.
# Every environment-specific value (workspace dir, bundle path, ref names, sentinel
# identity, ...) arrives as a positional argument so the script carries NO hardcoded
# paths or ref names and can run anywhere (production guest OR a local test harness).
# The the CLI bundle exporter owns those constants as the single source of
# truth and passes them in; this file owns only the mechanics.
#
# Positional arguments (all required except peer_head, which may be the empty string):
#   $1  workspace_dir      — repo root to snapshot (cd target)
#   $2  bundle_path        — output path for the git bundle
#   $3  temp_index_path    — throwaway index copy used to build the WIP snapshot tree
#   $4  sync_ref           — temp ref the snapshot commit is published under for bundling
#   $5  commit_message     — message stamped on the WIP snapshot commit
#   $6  metadata_marker    — sentinel line printed before the KEY=VALUE metadata block
#   $7  author_name        — GIT_AUTHOR_NAME sentinel (see "sentinel identity" below)
#   $8  author_email       — GIT_AUTHOR_EMAIL sentinel
#   $9  committer_name     — GIT_COMMITTER_NAME sentinel
#   ${10} committer_email  — GIT_COMMITTER_EMAIL sentinel
#   ${11} peer_head        — host HEAD for the thin-bundle boundary; empty string = none
#
# Fail fast on any unexpected git failure so the caller's exit-code check surfaces it.
set -e

workspace_dir="$1"
bundle_path="$2"
temp_index_path="$3"
sync_ref="$4"
commit_message="$5"
metadata_marker="$6"
author_name="$7"
author_email="$8"
committer_name="$9"
committer_email="${10}"
peer_head="${11}"

# --- Sentinel identity ---------------------------------------------------------------
# Stamp the snapshot commit with sentinel identity env vars BEFORE `cd` so they are in
# scope when `git commit-tree` runs below. commit-tree requires author + committer name +
# email and reads GIT_AUTHOR_*/GIT_COMMITTER_* first, falling back to user.name/user.email
# from git config and finally to an auto-generated `<user>@<host>.<domain>`. On a sandbox
# where the agent user has no git config at all AND the host's domain is `(none)`, that
# fallback becomes `agent@asb-...(none)`, which git rejects as not a valid email and
# fatals — breaking `vm sync`. The sentinel snapshot is internal-only: published under the
# sync ref, bundled, ref deleted before this script returns; the host applies the bundle via
# `cherry-pick -n` + reset, taking only the snapshot's TREE. So the sentinel never reaches
# origin and the operator's real git identity (when configured) is left untouched for their
# actual commits. (The transport base64-encodes this whole script so the outer login
# shell cannot pre-expand these values; see the base64-shielded login-shell wrapper (ASB-SPEC §guest-channel).)
export GIT_AUTHOR_NAME="$author_name"
export GIT_AUTHOR_EMAIL="$author_email"
export GIT_COMMITTER_NAME="$committer_name"
export GIT_COMMITTER_EMAIL="$committer_email"

# cd into the repo.
cd "$workspace_dir"

# --- Read the repo facts -------------------------------------------------------------
# symbolic-ref --quiet exits non-zero on a detached HEAD; `|| true` keeps set -e from
# aborting, leaving origBranch empty (the detached case). Likewise origin may be absent,
# so its capture is tolerated.
origBranch="$(git symbolic-ref --quiet --short HEAD || true)"
origHead="$(git rev-parse HEAD)"
originUrl="$(git remote get-url origin 2>/dev/null || true)"
repoName="$(basename "$(git rev-parse --show-toplevel)")"

# --- Build the WIP snapshot commit ---------------------------------------------------
# Build it against a COPY of the index (never the real index/HEAD/worktree), so the repo
# is byte-identical afterwards. If the WIP tree equals HEAD's tree there is no WIP, so
# reuse origHead as the snapshot; otherwise commit the tree parented on origHead via
# commit-tree (a dangling object — no ref/HEAD move).
cp "$(git rev-parse --git-path index)" "$temp_index_path"
GIT_INDEX_FILE="$temp_index_path" git add -A
tree="$(GIT_INDEX_FILE="$temp_index_path" git write-tree)"
rm -f "$temp_index_path"
if [ "$tree" = "$(git rev-parse HEAD^{tree})" ]; then
  S="$origHead"
else
  S="$(git commit-tree "$tree" -p "$origHead" -m "$commit_message")"
fi

# git bundle create refuses a bare SHA, so publish S at a temp ref first.
git update-ref "$sync_ref" "$S"

# --- Bundle creation -----------------------------------------------------------------
# The SAME two-level shape as the push side's the export procedure (ASB-SPEC §repo-sync):
#   1. (Optional) delta-by-merge-base: resolve `mb = merge-base(peerHead, S)` (gated by
#      cat-file -e so a peerHead we lack is never fed to merge-base), then `--not "$mb"`
#      guarded by `[ -n "$mb" ]`. The boundary is the best COMMON ancestor of the host's
#      HEAD and the snapshot, NOT peerHead itself — so the delta works even when the two
#      branches diverged. The merge-base is an ancestor of peerHead, and the FETCHING host
#      always has its own peerHead, so it provably holds the merge-base; the bundle's sole
#      prerequisite is always present on the host. When the guard fails (mb empty: peerHead
#      absent or no common ancestor) the `||` runs the self-contained full bundle.
#   2. Self-contained NON-thin bundle of the ref (no boundary, no prerequisites): the `||`
#      fallback for the empty-thin edge (mb == S, so `--not "$mb"` excludes every commit and
#      git aborts with "Refusing to create empty bundle") and the no-common-ancestor case,
#      AND the sole bundle when no peerHead was supplied.
# An `--not --remotes=origin` scope is DELIBERATELY ABSENT: the guest's refs/remotes/origin/*
# come from the vm-new bundle-clone and are never `git fetch`'d, so they can reference commits
# the HOST lacks (e.g. a vm-new WIP snapshot from `commit-tree`, applied to the host as
# working-tree changes but never committed there). Naming such a commit as a bundle
# prerequisite makes the host's `git fetch <bundle> <sync_ref>` fail with "couldn't find
# remote ref". merge-base-delta + self-contained-full only — matching the push side.
if [ -n "$peer_head" ]; then
  # Resolve the delta boundary into `mb`: merge-base(peerHead, S), the best common ancestor
  # of the host's HEAD and the snapshot. `git cat-file -e` first confirms peerHead is in the
  # guest object store (a peerHead we lack cannot be fed to merge-base); `git merge-base` then
  # prints the common ancestor SHA. 2>/dev/null suppresses the cat-file/merge-base stderr
  # noise, and `|| true` keeps `set -e` from aborting when peerHead is absent or there is no
  # common ancestor — `mb` is left empty in those cases so the `[ -n "$mb" ]` guard below
  # fails and the trailing self-contained fallback runs.
  mb="$( git cat-file -e "$peer_head" 2>/dev/null && git merge-base "$peer_head" "$S" 2>/dev/null || true )"
  # Optimised delta clause: when `mb` resolved (a common ancestor exists), bundle ONLY the
  # commits the host lacks via `--not "$mb"`. When peerHead is already an ancestor of S,
  # mb == peerHead, so the bundle is byte-identical to a `--not <peerHead>` scope (no
  # regression). The `||` falls through to the self-contained bundle for both the no-boundary
  # case (mb empty) AND the empty-thin edge (mb == S, "Refusing to create empty bundle").
  ( [ -n "$mb" ] && git bundle create "$bundle_path" "$sync_ref" --not "$mb" ) || git bundle create "$bundle_path" "$sync_ref"
else
  git bundle create "$bundle_path" "$sync_ref"
fi

# Delete the temp ref → the repo is byte-identical to before this script ran.
git update-ref -d "$sync_ref"

# --- Emit the machine-parseable metadata block ---------------------------------------
# The marker lets the parser skip any earlier incidental stdout (e.g. bundle-create
# progress, which git writes to stderr but be safe).
echo "$metadata_marker"
echo "branch=$origBranch"
echo "head=$origHead"
echo "snapshot=$S"
echo "origin=$originUrl"
echo "repo=$repoName"
echo "bundle=$bundle_path"
