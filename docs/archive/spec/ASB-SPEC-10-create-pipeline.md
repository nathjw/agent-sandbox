# ASB-SPEC-10: Create Pipeline (`vm new`)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

`asb new [--name <id>] --profile <name> --agent <name>
[--cpus N] [--memory <s>] [--disk <s>] [--workspace-disk <s>]`

Defaults: id = cwd basename. `--profile` and `--agent` are REQUIRED. `-w` is NOT allowed on
new: create always provisions the `default` workspace (with the given agent). Missing
`--profile`/`--agent` → exit 2 (usage). `-w` on new → exit 2. Conflicting flags: none.

## Pre-flight (before any step)

1. Platform + elevation guard (§cli): requires Windows + elevation (exit 3/5 with remediation).
2. Id resolution (`--name` or cwd basename; cannot-infer → error naming cwd; reject reserved
   `_global`).
3. VM-name suffix: fresh 6-char `[a-z0-9]` crypto-random per create (fresh
   `.mshome.net` DNS record); names `asb-sbx-<id>-<sfx>`, `asb-gw-<id>-<sfx>`, vSwitch
   `asb-net-<id>` (no suffix); names persisted in state.
4. Profile: `--profile` is REQUIRED (no defaulting);
   No picker, no defaulting: `--profile <name>` must name an existing profile in
   `~/.asb/profiles/` (missing → error listing available profiles). Load its manifest
   (`injectGitCredentials`). `--agent <name>` must name an existing agent
   in `~/.asb/agents/` (missing → error listing available agents). Both are recorded:
   `config.profileName` on the sandbox, agent on the default workspace record.
5. Git identity resolution (BEFORE long steps so an interactive prompt lands up front):
   host git config (`git -C <repoDir> config --get user.name/email` when the workspace's
   hostPath exists) → persisted `~/.asb/git-identity.json` → interactive prompt (persisted
   after answer).
6. Workspace-disk decision (IMPLICIT; unchanged by the state-adoption path): a VHDX exists for the id → adopt it (disk ensure + prep
   are idempotent; nothing is deleted or prompted); none → create a new one. Adoption is always implicit; a brand-new disk for an id whose disk exists is achieved by
   deleting the disk first (`vm delete --delete-disk` or the `vm disk` group, §workspace-disks).
7. Grow-only check: `--disk` < template disk baseline (15G) → refuse with
   both values.
8. Existing state for the id with LIVE VMs → REFUSE (exit 1: "sandbox '<id>' exists — run
   'asb delete <id>' first"). An orphaned state (VMs gone) is ADOPTED instead — see 9.
9. EXISTING state.json for the id whose VMs no longer exist (orphaned state — the delete
   flow's teardown ran, or VMs were removed manually) → ADOPT it: replace `vms` — fresh VM-name
   suffix (fresh .mshome.net DNS), fresh Get-VM-able NICs — and PRESERVE `config`,
   `workspaces`, `workspaceDisk`, `security` (octet/IPs, disk path, sizing, profile,
   workspaces, console password all ride along). This is the recreate path: `vm delete` (which PRESERVES
   state.json) followed by `vm new` rebuilds the VM pair with everything else intact. A state
   with VMs still PRESENT never reaches here (refused at 8).

## Steps (stable IDs, run in a defined order)

Steps have STABLE string IDs (never renumbered — logs, state, and docs reference them); a
create run is just an ordered list of step IDs. Each step logs `[step-id] <description>`;
checkpoint = persist the running state record after the step. Steps are idempotent-by-rerun.

| ID | Step | Actions |
|----|------|---------|
| `templates` | Ensuring template images are fresh | §vm-factory build-if-changed (sandbox + gateway); stamps template names+hashes into the create context |
| `network` | Setting up network | `ensure-network.ps1 <privateSwitch> <egressSwitch> <hostIp> <cidr> <natName>` (one invocation: private vSwitch + egress switch + static host IP + NetNat); allocate CIDR octet (scan state store, [2..254], exhaustion → clear error); stamp octet/sandboxIp/gatewayIp; stamp `hostServices` snapshot (resolved from the profile — the warm-run reconcile's baseline) |
| `ca` | Generating certificate authority | §gateway CA generate; stamp CA material + fingerprint |
| — | Early state checkpoint (quiet) | Persist state: Status=Provisioning, `security.caFingerprint`, `security.secretBindings`, timestamps — so a kill leaves `vm list`/`delete`/`shell` something to operate on |
| `clone` | Cloning the VM pair | §vm-factory clone (parallel): differencing VHDXs, NICs cold-attached (mgmt+privnet both; +egress for the gateway), workspace VHDX ensure+attach (sandbox), sizing (sandbox: resolved cpus/memory/disk; gateway: template defaults), start both; stamp `vms` (names/ips/vSwitch/octet), `config.sizing`, `workspaceDisk`, `refresh.templateImageHash` |
| `gateway-network` | Configuring the gateway network | cheap `cloud-init status` probe on both clones (seedless; catches a bad template; failure
      diagnostics per §vm-factory `cloud-init` anchor) → privnet netplan (no route/DNS) → read egress NIC MAC (Hyper-V; MUST exist) → egress netplan (static shape §network-model; DETACHED apply + route-settle poll) → `apply-egress-masquerade.sh <mac>` (60 s deadline; MASQUERADE + INPUT lockdown + MSS clamp + persist) |
| `gateway-proxy` | Configuring the gateway | combined PEM → squid path 0440 root:proxy → restart squid (first start; cache-init drop-in fires) → render allowlist include (§gateway) + push validate-swap-reconfigure → push merged secret include (single-pass) + stamp `security.secretsHash` → readiness probe (blocking); the wiring stamps `refresh.allowlistHash` over both rendered includes (the create push IS the first push — the first `vm run` must not re-push identical bodies; §11 allowlist gate) |
| `gateway-health` | Checking gateway health | disk-health advisory (§gateway rootfs budget; warn-only — moved off the vm-run cold-start path 2026-10-09, a filling gateway rootfs is a create/refresh-time concern) |
| `sandbox-config` | Configuring the sandbox | privnet netplan (static 10.42.N.10/24, route+DNS via gateway; DETACHED apply + IP poll) → §sandbox-config proxy env files + htpdate enable + docker restart-if-present → CA cert → trust store + `update-ca-certificates` |
| `bootstrap` | Applying bootstrap | git identity apply (as agent, POSIX single-quoted values, never unescaped); stamp `refresh.gitIdentityHash` |
| `firewall` | Applying firewall | `apply-firewall.ps1 <sandbox> <gateway> <privateSwitch> <gatewayIp> <egressSwitch> <egressPrefix> <hostIp> <hostServiceTcpPortsCsv>` — the whole composition in one invocation (§hyperv-firewall) |
| `workspace` | Provisioning the default workspace | prepare-disks.sh (§sandbox-config) → host key ensure + authorized_keys install + `~/.ssh/config` block → resolve the default workspace (NO `-w` on create) and record `{name, inVmPath, hostPath, agent, createdAt}` in state.workspaces → repo install (§repo-sync, implicit source: cwd repo bundle-push, else empty) → seed agent `config/` into `/data/.config/workspace/<name>/agent-home/` (agent `install` + `health` DEFERRED to the first `vm run` — the ordering note below explains why; §12 mirrors this) |
| `ready` | Saving sandbox state | final Status=Ready write |

Run order: `templates → network → ca → [checkpoint] → clone → gateway-network → gateway-proxy →
gateway-health → sandbox-config → bootstrap → firewall → workspace → ready`.

Rationale for the grouping: each step is one retryable unit whose sub-actions share a failure
domain (gateway software config; sandbox software config; the workspace as a produced
artifact). Sub-actions inside a step are individually idempotent, so a re-run covers a partial
failure. `gateway-network` absorbs the standalone cloud-init probe: clones are seedless, so the
probe is a pre-flight of the same SSH session that pushes the netplans.

Ordering note: `firewall` comes AFTER `bootstrap`/`workspace` on purpose — nothing before it
needs egress (repo install is a local bundle-push over the SSH channel; agent install/health
run on the NEXT `vm run`), so the privnet NIC stays permit-all during provisioning and the
deny-by-default posture locks in at the end. The proxy env files pushed by `sandbox-config`
only take effect for later logins.

## Post-pipeline (create tail)

- Sandbox connectivity probe (SSH reachable, privnet route live).
- `vm new` does NOT launch Claude — creating a sandbox and starting a Claude session are
  separate acts. Launch via `vm run` (immediately after create, or any time later).
- Completion banner: id, VM names, IPs, default workspace (name/inVmPath/hostPath/agent),
  profile, ssh block/one-liner, next-step hints (launch via `asb run <id>`).
- Console password (ALWAYS provisioned, both VMs): generate 24 chars `[A-Za-z0-9-_=+.]
  (crypto-random) → persist in `state.config.consolePassword` (PLAIN TEXT in state.json — operator
  convenience, accepted trade-off) → stage `/root/.asb-chpasswd` (0600) → `chpasswd < file &&
  shred -u` (never argv) → sshd drop-in `/etc/ssh/sshd_config.d/99-asb-no-password-auth.conf`
  (`PasswordAuthentication no`) + restart ssh. Purpose: Hyper-V VM Connect console login for
  both VMs; SSH stays key-only. State adoption (preflight 9) reuses the persisted password (same chpasswd again).

## Create context (the struct threaded through steps)

Immutable: StateStore, Input (all CLI flags + resolved profile manifest), VM names + vSwitch
(they seed `vms`), GitIdentity. Mutable (set by steps, read later): BuildInfoSet,
SandboxTemplate/GatewayTemplate, octet + IPs (seed `vms`), CaMaterial (seeds `security`),
HostServices, State (seeded after step `ca`, mutated with checkpoint after each step).

## Error envelope

`TemplateBuildFailed` (per-VM diagnostics), step failure (typed: step label + command + exit +
stderr), cloud-init failure (dump), catch-all → message + best-effort
Status=ProvisioningFailed write (swallow its own errors so the original surfaces).
Per-step checkpoints (persist the running state after each step) make a killed create
recoverable by `vm delete --force` / re-run; without lastCompletedStep tracking, a resumed
create simply restarts the pipeline from the first step (all steps are idempotent by design).
