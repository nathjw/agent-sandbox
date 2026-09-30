#!/usr/bin/env bash
#
# checkout-host-state.sh — the DESTRUCTIVE step of the host→guest "push": move the guest workspace
# onto the host's exact branch/HEAD, replay any work-in-progress, and (re-)assert upstream tracking.
#
# This is the in-guest mirror of the host-side GitBundleService.ApplyBundleToHostAsync checkout step.
# It runs AFTER the non-destructive bundle fetch and the divergence gate (both separate C# execs):
# the snapshot commit + its ancestry are already in the guest object store, so this script only
# reshapes refs + the working tree. Every environment-specific value (paths, branch, commit SHAs,
# origin URL) arrives as a positional argument so the script carries NO hardcoded values and can run
# anywhere (production guest OR a local test harness). The C# caller (GuestRepoBundleApplier) owns
# those constants as the single source of truth; this file owns only the mechanics.
#
# Positional arguments (all required; $2, $5 and $6 may be the empty string — see below):
#   $1  workspace_dir    — repo root to reshape (cd target)
#   $2  branch           — host branch to check out; EMPTY string = host HEAD was detached
#   $3  head             — host HEAD commit SHA to move onto
#   $4  snapshot_commit  — WIP snapshot SHA; when != head there is work-in-progress to replay
#   $5  force            — "1" = force path (append -f to the checkout); EMPTY = non-force
#   $6  origin_url       — host origin URL; EMPTY string = no origin (gates upstream tracking)
#
# Fail fast on any unexpected git failure so the caller's exit-code check surfaces it — the first
# failing step short-circuits, exactly like the old C# `&&`-chain did.
set -e

workspace_dir="$1"
branch="$2"
head="$3"
snapshot_commit="$4"
force="$5"
origin_url="$6"

cd "$workspace_dir"

# --- Move onto the host's branch@head ------------------------------------------------
# checkout -B resets/creates the branch at head; a null (empty) branch — the host was on a detached
# HEAD — maps to a detached guest checkout. -f is appended ONLY on the force path: the caller's
# step-1.5 stash already cleared the working tree, but -f is kept as robust defence for the
# no-op-but-tree-somehow-not-clean edge. On the non-force path NO -f — the coordinator's dirty-tree
# refusal guarantees a clean guest tree, so the plain checkout never has anything to conflict with.
if [ "$force" = "1" ]; then
  force_flag="-f"
else
  force_flag=""
fi

if [ -n "$branch" ]; then
  git checkout $force_flag -B "$branch" "$head"
else
  git checkout $force_flag --detach "$head"
fi

# --- Replay the host's work-in-progress, if any --------------------------------------
# When the snapshot commit differs from head the host had uncommitted work captured in the snapshot's
# tree. `cherry-pick -n` applies the snapshot delta to the index; `git reset -q` then un-stages it so
# it lands as unstaged modifications + untracked files + deletions — exactly mirroring the host
# working tree, without creating a commit (HEAD does not move).
if [ "$snapshot_commit" != "$head" ]; then
  git cherry-pick -n "$snapshot_commit"
  git reset -q
fi

# --- Best-effort upstream tracking ---------------------------------------------------
# Set ONLY when the branch is named (a detached HEAD has no branch to track) AND an origin URL is
# present (no origin ⇒ nothing to track against). `git checkout -B` above PRESERVES any existing
# branch.* config, so re-asserting it here is what self-heals a sandbox created by the OLD broken
# installer (which left the branch with no upstream). Assumes the branch tracks origin/<same-name>
# (the overwhelmingly common case); a differently-named upstream is not replicated because the host
# snapshot carries only the branch name.
#
# Why `git config` directly instead of `git branch --set-upstream-to`: the sandbox repo is created by
# a LOCAL bundle-clone and deliberately never has `git fetch origin` run against it (that would hit
# the slow gateway proxy during provisioning). `--set-upstream-to=origin/<branch>` REQUIRES the
# remote-tracking ref `refs/remotes/origin/<branch>` to already exist — which it does not pre-fetch —
# so it would fail and leave the branch with NO upstream, making in-sandbox `git pull` fail with
# "There is no tracking information for the current branch." Writing branch.<branch>.remote /
# branch.<branch>.merge directly sets the SAME config --set-upstream-to would, but needs no
# pre-existing remote-tracking ref. The operator's first in-sandbox `git pull` then fetches origin
# lazily (github is allowed through the gateway) and resolves the upstream.
#
# Wrapped in `( … ) || true` so a weird config state can NEVER fail the push — matching the original
# best-effort semantics. We never `git fetch` here.
if [ -n "$branch" ] && [ -n "$origin_url" ]; then
  ( git config "branch.$branch.remote" origin \
    && git config "branch.$branch.merge" "refs/heads/$branch" ) || true
fi
