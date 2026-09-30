# ASB-SPEC-11: Warm Run & Lifecycle

## `vm start [<id>]` (elevated paths only when needed)

1. Load state (none → "No state for sandbox '<id>'", exit 1).
2. Host-vNIC lockdown guard (§hyperv-firewall reconcile): drift+ports → elevated re-apply;
   ElevationRequired → hard-stop (exit 5, remediation shown; NO auto-elevation).
3. Host-uplink reconcile (ensure/reconcile-host-nat; best-effort; failure → warn + continue).
4. **Gateway first** (`Start-VM`, wait Running) — egress must be up before the workload.
5. Gateway warnings (never fatal): readiness probe (poll; not-ready → "Gateway '<id>' is not
   serving: <check>. Egress will fail until it recovers — run 'asb vm status <id>'…") + disk
   health (§gateway).
6. **Sandbox VM** start.
7. Clock push both guests: `sudo date -u -s @<epoch>` (best-effort; Hyper-V Time Sync is
   primary, htpdate steady-state).
8. Drift advisories (never fatal): template stale (`state.TemplateImageHash ≠ current hash` →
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
3. Warm refresh — hash-gated, persist hash ONLY after successful push; legacy/null hash =
   force push. The hash gates ARE the fast path: an unchanged sandbox re-pushes nothing, so
   the core path is fast by construction (no skip flag):
   - **CA material** `sha256(certPem+"\n"+keyPem)`: re-install gateway (cert+key) + sandbox (cert).
   - **Git identity** `sha256(name+"\n"+email)`: re-apply.
   - **Secrets** canonical hash (§secrets): re-push the merged secret include (single-pass).
   - **Gateway policy** `sha256(renderedBody)`: re-render + push include; effective allowlist
     recomputed (defaults ∪ the sandbox's profile ∪ hostServices ∪ state.Allowlist); state.Allowlist +
     PolicyHash persisted from the SAME render.
   - **hostServices reconcile**: resolved set ≠ persisted set → elevated re-apply of the egress
     lockdown's per-port allows only (§hyperv-firewall; the Default-Switch lockdowns are
     address-free and never need re-apply); unelevated → skip + keep persisted set.
     lockdown re-apply (§hyperv-firewall); unelevated → skip + keep persisted set (pre-flight
     should have demanded elevation).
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

The retired CLI kept a `.lifecycle-cache/` stamp to skip redundant refresh work. v1 skips it:
state-only checks + the hash gates are the source of truth. Add later if profiling demands.
