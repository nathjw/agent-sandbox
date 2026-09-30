# 09 — Create Flow (18 steps) & Warm-Run/Refresh Flow

Source: `Steps/Vm/Create/*.cs`, `VmCreateFlow.cs` (707), `VmRunFlow.cs` (486), `VmRefreshFlow.cs` (486),
`VmLifecycleService.cs`, `VmSandboxOrchestrator.cs`, `GatewayReadinessProbe.cs`, `VmConnectivityProbe.cs`.

## `vm new` pipeline (Hyper-V/Windows path)

1. **EnsureGoldenImages** — build/refresh golden pair if inputs changed (hash-gated, see 01).
2. **AllocateNetwork** (elevated) — ensure internal vSwitch `claude-net-<id>`; allocate CIDR octet
   (state-store scanned, [2..254]); ensure host NAT/egress uplink for the selected topology.
3. **GenerateCertificateAuthority** — per-sandbox CA (see 05); hash stamped on state.
4. **CloneVms** — clone sandbox+gateway from goldens in parallel; sizing overrides on sandbox
   (cpus/memory/disk, Stopped-only, grow-only disk); attach Internal NIC (both) + egress NIC +
   host-services NIC (gateway, topology-dependent) cold; create+attach workspace VHDX (sandbox);
   start both; stamp golden hash/disk path/topology version on state.
5. **WaitCloudInit** — in-guest `cloud-init status --wait` both VMs (clone boots have no cloud-init
   work but the check is harmless/keeps parity with fresh builds).
6. **ConfigureGatewayNetwork** — privnet netplan (no route/DNS) → egress netplan + MAC + masquerade
   script + DEPRIO sentinel handling → host-services netplan (external only) (see 04).
7. **InstallGatewayCa** — CA cert+key combined PEM → gateway + squid restart (first start).
8. **ConfigureGatewayProxy** — render+push allowlist include + secret include (validate-swap-
   reconfigure; see 05). (CORRECTION: dnsmasq host-records push is NOT here — it lives in step 13
   ApplyFirewallStep, VERIFIED ApplyFirewallStep.cs:158.)
9. **ConfigureSandboxNetwork** — sandbox privnet netplan (route+DNS via gateway).
10. **InstallSandboxProxyConfig** — the 8 proxy-config files + htpdate unit + docker restarts (see 06).
11. **InstallSandboxCa** — CA cert → sandbox trust store (`update-ca-certificates`).
12. **ApplyBootstrap** — git identity (host git config → persisted → interactive prompt), quoted
    POSIX single-quote, as agent, through proxy-aware exec.
13. **ApplyFirewall** — ThreeNicLockdown + topology egress lockdown (see 03), host vNIC IP fresh-resolved.
14. **PrepareWorkspaceDisk** — `prepare-workspace-disk.sh` (see 04).
15. **InstallSshKey** — ensure host key + install into guest authorized_keys; render ssh config.
16. **ProvisionRepo** — the repo-source step: if cwd is a git repo, capture host state
    (committed+WIP) via bundle → install into `/data/workspace/<default>`; else `--repo` clone
    (RepoCloner, proxy-aware); else empty workspace. (`--path` overrides host workspace path.)
17. **PushClaudeConfig** — dotClaude bundle (merged settings/agents/skills/commands per profile) →
    guest `~agent/.claude/`; `.claude.json` defaults merge (python script, argv-passed);
    SQL auto-start marker.
18. **PersistState** — write full state JSON (names, IPs, octet, hashes, disk path, topology,
    profile, sql flag, hostServices, workspace).

Then: gateway readiness probe (curl through the gateway's own privnet IP to a known allowlisted
host) + connectivity probe, launch Claude Code (unless `--no-launch-claude`).

`--recreate` = remove flow first (preserving workspace disk), then the same pipeline with
`--reuse-disk` semantics. `--reuse-disk`/`--fresh-disk` control the workspace VHDX at step 4.

## `vm run` / bare `vm` (warm path)

1. Preflight: platform guard, state exists, **legacy-gateway guard** (gateway predating egress
   NAT → fail fast with recreate guidance BEFORE the tightened lockdown could strand it).
2. Start both VMs (gateway first) — `vm start` order; stop is sandbox-first.
3. **Host-vNIC lockdown guard** (Hyper-V): if the Default Switch host IP drifted from what the
   address-pinned ACL rules assume, re-apply the sandbox Default-Switch lockdown (elevated ops;
   guard detects and re-applies when `hostServices`/hostAccess ports exist). Legacy gate: refuse
   rather than strand.
4. Host-uplink reconcile (ensure-host-nat / reconcile scripts) + clock push (`sudo date -u -s @<epoch>`
   to both guests).
5. Refresh (skipped by `--fast`): hash-gated pushes —
   - CA material hash → re-install both VMs.
   - git identity hash → re-apply.
   - config bundle hash → re-push dotClaude bundle.
   - SQL auto-start marker → re-applied EVERY load (cheap printf, ungated).
   - secrets canonical hash (bindings+revealed values) → re-push merged secret include; profile
     `injectGitCredentials=false` filters github binding on both global and sandbox sets.
   - gateway policy rendered-content hash → re-render+push allowlist include; host-service
     entries auto-merged; `state.Allowlist` = per-sandbox extra hosts (persisted).
   - hostServices/hostAccess ports change → re-apply Default-Switch lockdown (elevated;
     refused cleanly when unelevated with persisted set returned untouched).
   - dnsmasq host records re-push when host address drifted (Windows drift guard also
     re-applies address-pinned rules on Default Switch re-address).
6. Gateway-readiness probe (timeout-typed exception), named-workspace create-or-adopt, launch
   Claude Code with forwarded args (`vm -- -c` etc.).

Persist hash fields AFTER successful pushes so failures retry next run.

## State store fields (Go struct)

Id, sandbox VM name (+suffix), gateway VM name (+suffix), vSwitch name, CIDR octet, sandbox IP
(10.42.N.10), gateway IP (10.42.N.2), workspace host path, workspace disk path, provisioning
status (Ready etc.), profile name, NetworkType (+ topology version), golden image hash, CA
material hash, config bundle hash, git identity hash, secrets hash, policy hash, allowlist extras,
secret bindings (sandbox scope), hostAccessPorts, hostServices, SQL auto-start, named workspaces,
Claude desktop DE choice, usage tracking. Path: `~/.claude-sbx/vm-sandboxes/<id>/(state file)`.
Checkpointing during create: steps stamp fields onto a running state record; `CheckpointAfterRun`
persists after each step (interrupt-resumable via `vm recover`/re-run).

## Launching Claude Code

- In-guest exec as agent: login shell (`sudo -iu agent` semantics; SSH path uses the same env)
  running `claude <forwarded args>`; env is the baked profile.d set (placeholders + proxy).
- Streaming output passthrough with TTY; exit code propagates. ClaudeLauncher owns invocation;
  `IClaudeForwardArgs` validates what may be forwarded.

## Go notes

- Keep the 18-step structure; each step is a Go func with the same inputs/outputs. The step
  pipeline + checkpoint-persist pattern is simple sequential code — no framework needed.
- Refresh flow: keep ALL the hash gates — they're what make warm runs fast and idempotent.
- `VmSeedHashes` = simple canonical-JSON sha256 helpers.
