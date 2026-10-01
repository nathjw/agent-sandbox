# ASB-SPEC-11: Warm Run & Lifecycle

## `vm start [<id>]` (unelevated)

1. Load state (none → "No state for sandbox '<id>'", exit 1).
2. Host-uplink reconcile (ensure/reconcile-host-nat; best-effort; failure → warn + continue).
   (There is NO lockdown drift guard: every ACL address is a CLI-owned constant — §hyperv-firewall.)
3. **Gateway first** (`Start-VM`, wait Running) — egress must be up before the workload.
4. Gateway warnings (never fatal): readiness probe (poll; not-ready → "Gateway '<id>' is not
   serving: <check>. Egress will fail until it recovers — run 'asb vm status <id>'…") + disk
   health (§gateway).
5. **Sandbox VM** start.
6. Clock push both guests: `sudo date -u -s @<epoch>` (best-effort; Hyper-V Time Sync is
   primary, htpdate steady-state).
7. Drift advisories (never fatal): template stale (`state.refresh.templateImageHash ≠ current hash` →
   "…lacks any fixes made since… recreate when convenient"); CA expired/expiring
   ("…every TLS connection through the gateway fails…").

## `vm stop [<id>]` / `vm stop --all`

- Stop sandbox first (workload quiesces before egress disappears), then gateway.
- `--all`: resolve running-VM names once (authoritative snapshot); skip sandboxes whose both VMs
  are confirmed stopped; resolution failure → attempt every sandbox; per-sandbox best-effort
  (failures recorded, loop continues).

## `vm run [<id>] [-w <name>] [-- <claude args…>]`

1. Preflight: state exists; platform guard.
2. Start VMs (gateway-first sequence as §warm-run, including guards/clock/drift warnings).
2.5 **hostServices pre-check (BEFORE any VM starts)**: resolve the profile's hostServices; if
   the resolved set ≠ `state.hostServices`: unelevated → print remediation
   ("hostServices changed — re-run elevated: asb vm run <id>") + exit 5; elevated → re-run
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
   The allowlist include is re-rendered + pushed from the profile on EVERY run (cheap, seconds;
   no hash gate).
4. Gateway-readiness probe (blocking; typed timeout error).
5. Active workspace resolution: `-w <name>` (default `default`) — EXISTING workspaces only;
   `vm run` cannot create one (use `vm workspace new`). ADOPT NEVER MUTATES the workspace
   record (hostPath and agent are fixed at creation).
6. Launch the workspace's recorded agent: resolve `~/.asb/agents/<agent>` → run
   `install` (idempotent, proxy-aware, on-demand for non-baked agents) → `health` check →
   interactive launch via the agent's `run` shape (`{agentHome}`, `{workspace}`, `{args}`).
   `--agent` is NOT allowed on run.

## Claude launch (interactive TTY via ssh.exe)

```
ssh -t -i <key> -o StrictHostKeyChecking=no -o UserKnownHostsFile=NUL agent@<vm>.mshome.net
  "bash -lc '<quoted inner>'"
inner = cd '{workspace}' && <agent run shape with {agentHome}={ws}/agent-home and {args}>
(e.g. claude: `cd /data/workspace/default && claude --settings /data/workspace/default/agent-home/settings.json …`)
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
