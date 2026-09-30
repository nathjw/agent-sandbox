# 16 — Misc Features (remove flow, repo clone, usage, update, diagnostics)

## `vm rm` teardown (8 + optional 9 steps, best-effort per step, `--force` continues)

1. Stop + delete both VMs (sandbox+gateway; Stop-VM → Remove-VM in Go)
2. Purge (no-op in Go — no purge concept; VMs removed in step 1)
3. Remove per-sandbox Internal vSwitch
4. Delete per-sandbox CA directory
5. Delete sandbox-scope secrets (credential store scope dir)
6. Delete state file + lifecycle cache
7. Delete SSH config include (C#: macOS-only no-op on Windows — block intentionally left;
   GO PORT DECISION in 14: prune the marker-delimited block)
8. Delete per-sandbox `.rdp` file (with embedded DPAPI blob)
9. (only `--delete-disk`) delete workspace VHDX via WorkspaceDiskStore.RemoveAsync

## Repo clone at create (`--repo`) — RepoCloner

- Source parse: bare `owner/repo` slug, `https://github.com/owner/repo(.git)`, or
  `git@github.com:owner/repo(.git)` → canonical slug; parse failure = loud typed error (never
  silently skip — agent must not land in ~ with no warning).
- Idempotency: skip when `<workspacePath>/.git` exists (probe via `test -d`).
- Clone: `mkdir -p <parent> && gh repo clone '<slug>' '<path>' -- --recurse-submodules --filter=blob:none`
  as agent, PROXY-AWARE (env prefix `HTTP_PROXY/HTTPS_PROXY=http://gw:3128 NO_PROXY=localhost,127.0.0.1,direct.host.claude-sbx.internal NODE_EXTRA_CA_CERTS=<ca>` — `ProxyAwareGuestExec`; multipass transport runs `env … bash -lc "sudo -iu agent …"`, ssh transport runs as agent directly).
- Branch: `git -C <path> checkout <branch>` (gh repo clone takes no --branch).

## `vm usage` (model-usage reports)

- Clones private repo `OctopusDeploy/Cloud-Authentication-Claude-Plugins` (subpath
  `plugins/experimental/skills/model-usage/scripts`: `usage_report.py`, `session_html.py`) into
  guest `~agent/.cache/claude-sbx/model-usage` (shallow, wiped each run; optional ref pin from
  local dotClaude settings).
- Session enumeration: `list-claude-sessions.py` (30s exec timeout) lists
  `~/.claude/projects/**` transcripts; HTML report path pushes `/tmp/claude-sbx-model-usage-report*`
  then pulls via SFTP (120s summary timeout).
- **Port decision**: usage reporting is org-specific (private repo) — likely DROP from the Go port
  or keep behind a flag; document as excluded unless wanted.

## Update / install

- Velopack (GitHub Releases, OctopusDeploy org, gh-token-authenticated install.ps1); `--pre-release`,
  `--version`. Go port: pick own mechanism (e.g. plain GitHub Releases + self-update or just
  document manual install) — orthogonal to the vm backend.

## Diagnostics export

- `diagnostics export` → zip under `~/.claude-sbx/diagnostics/`: logs, system info, merged config
  (cloud-init templates, ports, dotClaude settings, profiles), local overrides, output of
  `vm ls`/`version`. Includes local config — warning printed. Cheap to port; keep.

## Create pre-flight order (verified, VmCreateFlow.CreateFreshAsync)

1. Fresh 6-char VM-name suffix; resolve names (`claude-sbx-<id>-<sfx>`, `claude-gw-<id>-<sfx>`, vSwitch `claude-net-<id>`).
2. Git identity resolution (interactive prompt BEFORE long steps; persisted to gitignored local layer; per-repo `git -C <dir> config --get` honored; skipped when pentest consent gate active without `--with-repo`).
3. Orphaned workspace-disk decision: `--fresh-disk` → refuse; else prompt (default adopt=true) unless `--reuse-disk`.
4. Disk grow-only validation vs variant-aware golden baseline (15G/30G) — refuse shrink with clear error.
5. Steps 1–3, then early state checkpoint (Status=Provisioning, LastCompletedStep=3), then steps 4–18 with per-step checkpoints.

## ProxyAwareGuestExec (transport seam — collapses in Go)

- Wraps an in-guest agent command with proxy env (`HTTP_PROXY/HTTPS_PROXY/NO_PROXY/NODE_EXTRA_CA_CERTS`)
  around `sudo -iu agent bash -lc '<inner>'`. Step-label typed failure (`ProxyAwareStepFailedException`).
- In Go: one function `RunAgentCommand(vm, innerScript, opts)` over the SSH channel with env prefix —
  no transport enum needed.

## Go port exclusions to confirm with user

- `vm usage` — DROPPED (USER-CONFIRMED, see 20).
- Pentest golden variant — template available; decide keep/drop.
- Velopack self-update — DROPPED for v1 (USER-CONFIRMED, see 20); manual install.
- `vm tui`, diagnostics (keep diagnostics; drop tui).
