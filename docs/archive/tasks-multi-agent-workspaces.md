# Tasks: multi-agent workspaces (`asb run --agent`)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

Implementation tracker for `docs/plan-multi-agent-workspaces.md`. One task per
row; each task is implemented by one agent, then validated by a *different*
agent (which may fix + commit). A task is **done** only when implemented AND
validated AND its gate (`go build ./...` + `GOOS=linux go build ./...` +
`go vet ./...` + `go test ./... -count=1`) is green.

| # | Task | Status | Implementer evidence | Validation |
|---|---|---|---|---|
| T1 | State substrate: schema v2, `AgentStamp`/`Agents` map, split agent-home paths, delete flat stamps + legacy relocation machinery, update all compile sites (default-agent behavior unchanged) | **done** | `b324a05` (12 files, +215/−145); helpers `Stamp`/`SetStamp`/`AgentHomePath(agent)`/`AgentHomeRoot()`; gate green ×2 | **GO** — validator `ses_ec1c4915`: 10/10 checklist pass; fix `c9bd6a8` (fixtures derive schemaVersion from const). One-off Windows AV file-lock flake in unrelated concurrency test (passed 5/5 isolated, suite green on re-run) |
| T2 | Provisioning + plumbing: `provisionAgentForRun` (absorbs `launchAgent`), `RunOptions.Agent` + effective-agent resolution, per-agent `refreshAgentConfigs`, `LaunchAgentTTY(agent)` + `ASB_AGENT_HOME`/`ASB_AGENT_NAME` exports | **done** | `a3d94b1` (6 files, +281/−86); `provisionAgentForRun`, `effectiveAgent`/`needsSeed`/`needsInstall`/`sortedAgentNames`, `launchInnerCommand`, `RunOptions.Agent`; provision_test.go (5 tests); gate green ×2 | **GO** — validator `ses_ec1ec84b`: 10/10 pass, exec shape byte-identical vs parent; fix `dc66122` (`asb shell` exports the new env vars too — plan D6 gap the implementer missed) |
| T3 | CLI: `run --agent` (+ early validation, completion), `workspace set-agent`, list columns, `launching %s` line, README | **done** | `f29ee05` (12 files, +375/−23); dial-free `WorkspaceSetAgent`; `__complete` fast-path; `EffectiveAgent` exported; README; live smoke | **GO** — validator `ses_ec1a1fa9`: found + fixed real bug `7271bdc` (empty-seed hash `""` collided with zero stamp → config-less agents never seeded; now hash `sha256("")`); fast-path scrutinized safe (cobra ShellCompRequestCmd name match, no false positives, fresh-host verified) |
| T4 | Optional: new agent seeds (gemini/copilot — npm-hosted; decide cursor/droid by egress hosts) | **skipped — deferred** | — | Decision (orchestrator): gemini runtime egress (`generativelanguage.googleapis.com`), copilot runtime (`api.individual.githubcopilot.com`), and cursor/droid download hosts are NOT in the default `networkAllow` — health checks would pass while real usage fails, shipping misleading half-working seeds. Adding default-allowlist hosts is an egress-policy change outside this feature. Seeds = pure data later (plan's follow-up table); claude/codex/opencode already cover the ask |
| T5 | Full feature review (fresh agent): diff vs plan, fix issues | **done** | 3 review commits: `3a1f800` (`__completeNoDesc` also fast-paths — was falling through to gated pre-run), `1a589a7` (hermetic `refreshAgentConfigs` skip-path test), `1de990e` (TASKS.md section); gate green ×3 | **SHIP** — reviewer `ses_ec193a64`: 9 dimensions pass; all 6 user flows traced in code; F3 (pre-existing adopt-path edge: `--delete-disk` → adopt different agent leaves default's agent-home unseedable by flag) reported-only, tracked in notes |
| T6 | Selected e2e: `core` + `lifecycle` suites via `bin\asb-e2e.exe` | **done** | `90f4058` (core-suite `--agent` scenarios: bogus fast-fail 0.33s; codex-1 provision 19.6s; codex-2 fast-path 3.2s = 6× faster; back-to-claude 3.0s; `workspace list` shows `(also: codex)`) | **GO** — validator = runner (`ses_ec186708`): core PASS 14:15, lifecycle PASS 10:48; 0 stray VMs after each run; harness builds its own asb under test; one environmental failure root-caused + cleaned (pinned state root poisoned repo-provisioning snapshot — fixed refs/asb/sync, `b03c186` closes the .gitignore gap) |
| T7 | Push to origin | **done** | this commit's push (after `git gc --prune=now`) | gate re-run green on final tree: both builds, vet, 24/24 packages |

## Ground rules (every task)

- AGENTS.md five rules. `spec/artifacts/**` untouchable. Never weaken a test.
- Gate per commit: both builds (reset `GOOS` after!), vet, `go test ./... -count=1`.
- Commit style per `git log`: `area: what changed and why` (present tense).
- No pre-existing state to honor — legacy layouts/migrations must be deleted, not converted (plan rev 2).
- No e2e during T1–T3 (tier-3 is expensive); unit gates only. E2E happens at T6.

## Notes / decisions log

- T1: exported `Stamp`/`SetStamp` (read-modify-write so ConfigHash/InstalledVM never clobber siblings); fixtures derive schemaVersion from the const (`c9bd6a8`).
- T2: `launchAgent` → `provisionAgentForRun` (seed → install+health, per-agent stamps); `effectiveAgent` single resolution point; validation fix `dc66122` added the new exports to `asb shell` (plan D6 gap).
- T3: dial-free `WorkspaceSetAgent` (convergence guaranteed by warm path; works while stopped); `__complete` fast-path in root.go (completion must not pay the gated pre-run); validation fix `7271bdc` — empty config seeds hash `sha256("")` not `""`, else config-less agents never seed (this is the fresh-host claude case: empty `config/` but manifest needs `settings.json` materialized).
- T4 skipped: new seeds need runtime egress hosts not in default `networkAllow`; health would pass while usage fails. Seeds are pure data later (plan's follow-up table).
- T5: SHIP. Fixes `3a1f800` (`__completeNoDesc`), `1a589a7`, `1de990e`. F3 (pre-existing, adopt-path): `--delete-disk` → adopt with a different agent leaves the old default's agent-home unseedable by flag; self-heals via host config edit; follow-up options in the review report.
- T6: e2e state roots must live OUTSIDE the repo tree (or rely on `.e2e-state*/` ignore now); `refs/asb/sync` bundles the whole tree on every create.
