# 08 — Repo Sync (git-bundle mirror) & Workspace Provisioning

Source: `GitBundleService.cs` (958), `GuestRepoBundleExporter.cs`, `GuestRepoBundleInstaller.cs`,
`GuestRepoBundleApplier.cs`, `VmRepoSyncCoordinator.cs` (632), guest scripts `export-repo-bundle.sh`,
`install-repo-bundle.sh`, `inspect-repo.sh`, `checkout-host-state.sh`, `VmWorkspaceProvisioner.cs`,
`RepoCloner.cs`.

All four guest scripts are copied in `reusable/vm-templates-and-scripts/scripts/guest/` — reusable
verbatim (fully parameterized).

## Sync model (one-directional mirror, host↔sandbox)

Transport is a **git bundle** over SFTP (no proxy egress; local git objects only):
1. **Export** (source side): snapshot working state as a thin bundle —
   - WIP snapshot commit: temp index (`GIT_INDEX_FILE` copy) + `git add -A` (skips gitignored) +
     `git write-tree` + commit on a temp ref `refs/claude-sbx/sync` under a sentinel identity
     (`claude-sbx sync <sync@claude-sbx.local>`), message `claude-sbx sync snapshot`.
   - `git bundle create <path> --all? <thin boundary: peer_head> <ref>` — thin when the peer HEAD is supplied.
   - Emits `CLAUDE_SBX_SYNC_METADATA` marker + KEY=VALUE block on stdout:
     `is_git_repo / is_dirty / origin / head / branch / snapshot_commit` (inspect side) or
     head/branch/snapshot/origin (export side). Parse the block, not the exit code.
   - Bundle at `/tmp/claude-sbx-sync.bundle`, temp index `/tmp/claude-sbx-sync-index` (guest);
     host-side equivalents are temp files.
2. **Transfer** bundle host↔guest via SFTP (size-verify on pull; the bundle in guest /tmp is owned
   by the transfer user in sticky /tmp — removal is a separate `sudo rm -f`, never chained).
3. **Install/apply** (destination side): `git clone <bundle>` into place (NO proxy egress),
   checkout `-B <branch> <head>` (or detached), replay WIP by checking out the snapshot commit's
   tree as uncommitted changes (`checkout-host-state.sh`: checkout -B head then `checkout <snapshot> -- .`
   pattern — see script), re-point origin when supplied, re-assert upstream tracking.
   - Divergence/dirty gates run BEFORE the destructive step; `--force` stashes destination
     prior state first; `--full` ships a complete (non-thin) bundle ignoring destination state.

## Gates (VmRepoSyncCoordinator)

- refuse dirty destination without `--force`; refuse divergence (dest has commits source lacks) without `--force`; refuse origin mismatch; refuse sandbox not in `Ready` state.
- already-in-sync check (same branch+HEAD, no source WIP, clean dest) → no-op message.
- best-effort post-mirror `git fetch origin` (non-throwing).

## Named workspaces

- Path in guest: `/data/workspace/<name>` (`WorkspaceResolver.ComposeInVmPath`), name = one path
  segment `[A-Za-z0-9._-]`, `default` reserved.
- Create-or-adopt verbs (`vm new -w`, `vm run -w`, bare `vm -w`) vs require-exists verbs (shell/exec/code/sync).
- Provision: inspect default workspace's origin → probe `test -d <target>/.git` → clone via
  `RepoCloner` (proxy-aware env: HTTPS_PROXY + NODE_EXTRA_CA_CERTS set on the exec) as agent user.
- `vm ls` shows workspaces.

## RepoCloner (create-time clone)

Runs `git clone` in-guest as agent with proxy env (HTTPS_PROXY=http://gateway:3128,
NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/sandbox-ca.crt), honors `--repo`/`--branch`
at create; also hosts the uncommitted-WIP capture path (see 09 for create flow).

## Go notes

- The bundle scripts + sentinel constants are directly reusable; Go needs the host-side
  `GitBundleService` equivalents (git CLI calls) + SFTP transfer + metadata-block parser
  (~a day of work, logic fully specified above).
