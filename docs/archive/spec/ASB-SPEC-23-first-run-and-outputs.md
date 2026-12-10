# ASB-SPEC-23: First Run, Seeds & Output Shapes

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Everything a fresh machine needs before the first `vm new`, and the exact machine-readable
output shapes. (Consolidates the scattered "first install seeds…" statements into one contract.)

## First run (implicit, on ANY command)

The first `asb` invocation on a host performs, in order, before the command's own work:

1. Create the `~/.asb/` skeleton (§host-layout tree; missing dirs created as touched —
   `profiles/`, `agents/`, `logs/` created eagerly; the rest lazily).
2. Seed `~/.asb/profiles/default/` IF ABSENT — never overwritten once present:
   - `ports.json` (safe toolchain-adjacent additions on top of the §13 baked
     defaults — cert revocation endpoints, NuGet/feedz, Terraform registry,
     Go module proxy, MCP catalogs, tool docs):
     ```json
     {
       "hostServices": [],
       "networkAllow": {
         "anthropic": [
           "claude.ai",
           "downloads.claude.ai",
           "mcp-proxy.anthropic.com"
         ],
         "certificates": [
           "digicert.com",
           "*.digicert.com"
         ],
         "packages": [
           "nuget.org",
           "api.nuget.org",
           "feedz.io",
           "f.feedz.io",
           "registry.terraform.io",
           "proxy.golang.org",
           "sum.golang.org"
         ],
         "mcps": [
           "context7.com"
         ],
         "docs": [
           "docs.renovatebot.com"
         ]
       }
     }
     ```
   - `profile.json`:
     ```json
     { "injectGitCredentials": true }
     ```
3. Seed `~/.asb/agents/<name>/` for each seed-set agent IF ABSENT
   (§13 `agents.SeedAgentNames()`: `claude`, `codex`, `opencode` — the EXACT
   manifests live in one table in the code):
   - `claude`:
     ```json
     {
       "name": "claude",
       "install": "claude --version >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash",
       "run": "claude --settings {agentHome}/settings.json {args}",
       "health": "claude --version"
     }
     ```
   - `codex`:
     ```json
     {
       "name": "codex",
       "install": "codex --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @openai/codex",
       "run": "codex {args}",
       "health": "codex --version"
     }
     ```
   - `opencode`:
     ```json
     {
       "name": "opencode",
       "install": "opencode --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @opencode/cli",
       "run": "opencode {args}",
       "health": "opencode --version"
     }
     ```
   - `config/` — empty directory per agent (an empty config seeds nothing).
     NOTE: `go:embed` cannot embed an empty dir — the CLI materializes it at
     seed time with an explicit mkdir.
   TUI-first agents (codex, opencode) carry no `{agentHome}` token (the
   launch wrapper handles cwd) and install via `npm --prefix ~/.local`
   (Ubuntu's system npm prefix /usr is root-owned; the sandbox agent user
   must install without sudo — `~/.local/bin` is already on PATH).
   Seeding is content-addressed-if-absent: the CLI writes these files only when missing;
   a user's edits are never clobbered.
4. Probe Hyper-V availability (§vm-factory) — only for verbs that need it (§cli gating).

No interactive first-run experience: no wizard, no prompts. `vm new` fails with the standard
"missing --profile/--agent" usage error if the operator skips them; the error message lists the
available profiles/agents (which after first run is exactly `default` / `claude, codex, opencode`).

## Agent install network note

An agent whose `install` downloads artifacts (e.g. codex via npm) can only succeed for hosts
whose download endpoints are in the effective allowlist. The default allowlist covers
claude/anthropic/npm/github — codex-class installs work if their registry host is added to the
profile's `networkAllow`. The health-check failure message must include this hint when the
install ran but `health` failed:
"agent '<name>' failed its health check: <stderr>. If it was installed from a download host,
that host may not be in the profile's networkAllow."

## Machine-readable output shapes

### `vm list --json`

```jsonc
{
  "sandboxes": [
    {
      "id": "my-project",
      "status": "Ready",                    // state.status
      "vms": { "sandbox": "Running", "gateway": "Running" },   // live Get-VM state
      "ips": { "sandbox": "10.42.5.10", "gateway": "10.42.5.2" },
      "profile": "cloud-authentication",
      "network": "nat",                     // CONSTANT (single egress topology; not state-derived)
      "workspaces": [ {"name":"default","hostPath":"C:\\repos\\my-project","agent":"claude"} ],
      "hostServices": [ {"name":"litellm","port":4000} ],
      "sizing": { "cpus":8, "memoryBytes":17179869184, "diskBytes":53687091200, "workspaceDiskBytes":53687091200 }
    }
  ]
}
```

### `vm secret list [<scope>] --json`

```jsonc
{
  "scope": "global",                        // resolved scope name (global | <id>)
  "secrets": [
    { "logicalName": "github-token", "bindings": [
        {"targetHostPattern":"api.github.com","headerName":"Authorization","scheme":"token"},
        {"targetHostPattern":"github.com","headerName":"Authorization","scheme":"basic","basicUsername":"x-access-token"},
        {"targetHostPattern":"codeload.github.com","headerName":"Authorization","scheme":"basic","basicUsername":"x-access-token"} ] }
  ]
}
```
(Names + binding metadata only; NEVER values.)

### `vm workspace list <id>` (plain)

```
NAME       AGENT     HOST PATH
default    claude    C:\repos\my-project
feature-x  claude    -
```

### Create completion banner (exact layout)

```
Sandbox '<id>' is ready.

  sandbox VM   asb-sbx-<id>-<sfx>   10.42.<N>.10   <Running>
  gateway VM   asb-gw-<id>-<sfx>    10.42.<N>.2    <Running>
  profile      <name>
  workspace    default → /data/workspace/default  (agent: claude)
               host: C:\repos\my-project
  ssh          ssh -i "<key>" -o StrictHostKeyChecking=no -o UserKnownHostsFile=NUL
                 -o ServerAliveInterval=30 -o ServerAliveCountMax=6
                 agent@<sandboxVm>.mshome.net
  next         asb run <id>            (launch the workspace agent)
               asb run <id> -- -c      (forward args to the agent)
               asb code <id>           (VS Code Remote-SSH)
```

## Version & build stamping

- Single source: the Go module's `debug.ReadBuildInfo` / ldflags `-X main.version=<semver>`
  (CI-stamped). `asb version` prints `<semver>+<short-commit>` (dev builds: `0.0.0-dev`).
- `.build-info.json`'s `asbVersion` is stamped at template build time from the same value;
  informational only (never a rebuild trigger).

## Debug surface

- `--debug` flag on the root command: file-log level → debug; PowerShell invocations logged
  with the FULL script body (%q-escaped — multiline bodies appear as \n escapes in one
  record; values never logged, the redaction invariant holds by construction; the earlier
  firstLine-truncated form hid exactly which query ran — e.g. the VM-snapshot loop showed
  only its first line). SSH argv logging is covered by the same no-values rule; the per-
  invocation log carries verb/exit/duration.
- **Console timing mirror (2026-10-09)**: under `--debug` the console shows WHERE the time
  goes, beyond the per-step `[step-id] done in <d>` lines:  - `[<step>.<sub>] <what> — done in <d>` — every expensive sub-step (RunFlow.SubStep):
    vm-query / start-gateway / start-sandbox / clock / drift under `start`; hostservices;
    per-gate sub-steps under `refresh` (ca / git-identity / secrets / allowlist /
    agent-config — a gate SKIP only logs `gate=<x> unchanged` to the file log);
    readiness.probe; agent.install-health. A failed sub-step prints
    `[<step>.<sub>] FAILED in <d>: <err>`.
  - `[pwsh] took=<d> script=<name> args=<n>` — EVERY PowerShell spawn's duration (the
    spawn cost dominates host-side steps).
  - `[ssh] <vm> exec took=<d> exit=<n>` — every guest SSH exec (the round-trip dominates
    guest-side steps).
  All lines also land in the invocation file log (`timing sub=…`, `powershell took=…`,
  `guest=… exec … took=…`) regardless of `--debug` — the file log remains the primary
  diagnostic surface; the console mirror is the at-a-glance view.
- **`asb sync` phase timings (2026-10-09)**: every §12 phase announces (`sync: <what>`)
  and, under `--debug`, prints `[sync.<phase>] done in <d>`. Phases: reach / inspect /
  divergence / stash / transfer (push: with inline leg progress — host export, SFTP push
  size, guest install; pull: export / transfer) + a completion line with branch + 12-hex
  head. File log: `timing sync=<phase> took=…` + `timing sync-leg=<leg> took=…`. The verb
  rides the task TUI (`app.TaskConsole` → spinner + live phase lines, same UX as
  `asb new`); `--debug` and non-TTY degrade to plain lines so the `[sync.*]` timings stay
  visible.
- **Hyper-V spawn budget (2026-10-09)**: hot paths (run/shell/exec/sync/logs/diag/stop)
  resolve VM state + mgmt IP through an INVOCATION-SCOPED snapshot (`internal/app/
  vmsnapshot.go`): `hyperv.Service.SnapshotVMs` returns state + IP for N VMs in ONE pwsh
  spawn (`name|state|ip` lines), `VMSnapshot` serves every later lookup from memory with a
  live-query miss path (a stopped VM reports no adapter IP; the first post-start lookup
  pays one spawn and caches it; negative results — not-found — are cached too). Every SSH
  dial previously re-resolved its IP through its own ≈3 s `Get-VMNetworkAdapter` spawn;
  the run flow now takes one snapshot at entry and `resolveVMIP` is cache-backed. Create is
  EXEMPT (its VMs do not exist until mid-pipeline; it keeps the live resolver). CIM
  (root\virtualization\v2) remains a future variant if the cmdlet path ever needs replacing
  — the snapshot shape does not change. The agent TTY launch rides the flow's snapshot
  (`LaunchAgentTTY(…, snap)`) — the last separate Get-VMNetworkAdapter spawn on the run
  path (the launch dial target) is gone; standalone callers get a one-VM snapshot.
- Env: `ASB_DEBUG=1` (equivalent of `--debug`), `ASB_STATE_ROOT=<dir>` (overrides `~/.asb/` for
  tests/e2e), `NO_COLOR` honored (disables ANSI color in console + gateway-log colouring).

## Install / uninstall (manual; no self-update)

- `install.ps1` (repo-root artifact, CI-published alongside releases): downloads the release
  zip for the pinned version, extracts `asb.exe` to `%LOCALAPPDATA%\asb\bin`, adds that dir to
  the user PATH (registry), prints `asb version` to verify.
- `uninstall.ps1`: removes the PATH entry + the bin dir. Does NOT touch `~/.asb/` (state,
  secrets, disks survive; explicit `asb delete --forget` / disk cleanup is the operator's act).
- Release layout (CI): `asb_<version>_windows_amd64.zip` containing `asb.exe` +
  `install.ps1`/`uninstall.ps1` are separate repo-root scripts fetched by the one-liner.
