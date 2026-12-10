# Plan — dsh (DeepSeek Harness) as asb's first GLOBAL harness

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

*Written 2026-10-13. dsh is a developer preview that changes daily — facts below were
verified against the npm registry, dsh docs, and a working POC (`C:\Code\dsh-poc`,
script + proven config seed) on this date; re-check before implementation.*

## TL;DR

dsh is a **web-app agent**, not a CLI TUI. It serves a UI from the sandbox on guest
loopback, and the user picks workspaces inside that UI. That inverts asb's current
model: instead of *workspace → agent*, dsh is *sandbox-global service → user-selected
workspaces*. The plan:

1. A new **`harnesses/` registry** (peer of `agents/`) for global, service-shaped harnesses.
2. A **portable config seed** (`harnesses/dsh/config/`) — the user's single dsh profile
   (models, providers, presets) carried in the **`asb config` git repo** and seeded into
   every sandbox's persistent dsh home on first `load`, with the POC-proven
   **first-boot dance** protecting it from dsh's own init rewrites.
3. A new **`asb harness <harness> [<id>]` verb** that installs the harness (once, stamped),
   seeds config, starts it as a **systemd service** with state on **`/data`** (survives
   recreate), opens an **SSH local forward** from the host, and prints dsh's
   **tokenized URL**.
4. **No new egress at all**: no `api.deepseek.com`. dsh's LLM + MCP traffic rides the
   user's **LiteLLM proxy** through the existing host-service path
   (`host.agent-sbx.internal:<port>`), exactly like the claude agent already does.
5. **No template changes, no pinned-hash churn, no per-workspace wiring.**

---

## 1. What dsh actually is (researched 2026-10-13)

| Fact | Value | Consequence for asb |
|---|---|---|
| npm package | `@deepseek-ai/dsh` — dist-tag `latest` = **0.2.0-rc.2**, `alpha` = 0.2.1-alpha.2 | install is one npm command; pin via manifest when needed |
| License | BSD-3-Clause (per npm metadata) | fine to install in guests |
| Runtime | Node.js `^22.19.0 \|\| >=24.0.0` | template already installs Node 22 (nodesource `setup_22.x`) ✅ |
| Web server | `dsh web` → **`127.0.0.1:3080`**; `--port`, `--no-open`; **rejects `--host 0.0.0.0` at startup** | must be reached by SSH tunnel; dsh's own docs recommend exactly that |
| Auth | startup **logs `dsh web: http://127.0.0.1:3080/?token=…`** (format confirmed in POC); the root **exchanges the token for a browser session cookie** | asb scrapes this line from the service log and hands the URL to the user; treat the token as a secret (never log it to the invocation log) |
| Workspaces | chosen with a **directory picker inside the Web UI** (explicitly *not* a CLI flag) | asb does nothing per-workspace; the agent user already owns `/data/workspace/*` |
| State home | `~/.dsh` by default, **`DSH_HOME` overrides** (sessions `sessions/`, profiles `profiles/web/`, credentials `.credentials.yaml` 0600, env `.env`, `settings.yaml`) | set `DSH_HOME=/data/.config/harness/dsh` → everything lands on the persistent disk |
| Credentials | priority: process env → `~/.dsh/.credentials.yaml` → cwd `.env` → **`$DSH_HOME/.env`**; `DEEPSEEK_API_KEY`/`LITELLM_API_KEY` etc.; also pasteable in **Web UI → Settings** | the seed's `.env` lands at `$DSH_HOME/.env` (§4.5) — dsh's documented env-fallback layer |
| Config | dsh profile = `profiles/<name>/` with `cordis.yml` (root, keep empty), `cordis.patch.yml` (the user's patch layer), `package.json` (`dsh.profile.bundles`), `pnpm-workspace.yaml` | this tree IS the user's portable config — see §4 |
| Headless | `dsh --profile headless "task"` — run-and-exit, no ports | future `asb exec`-style one-offs; not needed for v1 |
| Telemetry | `DSH_TELEMETRY_DISABLED=1` / `DSH_TELEMETRY_MODE=DISABLED` keeps everything local | set it in the service unit (sandbox hygiene) |
| Permissions | `DSH_PERMISSION_MODE` defaults to `workspace-write` | good default already; leave alone |

Sources: [repo](https://github.com/deepseek-ai/deepseek-harness) ·
[npm registry](https://registry.npmjs.org/@deepseek-ai/dsh) ·
[dsh CLI docs](https://deepseekdocs.com/en/docs/user-guide/cli) ·
[dsh quickstart](https://deepseekdocs.com/en/docs/getting-started/quickstart) ·
Local POC: `C:\Code\dsh-poc` (`setup-dsh.ps1` + `dsh-default-config`, not included)

---

## 2. Concept: global harness vs workspace agent

Today asb has exactly one harness shape — the workspace-bound TUI agent
(`agents/<name>/agent.json` = `{install, run, health}`), chosen per workspace via
`--agent`, launched by handing a TTY over ssh (`cd '{workspace}' && <run>`). Install is
lazy at first `asb run`, stamped `Workspace.AgentInstalledVM`.

dsh breaks three assumptions at once: no TTY to hand off, no single workspace, and a
long-lived service lifecycle instead of a per-run launch. Rather than bend `agents/`,
add a **peer registry with the same conventions** (manifest JSON, seed-if-absent,
config-repo distribution, lazy install + stamp):

```
<stateRoot>/
  agents/      → workspace-bound TUI agents (existing)
  harnesses/   → global service harnesses (NEW)
     dsh/harness.json        ← service contract
     dsh/config/             ← OPTIONAL portable seed tree (pushed into $DSH_HOME; §4)
  profiles/    → egress policy + host services (existing; unchanged role)
```

Separate directories make the type split physical: `--agent` validation can never
offer a global harness for a workspace, and `asb harness` (renamed from `load`) can never take a TUI agent —
no runtime checks needed. The `config/` subdir mirrors the existing
`agents/<name>/config/` seed convention (`AgentDeps.SeedConfig`): an arbitrary tree
pushed into the guest — but with **seed-once** semantics and a first-boot dance
(§4), not sync-on-change, because dsh writes settings back into it.

### `harness.json` schema (`internal/harnesses`, new package mirroring `internal/agents`)

```json
{
  "name": "dsh",
  "install": "dsh --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @deepseek-ai/dsh",
  "serve":   "dsh --profile web --no-open --port {port}",
  "health":  "curl -so /dev/null -w '%{http_code}' http://127.0.0.1:{port}/ | grep -qE '200|401|302'",
  "port": 3080,
  "home": "/data/.config/harness/dsh",
  "homeEnv": "DSH_HOME",
  "logFile": "web.log",
  "urlPattern": "dsh web:\\s*(\\S+)",
  "env": { "DSH_TELEMETRY_DISABLED": "1" },
  "workdir": "/data/workspace"
}
```

The generic knobs (`home`, `homeEnv`, `logFile`, `urlPattern`) make the load flow
fully manifest-driven — the flow code carries no dsh strings; each harness's
startup-log name, home env var, and URL line format ride its own seed data.

- `install` runs **as the agent user** (`--prefix ~/.local`, mirroring the codex/opencode
  seeds — the agent user must not need sudo). Idempotent + self-gating. Works today:
  `registry.npmjs.org` is already in the default profile's `node-python` group, and
  `ProxyAwarePrefix` already exports `NODE_EXTRA_CA_CERTS` for in-guest npm (that is
  how opencode installs). The POC proved npx-based install through the same proxy too.
- `health` accepts any HTTP answer — presence of a response proves the server is up
  (the root may 401/302 pre-auth).
- `home` is the harness's persistent state dir (asb's `.config` convention —
  `/data/.config/workspace/<name>/agent-home` is the per-workspace analog); the POC
  used `/data/config/dsh` — same idea. `homeEnv` names the env var that points the
  harness at it (rendered into the unit alongside `env`); `logFile` is the startup
  log (relative to `home`) the URL capture greps; `urlPattern` is the regex whose
  last match yields the tokenized launch URL (group 1 when present).
- Credentials ride the seed config, not the secrets store (all litellm services are
  local — same approach as the existing `agents/opencode/config/opencode.json`,
  which carries the key literally). See §5.3.

**Unit file**: rendered in Go from the manifest and pushed with the existing
`pushText` pattern:

```ini
[Unit]
Description=asb harness: dsh web
After=network.target

[Service]
User=agent
Environment=DSH_HOME=/data/.config/harness/dsh
Environment=DSH_TELEMETRY_DISABLED=1
WorkingDirectory=/data/workspace
ExecStart=/bin/bash -lc 'dsh --profile web web --no-open --port 3080'
StandardOutput=append:/data/.config/harness/dsh/web.log
StandardError=append:/data/.config/harness/dsh/web.log
Restart=on-failure
```

`bash -lc` is deliberate — it reads `~/.profile`, so any user-added env (the POC's
mechanism) still applies; `StandardOutput=append:` (systemd ≥ 240; Ubuntu 24.04 has
255) gives the **proven POC capture path**: grep `web.log` for the `dsh web:` line —
no journald parsing. Unit name `asb-harness-<name>.service` (generic form — the shipped dsh renders `asb-harness-dsh.service`). Rendered-in-Go keeps
`spec/artifacts` untouched (zero pinned hash churn); if it grows past ~30 lines,
promote it to a pinned artifact + parity list.

---

## 3. The four requirements, answered

### 3.1 Install globally — not per workspace, and why not `--profile`

**Recommendation: lazy install on first `asb harness dsh <id>`, stamped in sandbox state.**

- Consistent with the existing pattern (agent install is lazy at first `asb run`, and
  only after that stamped). Create stays fast; the 12-step pipeline is untouched.
- The install needs guest egress (npm). The default profile already allows npm, but a
  restrictive profile would fail an *eager* create-time install for a harness the user
  may never load. Lazy failure surfaces exactly when someone asked for dsh.
- `--profile` is egress/host-services policy, not software installation — coupling
  them muddies both. The **host-service** dsh needs (LiteLLM) *does* belong in the
  profile (§5.2); the *install* does not.
- Version freshness: dsh moves daily; installing at load time from npm is always
  current, while a template bake pins the version to whenever the image was last
  rebuilt (and would re-derive both pinned template hashes).

State stamp: `state.State.Harnesses map[string]string` (harness name → sandbox VM
name, mirroring `Workspace.AgentInstalledVM`). Recreate invalidates it naturally —
the fresh clone gets a new VM suffix. Mirror `--force-agent-install` with
`load --force-harness-install`.

*Future (P2):* a `profile.json` field `{"harnesses": ["dsh"]}` for eager install on
create, for teams that want it pre-baked. v1 does not need it.

### 3.2 State on `/data` — survives recreate

`DSH_HOME=/data/.config/harness/dsh` puts sessions, plugins, the seeded profile,
credentials (`.credentials.yaml`, 0600), `.env`, `settings.yaml`, and `web.log` on the
workspace disk, which delete→new preserves. Walk the recreate:

| dsh artifact | Lives | After recreate |
|---|---|---|
| npm package `dsh` | rootfs `~/.local` | **gone** → next `load` reinstalls (stamp invalid via new VM name) |
| `asb-harness-<name>.service` unit | rootfs `/etc/systemd/system` | **gone** → re-pushed idempotently on every `load` |
| sessions, seeded profile, credentials, `.env`, settings | `/data/.config/harness/dsh` | **intact** ✅ |
| workspaces dsh opened | `/data/workspace/*` | **intact** ✅ |

Result: **recreate loses no dsh data**; it only re-does cheap, idempotent rootfs work
on next load. (`--delete-disk` explicitly wipes, as documented for everything else.)
The dsh home dir is created `agent:agent` on first start (the service runs as the
agent user, so it can create it; `EnsureWorkspaceDir`-style prep is optional).

### 3.3 Web server on the sandbox, exposed via SSH tunnel

**The POC proved this end to end from a Windows host** (`ssh -N -L 3080:127.0.0.1:3080`
with the same option set asb uses; tokenized URL opened through the tunnel; browser
session established). All the pieces exist in asb:

- The host already reaches the guest **mgmt IP** directly (that is how SSH/SFTP work;
  `VMSSHTargetWith` / `resolveVMIP` are provider-neutral — both backends peer here).
- dsh **binds guest loopback only** (it refuses `0.0.0.0`), so the tunnel must
  originate from an SSH session into the guest — a plain SSH **local forward** does it:

```
ssh -N -L <hostPort>:127.0.0.1:3080 -i <stateRoot>/ssh/id_ed25519 agent@<mgmtIP>
```

The `load` verb runs this **in the foreground** (same spawn style as
`LaunchAgentTTY`: `ssh.exe` + `SSHInteractiveOpts()` + CLI-managed key) after printing
the URL. Ctrl-C closes the tunnel; **dsh keeps running** in the guest. Loopback binds
bypass Windows Firewall, and no host-port listener outlives the CLI.

- Host port: try 3080; if taken, pick the next free (3081…) and **rewrite only the
  host:port part of dsh's printed URL**, keeping the token query (as implemented:
  `pickHostPort` probes 127.0.0.1, preferred..+19). A `--trusted-host` fallback was
  considered but is NOT implemented — the shipped manifest carries no such flag;
  if a rewritten origin ever upsets dsh's Host check, that is the lever (verify
  live first; likely unneeded when host port == guest port, the common case).
- A `--no-tunnel` flag prints the URL + the ssh one-liner for users who prefer to
  tunnel themselves via `asb ssh` (the POC's `-NoTunnel` mode).

### 3.4 On start, dsh logs a tokenized URL — surface it to the user

POC-verified format: the process log contains a **`dsh web: <url>`** line. `load` flow:

1. Ensure VMs up (reuse `RunFlow.Start`) and warm refresh (hash-gated, re-pushes
   allowlist/host-services so the LiteLLM path is current).
2. Ensure harness installed + health (one exec, 10-min budget, stamped) — skipped
   when `Harnesses[name]` matches the live VM name.
3. Seed config per §4 (seed-once + first-boot dance when fresh).
4. Push the unit idempotently; truncate/rotate `web.log`; `systemctl restart
   asb-harness-dsh` (restart = **fresh, deterministic token** — the POC does exactly
   this: "Restart the web UI so we get a fresh token"; avoids stale-token scraping).
5. Poll health in-guest until it answers (30 × 2 s ≈ 60 s, as implemented).
6. Capture: grep the unit's `web.log` (via one exec) for `dsh web:\s*(\S+)` — the
   exact POC regex. One isolated Go function; if dsh changes its print format, only
   this changes. (journald `journalctl -u asb-harness-dsh -o cat` is the fallback if the
   `append:` file ever misbehaves.)
7. Rewrite host:port if needed; print a banner block: the full URL, sandbox id, and
   "Ctrl-C closes the tunnel — dsh keeps running; reopen with `asb harness dsh`".
8. Foreground `ssh -N -L …`; propagate exit code.

**Token discipline**: the token *is* a credential (it authenticates the whole UI).
It is written to the user's console only — never to the invocation log or any `Logf`
(the existing redaction invariant). The log-file copy lives inside the guest on the
persistent disk, readable only by the agent user — acceptable.

*Trade-off (documented)*: restarting on every `load` invalidates prior browser
session cookies (each open browser must re-open the URL). That is fine for v1 —
deterministic beats clever, and it is what the POC does. *P2 alternative:* if the
unit is already `active`, skip the restart and take the most recent token from
`web.log`.

---

## 4. The portable config seed — one configuration for every sandbox

The POC's core idea, promoted into asb: the user's dsh profile lives **host-side next
to the manifest** (`harnesses/dsh/config/`) and is distributed by the **`asb config`
git repo**, so every sandbox gets the identical dsh configuration on first `load`.

### 4.1 What the seed contains (from the POC, proven)

```
harnesses/dsh/config/
  .env                   # LITELLM_API_KEY=sk-… — pushed to $DSH_HOME/.env, dsh's
                         # documented env-fallback layer; the literal key lives here
  profiles/web/
    cordis.yml            # root file — stays an empty entry list; edit the patch
    cordis.patch.yml      # THE user layer: providers, models, presets, MCP wiring
    package.json          # { "dsh": { "profile": { "bundles": ["@deepseek-ai/dsh-base",
                          #    "@deepseek-ai/dsh-web-app"] } } }
    pnpm-workspace.yaml   # packages: [.]; nodeLinker: hoisted; autoInstallPeers: false
```

The POC's `cordis.patch.yml` shows what a real one carries: a `litellm` provider
(`apiKeyEnv: LITELLM_API_KEY`, `baseURL: http://…/v1`, model list), an
`agent-default-model` override, a customized `standard` preset (swapping the built-in
web tools for the LiteLLM MCP bridge), and UI preferences. This tree is the user's
single source of truth — edit it in the config repo, every sandbox inherits it.

### 4.2 Seed semantics — seed-once, never sync (POC-proven)

dsh **writes back** into `cordis.patch.yml` (the `ui-settings-general` entry appears
when the user changes settings in the UI), so the seed must be **write-if-absent** —
the guest copy is authoritative after first seed, like `firstrun`'s never-overwrite
rule and unlike the agent-config warm re-push (`AgentConfigHash`).

- On `load`: if `$DSH_HOME/profiles/<profile>/cordis.patch.yml` exists → **leave it
  alone**; if absent → push the `config/` tree (existing SFTP staged-push; a small
  tar over the existing sftp channel for the tree, extracted in-guest).
- `--reseed` flag: force re-apply (the POC's mental model: "seed replaces
  $DSH_HOME/profiles").

### 4.3 The first-boot dance (POC gotcha #1 — mandatory)

> dsh's FIRST boot (no browser connected) can rewrite
> `profiles/web/cordis.patch.yml` and drop the seeded entries (observed: truncated
> to just the `ui-settings-general` entry).

So on a **fresh** seed (config was absent), the flow is: push seed → boot once (let
dsh finish first-run init: npx fetch, profile scaffolding) → stop → **re-apply the
seed** → start for real. The POC implements exactly this (`$freshInstall` block);
`load` replicates it as a `SeedOnceDance` step: only when the seed was freshly
applied, and only on the *first* boot after that. After the dance, `web.log` is
rotated and the real start happens — the user never sees the throwaway boot.

### 4.4 Distribution via `asb config`

`asb config set owner/repo` already git-syncs `agents/` + `profiles/` into every
invocation (`autoSyncConfig`). Add `harnesses/` to the synced set:

```
my-asb-config/            (the user's git repo)
  agents/claude/…         (existing)
  agents/opencode/…       (existing — creds-in-config precedent)
  profiles/agent/…        (existing — includes the litellm allowlist entry)
  harnesses/dsh/          (NEW — manifest + config seed)
```

One commit now provisions dsh identically on every sandbox (and reinstalls it after
every recreate). Local state-root copies of `harnesses/` follow the same
content-addressed rules as agents (seed-if-absent, repo sync for distribution).
An example private repo is `github.com/example-user/sandbox-config` (profile `agent`, not
`default`), and its `harnesses/dsh/` is already committed and pushed.

### 4.5 Credentials in the seed — accepted (all litellm services are local)

dsh's provider schema is **`apiKeyEnv`-only** (the `dsh-llm-pi-ai` README: a
credential *reference* resolved per request "so no secret enters the configuration
file") — a literal key inside the provider block is not a documented option. The
credential therefore rides the seed's **`.env`** → `$DSH_HOME/.env`, dsh's documented
env-fallback layer: still a config file in the repo, the same approach as
`agents/opencode/config/opencode.json`, which carries its `apiKey` literally. The
MCP bridge header keeps its literal `Authorization: Bearer …` in `cordis.patch.yml`,
exactly like `opencode.json`'s MCP `headers`. No secrets-store involvement in v1;
the config repo is the credential carrier for local litellm services.

### 4.6 Config cloning between sandboxes (P2)

The POC's `-CloneFrom <sandbox>` (clone another sandbox's live `/data` dsh config
instead of the repo seed) maps to a future `asb harness dsh <id> --clone-config-from
<other-id>`. Useful for diverging one sandbox's config without a repo round-trip.

---

## 5. Wiring details

### 5.1 Egress — **no new allowlist entries**

**No `api.deepseek.com`.** dsh's model + MCP traffic goes to the user's **LiteLLM
proxy**, not the DeepSeek API — the POC proves the pattern (provider
`apiKeyEnv`/`baseURL` in `cordis.patch.yml`; MCP bridge to the same proxy).

The user's profile (`profiles/agent` in the config repo) **already** carries
`"litellm": ["203.0.113.10:4000"]` in `networkAllow` — the same entry opencode and
claude ride. The seed's `baseURL`/MCP `url` point at that IP:port, so dsh needs
**zero** egress changes on any sandbox provisioned from this config repo. npm
install egress is already covered (`node-python` group). A future HostService
migration (LAN IP → `host.agent-sbx.internal:<port>`) would be a seed + profile
edit riding the same repo — nothing in asb code.

### 5.2 `internal/firstrun` + config repo touch points

- Seed `harnesses/dsh/harness.json` only (**not** a default `config/` — dsh's own
  profile defaults are fine out of the box, and seeding a config would make every
  fresh sandbox run the first-boot dance for a config the user didn't choose; the
  dance belongs to user-provided seeds). The user's seed arrives via the config repo
  or a manual edit in the state root.
- Add `harnesses` to the skeleton dirs; add `harnesses/` to the config-repo synced
  set (`internal/configrepo`, `cmd/asb/verbs_config.go`).
- *Existing state roots:* seeds never overwrite — document that a pre-existing state
  root gains `harnesses/dsh` via the config repo (or delete the seed dir to reseed).

### 5.3 Credentials — the seed's `.env`, not the secrets store

All litellm services are local and the established convention is **credentials
literal in the config files** (`agents/opencode/config/opencode.json` carries the
key in `apiKey` and MCP `headers`). dsh follows suit, adapted to its schema: the
provider block uses `apiKeyEnv: LITELLM_API_KEY` (dsh's only config-file credential
mechanism), and the seed's `config/.env` — pushed to `$DSH_HOME/.env`, dsh's
documented env-fallback layer — carries the literal key. The MCP header stays
literal in `cordis.patch.yml`. Nothing new: no secrets-store resolution, no
guest-env plumbing, no `EnvironmentFile` in the unit. (A secrets-store → `.env`
push remains a possible P2 for users who prefer central credential management.)

## 6. CLI

```
asb harness dsh [<id>]            # install-if-needed + seed + start + tunnel + print URL
asb harness dsh <id> --no-tunnel  # just print the URL + ssh one-liner
asb harness dsh <id> --force-harness-install
asb harness dsh <id> --reseed     # re-apply the config seed over the guest copy
```

- The verb is `harness` (renamed from the originally planned `load`): one new verb
  (`harness <harness> [<id>]`). Positional 1 =
  harness name (`harnesses.Load` errors listing available), positional 2 = sandbox id
  with the usual cwd-basename default.
- `cmd/asb/verbs_harness.go` (new) + `internal/app/load_harness.go` (new): the flow
  in §3.4.
- Exit codes: the CLI maps errors per the standard contract (usage 2, unknown
  harness 1, elevation 5, ssh exit propagated). The 41/42 sentinels are the
  in-guest install/health exec's internal exits — they surface *inside the error
  message* ("harness 'dsh' install failed (exit 41)"), not as the CLI's process
  exit code.
- Stopping: `asb shell` + `sudo systemctl stop asb-harness-dsh` for v1 (the POC's
  pid-file/port-holder kill dance is unnecessary under systemd). *P2:* `asb harness
  --stop dsh`; a harness line in `asb status`; `asb harness list`.

## 7. Security notes

- Token never logged (console-only; the redaction invariant already enforced in `Logf`).
- dsh stays loopback-bound (its own hard rule) — the tunnel is the only door, and it
  requires the CLI-managed ed25519 key.
- The web UI can execute commands in the guest — effectively the same trust level as
  `asb shell`; the launch token must not be pasted into shared channels.
- Telemetry disabled via `DSH_TELEMETRY_DISABLED=1`.
- `DSH_PERMISSION_MODE` stays at dsh's `workspace-write` default; the guest is already
  the sandbox boundary.
- Credentials live in the seed config by decision (all litellm services are local,
  matching `opencode.json`) — §4.5. The config repo is the credential carrier;
  keep it access-controlled as today.

## 8. POC checklist — what's proven vs what still needs a live check

**Proven by `C:\Code\dsh-poc`** (script + seed, run against a claude-sbx sandbox):

- ✅ dsh installs and runs in this kind of guest (npx path; Node 22; through an egress
  proxy) — asb uses the npm-global path, same registry/CA mechanics.
- ✅ `DSH_HOME` on the persistent disk works; `DSH_HOME` + key env must land in BOTH
  `~/.profile` and `~/.bashrc` (stock `~/.bashrc` early-returns for non-interactive
  shells) — moot under systemd (`bash -lc` reads `~/.profile`), but the reason is
  recorded here.
- ✅ Tunnel from a Windows host with asb's exact ssh option set; tokenized URL opens
  and exchanges for a session cookie.
- ✅ URL scrape format: `dsh web:` line in the process log; regex `dsh web:\s*(\S+)`.
- ✅ Fresh-restart-per-load → fresh token, deterministic.
- ✅ First-boot rewrite gotcha + the boot-once/re-seed dance (§4.3).
- ✅ The seed tree shape (`profiles/web/*`) and a real patch layer (litellm provider,
  custom `standard` preset, MCP bridge).

**Still to verify live in an asb sandbox (short checklist, ~1 hour):**

1. `npm install -g --prefix ~/.local @deepseek-ai/dsh` via `ProxyAwarePrefix` env —
   confirm native addons (`dsh-pty`) build on Ubuntu 24.04 / Node 22 (npx worked in
   the POC; npm-global is the remaining variant).
2. The systemd unit: does `StandardOutput=append:` land the `dsh web:` line as
   expected (systemd 255), and does `bash -lc` ExecStart resolve `~/.local/bin/dsh`?
3. Host-port rewrite (3081) + whether `--trusted-host 127.0.0.1` is needed at all.
4. The directory picker can open `/data/workspace/*` (agent:agent) — POC picker
   worked on its layout; confirm asb's paths.
5. Delete + `asb new` → confirm `/data/.config/harness/dsh` survived and `load`
   reinstalls/re-seeds cleanly (the recreate story, end to end).
6. Litellm reachability: dsh → `203.0.113.10:4000` (the existing `litellm`
   allowlist entry) for both `/v1` and `/mcp` — same entry opencode rides; and the
   seed `.env` lands at `$DSH_HOME/.env` with the key resolving per request.

## 9. Implementation order (after the live checklist)

1. `internal/harnesses` package (manifest + seeds + tests) — pure, no deps.
2. `firstrun` harness seeding; `harnesses/` in the config-repo synced set.
3. `state.State.Harnesses` stamp field.
4. `internal/app/load_harness.go`: install/health exec, config-seed push (including
   the seed `.env`) + first-boot dance, unit render+push, restart, `dsh web:` URL
   capture, port pick.
5. `cmd/asb/verbs_harness.go` + `commands.go` wiring.
6. Docs: `docs/agent-testing.md` manual section; README verb list.
7. Commit as you go; each step keeps both builds green.

## 10. Open questions / risks

- **dsh format drift**: it is a preview (0.2.0-rc.2); the `dsh web:` log format,
  flag names, or first-boot behavior may change. Isolation: manifest data + one
  regex function + one dance step. When a release breaks `load`, the fix is usually
  data or one function.
- **`--trusted-host` semantics**: deferred — not implemented; the URL rewrite
  (host port 3080 → next free) is the only port accommodation. If a rewritten
  origin ever fails dsh's Host check, adding the flag to the seed's `serve` is the
  escape hatch (data change, no code).
- **`StandardOutput=append:` behavior under the agent user**: if the dir isn't
  writable at unit start (first load creates it before the push — ordering handles
  it), fall back to journald capture.
- **npm global installs vs `~/.local` prefix**: dsh's launcher is a small bin that
  resolves its deps from the prefix — same shape as codex/opencode, but live check
  #1 confirms native addons don't need extra build tools.
- **Concurrent `load` on two terminals**: second restart re-tokens both (documented);
  P2 can switch to skip-restart-if-active.

## 11. What we are explicitly NOT doing in v1

- **No `api.deepseek.com` egress group** — dsh rides the user's LiteLLM proxy
  (`203.0.113.10:4000`, already allowlisted); nothing new opens to the DeepSeek API.
- No per-workspace dsh wiring anywhere (create pipeline untouched — no new step).
- No template/cloud-init changes (no pinned-hash re-derivation).
- No default `config/` seed shipped by firstrun — the user's seed rides the config
  repo; out-of-the-box dsh uses its own profile defaults.
- No secrets-store involvement — credentials live literally in the seed config
  (`config/.env` + the MCP header in `cordis.patch.yml`), per the opencode.json
  precedent for local litellm services (§4.5, §5.3).
- No background/detached tunnels, no `asb harness list`, no eager profile install,
  no `--clone-config-from`.
