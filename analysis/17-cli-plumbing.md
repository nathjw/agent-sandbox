# 17 — CLI Plumbing (exit codes, elevation, id resolution, status)

## Exit codes (VmExitCodes + guards)

| Code | Meaning | Source |
|---|---|---|
| 0 | Success | |
| 1 | Failure / no state (NoState == Failure) | |
| 2 | Conflicting sources (e.g. `--reuse-disk` + `--fresh-disk`) | VmExitCodes |
| 3 | Host platform not supported (Windows required) | VmPlatformGuard.NotSupportedExitCode |
| 4 | VM runtime not installed/available | MultipassService (Go: Hyper-V probe) |
| 5 | Not elevated | ElevationGuard |

## Elevation guard

- Windows check: process runs elevated (Administrators group membership / elevated token).
- Refused verbs: `vm new`, `vm rm` (elevation enforced BEFORE work; message lists exact remediation
  + notes read-only verbs need no elevation). **`vm build` deliberately does NOT demand elevation**
  (VERIFIED VmBuildCommand.cs:28 — the build itself is a plain VM-tooling workload with no Hyper-V
  cmdlets; Go port: keep it unelevated). `vm run` is normally unelevated
  but pre-flight demands elevation when a hostServices/hostAccess change is pending (refresh
  reconcile), and the reconcile re-checks before any privileged re-apply.
- Go: `IsElevated()` via token query (`golang.org/x/sys/windows` `OpenProcessToken` +
  `TokenElevation`).

## Sandbox id resolution (VmNameResolver)

- Every single-sandbox verb defaults the id to the **cwd basename**; explicit id/`--name` wins;
  cannot-infer → clear error naming the current directory. `vm new` uses `--name`; run/attach verbs
  use positional `<id>`.
- Preflight `EnsureStateAsync`: load state or "No state for sandbox '<id>'" + exit 1.

## `vm ls` data (VmLsCommand + VmUsageReportService)

- Scans state store; columns include Status (state file Status + live VM state via Get-VM),
  Network (NetworkType ?? Nat, lowercase), named workspaces, VM names, IPs. `--json` variant.
- Orphan VMs (suffixed instances matching prefix without state) surfaced in remove flow only.

## `vm status` health

- Sandbox side: rootfs headroom (`df -BM /`), workspace headroom (`df -BM /data`), VM state.
- Gateway side: the four readiness checks (12) run WITHOUT short-circuit (one row per check).

## Bootstrap/usage timestamps

- `SandboxConstants.TimestampFormat` used for usage files; `VmTimestampFormat` for state.

## Go CLI shape recommendation

- Single binary `claude-sbx` (or new name), `cmd` package per verb; shared `console` package
  (plain fmt + optional spinner — no Spectre equivalent needed; a tiny `\r`-based spinner).
- Config/state root **`~/.agent-sbx/`** (USER-CONFIRMED, doc 20; was ~/.claude-sbx): `sandboxes/<id>/state.json`,
  `secrets/<scope>/`, `ca/<id>/`, `workspaces/<id>.vhdx`, `ssh/`, `logs/`, `.build-info.json`.
- **Clean schema** (USER-CONFIRMED): evolve fields freely, drop macOS/legacy (MacPf*) fields,
  SchemaVersion starts at 1; no C# back-compat needed.

## Addendum (second pass) — lifecycle service (vm start/stop/stop-all)

**`vm start`** (VmLifecycleService.StartAsync):
1. Load state (NotFound → message + non-zero).
2. Legacy-gateway guard (refuse pre-egress-NAT state before any heal).
3. Host-vNIC lockdown guard `EnsureCurrentAsync` — re-applies Default-Switch lockdown when the
   host IP drifted AND host-access ports exist; `ElevationRequired` → hard-stop (no auto-elevation).
4. Best-effort host-uplink reconcile (ensure/reconcile-host-nat or external-switch presence + NAT).
5. **Gateway first**, then collect non-fatal warnings (readiness probe poll + gateway disk health),
   then **sandbox VM**.
6. Clock push to both guests (`sudo date -u -s @<epoch>`).
7. Drift advisories (never throw): golden stale (state.GoldenImageHash ≠ current build hash →
   "recreate when convenient"), CA expired / expiring-soon (CA notAfter from disk).
8. Lifecycle cache stamps (Running) — smart invalidation so refreshes don't re-run needlessly.

**`vm stop`**: sandbox first, then gateway (workload quiesces before egress disappears);
lifecycle cache stamps Stopped.

**`vm stop --all`**: per-sandbox loop, skipping sandboxes whose both VMs are confirmed stopped
(authoritative running-VM snapshot; resolution failure → attempt every sandbox), best-effort
per sandbox (failure recorded, loop continues).

Warnings surface as operator-visible lines, never failures (GatewayNotReady, GatewayDiskNearlyFull
"clear /var/spool/squid", GoldenStale, CaExpired/CaExpiring).

**Go note**: `VmLifecycleCache` (`~/.claude-sbx/vm-sandboxes/.lifecycle-cache/<id>`) is a
warm-run optimisation — a new port can start with state-only checks and add the cache later.
