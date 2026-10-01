# asb build task list

Build order follows spec/README (17 shell + 01 constants → 02 → 09 → 03 → 04/05 → 06/07/08 → 10 → 11 → 12 → 13/14 → 15/16). Each item: code + tests land together; commit as you go.

## Phase 0 — foundation
- [x] Read all specs; confirm environment (Hyper-V, pwsh 7.6.6 always present — user decision: no probe/fallback)
- [x] pwsh argv contract verified empirically (join+re-lex; `& {} -- args` works; `$` must trigger quoting)
- [x] go.mod deps (x/crypto, pkg/sftp, x/sys)
- [x] TASKS.md

## Phase 1 — cli shell + constants + state (§17, §01, §02)
- [ ] internal/hyperv: PowerShell runner (argv shape, escaper, embed loader) + tests
- [ ] internal/cli: exit codes, version, console (Spin/WriteLine/Warn/Error, NO_COLOR), id resolution + tests
- [ ] internal/state: schema (grouped), atomic store (+bak/lock), build-info, hash canonical forms + tests
- [ ] internal/artifacts: go:embed of spec/artifacts + parity test vs spec tree

## Phase 2 — config/agents/secrets host side (§13, §14, §23)
- [ ] internal/config: profile loading (single, no merge), hostServices resolution, default allowlist table
- [ ] internal/agents: agent.json parse/validate, token substitution, seeding specs
- [ ] internal/secrets: DPAPI store (windows), bindings, presets, merge+filter, canonical hash
- [ ] first-run seeding (§23) wired into CLI entry

## Phase 3 — network + gateway math (§04, §05, §07)
- [ ] internal/network: netplan renderers (privnet/egress, byte-exact), MAC normalisation, CIDR allocator, allowlist renderer + parse
- [ ] internal/gateway: CA generation, secret-include renderer, readiness check list, disk health

## Phase 4 — guest channel (§09)
- [ ] internal/guest: SSH/SFTP client, four invocation shapes, POSIX single-quote, staged push/pull, ssh-config block, proxy-aware wrapper

## Phase 5 — vm factory + hyperv services (§03, §04, §05 host side)
- [ ] internal/hyperv: VM service (start/stop/state/list/probe), network service (ensure-network, apply-firewall, teardown, mac/ip probes, workspace disk)
- [ ] internal/vmfactory: base image (download+qemu-img), template build sequence, clone invocation, sizing logic, ISO writing via internal/iso9660

## Phase 6 — create pipeline + sandbox config (§10, §06, §07, §08)
- [ ] internal/create: 12-step pipeline with checkpoints, pre-flight, banner
- [ ] internal/sandbox: proxy env files, htpdate unit, CA trust, workspace disk prep invocation

## Phase 7 — warm run + verbs (§11, §15, §12, §16)
- [ ] internal/run: warm-run gates (hash-gated refresh, hostServices pre-check, readiness, agent launch)
- [ ] verbs: list/start/stop/status/ssh/code/exec/shell/resize/delete/build/gateway logs/workspace/secret/sync/mount
- [ ] internal/sync: bundle coordinator (host-side export/install + guest scripts)
- [ ] internal/smbmount: WNetUseConnectionW/WNetCancelConnection2W

## Phase 8 — cmd/asb wiring + e2e
- [ ] cmd/asb main: command tree (§17), gating, elevation, debug surface, ASB_STATE_ROOT
- [ ] e2e harness + suites (§22 tier 3)
- [ ] validation pass: build + unit + integration; spec §21 changelog entries

## Working notes
- pwsh 7.6.6 is the runner binary (user decision 2026-10-01; §17 probe/fallback wording superseded)
- PowerShell escaper: bareword charset tightened to `[A-Za-z0-9._\-\\/:]` (superset-safe vs §17 trigger list — `#`,`|`,parens now quote too); verified against real pwsh re-lex
- Windows PowerShell 5.1 quirk retained in scripts: integration service by name `Time Synchronization`
- PoC artifacts live in ~/.asb/poc; PoC VMs (poc-*) still on the host, untouched by asb
