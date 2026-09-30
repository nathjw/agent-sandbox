# ASB-SPEC-10: Create Pipeline (`vm new`)

`asb vm new [--name <id>] [-w <workspace>] [--path <hostdir>] [--repo <url>] [--branch <b>]
[--profile <name>|none] [--sql|--no-sql]
[--path <hostdir>] [--repo <url>] [--branch <name>] [--cpus N] [--memory <s>] [--disk <s>]
[--workspace-disk-size <s>] [--no-launch-claude] [--recreate] [--reuse-disk] [--fresh-disk]
[--debug-password <pw>] [--network {nat|external}] [--external-nic <name>] [--with-repo]`

Defaults: id = cwd basename; workspace = `default` (always provisioned; `-w <name>` at
create creates that workspace INSTEAD as the launch target in addition to default); network = nat. Conflicting flags (exit 2):
`--reuse-disk`+`--fresh-disk`, `--sql`+`--no-sql`, `--external-nic`+`--network nat`.

## Pre-flight (before any step)

1. Platform + elevation guard (§cli): requires Windows + elevation (exit 3/5 with remediation).
2. Id resolution (`--name` or cwd basename; cannot-infer → error naming cwd; reject reserved
   `_global`).
3. VM-name suffix: fresh 6-char `[a-z0-9]` crypto-random per create/recreate (fresh
   `.mshome.net` DNS record); names `asb-sbx-<id>-<sfx>`, `asb-gw-<id>-<sfx>`, vSwitch
   `asb-net-<id>` (no suffix); names persisted in state.
4. Profile selection: `--profile` wins; else state-existing profile (recreate re-prompts);
   else interactive picker (shows profile sqlAutoStart default + cli-override indicator;
   `none` = base only). Load profile manifest (`sqlAutoStart`, `injectGitCredentials`,
   `imageVariant`, `requireRepoConsent`).
5. Git identity resolution (BEFORE long steps so an interactive prompt lands up front):
   host git config (`git -C <repoDir> config --get user.name/email` when the workspace's
   hostPath exists) → persisted `~/.agent-sbx/local/git-identity.json` → interactive prompt (persisted
   after answer). Skipped (use persisted or empty) when `requireRepoConsent` is set and no
   `--with-repo`.
6. Workspace-disk decision: orphaned VHDX exists for the id?
   `--fresh-disk` → refuse (exit 1); `--reuse-disk` → adopt; else confirm-prompt (default
   adopt). Adoption needs no special code (disk ensure + prep are idempotent).
7. Grow-only check: `--disk` < variant template disk baseline (15G, pentest 30G) → refuse with
   both values.
8. `--recreate`: run the delete flow FIRST (workspace disk preserved), then create.
   Explicit `--cpus/--memory/--disk` flags override; ABSENT flags reuse the persisted
   `state.sizing` values (so a recreate keeps the sizing the user chose) — a fresh create with
   no flags uses the §constants defaults.

## The 18 steps (sequential; each logs `[N/18] <description>`; checkpoint = persist running
state record after the step; steps are idempotent-by-rerun where feasible)

| # | Step | Actions |
|---|------|---------|
| 1 | Ensuring template images are fresh | §vm-factory build-if-changed (sandbox + gateway per variant); stamps SandboxTemplate/GatewayTemplate (name+hash) into the create context |
| 2 | Setting up network | ensure Internal vSwitch `asb-net-<id>`; allocate CIDR octet (scan state store, [2..254], exhaustion → clear error); ensure host uplink per topology (§network-model strategies); stamp octet/sandboxIp/gatewayIp |
| 3 | Generating certificate authority | §gateway CA generate; stamp CA material + fingerprint |
| — | Early state checkpoint (quiet) | Persist state: Status=Provisioning, CA fingerprint, effective allowlist, secret bindings, timestamps — so a kill leaves `vm list`/`delete`/`shell` something to operate on |
| 4 | Cloning sandbox and gateway VMs | §vm-factory clone (parallel): differencing VHDXs, NICs cold-attached (mgmt+privnet both; +egress [+hostsvc] gateway), workspace VHDX ensure+attach (sandbox), sizing (sandbox: resolved cpus/memory/disk; gateway: template defaults), start both; stamp templateHash/diskPath/sizing/topologyVersion/networkType |
| 5 | Waiting for cloud-init | Clones are seedless: single cheap `cloud-init status` probe per VM (clean = pass; degraded-done = warn; else fail with `--long` + output-log tail per §vm-factory 3f) |
| 6 | Configuring gateway network | privnet netplan (no route/DNS) → read egress NIC MAC (Hyper-V; MUST exist) → egress netplan (topology shape §network-model) → run apply-egress-masquerade.sh (60 s deadline) → DEPRIO sentinel handling (detached apply + route-settle poll) → host-services NIC netplan (external only) |
| 7 | Installing CA on gateway | combined PEM → squid path 0440 root:proxy → restart squid (first start; cache-init drop-in fires) |
| 8 | Configuring gateway proxy | render allowlist include (§gateway) + push validate-swap-reconfigure; push merged secret include (single-pass, §gateway); readiness probe (blocking) |
| 9 | Configuring sandbox network | privnet netplan: static 10.42.N.10/24, default route via gateway, nameserver = gateway |
| 10 | Installing sandbox proxy config | §sandbox-config 8 files + htpdate enable + docker restart-if-present |
| 11 | Installing CA on sandbox | cert → trust store + update-ca-certificates |
| 12 | Applying per-sandbox bootstrap | git identity apply (as agent, POSIX single-quoted values, never unescaped) |
| 13 | Applying firewall rules | §hyperv-firewall composition (fresh host IP; resolve hostServices from config; push dnsmasq host-records when any host services exist; egress lockdown per topology) |
| 14 | Preparing workspace disk | prepare-workspace-disk.sh (§sandbox-config) |
| 15 | Installing SSH key | host key ensure + authorized_keys install + `~/.ssh/config` block |
| 16 | Cloning repository | §repo-sync: resolve the ACTIVE workspace (`-w`, default `default`) — record `{name, inVmPath, hostPath}` in state.workspaces. Repo-source resolution — (a) the workspace's hostPath (cwd or `--path`) is a git repo (and no `--repo`): capture host state (committed+WIP) via bundle → install into `<inVmPath>`; (b) `--repo` (or `--with-repo` with no host repo): in-guest proxy-aware `gh repo clone <slug> <inVmPath> -- --recurse-submodules --filter=blob:none` + optional branch checkout (parse: bare slug / https / ssh URL; parse failure = loud error; idempotency: skip when `<inVmPath>/.git` exists); (c) neither: empty workspace. hostPath + origin stamped on the workspace record |
| 17 | Pushing Claude config | dotClaude bundle push (hash stamped) + `.claude.json` defaults + SQL marker |
| 18 | Saving sandbox state | final Status=Ready write |

## Post-pipeline (create tail)

- Sandbox connectivity probe (SSH reachable, privnet route live).
- Launch Claude unless `--no-launch-claude` (§verbs-core run-launch).
- Completion banner: id, VM names, IPs, active workspace name + inVmPath + hostPath, ssh
  block/one-liner, next-step hints.
- Debug password (`--debug-password`): stage `/root/.asb-chpasswd` (0600) → `chpasswd < file &&
  shred -u` (never argv) + sshd drop-in `/etc/ssh/sshd_config.d/99-asb-no-password-auth.conf`
  (`PasswordAuthentication no`) + restart ssh — console (VM Connect) login only; SSH stays key-only.

## Create context (the struct threaded through steps)

Immutable: StateStore, Input (all CLI flags + resolved profile manifest), SandboxVmName,
GatewayVmName, VSwitchName, GitIdentity. Mutable (set by steps, read later): BuildInfoSet,
SandboxTemplate/GatewayTemplate, Octet, SandboxIp, GatewayIp, CaMaterial, HostAccessPorts,
HostServices, State (seeded after step 3, mutated with checkpoint after each step).

## Error envelope

`TemplateBuildFailed` (per-VM diagnostics), step failure (typed: step label + command + exit +
stderr), cloud-init failure (dump), catch-all → message + best-effort
Status=ProvisioningFailed write (swallow its own errors so the original surfaces).
Per-step checkpoints (persist the running state after each step) make a killed create
recoverable by `vm delete --force` / re-run; without lastCompletedStep tracking, a resumed
create simply restarts the pipeline from step 1 (all steps are idempotent by design).
