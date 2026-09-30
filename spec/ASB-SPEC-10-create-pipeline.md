# ASB-SPEC-10: Create Pipeline (`vm new`)

`asb vm new [--name <id>] --profile <name> --agent <name>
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
   are idempotent; nothing is deleted or prompted); none → create a new one. There is no
   Adoption is always implicit; a brand-new disk for an id whose disk exists is achieved by
   deleting the disk first (`vm delete --delete-disk` or the `vm disk` group, §workspace-disks).
7. Grow-only check: `--disk` < template disk baseline (15G) → refuse with
   both values.
8. Existing state for the id → REFUSE (exit 1: "sandbox '<id>' exists — run
   'asb vm delete <id>' first"). State-level adoption (next bullet) covers the recreate path.
9. EXISTING state.json for the id whose VMs no longer exist (orphaned state — the delete
   flow's teardown ran, or VMs were removed manually) → ADOPT it: replace `vms` — fresh VM-name
   suffix (fresh .mshome.net DNS), fresh Get-VM-able NICs — and PRESERVE `config`,
   `workspaces`, `workspaceDisk`, `security` (octet/IPs, disk path, sizing, profile,
   workspaces, console password all ride along). This is the recreate path: `vm delete` (which PRESERVES
   state.json) followed by `vm new` rebuilds the VM pair with everything else intact. A state
   with VMs still PRESENT never reaches here (refused at 8).

## The 18 steps (sequential; each logs `[N/18] <description>`; checkpoint = persist running
state record after the step; steps are idempotent-by-rerun where feasible)

| # | Step | Actions |
|---|------|---------|
| 1 | Ensuring template images are fresh | §vm-factory build-if-changed (sandbox + gateway per variant); stamps SandboxTemplate/GatewayTemplate (name+hash) into the create context |
| 2 | Setting up network | `ensure-network.ps1 <privateSwitch> <egressSwitch> <hostIp> <cidr> <natName>` (one invocation: private vSwitch + egress switch + static host IP + NetNat); allocate CIDR octet (scan state store, [2..254], exhaustion → clear error); stamp octet/sandboxIp/gatewayIp |
| 3 | Generating certificate authority | §gateway CA generate; stamp CA material + fingerprint |
| — | Early state checkpoint (quiet) | Persist state: Status=Provisioning, `security.caFingerprint`, `security.secretBindings`, timestamps — so a kill leaves `vm list`/`delete`/`shell` something to operate on |
| 4 | Cloning sandbox and gateway VMs | §vm-factory clone (parallel): differencing VHDXs, NICs cold-attached (mgmt+privnet both; +egress for the gateway), workspace VHDX ensure+attach (sandbox), sizing (sandbox: resolved cpus/memory/disk; gateway: template defaults), start both; stamp `vms` (names/ips/vSwitch/octet), `config.sizing`, `workspaceDisk`, `refresh.templateImageHash` |
| 5 | Waiting for cloud-init | Clones are seedless: single cheap `cloud-init status` probe per VM (clean = pass; degraded-done = warn; else fail with `--long` + output-log tail per §vm-factory 3f) |
| 6 | Configuring gateway network | privnet netplan (no route/DNS) → read egress NIC MAC (Hyper-V; MUST exist) → egress netplan (static shape §network-model; DETACHED apply + route-settle poll) → run apply-egress-masquerade.sh (60 s deadline; MASQUERADE + INPUT lockdown + MSS clamp + persist) |
| 7 | Installing CA on gateway | combined PEM → squid path 0440 root:proxy → restart squid (first start; cache-init drop-in fires) |
| 8 | Configuring gateway proxy | render allowlist include (§gateway) + push validate-swap-reconfigure; push merged secret include (single-pass, §gateway); readiness probe (blocking) |
| 9 | Configuring sandbox network | privnet netplan: static 10.42.N.10/24, default route via gateway, nameserver = gateway |
| 10 | Installing sandbox proxy config | §sandbox-config 8 files + htpdate enable + docker restart-if-present |
| 11 | Installing CA on sandbox | cert → trust store + update-ca-certificates |
| 12 | Applying per-sandbox bootstrap | git identity apply (as agent, POSIX single-quoted values, never unescaped); stamp `refresh.gitIdentityHash` |
| 13 | Applying firewall rules | `apply-firewall.ps1 <sandbox> <gateway> <privateSwitch> <gatewayIp> <egressSwitch> <egressPrefix> <hostIp> <hostServiceTcpPortsCsv>` — the whole composition in one invocation (§hyperv-firewall) |
| 14 | Preparing workspace disk | prepare-workspace-disk.sh (§sandbox-config) |
| 15 | Installing SSH key | host key ensure + authorized_keys install + `~/.ssh/config` block |
| 16 | Cloning repository | §repo-sync: resolve the ACTIVE workspace (`-w`, default `default`) — record `{name, inVmPath, hostPath, agent}` in state.workspaces. Repo-source is IMPLICIT only — (a) the workspace's hostPath (the invocation cwd) is a git repo: capture host state (committed+WIP) via bundle → install into `<inVmPath>`; (b) it is not a repo: empty workspace. There is NO `--repo`/`--branch` (cloning a remote repo is a deliberate `git clone` run inside the sandbox over the proxy, or a `vm sync push` from a host clone). Idempotency: skip install when `<inVmPath>/.git` exists. hostPath stamped on the workspace record |
| 17 | Provisioning the workspace agent | run the agent's `install` (idempotent, proxy-aware) → `health` check → seed `config/` files into `<inVmPath>/agent-home/` → run-shape launch happens on `vm run`, not here |
| 18 | Saving sandbox state | final Status=Ready write |

## Post-pipeline (create tail)

- Sandbox connectivity probe (SSH reachable, privnet route live).
- `vm new` does NOT launch Claude — creating a sandbox and starting a Claude session are
  separate acts. Launch via `vm run` (immediately after create, or any time later).
- Completion banner: id, VM names, IPs, default workspace (name/inVmPath/hostPath/agent),
  profile, ssh block/one-liner, next-step hints (launch via `asb vm run <id>`).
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
HostServices, State (seeded after step 3, mutated with checkpoint after each step).

## Error envelope

`TemplateBuildFailed` (per-VM diagnostics), step failure (typed: step label + command + exit +
stderr), cloud-init failure (dump), catch-all → message + best-effort
Status=ProvisioningFailed write (swallow its own errors so the original surfaces).
Per-step checkpoints (persist the running state after each step) make a killed create
recoverable by `vm delete --force` / re-run; without lastCompletedStep tracking, a resumed
create simply restarts the pipeline from step 1 (all steps are idempotent by design).
