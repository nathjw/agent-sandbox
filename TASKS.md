# asb build task list

Build order follows spec/README (17 shell + 01 constants → 02 → 09 → 03 → 04/05 → 06/07/08 → 10 → 11 → 12 → 13/14 → 15/16). Each item: code + tests land together; commit as you go.

## Phase 0 — foundation
- [x] Read all specs; confirm environment (Hyper-V, pwsh 7.6.6 always present — user decision: no probe/fallback)
- [x] pwsh argv contract verified empirically (join+re-lex; `& {} -- args` works; `$` must trigger quoting)
- [x] go.mod deps (x/crypto, pkg/sftp, x/sys)
- [x] TASKS.md

## Phase 1 — cli shell + constants + state (§17, §01, §02)
- [x] internal/hyperv: PowerShell runner (argv shape, escaper, embed loader) + tests
- [x] internal/cli: exit codes, version, console (Spin/WriteLine/Warn/Error, NO_COLOR), id resolution + tests
- [x] internal/state: schema (grouped), atomic store (+bak/lock), build-info, hash canonical forms + tests
- [x] internal/artifacts: go:embed of spec/artifacts + parity test vs spec tree

## Phase 2 — config/agents/secrets host side (§13, §14, §23)
- [x] internal/config: profile loading (single, no merge), hostServices resolution, default allowlist table
- [x] internal/agents: agent.json parse/validate, token substitution, seeding specs
- [x] internal/secrets: DPAPI store (windows), bindings, presets, merge+filter, canonical hash
- [x] first-run seeding (§23) wired into CLI entry (verified live: seeds on any command, never-overwrite)

## Phase 3 — network + gateway math (§04, §05, §07)
- [x] internal/network: netplan renderers (privnet/egress, byte-exact), MAC normalisation, CIDR allocator, allowlist renderer + parse
- [x] internal/gateway: CA generation, secret-include renderer, readiness check list, disk health

## Phase 4 — guest channel (§09)
- [x] internal/guest: SSH/SFTP client, four invocation shapes, POSIX single-quote, staged push/pull, ssh-config block, proxy-aware wrapper

## Phase 5 — vm factory + hyperv services (§03, §04, §05 host side)
- [x] internal/hyperv: VM service (start/stop/state/list/probe), network service (ensure-network, apply-firewall, teardown, mac/ip probes, workspace disk)
- [x] internal/vmfactory: base image (download+qemu-img), template build sequence, clone invocation, sizing logic, ISO writing via internal/iso9660

## Phase 6 — create pipeline + sandbox config (§10, §06, §07, §08)
- [x] internal/create: 12-step pipeline with checkpoints, pre-flight, banner
- [x] internal/sandbox: proxy env files, htpdate unit, CA trust, workspace disk prep invocation

## Phase 7 — warm run + verbs (§11, §15, §12, §16)
- [x] internal/run: warm-run gates (hash-gated refresh, hostServices pre-check, readiness, agent launch) — E2E validated (claude launches in-sandbox)
- [x] verbs: list/start/stop/status/ssh/code/exec/shell/resize/delete/build/gateway logs/workspace/secret/sync/mount
- [x] internal/sync: bundle coordinator — E2E validated (push/pull with WIP both ways)
- [x] internal/smbmount: WNetUseConnectionW/WNetCancelConnection2W (guest side validated; host SMB client refuses VMnet targets on this Win11 build — §21 note)

## Phase 8 — cmd/asb wiring + e2e
- [x] cmd/asb main: command tree (§17), gating, elevation, debug surface, ASB_STATE_ROOT
- [x] E2E validation (manual, live Hyper-V): vm build (templates + hash-gate), vm new (12/12 steps + banner), security model (allow 200 / deny 403 / direct dropped), stop/start, delete→new adoption, workspace new (repo+WIP), sync push/pull, secrets (DPAPI + 4 bindings injected), resize (both disks), gateway logs, agent launch (claude runs in-guest); unit suite 17 pkgs green
- [ ] e2e harness binary (§22 tier 3 scripted suites) — the manual E2E pass above covers the suite map; harness codification remains

## Validation results (2026-10-01)
- vm build: both templates built end-to-end on real Hyper-V; second run = hash-gated no-op
- vm new: all 12 steps + §23 banner; sandbox Ready; all 4 readiness checks ok
- Security: allowlisted → 200 through ssl_bump; probe.invalid → 403; direct HTTPS → timeout (hypervisor ACL)
- Lifecycle: stop/start with drift advisories; delete (preserve) → new (adopt: fresh suffix, same octet/disk/sizing/workspaces/pw); delete --forget/--delete-disk wired
- Workspaces: default + repo1 (host git repo → bundle → guest repo at HEAD + WIP replayed)
- Sync: push (host→guest WIP), gates (dirty refuse, --force, in-sync no-op), pull (guest→host replay)
- Secrets: presets stored via DPAPI; 4 bindings rendered source-scoped; injected header reaches GitHub
- Resize: running→refuse; stopped→apply (state + VHD + guest ext4 grow)
- Gateway logs: live stream, §15 colouring
- Agent: claude --settings {agentHome}/settings.json runs in-guest via ssh.exe (KVP-IP dial)
- Known deviation: host SMB client refuses VMnet outbound on this build (§21); mount guest-side fully validated

## Working notes
- pwsh 7.6.6 is the runner binary (user decision 2026-10-01; §17 probe/fallback wording superseded)
- PowerShell escaper: bareword charset tightened to `[A-Za-z0-9._\-\\/:]` (superset-safe vs §17 trigger list — `#`,`|`,parens now quote too); verified against real pwsh re-lex
- Windows PowerShell 5.1 quirk retained in scripts: integration service by name `Time Synchronization`
- PoC artifacts live in ~/.asb/poc; PoC VMs (poc-*) still on the host, untouched by asb
