#!/usr/bin/env bash
#
# install-repo-bundle.sh — reconstruct the host repo inside the guest from a transferred git
# bundle, checking out the host's exact branch/HEAD and replaying any work-in-progress.
#
# This is the mirror image of the host-side export (export-repo-bundle.sh): the host snapshots
# its working state into a `git bundle`, transfers it onto the guest, and this script clones the
# bundle locally (NO proxy/gateway egress) and reshapes the fresh clone into the dev's exact
# state. Every environment-specific value (paths, origin URL, branch, commit SHAs) arrives as a
# positional argument so the script carries NO hardcoded paths or ref names and can run anywhere
# (production guest OR a local test harness). The C# caller (GuestRepoBundleInstaller) owns those
# constants as the single source of truth and passes them in; this file owns only the mechanics.
#
# Positional arguments (all required; $4 and $5 may be the empty string — see below):
#   $1  bundle_path      — bundle file already present on the guest; the clone SOURCE
#   $2  workspace_root   — parent dir to `mkdir -p` (e.g. /data/workspace)
#   $3  workspace_path   — clone target / repo root (e.g. /data/workspace/<repo>)
#   $4  origin_url       — real origin URL to re-point at; EMPTY string = host had no origin
#   $5  branch           — host branch name to check out; EMPTY string = host HEAD was detached
#   $6  head             — host HEAD commit SHA to check out
#   $7  snapshot_commit  — WIP snapshot SHA; when != head there is work-in-progress to replay
#
# The bundle file itself is NOT removed here. It is owned by the `ubuntu` transfer user and lives
# in sticky-bit /tmp, so the `agent` user this script runs as cannot delete it directly; chaining
# an EPERM `rm` onto the success chain would falsely fail the step. The C# caller removes it via a
# SEPARATE post-install `sudo rm -f` whose exit code is decoupled from this script.
#
# Fail fast on any unexpected git failure so the caller's exit-code check surfaces it.
set -e

bundle_path="$1"
workspace_root="$2"
workspace_path="$3"
origin_url="$4"
branch="$5"
head="$6"
snapshot_commit="$7"

# --- Clone the bundle ----------------------------------------------------------------
# `mkdir -p` the workspace root so the clone target's parent exists on a fresh data disk, then
# clone the bundle LOCALLY into the repo path. A bundle clone is self-contained (no network): it
# materialises the full history the bundle carries.
mkdir -p "$workspace_root"
git clone "$bundle_path" "$workspace_path"
cd "$workspace_path"

# --- Re-point origin -----------------------------------------------------------------
# `git clone <bundle>` leaves `origin` pointing at the bundle FILE path. When the host had a real
# origin, re-point at it so the operator's first in-sandbox `git pull`/`git push` reaches the real
# remote. When origin_url is empty the host had no origin, so leave the clone default untouched.
if [ -n "$origin_url" ]; then
  git remote set-url origin "$origin_url"
fi

# --- Restore the host branch / HEAD --------------------------------------------------
# Re-create the host's branch at the host's HEAD (`-B` resets/creates the branch to that commit),
# or check out a detached HEAD when the host itself was detached (empty branch).
if [ -n "$branch" ]; then
  git checkout -B "$branch" "$head"
else
  git checkout --detach "$head"
fi

# --- Replay work-in-progress ---------------------------------------------------------
# When the snapshot commit differs from HEAD the host had uncommitted work captured in the
# snapshot's tree. `cherry-pick -n` applies the snapshot delta and STAGES it; `git reset -q` then
# un-stages it so it lands as unstaged modifications + untracked files + deletions — byte-for-byte
# the host's working tree, without creating a commit (HEAD does not move).
if [ "$snapshot_commit" != "$head" ]; then
  git cherry-pick -n "$snapshot_commit"
  git reset -q
fi

# --- Best-effort upstream tracking ---------------------------------------------------
# Set ONLY when the branch is named (a detached HEAD has no branch to track) AND an origin URL is
# present (no origin ⇒ nothing to track against). Assumes the branch tracks origin/<same-name>
# (the overwhelmingly common case); a differently-named upstream is not replicated because the
# host snapshot carries only the branch name.
#
# Why `git config` directly instead of `git branch --set-upstream-to`: the sandbox repo is created
# by a LOCAL bundle-clone and deliberately never has `git fetch origin` run against it (that would
# hit the slow gateway proxy during provisioning). `--set-upstream-to=origin/<branch>` REQUIRES the
# remote-tracking ref `refs/remotes/origin/<branch>` to already exist — which it does not pre-fetch
# — so it would fail and leave the branch with NO upstream, making in-sandbox `git pull` fail with
# "There is no tracking information for the current branch." Writing branch.<branch>.remote /
# branch.<branch>.merge directly sets the SAME config --set-upstream-to would, but needs no
# pre-existing remote-tracking ref. With origin re-pointed above, the operator's first in-sandbox
# `git pull` fetches origin lazily (github is allowed through the gateway) and resolves the upstream.
#
# Wrapped in `( … ) || true` so a weird config state can NEVER fail the install — matching the
# original C# `( git config … && git config … || true )` best-effort semantics. We never `git fetch`
# here.
if [ -n "$branch" ] && [ -n "$origin_url" ]; then
  ( git config "branch.$branch.remote" origin \
    && git config "branch.$branch.merge" "refs/heads/$branch" ) || true
fi
