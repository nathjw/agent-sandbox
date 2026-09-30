# 18 — Review Blockers Filled (implementation contracts)

Fills the 10 blockers from `../review/REVIEW.md`. All facts VERIFIED against source; file:line cited.

## B1. PowerShell argv contract (full, replaces the addendum in 03)

Argv (each element a separate process argument; see PowerShellRunner.BuildArguments :42-53):
```
[ "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
  "& { <scriptBlock> }",                       # script wrapped in & { … }
  "--",                                        # separator
  <escapedArg1>, <escapedArg2>, ... ]          # positional args, EACH escaped
```
- Binary probe: try `pwsh`, fall back to `powershell.exe` (Windows); probe = run
  `<bin> -NoProfile -Command $PSVersionTable.PSVersion` (real execution, result cached).
- Escaper `EscapeForPowerShellCommand` (:80-97): empty → `''`; bare (no whitespace `'` `"` `` ` `` `,` `;`) → verbatim; else `'…'` with `'`→`''`. POSIX-style `'O''Brien'` idiom equivalent.
- Non-zero exit → throw naming the script + stderr.

## B2. Golden build-info (F2/F9 extension)

- Hash string: `"imageKey=<key>\n" + <expanded template>` (ONLY inputs; VERIFIED :183-197).
- Image keys: `sandbox`, `gateway`, `pentest-sandbox` (`VmBuildInfoSet`). Unknown variant throws.
- Build-info file `~/.claude-sbx/vm-sandboxes/.vm-build-info.json`: shape `{"Images": {<key>: {GoldenVmName, ContentHash, BuiltAt, ClaudeSbxVersion}}}`; legacy flat shape detected and migrated. Selective `--images` rebuilds only named keys and PRESERVES unselected persisted entries (seed from every persisted entry, overwrite only selected).
- Each rebuild: fresh suffixed name `<base>-<6hex>`; delete old by previously-persisted suffixed name; persist new name. Clone reads GoldenVmName from build-info.

## B3. VmCreateContext — the step-pipeline data handoff (VERIFIED VmCreateContext.cs)

Constructor-injected (immutable for the run): `StateStore`, `Input (VmContext)`, `SandboxVmName`,
`GatewayVmName`, `VSwitchName`, `GitIdentity`.
Mutable (set by steps, read by later steps):
`BuildInfoSet` (step 1), `SandboxGolden`/`GatewayGolden` (VmBuildInfo; step 1), `Octet`/`SandboxIp`
(10.42.N.10)/`GatewayIp` (10.42.N.2) (step 2), `CaMaterial` (step 3), `HostAccessPorts`/
`HostServices` (resolved pre-lockdown), `State` (running VmSandboxState; seeded after step 3,
mutated via `State = State with {…}` then `CheckpointAsync(step, name)` persists).
`VmContext` (the CLI input record) fields: Id, Profile, WorkspacePath, WorkspaceName, Repo, Branch,
Cpus (int, 0=unset), Memory, Disk, WorkspaceDiskSize, Recreate, ReuseDisk, FreshDisk, WithRepo,
LaunchClaude (default true), InitialSecretBindings, AllowlistAdditions, Fast, DebugPassword
(Secret), ProfileManifest, SqlAutoStart (resolved bool?), NetworkType, ExternalNic.
Go: a struct threaded through the 18 steps with the same lifecycle (seed after step 3, per-step checkpoint).

## B4. The FOUR in-guest invocation shapes (VERIFIED GuestShell.cs; doc 07 had only one)

1. **RootBashScriptInvocation** (:307): argv `[sudo, bash, -c, <scriptBody>, <name>, <args>…]` —
   exec-argv path (multipass exec today; Go: SSH with argv). NO login shell, NO base64 needed —
   argv elements pass through intact. `$0` = `<name>` labels the script. Used for
   prepare-workspace-disk.sh, apply-egress-masquerade.sh, hosts-block rewrite.
2. **AgentExecArgs** (:177): argv `[sudo, -iu, agent, bash, -lc, <innerScript>]` — ONE shell layer,
   inner passed verbatim as the final argv element. Login shell required so `$HOME`/PATH load from
   the agent profile. Bundle exporter/installer/applier use this + `WrapScriptWithArgs` as inner.
3. **AgentLoginShellCommand** (:163) / **LoginShellCommand** (:194): STRING form for the
   shell-re-parsed transports. `sudo -iu agent bash -lc '<SingleQuote(innerScript)>'` (multipass
   exec → string) vs `bash -lc '<SingleQuote(innerScript)>'` (direct ssh already connects AS
   agent). The whole string is ONE argv element; the remote shell re-parses it.
   **The base64 rule**: when a multi-statement body rides `bash -lc` (login-shell re-parses and
   space-joins args WITHOUT quoting), the outer shell would expand `$var` at empty scope —
   cross-statement references break. Shield with:
   `echo "<base64(body)>" | base64 -d | bash -s -- 'a1' 'a2'…` (**WrapScriptWithArgs** :226),
   args POSIX-quoted.
4. **PythonScriptStdinInvocation** (:266): `echo "<base64>" | base64 -d | python3 - 'a1'…` for
   merge-claude-json.py / list-claude-sessions.py over direct ssh.
ShellQuoting.SingleQuote (:24): `'` + value with `'`→`'\''` + `'` (POSIX, NOT the PS doubling —
different escaping for guest-shell vs PS-boundary!).

## B5. File push / command runner seam (extends 07)

- `IGuestFilePusher` (exec-transport): host temp `claude-sbx-push-<hex>` (optionally restricted
  perms for secret content) → transfer → guest staging `/tmp/<unique>` → `sudo mv` → `sudo chmod`
  → `sudo chown`. Plus `RestartUnitIfPresentAsync(vm, unit, daemonReloadFirst)`: presence check =
  `systemctl list-unit-files <unit> --no-legend --no-pager` + grep for unit name (exit code alone
  unreliable — prints "0 unit files listed" with exit 0); then optional `daemon-reload` + `restart`.
- `IGuestCommandRunner` (ssh transport): captured (timeout-typed GuestCommandTimeoutException) and
  streaming variants over `ssh <alias> '<command>'` where alias = the provisioned config block.
- Go: one `Guest` client (SSH exec + SFTP with staged-finalize + host-temp perms) + `RestartUnit`.
- `RestartUnitIfPresent` callers: docker.service, squid.service, dnsmasq.service, smbd.

## B6. State schema — field-by-field (VERIFIED VmSandboxState.cs)

Positional record, JSON camelCase (SbxJsonContext defaults; enums persisted as NAMES via
JsonStringEnumConverter):

| Field | Type | Notes |
|---|---|---|
| Id | string | |
| SchemaVersion | int | `CurrentSchemaVersion = 1` |
| SandboxVmName / GatewayVmName | string | suffixed (`-<6hex>`) |
| VSwitchName | string | `claude-net-<id>` |
| CidrOctet | int | [2..254] |
| SandboxIp / GatewayIp | string | 10.42.N.10 / 10.42.N.2 |
| CaFingerprintSha256 | string | |
| Allowlist | []string | per-sandbox extra allow hosts |
| SecretBindings | []SecretBinding | sandbox-scope bindings snapshot |
| CreatedAt / UpdatedAt | RFC3339 | |
| HostAccessPorts | []int | **null-tolerant → empty** (backing-field guard) |
| HostServices | []HostServiceEntry | **null-tolerant → empty** |
| Workspaces | []VmWorkspace{Name,InVmPath} | **null-tolerant → empty**; `default` never listed |
| HostVnicIpApplied | string? | lockdown guard drift compare |
| ProfileName | string? | |
| ConfigBundleHash / PolicyHash / GoldenImageHash / CaMaterialHash / SecretsHash / GitIdentityHash / DesktopToolingHash | string? | hash gates (B7) |
| WorkspacePath | string? | host workspace dir |
| WorkspaceDiskPath | string | host VHDX path |
| Status | enum (name) | Provisioning/Ready/… |
| LastCompletedStep | int | + LastCompletedStepName |
| MacPfAppliedSandboxIp / MacPfAppliedBootId | string? | macOS only — EXCLUDE from Go schema |
| SqlAutoStart | bool? | |
| DesktopEnvironment | string? | last `--de` choice |
| NetworkTopologyVersion | int? | 1 = current; null = legacy |
| NetworkType | enum? | nat/external; null = legacy |
| HostSyncDirectory | string? | sync --path default |

Persistence (`VmStateStore` + `AtomicJsonFile` + `AtomicFileLock`): write `state.json.tmp` →
`File.Replace` moving prior to `state.json.bak` → on read, JSON parse failure falls back to `.bak`.
Cross-process write lock: `.lock` sidecar opened `FileShare.None`, 100ms poll, 30s timeout →
TimeoutException. `ListAsync` = NON-recursive `*.json` glob of `~/.claude-sbx/vm-sandboxes/*/state.json`
(.bak/.tmp excluded by glob shape; the dot-prefixed `.lifecycle-cache` dir name dodges the glob).
Go: `os.Rename` + write-temp + same fallbacks; lock via `LockFileEx` or a rename-based mutex.

## B7. VmSeedHashes — exact canonical forms (VERIFIED; NOT JSON)

All uppercase hex SHA-256 (`Sha256Hex`):
- policy: `sha256(renderedPolicyBody)` (the exact bytes WriteAsync deploys — RenderPolicy must be byte-identical).
- CA: `sha256(certPem + "\n" + keyPem)`.
- git identity: `sha256(name + "\n" + email)`.
- secrets: canonical form = bindings sorted Ordinal by (LogicalName, TargetHostPattern, HeaderName),
  each line `"{LogicalName}\t{TargetHostPattern}\t{HeaderName}\t{Scheme}\t{BasicUsername}\t{sha256(value)|<missing>}\n"`,
  outer `sha256(canonical)`. Value hash (not raw bytes) keeps secrets out of serialization; `<missing>`
  literal when the store has no value for the logical name.
- config bundle: SHA-256 stream over (relpath bytes ∥ content bytes) per file, paths sorted ordinal (13).
- golden: `"imageKey=<key>\n" + <expanded template>` (B2).

## B8. `vm sync` full coordinator semantics (extends 08; VERIFIED VmRepoSyncCoordinator)

- `--full` ⇒ `--force` (full re-mirror, complete non-thin bundle, runs even when "in sync").
- Already-in-sync no-op check: same branch+HEAD, no source WIP, clean destination → prints
  "already in sync", NO transfer. FIRES under `--force` too, but is BYPASSED by `--full`.
- Dirty/diverged destination without `--force` → refuse. With `--force`: destination prior state
  STASHED (recoverable via `git stash list`/`pop`; hint printed) on BOTH sides as applicable.
- Reachability probe before any transfer (sandbox Ready + VM reachable), no-WorkspacePath refusal,
  origin-mismatch refusal — both directions.
- Pull = same pipeline mirrored VM→host (guest export → host install via GitBundleService).
- Inspect-before-apply on BOTH sides (`inspect-repo.sh` → is_git_repo/is_dirty/origin/head/branch);
  marker-block parse contract: lines before the `CLAUDE_SBX_SYNC_METADATA` marker ignored; missing
  marker = fail-closed `is_git_repo=false`; broken exec maps to not-a-repo.
- Post-mirror: best-effort `git -C <dir> fetch origin` (non-throwing, offline-safe).
- Guest bundle in sticky /tmp owned by transfer user: removal via separate `sudo rm -f`, never chained.

## B9. Cloud-init wait + diagnostics contract (VERIFIED MultipassCloudInitWaiter + CloudInitDiagnostics)

- Per-VM: `cloud-init status --wait` exit 0 = clean; **exit 2 = degraded-done → warn + CONTINUE**
  (log `--long` output); anything else = failure.
- On failure: fetch `cloud-init status --long` (note `(no diagnostics)` when the fetch itself
  fails) + last 100 lines of `/var/log/cloud-init-output.log` (`sudo tail -n 100 --no-pager`,
  `(no output captured …)` when empty); collect per-VM results; if ANY failed →
  `CloudInitFailedException` listing per-VM role/name/exit/diagnostics ("cloud-init failed on N
  VM(s): <role> VM '<name>' exit <code>…").
- Clone boots: no cloud-init work (seedless) — Go: keep the check cheap (single status call, no
  wait) or drop for clones; keep full wait for golden builds.

## B10. `vm exec` / `vm ssh` contract (VERIFIED VmExecCommand)

- No command after `--` → exit **2** (conflicting usage), not 1. Requires-elevation path → 5.
- Captured (not streaming) execution; workspace `-w` must EXIST (require-exists verb); exit code,
  stdout, stderr propagated from the ssh result.
- `vm ssh` (no `--write`): print the rendered config block + one-liner; `--write`: idempotent
  marker-block replace in `~/.ssh/config`. Exact block content in 07.

## Cross-doc coherence fixes (from review §6)

- Host-records step: 13 (fixed in 09/12).
- "SFTP"→scp staged-finalize + gateway user `ubuntu` (fixed in 07).
- `xrdp.ini` (doc 10 typo `xrdi.ini` corrected in the original doc's text at review time; the
  sed target is `/etc/xrdp/xrdp.ini`, `max_bpp=16`).
- Build order in 00: gateway policy include (step 8) must come AFTER CA install (step 7) — the
  listed order is correct; the review's flag was about the *Go build-order suggestion*, which
  also sequences CA before policy. No change needed beyond this note.
- Pentest keep/drop: open decision for the user (both docs now point here).

## Addendum — per-call timeout map (from MultipassTimeoutPolicy; adapt to the Go SSH/Hyper-V verbs)

| Verb | Today | Go mapping |
|---|---|---|
| version/availability probe | 30s | Hyper-V probe 30s |
| list/info/get/set | 30s | Get-VM/info 30s |
| start | 300s | Start-VM + wait-running 300s |
| stop | 120s | Stop-VM 120s |
| delete/clone | 300s / 300s | clone (New-VHD+New-VM) 300s; delete 120s |
| transfer | 60s | SFTP push/pull 60s (bundles larger: bundle flows use their own budgets) |
| exec (streaming/captured default) | unbounded | SSH exec default unbounded; per-call deadline opt-in (GuestCommandTimeoutException family) |
