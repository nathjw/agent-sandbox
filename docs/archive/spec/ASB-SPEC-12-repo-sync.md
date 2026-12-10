# ASB-SPEC-12: Repo Sync & Workspace Provisioning

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Transport = git bundle over SFTP (no proxy egress; local git objects only). Scripts:
`artifacts/scripts/guest/export-repo-bundle.sh`, `install-repo-bundle.sh`, `inspect-repo.sh`, `checkout-host-state.sh`
(all positional-args; inline comments normative).

## Metadata block contract

Guest scripts print the marker `ASB_SYNC_METADATA` — then KEY=VALUE lines. Per script:
`inspect-repo.sh` emits `is_git_repo`, `is_dirty`, `origin`, `head`, `branch`;
`export-repo-bundle.sh` emits `branch`, `head`, `snapshot`, `origin`, `repo`, `bundle`
(stdout KEY=VALUEs; no argv).
Parse the BLOCK, not the exit code: lines before the marker ignored; missing marker =
fail-closed `is_git_repo=false`; individual probes may fail (detached HEAD etc.) and map to
defaults; script always exits 0 once it can emit the block.

## Export (source side — all four sync scripts run as the AGENT user via §guest-channel shape 2
(direct-agent argv or the base64-wrapped form); never sudo/root: the workspace is agent-owned
and the snapshot commit identity must be the agent's)

- WIP snapshot: temp index (`GIT_INDEX_FILE` copy) + `git add -A` (skips gitignored) +
  `git write-tree` + commit on temp ref `refs/asb/sync` with sentinel identity
  (`asb sync <sync@agent-sbx.local>`), message `asb sync snapshot`.
- Thin bundle when a peer HEAD is supplied; complete bundle for `--full`.
- Bundle path `/tmp/asb-sync.bundle`; temp index `/tmp/asb-sync-index`.
- The staged bundle in guest /tmp is removed by a SEPARATE `sudo rm -f` after install, never
  chained into the install's exit path.

## Install / apply (destination side)

`install-repo-bundle.sh <bundle> <workspaceRoot> <clonePath> <originUrl?> <branch?>
<head> <snapshotCommit?>`: mkdir -p root → `git clone <bundle> <path>` (NO proxy egress) →
checkout `-B <branch> <head>` (or detached) → replay WIP (snapshot tree as uncommitted changes)
→ re-point origin when supplied → re-assert upstream tracking → best-effort identity fetch.
`checkout-host-state.sh` is the reshape variant for an already-existing destination repo
(destructive to the working tree like the fresh-clone path); used when the destination
repo already exists (fetch bundle objects, then checkout -B/checkout -- .).

## `vm sync push [<id>] [--force] [--full]` (host → VM) / `pull` (VM → host)

Progress + timing surface (2026-10-09, §23): every phase announces itself to the console
(`sync: <what>`) and is timed — under `--debug` each phase also prints
`[sync.<phase>] done in <d>` (`FAILED in <d>` on error). Phases: reach (SSH probe),
inspect (both sides), divergence (merge-base probe), stash (--force), transfer
(export → SFTP → install; the push transfer reports its three LEGS inline: host bundle
export, SFTP push with KB size, guest install), export (pull: guest bundle export, thin
vs peer HEAD). A completion line carries the branch + 12-hex head
(`pushed <host> → <vm> (branch X @ abc123def456)` / `pulled …`). Every duration lands in
the invocation file log (`timing sync=<phase> took=…`, `timing sync-leg=<leg> took=…`,
`timing sync=<dir> total took=…`) regardless of --debug.

1. Resolve id (cwd default); the host side is ALWAYS the active workspace's `hostPath`
   (refuse when it is null); state must be Ready; reachability probe (SSH) before any transfer.
2. Inspect BOTH sides (`inspect-repo.sh` in-guest; host `git` directly).
3. Gates (refuse without `--force`): dirty destination; divergence (destination has commits the
   source lacks); origin mismatch. (State must be Ready — covered by the reachability probe.)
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

## Workspaces (first-class)

- A sandbox holds one or more workspaces; EVERY one appears in `state.workspaces`, including
  `default`. `default` always exists (provisioned by `vm new`; `-w` is NOT allowed on new).
  Additional workspaces come ONLY from `vm workspace new <id> -w <name> --agent <name>`
  (agent REQUIRED; recorded, immutable). Record per workspace:
  `{name, inVmPath, hostPath, agent, createdAt}` where
  - `inVmPath` = `/data/workspace/<name>` (name `[A-Za-z0-9._-]+`, single segment, no `..`),
  - `hostPath` = the host dir bound to this workspace (null when the sandbox was created
    without one, or for ad-hoc named workspaces) — per-workspace host binding lets ONE sandbox
    serve MANY host dirs/repos,
- Active workspace per invocation: `-w <name>` (default `default`).
- Binding rule: a workspace's `hostPath` is FIXED AT CREATION (the cwd of the creating
  invocation; null when there was none) and NEVER re-bound. `-w` adopt on an existing workspace
  is pure launch-into — it does NOT touch the record. To work a different host dir, create a
  NEW workspace (`vm workspace new <id> -w <new-name> --agent <agent>` run from that dir).
  Workspaces are ephemeral: recreate the sandbox (or delete the workspace) to start over.
- `vm workspace new <id> -w <name> --agent <name>` provision procedure (same for create's
  default workspace, create-pipeline step `workspace`): fail when the name exists; mkdir `<inVmPath>`
  + the agent home at `/data/.config/workspace/<name>/agent-home/` (OUTSIDE the repo tree; §01); repo source IMPLICIT (the invocation cwd if a git repo → bundle-push its
  state into `<inVmPath>`, else empty dir); seed the agent's `config/` files into
  the agent home; agent `install` + `health` are NOT run here (deferred to the next `vm run`,
  matching create's `workspace` step); record
  `{name, inVmPath, hostPath, agent, createdAt}` in state (hostPath = the invocation cwd, or
  null when there is none). (Create's `workspace` step also provisions the default workspace the same way — plus the
  one-time host SSH key ensure + `~/.ssh/config` block, which is create-only — before the
  first `vm run`.)
- `vm run`/`shell`/`exec`/`code`/`sync`/`workspace delete|list` operate on EXISTING
  workspaces only: missing → clear error ("workspace '<name>' does not exist; run
  'asb workspace new <id> -w <name> --agent <agent>' first").
- `vm workspace delete <id> -w <name>`: refuse `default` (the sandbox's anchor; `vm delete`
  removes everything). Confirm + `--force`; removes `<inVmPath>` AND the agent home
  (`/data/.config/workspace/<name>/agent-home/` - no longer inside the repo tree, so the plain rm of `<inVmPath>` no longer covers it) and the
- `vm workspace list <id>` (and `vm list`) shows workspaces with hostPath (or `-`) + agent.
- `vm sync push|pull -w <name>` mirrors between that workspace's `hostPath` and its `inVmPath`.
  NO `--path` flag: the binding is whatever the workspace record says (fixed at creation; see
  binding rule above).

## Host-side bundle service

Host export/install mirror the guest scripts using host `git`:
- export: temp index (`GIT_INDEX_FILE`) + `git add -A` + write-tree + commit-tree on
  `refs/asb/sync` + `git bundle create <tmp> <peerHead>… <ref>`.
- install (host pull path): `git clone <bundle> <tmpDir>` → re-point origin →
  `checkout -B <branch> <head>` → replay WIP → swap into the destination dir (the swap is what
  the dirty-destination gate + `--force` stash protect).
- Snapshot commit message `asb provisioning snapshot` (create-time capture) vs
  `asb sync snapshot` (sync) — both under the sentinel identity.
