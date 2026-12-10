# ASB-SPEC-11: Warm Run & Lifecycle

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

## `vm start [<id>]` (unelevated)

0. **VM snapshot (2026-10-09, §15 hot path)**: `vm run`'s flow takes ONE Hyper-V snapshot
   at entry (`VMSnapshot`, `internal/app/vmsnapshot.go`): state + mgmt IPv4 for BOTH VMs in
   a single pwsh spawn (`SnapshotVMs`, `name|state|ip`). Every dialer in the invocation —
   readiness probe, warm refresh pushes, agent install/health, the TTY launch — resolves
   its IP through the cache (hit = zero spawns); a stopped VM reports no adapter IP, so the
   first post-start lookup takes one live query and caches it; not-found is negatively
   cached. Standalone `vm start` (no snapshot wired) keeps the per-call resolver.
   The IP rides the Default-Switch adapter ONLY and a resolution miss ERRORS — no
   state-IP fallback (the recorded IP is the host-unroutable privnet address; §04).
1. Load state (none → "No state for sandbox '<id>'", exit 1).
2. **Gateway first** (`Start-VM`, wait Running) — egress must be up before the workload.
   The VM state query rides the snapshot when wired (`Running()` per VM, cache-backed);
   the standalone path batches via `SnapshotVMs` (one spawn — the former `VMsRunning` thin
   wrapper folded into the app-level `vmRunningStates` helper in the 2026-10 P2 refactor).
   (The host-uplink NAT reconcile MOVED to the explicit `asb host natfix` verb, 2026-10-09 —
   a host-churn repair is not a per-start step; create still reconciles at the §10 network
   step. There is NO lockdown drift guard: every ACL address is a CLI-owned constant —
   §hyperv-firewall.)
3. **Sandbox VM** start.
4. Clock push both guests (cold starts only; two SSH dials on a warm start bought nothing):
   `sudo date -u -s @<epoch>` (best-effort; Hyper-V Time Sync is primary, htpdate
   steady-state).
5. Drift advisories (never fatal): template stale (`state.refresh.templateImageHash ≠ current hash` →
   "…lacks any fixes made since… recreate when convenient"); CA expired/expiring
   ("…every TLS connection through the gateway fails…").

Gateway readiness + disk health moved to the create pipeline (§10 gateway-proxy readiness,
blocking; §10 gateway-health disk advisory): create fails loudly on a gateway that cannot
serve, instead of warning on every run. `asb host natfix` is the manual repair for the
shared host egress stack (vNIC IP, NAT, prefix).

## `vm stop [<id>]` / `vm stop --all`

- Stop sandbox first (workload quiesces before egress disappears), then gateway.
- `--all`: resolve running-VM names once (authoritative snapshot); skip sandboxes whose both VMs
  are confirmed stopped; resolution failure → attempt every sandbox; per-sandbox best-effort
  (failures recorded, loop continues).

## `vm run [<id>] [-w <name>] [-- <claude args…>]`

1. Preflight: state exists; platform guard.
2. Start VMs (gateway-first sequence as §warm-run, including clock + drift advisories).
2.5 **hostServices pre-check (BEFORE any VM starts)**: resolve the profile's hostServices; if
   the resolved set ≠ `state.hostServices`: unelevated → print remediation
   ("hostServices changed — re-run elevated: asb run <id>") + exit 5; elevated → re-run
   `apply-firewall.ps1` (idempotent clear-then-add) + persist the new set, then continue.
3. Warm refresh — hash-gated, persist hash ONLY after successful push; null/missing hash =
   force push. The hash gates ARE the fast path: an unchanged sandbox re-pushes nothing, so
   the core path is fast by construction (no skip flag):
   - **CA material** `sha256(certPem+"
"+keyPem)` vs `security.caMaterialHash`: re-install
     gateway (cert+key) + sandbox (cert).
   - **Git identity** `sha256(name+"
"+email)` vs `refresh.gitIdentityHash`: re-apply.
   - **Secrets** canonical hash (§secrets) vs `security.secretsHash`: re-push the merged secret
     include (single-pass).
   - **Allowlist (HTTP + DNS, one gate)** `sha256(httpBody + NUL + dnsBody)` vs
     `refresh.allowlistHash`: both includes are re-rendered every run but PUSHED only on a
     hash miss (2026-10-09; previously pushed every run, ~2 s of staged swaps + HUPs). The
     hash covers both because they derive from the SAME merged entry set — one miss pushes
     the lockstep pair, so HTTP and DNS policy can never drift apart. Empty stamped hash
     (sandboxes created before the gate) = push once, then converge; create stamps the gate
     (§10) so a fresh sandbox's first run pushes nothing.
4. Active workspace resolution: `-w <name>` (default `default`) — EXISTING workspaces only;
   `vm run` cannot create one (use `vm workspace new`). ADOPT NEVER MUTATES the workspace
   record (hostPath and agent are fixed at creation).
5. Launch the workspace's recorded agent: resolve `~/.asb/agents/<agent>` → run
   `install` (idempotent, proxy-aware, on-demand for non-baked agents) → `health` check →
   interactive launch via the agent's `run` shape (`{agentHome}`, `{workspace}`, `{args}`).
   `--agent` is NOT allowed on run.
   **Stamp gate (2026-10-09)**: a successful install+health pass stamps
   `workspaces[].agentInstalledVM = <sandbox VM name>` (persisted right after the step, by
   the run flow). While the stamp matches the LIVE sandbox VM name the whole install+health
   exec is SKIPPED (it was a 5 s SSH round-trip behind a 3 s KVP IP probe per run,
   re-proving what the last run proved). Invalidation is natural — delete→new recreate
   keeps the state record but mints a NEW VM suffix → mismatch → the fresh clone installs;
   `vm workspace new` records start unstamped; a FAILED pass never stamps (next run
   retries). `--force-agent-install` forces the pass regardless (suspected-broken install,
   new agent manifest version).

(The gateway-readiness probe moved to create (§10 gateway-proxy): a gateway that cannot
serve fails create loudly; per-run, the warm refresh's pushes would fail anyway and surface
the same fault.)

## Claude launch (interactive TTY via ssh.exe)

```
ssh -t -i <key> -o StrictHostKeyChecking=no -o UserKnownHostsFile=NUL agent@<mgmt-ip>
  "bash -lc '<quoted inner>'"
(DIAL TARGET: the KVP-resolved mgmt IP, NOT `<vm>.mshome.net` — seedless clones keep the
template hostname so the per-VM `.mshome.net` A-record never registers, §04/§15. Resolve via
the VM's KVP snapshot; the name is a template-build-only fallback.)
inner = cd '{workspace}' && <agent run shape with {agentHome}=/data/.config/workspace/<name>/agent-home and {args}>
(e.g. claude: `cd /data/workspace/default && claude --settings /data/.config/workspace/default/agent-home/settings.json …`)
```
Login shell (env from /etc/profile.d: proxy, placeholders, COLORTERM) is deliberate. Exit code
propagated. Forwarded args = everything after a literal `--`.

## Clock sync summary

No NTP path exists (by design). Three layers: Hyper-V Time Sync integration (primary),
host clock push on start/run (bootstrap; works even when TLS can't validate), htpdate
unit (steady-state, through the proxy; RuntimeMaxSec recycle = recovery cadence).

## Lifecycle cache (v1: OMIT)

There is no lifecycle cache in v1: state-only checks + the hash gates are the source of
truth. Add later if profiling demands.
