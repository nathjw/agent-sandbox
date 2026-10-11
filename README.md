# asb — agent sandbox

`asb` is a Windows CLI that runs TUI coding agents (Claude Code by default; any agent
definable via an agent definition) inside **disposable Hyper-V VM pairs** with
**deny-by-default egress**. Your credentials never enter the VM, and the sandbox can only
reach the network through an allowlisted proxy — enforced at the hypervisor, where root
inside the guest can't touch it.

```
┌───────────────────────────── Windows 11 host ─────────────────────────────┐
│                                                                            │
│  ~/.asb/  state, secrets (DPAPI), profiles, agents, workspace VHDXs        │
│                                                                            │
│      ┌── private vSwitch ──────────────────────────────────────┐           │
│      │                                                          │           │
│      │   ┌────────────────┐          ┌────────────────────┐    │  Hyper-V  │
│      │   │  sandbox VM    │  HTTP/S  │   gateway VM       │    │  ACLs     │
│      │   │  agent + repo  ├─────────►│  Squid ssl_bump    ├────┼──► egress │
│      │   │  (your agent)  │  + DNS   │  + dnsmasq         │    │  (NAT)    │
│      │   └────────────────┘          └────────────────────┘    │           │
│      │        deny all other egress (hypervisor-enforced)       │           │
│      └──────────────────────────────────────────────────────────┘           │
└────────────────────────────────────────────────────────────────────────────┘
```

## Why

Coding agents want broad network access and hold live credentials. `asb` inverts that:

1. **Deny-by-default egress.** The sandbox's only route out is the gateway; Hyper-V
   extended ACLs drop everything else. The rules live on the host, outside the guest's
   reach — even root in the VM cannot disable them.
2. **Allowlist proxy.** The gateway runs Squid (ssl_bump) passing only allowlisted hosts;
   TLS is intercepted with a per-sandbox CA that the sandbox trusts. DNS is gated the same
   way (dnsmasq, default-deny), and DoH/DoT providers are never allowlistable.
3. **Credential injection.** Secrets stay on the host, DPAPI-encrypted. The gateway injects
   auth headers into matching proxied requests (scoped to the sandbox's source IP and the
   bound host:port), so the sandbox only ever sees placeholder env values.
4. **Disposable by design.** Sandboxes are create → run → sync → delete. The workspace
   disk is a separate VHDX that survives `delete` by default, so state is recoverable but
   the compute is throwaway.

## Platform

Windows 11 with Hyper-V enabled. Every VM-touching verb exits early on any other host.
State lives under `~/.asb/` (override with `ASB_STATE_ROOT`).

## Install

```powershell
# Release build (no admin needed; installs to %LOCALAPPDATA%\asb\bin + user PATH)
irm https://raw.githubusercontent.com/agent-sandbox/asb/main/install.ps1 | iex

# From a repo checkout (builds bin\asb.exe on the spot if missing)
git clone <repo> && cd asb
.\install.ps1 -Local
```

`.\uninstall.ps1` removes the binary and PATH entry (host state under `~/.asb/` is kept).

## Quick start

```powershell
asb new                       # sandbox "myslice" (cwd basename) — requires a profile + agent:
asb new --profile default --agent claude
asb build                     # one-time: base image + VM templates (idempotent)
asb secret add claude         # store ANTHROPIC_AUTH_TOKEN on the host (DPAPI)
asb run                       # boot the VM pair + launch Claude Code in the workspace
asb sync push                 # push host repo state into the VM (git bundles)
#   …agent works in the VM…  asb sync pull
asb status                    # VM states, gateway readiness, drift advisories
asb stop                      # quiesce the pair
asb delete                    # tear it down (workspace disk + state preserved)
```

The sandbox id defaults to the current directory's basename, so `asb` is effectively
per-project: `cd myrepo; asb new --profile default --agent claude; asb run`.

Every verb writes a per-invocation log under `~/.asb/logs/`; add `--debug` (or
`ASB_DEBUG=1`) for verbose timing.

## Commands

Sandbox ids are optional positionals — omitted means "infer from the cwd basename".

| Command | What it does |
|---|---|
| `asb new --profile P --agent A` | Create a sandbox: VM pair + gateway + default workspace (`--name`, sizing overrides) |
| `asb build [--force] [--images k,k]` | Build base image + templates (idempotent; content-hash gated) |
| `asb list [--json]` | List sandboxes (works without Hyper-V) |
| `asb start` / `asb stop [--all]` | Boot / quiesce the VM pair (sandbox first, then gateway) |
| `asb status` | VM states + the seven gateway readiness checks + drift advisories |
| `asb run [-w ws] [-- agent args…]` | Start the pair (if needed) and launch the workspace's agent; args after `--` pass through verbatim |
| `asb shell` / `asb exec -- cmd…` | Interactive SSH in the workspace / run a captured command as the agent user |
| `asb code` | Open the workspace in VS Code Remote-SSH |
| `asb ssh [--write]` | Print (or upsert) the SSH config block for the sandbox VM |
| `asb sync push\|pull [-w ws] [--full]` | Git-bundle repo sync host↔sandbox, with dirty/divergence gates (`--force` overrides) |
| `asb workspace new\|delete\|list` | Workspaces: one repo/dir + one agent per workspace, agent home per workspace |
| `asb secret add\|list\|remove` | DPAPI credential store + gateway injection bindings (values never on argv, never printed) |
| `asb mount` / `asb unmount` | SMB-map the sandbox `/data` share to a host drive letter |
| `asb resize` | Resize a stopped sandbox — disks are grow-only; cpus/memory move freely |
| `asb delete [--forget] [--delete-disk]` | Tear down (state, CA, workspace disk preserved by default) |
| `asb gateway logs\|shell\|ssh\|diag` | Squid access log stream, gateway inspection, DNS/proxy diagnostics |
| `asb host diag` / `asb host natfix` | Host egress-stack dump / repair (vNIC IP, NetNat); `diag` is read-only and works without Hyper-V, `natfix` is elevated |
| `asb config set\|show\|pull\|remove` | Centralize profiles/agents in a git repo (auto-pulled on every command) |
| `asb version` | Print the version |

## Configuration

Two independent, user-owned concepts — neither has defaults beyond the first-install seeds:

- **Profiles** (`~/.asb/profiles/<name>/`) shape the **gateway**: the egress allowlist
  (`networkAllow` groups, port-scoped), and gateway-path host services. The seeded
  `default` profile allows a broad toolchain set (Anthropic, GitHub, npm, PyPI, apt, NuGet,
  Docker registries, VS Code update channels, …).
- **Agents** (`~/.asb/agents/<name>/`) shape the **workspace**: an `agent.json` manifest
  (`install` / `run` / `health` commands with `{agentHome}`, `{workspace}`, `{args}`
  tokens) plus a `config/` directory seeded into the workspace's agent home. First run
  seeds `claude`, `codex`, and `opencode` definitions.

To share config across machines, point `asb` at a git repo with `agents/` and `profiles/`
folders at its root — every command then re-checks it (cheap `git ls-remote`) and pulls
when `main` moved:

```powershell
asb config set owner/repo     # GitHub shorthand; full URLs + local paths work
asb config show / pull / remove
```

## Development

```powershell
.\build.ps1                 # dev build  -> bin\asb.exe + bin\asb-e2e.exe
.\build.ps1 -Test           # run the unit suite first
.\build.ps1 -Release        # trimmed, stamped release build
go test ./...               # unit + integration
```

The repo is **spec-driven**: `spec/` holds the full build specification (start at
`spec/ASB-SPEC-00-overview.md`), including the constants table, host layout, network
model, gateway design, verb contracts, and the three-tier test strategy. `spec/README.md`
is the index; `TASKS.md` tracks work in progress.

Key invariants worth knowing before hacking: cloud-init runs only at template build;
everything per-sandbox is pushed over SSH post-clone; clones are differencing disks off a
stopped template; every Squid include push is validate-before-swap; netplan applies are
detached (`systemd-run`); all in-guest scripts are parameterized positionally.
