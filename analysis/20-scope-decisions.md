# 20 — Scope Decisions (user-confirmed, 2025-09-30)

Supersedes the open-decision notes in docs 12, 14, 16, 19.

## Confirmed by user

| Decision | Choice | Consequence |
|---|---|---|
| Pentest golden variant | **KEEP** | imageVariant=pentest → `pentest-sandbox` golden key; template already in reusable/; `vm build` builds all configured goldens; `requireRepoConsent`/`injectGitCredentials:false` honoured |
| `vm usage` (model-usage reports) | **DROP** | No private-plugins-repo dependency; `list-claude-sessions.py` + `VmUsageReportService` not ported; `ScriptsRepoSlug` coupling gone |
| Self-update | **DROP for v1** | No Velopack; install stays manual (`install.ps1` one-liner); add a checker later if wanted |
| v1 secondary verbs | **mount/unmount (SMB) + vm resize + vm options** | Win32 MPR P/Invoke in scope; `Set-VM*`/`Resize-VHD` sizing in scope; SQL auto-start view/set in scope |

## Deferred to post-v1 (NOT in the initial build)

- `vm desktop` (RDP + DPAPI .rdp + mstsc) — doc 10/19 keeps the full spec for later
- `vm recover` (WSL2 `wsl --mount`)
- `vm disk ls/rm/prune` group (workspace-disk management beyond create/rm defaults)
- `diagnostics export`
- Self-update checker

## v1 verb surface (final)

Core: `vm [id]` (shorthand run), `new`, `build`, `ls`, `start`, `stop`, `rm`, `run`, `shell`,
`exec`, `ssh`, `code`, `sync push|pull`, `secret add|list|remove`, `logs`, `gateway logs`,
`gateway allow list|add|rm`, `options`, `resize`, `mount`, `unmount`.
Excluded entirely: `desktop`, `recover`, `disk group`, `usage`, `update`, TUI, docker backend, macOS.

## Still open (design ratifications — recommendations in docs, awaiting user nod)

1. Gateway SSH user: unify on `agent` (today C# uses `ubuntu` on the gateway) — doc 07.
2. Golden build architecture: base Ubuntu VHDX + NoCloud seed + differencing clones (doc 15 PoC list).
3. SSH channel: x/crypto/ssh+SFTP in-process; ssh.exe only for interactive TTY — doc 07.
4. SSH config block PRUNED on `vm rm` (diverges from C# which leaves it) — doc 14.
5. Keep `~/.claude-sbx/` layout + state field names for compatibility — doc 17.
6. `pwsh` preferred with `powershell.exe` fallback — doc 03.


## Design ratifications (second decision round, user-confirmed)

| Decision | Choice | Consequence |
|---|---|---|
| Gateway SSH user | **`agent` everywhere** | Gateway golden gains an `agent` user with passwordless sudo (same shape as the sandbox golden); one SSH user/key install path; supersedes the `ubuntu` gateway-user notes in 07 |
| SSH channel | **Hybrid** | x/crypto/ssh + pkg/sftp in-process for captured execs/pushes; shell out to ssh.exe only for interactive TTY (`vm shell`, claude launch, log follow) |
| State root | **`~/.agent-sbx/`** (new, not ~/.claude-sbx) | Go CLI fully independent of the .NET CLI; both can coexist on one host |
| State schema | **Clean schema** | Evolve fields freely (drop macOS/legacy fields); schema version starts at 1; no C# back-compat |
| Binary name | **`asb`** (agent sandbox) | New command name; verb surface unchanged (`asb vm new`, `asb vm run`, …) |

## Previously-ratified design recommendations (now confirmed by these choices)

- SSH config block PRUNED on `vm rm` (doc 14) — stands.
- pwsh preferred, powershell.exe fallback (doc 03) — stands (last open item; no further user input needed unless vetoed).
- VM factory: base Ubuntu VHDX + NoCloud seed + differencing clones (doc 15) — stands; PoC required.
