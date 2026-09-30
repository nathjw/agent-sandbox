# claude-sbx `vm` backend — porting analysis index

Goal: rebuild the Hyper-V VM-backend of claude-sbx in Go as a NEW CLI named **`asb`** (agent
sandbox) with a subset of features and a much smaller codebase. State root `~/.agent-sbx/`;
`agent` SSH user on ALL VMs; hybrid SSH channel; clean state schema. Scope + design decisions
in 20-scope-decisions.md (user-confirmed). Excluded: docker-sbx backend, TUI, macOS, multipass (replicate its needed
capabilities directly on Hyper-V), test documentation.

## Reading order

| Doc | Topic |
|---|---|
| 01-golden-images-and-cloud-init.md | The two cloud-init templates; what's baked vs pushed |
| 02-multipass-layer-and-what-to-replace.md | What multipass does today + the Go replacement strategy |
| 03-hyperv-network-and-acls.md | vSwitches, extended ACLs, host NAT, egress topologies (all scripts) |
| 04-guest-network-config.md | Netplan shapes, detached-apply, workspace disk prep |
| 05-gateway-policy-secrets-ca.md | Squid allowlist/secret includes, per-sandbox CA, credential store |
| 06-sandbox-proxy-config-ca-push.md | Proxy env files, htpdate, file-push mechanics |
| 07-ssh-and-guest-channel.md | SSH/SFTP channel (replaces multipass exec/transfer) |
| 08-repo-sync-and-bundles.md | git-bundle mirror, named workspaces |
| 09-create-and-run-flows.md | 18-step create pipeline; warm-run refresh hash gates; state store |
| 10-commands-and-host-features.md | Full verb list; SMB mount; RDP desktop; disks; SQL; logs |
| 11-configuration-model.md | ports.json/profiles/dotClaude merge; hostServices semantics |
| 12-host-services-dns-and-readiness.md | dnsmasq records; gateway readiness checks; golden build sequence |
| 13-dotclaude-bundle.md | dotClaude merge rules, exclusions, hash, push |
| 14-gaps-second-pass.md | Profiles/variants, guards, claude launch, name suffix, state schema |
| 15-hyperv-vm-factory-design.md | NEW: Go-side VM factory design (replaces multipass) + PoC list |
| 16-misc-features-second-pass.md | rm flow, repo clone, usage, update, preflight order |
| 17-cli-plumbing.md | Exit codes, elevation, id resolution, lifecycle start/stop |
| 18-review-blockers-filled.md | Implementation contracts from the review: PS argv, build-info, create context, guest invocation shapes, state schema, hash forms, sync, cloud-init, exec |
| 19-review-important-filled.md | Review important/nice-to-have gaps: guards, desktop, logs, allowlist mgmt, sizing, MPR, NoCloud, secret UX |
| 20-scope-decisions.md | USER-CONFIRMED scope: pentest keep, usage drop, update drop, v1 verb list |

## Reusable assets (already extracted)

- `reusable/vm-templates-and-scripts/` — the two golden cloud-init templates + all guest scripts
  (bash/python) + all Hyper-V PowerShell scripts + Windows helpers. **Port verbatim** (go:embed).
  Includes the pentest template (decide keep/drop). Excludes `Vm/macos/` (pf backend).
- `reusable/shared/` — setup-sql.sh, workspace-CLAUDE.md(.sql-off), claude-sbx-sql.sh.

## Suggested build order for the Go CLI

1. **PowerShell runner + embed layer** — run embedded .ps1 with positional args (mirrors
   `PowerShellRunner.RunScriptAsync`); the 17 Hyper-V scripts work unchanged.
2. **Hyper-V VM lifecycle** — `Get-VM`/`Stop-VM`/`Start-VM`/`Remove-VM`; replace multipass
   launch/clone/set/get with base-VHDX + NoCloud seed ISO + differencing-disk clones
   (`New-VHD -Differencing -ParentPath`) + `Set-VM(Processor|Memory)` + `Resize-VHD`.
3. **SSH/SFTP channel** — x/crypto/ssh + sftp; guest script push/exec patterns from GuestShell
   (`sudo bash -c '<body>' <name> <args...>`); replaces multipass exec/transfer everywhere.
4. **Golden build** — one Ubuntu 24.04 base VM per role, cloud-init via NoCloud seed, hash-gated
   (same hash inputs), stopped clone-source invariant.
5. **Create pipeline** — 18 steps (09), reusing the netplan shapes (04), proxy config (06),
   CA (05), firewall scripts (03).
6. **Gateway policy/secrets** — allowlist renderer + dedup + secret include + deploy
   validate-swap-reconfigure (05); DPAPI credential store. ORDER MATTERS: gateway CA install
   (step 7) must precede the policy include push (step 8) — squid's first start (and its
   `squid -z` cache init) requires the CA to have landed.
7. **Warm run** — start VMs, clock push, hash-gated refresh (09), readiness probe (12).
8. **Remaining verbs** — sync (08), mount (10), desktop (10), disk (10), logs, secrets, etc.

## Key invariants to preserve

- Deny-by-default egress; ACLs enforced at hypervisor level; stateful inbound pairs.
- Cloud-init runs only at golden build; everything per-sandbox is pushed over SSH.
- Golden VMs Stopped; clones are cheap; workspace disk is a separate VHDX that survives rm.
- Validate-before-swap on every Squid include; header-excluding log format; secrets scoped by
  sandbox source IP; dstdomain unquoted / request_header_add value quoted.
- Detached netplan apply (systemd-run) — sync apply kills the control channel.
- Weight-unique per-direction Hyper-V ACLs; clear-then-add per owning script.
- Per-create VM-name suffix avoids stale .mshome.net DNS.
- Hash-gated warm refresh; persist hash only after successful push.

## go:embed logical-name mapping (pin — the C# loader keys on exact strings)

- `golden/golden.user-data.yaml.template`, `golden/gateway-golden.user-data.yaml.template`
  (go:embed under a `golden/` prefix to match the C# LogicalNames)
- `scripts/guest/*.sh|*.py`, `scripts/hyperv/*.ps1`, `scripts/windows/*.ps1`
- `shared/setup-sql.sh`, `shared/workspace-CLAUDE.md`, `shared/workspace-CLAUDE.sql-off.md`,
  `shared/claude-sbx-sql.sh`
- NEW: `scripts/hyperv/create-vm.ps1`, `scripts/hyperv/remove-vm.ps1` (drafted in reusable/)
- Template expansion: `{{include:shared/<file>}}` resolution reads the SAME embedded tree.
