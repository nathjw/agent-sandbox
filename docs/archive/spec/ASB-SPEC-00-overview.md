# ASB — Agent Sandbox (Windows/Hyper-V) — SPEC 00: Overview

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

`asb` is a Go CLI that runs TUI CLI coding agents (Claude Code by default; any agent definable
via an agent definition) inside a per-sandbox pair of Hyper-V VMs on Windows: a **sandbox VM**
(tooling) and a **gateway VM** (Squid ssl_bump proxy + dnsmasq). All sandbox-initiated egress
that does not go through the gateway is dropped by host-enforced Hyper-V ACLs. Auth credentials
stay on the host; the gateway injects them into proxied requests, so the sandbox never sees a
raw token. Sandboxes hold **workspaces** (each workspace = one host dir/repo + one agent
definition, provisioned with its own agent home); a **profile** (network/policy) is required at
create.

This spec set is **self-contained**: it is written to be built from directly.
`ASB-SPEC §<name>` references resolve within this spec set.

## Decided scope (v1)

**Verbs** (`asb vm <verb>`; the `vm` group is the whole CLI surface):

- Core: `vm new` (`--profile` + `--agent` REQUIRED), `vm build`, `vm list`, `vm start`,
  `vm stop`, `vm workspace new|delete|list`, `vm status`,
  `vm delete`, `vm run`, `vm shell`, `vm exec`, `vm ssh`, `vm code`, `vm sync push|pull`,
  `vm secret add|list|remove`, `vm gateway logs`
- Secondary: `vm mount` / `vm unmount` (SMB), `vm resize`
- **NOT in v1** (designs exist in this spec where noted; build later): `vm desktop` (§desktop),
  `vm disk list|rm|prune` (§workspace-disks). Updates are manual (install script); no TUI.

**Platform**: Windows 11 + Hyper-V, or Linux + KVM/libvirt (the per-host-OS default;
`ASB_PROVIDER` overrides). Every verb exits early (code 3) on a host with no usable
provider.

**Environment**: single host; `~/.asb/` state root; per-VM SSH user `agent` (with
passwordless sudo) on BOTH sandbox and gateway.

## Top-level security model (the product's reason to exist)

1. **Deny-by-default egress.** The sandbox's only egress path is the gateway: Hyper-V extended
   ACLs on the hypervisor drop everything else (outside the guest's reach — root in the guest
   cannot disable them).
2. **Allowlist proxy.** The gateway runs Squid (ssl_bump, bump-all) passing only hosts on a
   pushed allowlist; TLS is intercepted with a per-sandbox CA; the sandbox trusts that CA.
3. **Credential injection.** Secrets live on the host (DPAPI-encrypted). The gateway injects
   auth headers into matching requests; the sandbox only ever sees placeholder env values.
4. **Port-scoped allowlist.** Bare entries allow 80+443; `host:port` allows that port only.
5. **Source-scoped injection.** Injected credentials attach only to requests originating from
   the sandbox's own IP.

## Spec set map

| # | Spec | Contents |
|---|------|----------|
| 00 | overview | this file |
| 01 | constants | every name, address, port, weight, timeout, default (single source of truth) |
| 02 | host-layout | `~/.asb/` on-disk layout, state JSON schema, atomic-write rules |
| 03 | vm-factory | base image download, template build, NoCloud seed, differencing clones, sizing, lifecycle (the PoC-critical spec) |
| 04 | network-model | vSwitches, subnets, addressing, netplan shapes, detached apply, MASQUERADE |
| 05 | hyperv-firewall | the single apply-firewall.ps1 composition (ACL rule tables per NIC) |
| 06 | cloud-init-templates | the two cloud-init templates: substitution tokens, include mechanism, what's baked |
| 07 | gateway | Squid config, allowlist include render, secret include render, CA, readiness probes, dnsmasq host records |
| 08 | sandbox-config | proxy env files, htpdate, CA trust, workspace disk prep |
| 09 | guest-channel | SSH/SFTP client contract, the four guest invocation shapes, file push patterns, timeouts |
| 10 | create-pipeline | the create pipeline: stable step IDs, inputs, actions, checkpointing, pre-flight |
| 11 | warm-run | `vm run`/`start`/`stop` lifecycle, refresh hash gates, guards, clock |
| 12 | repo-sync | git-bundle mirror (push/pull), gates, workspace provisioning, repo clone |
| 13 | config-and-agents | profiles (network/policy) + agents (per-workspace TUI CLI) definitions |
| 14 | secrets | credential store (DPAPI), bindings, presets, UX |
| 15 | verbs-core | per-verb contracts: args, exits, output (list/ssh/code/exec/shell/gateway-logs/allow/resize) |
| 16 | verbs-mount | SMB mount/unmount (Win32 MPR) |
| 17 | cli | command tree, id resolution, exit codes, elevation, console UX, PowerShell runner |
| 18 | desktop | RDP desktop (deferred; design included) |
| 19 | workspace-disks | VHDX orphan management (deferred) |
| 20 | poc | hardware validation plan for §vm-factory (run before/with the build) |
| 21 | changes | changelog of spec edits (append-only; keeps edits simple and complete) |
| 22 | testing | three-tier test spec: unit / integration / e2e |
| 23 | first-run-and-outputs | first-run seeding contract, machine-readable output shapes, banner, version, debug surface, install |

## Artifacts (`artifacts/` next to the specs)

Embeddable files, self-contained, asb-branded:

- `sandbox-template.user-data.yaml.template` + `gateway-template.user-data.yaml.template`
  — cloud-init templates
- `scripts/guest/*.sh|*.py` — in-guest scripts (positional-args contract)
- `scripts/hyperv/*.ps1` — host Hyper-V scripts (positional-args contract; 10 scripts)
- `scripts/windows/*.ps1` — SMB drive-letter + local-path helpers
- `shared/asb-sql.sh`, `shared/setup-sql.sh`, `shared/workspace-CLAUDE.md`
- Repo-root (NOT embedded): `install.ps1`, `uninstall.ps1` (§first-run-and-outputs)

go:embed logical names (pin; template include resolution reads the same tree):
`templates/<template>`, `scripts/guest/*`, `scripts/hyperv/*`, `scripts/windows/*`, `shared/*`.

## Key invariants (the contract the whole set enforces)

1. Cloud-init runs ONLY at template build; everything per-sandbox is pushed over SSH post-clone.
2. Template VMs are Stopped after build; clones are differencing disks (seconds, seedless).
3. The workspace disk is a separate VHDX that survives `vm delete` by default.
4. Every Squid include push is validate-before-swap (`squid -k parse` on a `.candidate`,
   swap on success, `squid -k reconfigure`).
5. Hash-gated warm refresh: re-push only what changed; persist the hash only after success.
6. Deny-by-default everywhere; every allow is narrow (port + destination + source).
7. Per-NIC ACL ownership: each Hyper-V script owns exactly one NIC's rules, clear-then-add.
8. Hyper-V ACL weights are unique per direction; highest weight wins.
9. Netplan applies are DETACHED (`systemd-run`) — a sync apply kills the control channel.
10. Per-create VM-name suffix (`-<6hex>`) avoids stale `.mshome.net` DNS.
11. Every in-guest script is parameterized positionally; no environment values in script bodies.
