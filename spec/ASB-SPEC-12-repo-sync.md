# ASB-SPEC-12: Repo Sync & Workspace Provisioning

Transport = git bundle over SFTP (no proxy egress; local git objects only). Scripts:
`artifacts/scripts/guest/{export-repo-bundle,install-repo-bundle,inspect-repo,checkout-host-state}.sh`
(all positional-args; inline comments normative).

## Metadata block contract

Guest scripts print the marker `ASB_SYNC_METADATA` — then KEY=VALUE lines: `is_git_repo`, `is_dirty`, `origin`, `head`,
`branch`, `snapshot_commit` (export side also emits bundle path facts via argv contract).
Parse the BLOCK, not the exit code: lines before the marker ignored; missing marker =
fail-closed `is_git_repo=false`; individual probes may fail (detached HEAD etc.) and map to
defaults; script always exits 0 once it can emit the block.

## Export (source side, in-guest root/agent per direction)

- WIP snapshot: temp index (`GIT_INDEX_FILE` copy) + `git add -A` (skips gitignored) +
  `git write-tree` + commit on temp ref `refs/asb/sync` with sentinel identity
  (`asb sync <sync@agent-sbx.local>`), message `asb sync snapshot`.
- Thin bundle when a peer HEAD is supplied; complete bundle for `--full`.
- Bundle path `/tmp/asb-sync.bundle`; temp index `/tmp/asb-sync-index`.
- The bundle file in guest /tmp is owned by the transfer user in sticky /tmp: removal is a
  separate `sudo rm -f` AFTER install, never chained into the install's exit path.

## Install / apply (destination side)

`install-repo-bundle.sh <bundle> <workspaceRoot> <workspacePath> <originUrl?> <branch?>
<head> <snapshotCommit?>`: mkdir -p root → `git clone <bundle> <path>` (NO proxy egress) →
checkout `-B <branch> <head>` (or detached) → replay WIP (snapshot tree as uncommitted changes)
→ re-point origin when supplied → re-assert upstream tracking → best-effort identity fetch.
`checkout-host-state.sh` is the non-destructive-tree reshape variant used when the destination
repo already exists (fetch bundle objects, then checkout -B/checkout -- .).

## `vm sync push [<id>] [--path <host>] [--force] [--full]` (host → VM) / `pull` (VM → host)

1. Resolve id (cwd default) + host repo dir (`--path` or cwd); refuse when the sandbox state has
   no WorkspacePath; state must be Ready; reachability probe (SSH) before any transfer.
2. Inspect BOTH sides (`inspect-repo.sh` in-guest; host `git` directly).
3. Gates (refuse without `--force`): dirty destination; divergence (destination has commits the
   source lacks); origin mismatch; not-Ready state.
4. Already-in-sync check (same branch+HEAD, no source WIP, clean destination) → "already in
   sync", no transfer. Fires under `--force` too; BYPASSED by `--full`.
5. `--force`: stash destination prior state first (host: `git stash`; guest: guest-side stash
   via the coordinator) — recoverable via `git stash list`/`pop`; hint printed.
6. `--full` implies `--force`: complete non-thin bundle ignoring destination state; runs even
   when "in sync"; slower (whole repo).
7. Export → SFTP transfer (size-verify) → install/apply → post-mirror best-effort
   `git -C <dir> fetch origin` (non-throwing; offline-safe).
8. Mirror semantics: one-directional; destination branch reset to source HEAD; tracked mods +
   untracked + deletions land UNCOMMITTED on the matched HEAD; `.gitignore`d files not synced;
   staged/unstaged distinction flattened.

## Named workspaces

- Path `/data/workspace/<name>`; name `[A-Za-z0-9._-]+` (single segment, no `..`), `default`
  reserved (the default workspace is the sandbox's primary, never listed in state.workspaces).
- Create-or-adopt verbs (`vm new -w`, `vm run -w`): provision if missing —
  inspect default workspace's origin → probe `test -d <target>/.git` (idempotency) → in-guest
  proxy-aware `gh repo clone <originUrl> <target>` (branch = default) as agent; adopt = launch
  into existing.
- Require-exists verbs (`vm shell/exec/code/sync` with `-w`): missing → clear error
  ("workspace '<name>' does not exist; run 'asb vm <id> -w <name>' first").
- `vm list` lists named workspaces.

## Host-side bundle service (GitBundleService equivalents)

Host export/install mirror the guest scripts using host `git`:
- export: temp index (`GIT_INDEX_FILE`) + add -A + write-tree + commit-tree on
  `refs/asb/sync` + `git bundle create <tmp> <peerHead>… <ref>`; metadata block parsed from the
  guest scripts on guest-side export.
- install (host): clone bundle to temp → set origin → fetch into the destination or replace —
  the host pull path: `git clone <bundle> <tmpDir>` → re-point/remove origin →
  checkout -B <branch> <head> → replay WIP → move into place (host dir swap guarded by the
  dirty-destination gate + `--force` stash).
- Snapshot commit message `asb provisioning snapshot` (create-time capture) vs
  `asb sync snapshot` (sync) — both under the sentinel identity.
