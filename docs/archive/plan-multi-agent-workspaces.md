# Plan: multi-agent workspaces — `asb run --agent <name>`

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

Date: 2026-10-14 (rev 2: no migration / no backward compat)
Status: plan (pre-implementation)

## Problem

`asb run` launches the workspace's one configured agent. The agent is chosen at
workspace creation and is immutable; opening the same workspace in a different
agent requires deleting and recreating the workspace. Goal: `asb run --agent
codex|opencode|claude|…` opens any workspace in any available agent, and a
workspace accumulates agents as they are used.

Key enabling fact: the agent registry (`internal/agents`) is already
data-driven — `~/.asb/agents/<name>/agent.json` with `install`/`run`/`health`
shell strings and token substitution. Adding *agents* is data; the only real
blocker is the 1:1 workspace↔agent binding in state, stamps, agent-home
layout, and the launch path. Cloud-init/templates know nothing about agents
(`spec/artifacts` untouched → no pin concerns).

**No backward compat.** There is no pre-existing state to honor: existing
sandboxes, state.json files, and workspace disks are nuked before first use of
the new build. Legacy-format state fails loudly (schema-version bump) rather
than being converted. This deletes the existing agent-home relocation
machinery outright instead of layering more of it.

## Current mechanics (verified)

| Seam | Location | Today |
|---|---|---|
| Agent identity | `internal/state/schema.go:88` | `Workspace.Agent` string, set at create, immutable |
| Config-drift stamp | `schema.go:93` | `AgentConfigHash` — one per workspace |
| Install stamp | `schema.go:102` | `AgentInstalledVM` — one per workspace, VM-name-scoped |
| Agent home | `schema.go:111-120` | `/data/.config/workspace/<name>/agent-home` — one per workspace |
| Warm config re-push | `internal/app/run.go:498-538` | `refreshAgentConfigs` keyed by `ws.Agent`, gated by `ws.AgentConfigHash` |
| Install+health | `internal/app/run.go:633-672` | `launchAgent` loads `ws.Agent`, execs install+health, stamps |
| TTY launch | `internal/app/launch.go:22-64` | `LaunchAgentTTY` re-loads `ws.Agent`, renders run shape, `ssh -t` |
| Verb | `cmd/asb/verbs_run_sync.go:16-54` | builds `RunOptions`, then calls `LaunchAgentTTY` with `ws.Agent` |
| Also exports agent-home | `cmd/asb/verbs_ssh.go:109-112` | `asb shell` exports `CLAUDE_USER_DIR=<agent-home>` |
| Create-time seed | `internal/create/steps.go:430`, `internal/app/workspace.go:40-68` | seed config into agent-home, record agent |
| Legacy relocation (to delete) | `internal/app/run.go:540-580`, `agent_home_migration_test.go` | `<inVmPath>/agent-home` → new location, per run |

Two subtleties that constrain the design:

1. **Two independent load points.** The flow (`launchAgent`) and the verb
   (`LaunchAgentTTY`) *each* load the agent and render. An override must reach
   both or they disagree.
2. **`CLAUDE_USER_DIR`** is exported unconditionally (all agents) pointing at
   the workspace agent-home; seeded claude config files reference
   `${CLAUDE_USER_DIR:-…}` for relative resolution. Existing seeds depend on
   that name continuing to be exported.

## Design decisions

### D1 — `--agent` is a per-run override; the workspace keeps a default agent

- `asb run --agent X` uses X for this launch; `ws.Agent` (default) is
  unchanged. No surprise mutation of state.
- First use of X on a workspace provisions it (config seed + install + health)
  and records it in the workspace's agent set — "workspace supports many
  agents" falls out of this.
- A small explicit verb `asb workspace set-agent --agent X` changes the
  default (seed + rewrite `ws.Agent`; install stays deferred to next run,
  matching `workspace new`'s contract).

### D2 — agent-home becomes per-(workspace, agent), fresh layout

`/data/.config/workspace/<name>/agent-home/<agent>/`. Rationale:

- Seed files from different agents can collide on names (`settings.json` is
  not claude-exclusive — gemini/qwen use it too); per-agent dirs make
  coexistence collision-free.
- Agent persistent state (e.g. opencode's `opencode-state/`, linked rootfs
  dirs) is isolated per agent — running codex in a workspace cannot perturb
  opencode's state.
- Manifest run shapes already reference `{agentHome}`, so they pick the
  per-agent path with **zero manifest changes**.
- No migration: the layout is simply created fresh (`appSeedAgentConfig`
  already `mkdir -p`s the home it seeds into). Delete→new recreate keeps the
  workspace disk, so per-agent homes survive recreations unchanged — no merge
  step needed once the legacy-relocation machinery is gone.

### D3 — state schema: per-agent stamps in a map, clean cut

```go
// AgentStamp records one agent's provisioning state within a workspace.
type AgentStamp struct {
    ConfigHash  string `json:"configHash,omitempty"`
    InstalledVM string `json:"installedVM,omitempty"`
}

type Workspace struct {
    // ... existing fields; Agent stays = the workspace's DEFAULT agent ...
    // Agents records every agent provisioned for this workspace (the
    // default included). Key = agent name.
    Agents map[string]AgentStamp `json:"agents"`
}
```

- `AgentConfigHash` / `AgentInstalledVM` are **deleted** from the struct — no
  dual fields, no lazy derivation. `Agents` is the single source of truth.
- `SchemaVersion` bumps 1 → 2 (`schema.go:19`); `Parse`'s existing hard error
  (`store.go:71-73`) makes any leftover old state.json fail with a clear
  "recreate" message instead of silently misreading. Writers stamp the new
  const (`create_wiring.go:351` etc. already use `state.SchemaVersion`).
- `AgentHomePath()` splits: `AgentHomeRoot()` →
  `/data/.config/workspace/<name>/agent-home`,
  `AgentHomePath(agent)` → root + `/<agent>`. Same for
  `AgentHomeForWorkspacePath(inVmPath, agent)`.

### D4 — one provisioning function, keyed by effective agent

Replace `launchAgent` with `provisionAgentForRun(ctx, st, ws, agent)`:

1. `agents.Load` the manifest (unknown agent → error listing available — and
   the verb validates *early*, before any VM starts).
2. Seed config: if `ws.Agents[agent].ConfigHash != hash(agentConfigFiles)`
   → `appSeedAgentConfig(env, agent, ws.AgentHomePath(agent), sb)` (mkdir +
   push); stamp ConfigHash on push success (independent of install).
3. Install+health: skip while `Agents[agent].InstalledVM == sandbox VM name`
   (or `--force-agent-install`); on success stamp `InstalledVM`. A failed
   pass never stamps (existing rule).
4. Ensure the map entry exists (init nil map).

`refreshAgentConfigs` (`run.go:498`) iterates **all agents in each
workspace's map** (cache per agent name), re-pushing on hash drift — so
config edits converge for every known agent, not just the last-run one. The
first-use seed for a brand-new agent happens in step 2 above (it is not in
the map yet when WarmRefresh runs). The per-workspace
`migrateAgentHome` call in its loop is deleted (see D5).

### D5 — legacy machinery deleted, not extended

Remove outright:

- `agentHomeMigrationScript` + `migrateAgentHome` (`internal/app/run.go:540-580`)
  and the per-workspace call in `refreshAgentConfigs` (`run.go:505`).
- `internal/app/agent_home_migration_test.go` (whole file).
- The stale comment reference at `internal/agents/agents.go:173` ("the
  recreate merge in agentHomeMigrationScript carries opencode-state/ across
  intact") — reword to reference the persistent per-agent home directly.

Nothing replaces them: with per-agent homes created fresh and no pre-existing
sandboxes, there is no legacy layout ever encountered.

### D6 — plumbing the effective agent

- `RunOptions.Agent string` (override; "" = default). `runInteractiveTask`
  passes the flag value. (`ForceAgentInstall` stays on `RunFlow` — flow-level
  like today.)
- `RunInteractive` computes `agent := effectiveAgent(ws, opts.Agent)` once
  after workspace resolution and uses it for the step label, log line, and
  the provision call.
- `LaunchAgentTTY(env, st, ws, agent string, args, snap)` — the verb passes
  the same resolved name; internally loads that manifest and renders with
  `ws.AgentHomePath(agent)`.
- Launch exports (per effective agent): keep
  `CLAUDE_USER_DIR=<agent-home>` (existing seeds depend on the name) and add
  `ASB_AGENT_HOME=<agent-home>` + `ASB_AGENT_NAME=<agent>` as the
  agent-neutral convention for future seeds. Same exports in `asb shell`
  (default agent; shell has no `--agent` — noted as a future nicety).

## Changes by file

**`internal/state/schema.go`** — `SchemaVersion` → 2; `AgentStamp` type;
`Workspace.Agents` map (flat stamps deleted); split `AgentHomePath(agent)` /
`AgentHomeRoot()`; `AgentHomeForWorkspacePath(inVmPath, agent)`.

**`internal/state/store_test.go`** — update fixture states to the new shape;
round-trip test with a populated `Agents` map.

**`internal/agents/agents.go`** — no manifest changes; reword the
`agents.go:173` comment (D5).

**`internal/app/agent_home_migration_test.go`** — deleted.

**`internal/app/run.go`** — `refreshAgentConfigs` iterates `ws.Agents`,
migration call removed; `launchAgent` → `provisionAgentForRun(ctx, st, ws,
agent)` per D4; `agentHomeMigrationScript`/`migrateAgentHome` deleted.

**`internal/app/run_interactive.go`** — effective-agent resolution; step 6
label/log use it; pass override through.

**`internal/app/launch.go`** — `LaunchAgentTTY` takes `agent`; per-agent home;
new env exports.

**`internal/app/workspace.go`** — `WorkspaceNew`: per-agent home mkdir + seed
+ `Agents: map[string]AgentStamp{agent: {ConfigHash: cfgHash}}`;
`WorkspaceDelete` unchanged (rm of `AgentHomeRoot()` covers all agents);
`appSeedAgentConfig` gains the per-agent home param (signature change only).

**`internal/create/steps.go:430` + `internal/app/create_wiring.go:386-392`** —
per-agent home path; new default-workspace record carries `Agents` seed map.

**`cmd/asb/commands.go`** — `run --agent` flag (with `ValidArgsFunction`
listing `agents.List` for shell completion); `workspace set-agent` command.

**`cmd/asb/verbs_run_sync.go`** — read `--agent`, validate early via
`agents.Load` (fail fast with available names before touching VMs — improves
on today's late failure), thread into `RunOptions.Agent` + `LaunchAgentTTY`;
`launching %s` line shows the effective agent.

**`cmd/asb/verbs_lifecycle.go`** — `set-agent` verb impl (validate, seed into
per-agent home, set default, record stamp, save); `workspace list` + `list
--json` show the agent set (default + others).

**`cmd/asb/verbs_ssh.go:109-112`** — `shell` exports default agent's home
(via `AgentHomePath(ws.Agent)`).

**Docs** — README (`asb run --agent`, set-agent, multi-agent notes, and the
"nuke state before upgrading" note). `spec/ASB-SPEC-13` is a historical
snapshot (per AGENTS.md) — not edited.

## CLI surface

```
asb run [-w <ws>] [--agent <name>] [--force-agent-install] [-- <agent args…>]
asb workspace set-agent --agent <name> [-w <ws>]
```

- `--agent ""` (default) → workspace default agent — byte-for-byte today's
  behavior.
- Unknown `--agent` → immediate error naming available agents.
- `--force-agent-install` forces install+health for the *effective* agent only.

## Optional follow-up: widen the seed set

The mechanism above is agent-agnostic; new agents are pure data in
`SeededManifests` (`internal/agents/agents.go:182`). Researched launch lines
(verify each against the installed CLI before landing):

| Agent | install | run | health |
|---|---|---|---|
| gemini | `npm install -g --prefix ~/.local @google/gemini-cli` | `gemini {args}` (or `-p` headless) | `gemini --version` |
| cursor | `curl -fsSL https://cursor.com/install \| bash` | `cursor-agent {args}` | `cursor-agent --version` |
| droid | `curl -fsSL https://app.factory.ai/cli \| sh` | `droid {args}` | `droid --version` |
| copilot | `npm install -g --prefix ~/.local @github/copilot` | `copilot {args}` | `copilot --version` |

Each new seed needs its download/registry hosts in the default profile
`networkAllow` (firstrun.go:42 — `registry.npmjs.org` is already there).
Treat as a separate commit; not required for the core change.

## Prerequisite

Before first use of the new build: delete existing sandboxes
(`asb delete --forget --delete-disk` per sandbox, or rm `~/.asb/sandboxes`
plus the workspace disks under DiskRoot). Any missed old state.json fails
fast with `state schemaVersion 1, want 2` — recreate, don't convert.

## Testing

- **Unit** (hermetic): state round-trip with a populated `Agents` map +
  version-2 gate; `provisionAgentForRun` stamp logic (skip-on-match,
  force, no-stamp-on-failure — following existing guest-fake patterns);
  `refreshAgentConfigs` map iteration; `RenderRun` with per-agent paths.
- **Rule 1 gate every commit**: `go build ./...`, `GOOS=linux go build ./...`
  (reset GOOS), `go vet ./...`, `go test ./... -count=1`.
- **Manual POC** (dev VM / Hyper-V), on fresh state:
  1. `asb new … --agent claude` → `asb run` → claude launches; second run
     skips install (stamp).
  2. `asb run --agent codex` → first run installs (npm) + health + TUI;
     second run fast-paths via stamp.
  3. `asb run` → back to claude with no reinstall.
  4. `asb workspace set-agent --agent opencode` → `asb run` → opencode;
     opencode state under `agent-home/opencode/opencode-state/`.
  5. `asb workspace new -w w2 --agent codex` → `asb run -w w2`.
  6. `asb delete` → `asb new` (recreate) → per-agent homes survive on the
     kept workspace disk; install stamps invalidated by the new VM suffix.
- **E2E**: existing suites stay green (`suites.go:78` asserts
  `Workspaces[0].Agent == "claude"` — still true). A `--agent codex` suite is
  viable (npmjs is allowlisted) but optional tier-3 work.

## Sequencing (commit per step, both builds green each step)

1. **State substrate**: `SchemaVersion` 2, `AgentStamp`/`Agents` map, split
   `AgentHomePath`/`AgentHomeForWorkspacePath`, flat stamps deleted, legacy
   relocation machinery deleted (`run.go`, its test file) — update all
   compile sites (behavior unchanged: default agent everywhere) + tests.
2. **Provisioning + plumbing**: `provisionAgentForRun` (absorbs
   `launchAgent`), `RunOptions.Agent`, per-agent `refreshAgentConfigs`,
   `LaunchAgentTTY(agent)`, env exports.
3. **CLI**: `run --agent` (+ early validation, completion), `workspace
   set-agent`, list columns, shell export, README.
4. **(Optional) new agent seeds** + manual POC evidence.

## Risks / notes

- **Default profile egress**: npmjs/claude.ai hosts are allowlisted
  (firstrun.go:42, spec-13 §defaults) so seeded-agent first installs work;
  POC step 2 confirms end-to-end.
- **`--agent` on `sync`/`shell`**: out of scope; neither launches an agent.
  `shell` keeps exporting the default agent's home.
- Old spec docs describe the agent as immutable — intentionally left as
  historical snapshots. The state-format break is surfaced by the
  schema-version gate, not by doc edits.
