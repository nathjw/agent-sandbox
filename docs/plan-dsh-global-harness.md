# Plan — dsh (DeepSeek Harness) as asb's first GLOBAL harness

*Written 2026-10-13. dsh is a developer preview that changes daily — facts below were
verified against the npm registry and dsh docs on this date; re-check before implementation.*

## TL;DR

dsh is a **web-app agent**, not a CLI TUI. It serves a UI from the sandbox on guest
loopback, and the user picks workspaces inside that UI. That inverts asb's current
model: instead of *workspace → agent*, dsh is *sandbox-global service → user-selected
workspaces*. The plan:

1. A new **`harnesses/` registry** (peer of `agents/`) for global, service-shaped harnesses.
2. A new **`asb load <harness> [<id>]` verb** that installs the harness (once, stamped),
   starts it as a **systemd service** with state on **`/data`** (survives recreate),
   opens an **SSH local forward** from the host, and prints dsh's **tokenized URL**.
3. One egress addition: `api.deepseek.com` allow group.
4. **No template changes, no pinned-hash churn, no per-workspace wiring.**

---

## 1. What dsh actually is (researched 2026-10-13)

| Fact | Value | Consequence for asb |
|---|---|---|
| npm package | `@deepseek-ai/dsh` — dist-tag `latest` = **0.2.0-rc.2**, `alpha` = 0.2.1-alpha.2 | install is one npm command; pin via manifest when needed |
| License | BSD-3-Clause (per npm metadata) | fine to install in guests |
| Runtime | Node.js `^22.19.0 \|\| >=24.0.0` | template already installs Node 22 (nodesource `setup_22.x`) ✅ |
| Web server | `dsh web` → **`127.0.0.1:3080`**; `--port`, `--no-open`; **rejects `--host 0.0.0.0` at startup** | must be reached by SSH tunnel; dsh's own docs recommend exactly that |
| Auth | startup prints `http://127.0.0.1:3080/?token=…`; the root **exchanges the token for a browser session cookie** and redirects to a clean URL | asb must capture this URL from the service log and hand it to the user; treat the token as a secret (never log it) |
| Workspaces | chosen with a **directory picker inside the Web UI** (explicitly *not* a CLI flag) | asb does nothing per-workspace; the agent user already owns `/data/workspace/*` |
| State home | `~/.dsh` by default, **`DSH_HOME` overrides** (sessions `sessions/`, profiles `profiles/web/`, credentials `.credentials.yaml` 0600, env `.env`, `settings.yaml`) | set `DSH_HOME=/data/harnesses/dsh` → everything lands on the persistent disk |
| Credentials | priority: process env → `~/.dsh/.credentials.yaml` → cwd `.env` → `$DSH_HOME/.env`; `DEEPSEEK_API_KEY`; also pasteable in **Web UI → Settings → Models** | v1: user pastes the key in the UI; it persists on `/data` for free. No new asb plumbing |
| Headless | `dsh --profile headless "task"` — run-and-exit, no ports | future `asb exec`-style one-offs; not needed for v1 |
| Telemetry | `DSH_TELEMETRY_DISABLED=1` / `DSH_TELEMETRY_MODE=DISABLED` keeps everything local | set it in the service unit (sandbox hygiene) |
| Permissions | `DSH_PERMISSION_MODE` defaults to `workspace-write` | good default already; leave alone |

Sources: [repo](https://github.com/deepseek-ai/deepseek-harness) ·
[npm registry](https://registry.npmjs.org/@deepseek-ai/dsh) ·
[dsh CLI docs](https://deepseekdocs.com/en/docs/user-guide/cli) ·
[dsh quickstart](https://deepseekdocs.com/en/docs/getting-started/quickstart) ·
[practitioner write-up w/ systemd unit](https://www.laserlloyd.com/projects/deepseek-harness-dsh-first-look/)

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
     dsh/harness.json
  profiles/    → egress policy + host services (existing; unchanged role)
```

Separate directories make the type split physical: `--agent` validation can never
offer a global harness for a workspace, and `asb load` can never take a TUI agent —
no runtime checks needed. The manifest shape is deliberately generic so *similar
global tools* (any sandbox-resident web UI: Jupyter, Open WebUI, a future harness)
arrive as data, not code.

### `harness.json` schema (`internal/harnesses`, new package mirroring `internal/agents`)

```json
{
  "name": "dsh",
  "install": "dsh --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @deepseek-ai/dsh",
  "serve":   "dsh web --no-open --port {port}",
  "health":  "curl -so /dev/null -w '%{http_code}' http://127.0.0.1:{port}/ | grep -qE '200|401|302'",
  "port": 3080,
  "env": { "DSH_HOME": "/data/harnesses/dsh", "DSH_TELEMETRY_DISABLED": "1" },
  "workdir": "/data/workspace"
}
```

- `install` runs **as the agent user** (`--prefix ~/.local`, mirroring the codex/opencode
  seeds — the agent user must not need sudo). Idempotent + self-gating like the agent
  manifests. Works today: `registry.npmjs.org` is already in the default profile's
  `node-python` group, and `ProxyAwarePrefix` already exports `NODE_EXTRA_CA_CERTS`
  for in-guest npm (that is how opencode installs).
- `health` accepts any HTTP answer — presence of a response proves the server is up
  (the root may 401/302 pre-auth).
- `env` + `workdir` render into the systemd unit; `{port}` is token-substituted like
  `RenderRun`.

**Unit file**: rendered in Go from the manifest and pushed with the existing
`pushText` pattern (`User=agent`, `Environment=…`, `WorkingDirectory=…`,
`ExecStart=/bin/bash -lc '<serve>'`, `Restart=on-failure`), unit name
`asb-dsh-web.service`. Rendered-in-Go keeps `spec/artifacts` untouched (zero pinned
hash churn); if it grows past ~30 lines, promote it to a pinned artifact + parity list.

---

## 3. The four requirements, answered

### 3.1 Install globally — not per workspace, and why not `--profile`

**Recommendation: lazy install on first `asb load dsh <id>`, stamped in sandbox state.**

- Consistent with the existing pattern (agent install is lazy at first `asb run`, and
  only after that stamped). Create stays fast; the 12-step pipeline is untouched.
- The install needs guest egress (npm). The default profile already allows npm, but a
  restrictive profile would fail an *eager* create-time install for a harness the user
  may never load. Lazy failure surfaces exactly when someone asked for dsh.
- `--profile` is egress/host-services policy, not software installation — coupling
  them muddies both. The **allowlist side** of dsh *does* belong in the profile
  (below); the *install* does not.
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

`DSH_HOME=/data/harnesses/dsh` puts sessions, plugins, profiles, credentials
(`.credentials.yaml`, 0600), `.env`, and `settings.yaml` on the workspace disk, which
delete→new preserves. Walk the recreate:

| dsh artifact | Lives | After recreate |
|---|---|---|
| npm package `dsh` | rootfs `~/.local` | **gone** → next `load` reinstalls (stamp invalid via new VM name) |
| `asb-dsh-web.service` unit | rootfs `/etc/systemd/system` | **gone** → re-pushed idempotently on every `load` |
| sessions, plugins, credentials, settings | `/data/harnesses/dsh` | **intact** ✅ |
| workspaces dsh opened | `/data/workspace/*` | **intact** ✅ |

Result: **recreate loses no dsh data**; it only re-does cheap, idempotent rootfs work
on next load. (`--delete-disk` explicitly wipes, as documented for everything else.)
The dsh home dir is created `agent:agent` on first start (the service runs as the
agent user, so it can create it; `EnsureWorkspaceDir`-style prep is optional).

### 3.3 Web server on the sandbox, exposed via SSH tunnel

No port-forwarding exists in asb today, but all the pieces do:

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
  host:port part of dsh's printed URL**, keeping the token query. If a rewritten
  origin upsets dsh's Host check, append `--trusted-host 127.0.0.1` to `serve` —
  verify in the POC which is needed (likely none when host port == guest port, the
  common case).
- A `--no-tunnel` flag prints the URL + the ssh one-liner for users who prefer to
  tunnel themselves via `asb ssh`.

### 3.4 On start, dsh logs a tokenized URL — surface it to the user

dsh prints `http://127.0.0.1:3080/?token=…` at startup; under a systemd unit that
lands in journald. `load` flow:

1. Ensure VMs up (reuse `RunFlow.Start`) and warm refresh (hash-gated, gets the new
   allowlist pushed).
2. Ensure harness installed + health (one exec, 10-min budget, stamped) — skipped
   when `Harnesses[name]` matches the live VM name.
3. Push the unit idempotently; `systemctl restart asb-dsh-web` (restart = **fresh,
   deterministic token**; avoids stale-token journal scraping — see trade-off below).
4. Poll health in-guest until it answers (~30 s cap).
5. Capture: `journalctl -u asb-dsh-web --no-pager -o cat` → regex
   `http://127\.0\.0\.1:\d+/\?token=[A-Za-z0-9._-]+` (last match). One isolated Go
   function; if dsh changes its print format, only this changes.
6. Rewrite host:port if needed; print a banner block: the full URL, sandbox id, and
   "Ctrl-C closes the tunnel — dsh keeps running; reopen with `asb load dsh`".
7. Foreground `ssh -N -L …`; propagate exit code.

**Token discipline**: the token *is* a credential (it authenticates the whole UI).
It is written to the user's console only — never to the invocation log or any `Logf`
(the existing redaction invariant). The journald copy lives inside the guest, which
only the agent user / root can read — acceptable.

*Trade-off (documented)*: restarting on every `load` invalidates prior browser
session cookies (each open browser must re-open the URL). That is fine for v1 —
deterministic beats clever. *P2 alternative:* if the unit is already `active`, skip
the restart and take the most recent token from the journal.

---

## 4. CLI

```
asb load dsh [<id>]            # install-if-needed + start + tunnel + print URL
asb load dsh <id> --no-tunnel  # just print the URL + ssh one-liner
asb load dsh <id> --force-harness-install
```

- `cmd/asb/commands.go`: one new verb (`load <harness> [<id>]`, hidden parent-free).
  Positional 1 = harness name (`harnesses.Load` errors listing available), positional 2
  = sandbox id with the usual cwd-basename default.
- `cmd/asb/verbs_harness.go` (new) + `internal/app/load_harness.go` (new):
  the flow in §3.4.
- Exit codes: install fail 41 / health fail 42 (same convention as agents), tunnel
  ssh exit propagated.
- *P2 niceties:* `asb harness list`; a harness line in `asb status`;
  `asb load --stop dsh` (runs `systemctl stop` via root exec).

## 5. Egress + config-repo + seeding touch points

1. `internal/firstrun/firstrun.go`:
   - add `"deepseek": {"api.deepseek.com"}` to `seedAllowGroups` (runtime LLM calls
     go guest→gateway→api.deepseek.com; npm is already covered by `node-python`).
   - add `harnesses` to the skeleton dirs; seed `harnesses/dsh/harness.json`
     (write-if-absent, like agents).
   - *Existing state roots:* seeds never overwrite, so pre-existing `profiles/default`
     won't grow the deepseek group automatically — document the one-line `ports.json`
     edit (or config-repo update) for existing sandboxes.
2. `internal/configrepo` + `cmd/asb/verbs_config.go`: include `harnesses/` in the
   distributed set (one-line change; dsh then ships to a whole team via the config
   repo, version pinned per commit).
3. **No** `spec/artifacts` template/fragment changes → `TestExpandTemplatePinned*Hashes`
   untouched. If the unit file is promoted to an artifact later: add to
   `TestEmbeddedArtifactTree` parity list, LF endings.

## 6. Security notes

- Token never logged (console-only; the redaction invariant already enforced in `Logf`).
- dsh stays loopback-bound (its own hard rule) — the tunnel is the only door, and it
  requires the CLI-managed ed25519 key.
- The web UI can execute commands in the guest — effectively the same trust level as
  `asb shell`; the launch token must not be pasted into shared channels.
- Telemetry disabled via `DSH_TELEMETRY_DISABLED=1`.
- `DSH_PERMISSION_MODE` stays at dsh's `workspace-write` default; the guest is already
  the sandbox boundary.

## 7. Testing

- **Unit** (hermetic): manifest load/validate/seed; token-URL regex (happy + dsh
  format-drift cases); URL host:port rewrite; free-port pick; state stamp round-trip;
  firstrun seed content. `go build ./...` + `GOOS=linux` + `go vet` + `go test` per
  the five rules.
- **Manual/POC** (needs a live sandbox — see checklist in §8).
- **E2E** (optional, P1+): a tier-3 `load` suite that asserts the URL is printed and
  the forward port answers HTTP (skip token assert to keep the sink hops out).
- Contract tests unaffected — no new `virt.Provider` surface; the tunnel composes over
  `GetVMIP` + ssh exactly like `launch` does on both stacks.

## 8. POC checklist — verify in a live sandbox before writing app code

Bias for action: spin up one sandbox and hand-drive these; ~1 hour.

1. `npm install -g --prefix ~/.local @deepseek-ai/dsh` through the proxy env
   (expect: works — opencode precedent; dsh has native addons (`dsh-pty`), confirm
   they build on Ubuntu 24.04 / Node 22).
2. `DSH_HOME=/data/dsh dsh web --no-open --port 3080` → confirm the tokenized URL is
   printed, and *where* it lands (stdout vs stderr) for journal capture.
3. Under a draft systemd unit: confirm the URL is retrievable via
   `journalctl -u asb-dsh-web -o cat` and the regex matches the real format.
4. From the host: `ssh -N -L 3080:127.0.0.1:3080 …` → open the tokenized URL →
   token exchanges for a cookie session, redirect lands clean. Also test a rewritten
   port (host 3081) and whether `--trusted-host 127.0.0.1` is needed.
5. In the UI: directory picker can open `/data/workspace/default` (agent:agent ok) and
   paste the API key (Settings → Models) → confirm it writes
   `/data/dsh/.credentials.yaml` mode 0600.
6. `systemctl restart` → confirm a *new* token prints and the old browser session is
   invalidated (validates the always-restart trade-off).
7. Delete + `asb new` the sandbox → confirm `/data/dsh` survived and `load` reinstalls
   cleanly against it (the recreate story, end to end).

## 9. Implementation order (after POC)

1. `internal/harnesses` package (manifest + seeds + tests) — pure, no deps.
2. `firstrun` seeding + `deepseek` allow group + config-repo dir.
3. `state.State.Harnesses` stamp field.
4. `internal/app/load_harness.go` (install/health exec, unit render+push, restart,
   token capture, port pick) + `verbs_harness.go` + `commands.go` wiring.
5. Docs: `docs/agent-testing.md` manual section; README verb list.
6. Commit as you go; each step keeps both builds green.

## 10. Open questions / risks

- **dsh format drift**: it is a preview (0.2.0-rc.2); the token URL print format, flag
  names, or journal behavior may change. Isolation: manifest data + one regex function.
  When a release breaks `load`, the fix is usually data or one function.
- **`--trusted-host` semantics**: unknown whether it accepts `host:port`; POC #4
  resolves it. Default path (host 3080) likely needs nothing.
- **Journal capture robustness**: if dsh ever stops printing the URL (e.g. a future
  "session file" flow), fallback = run `dsh web` under `script`/pty and scrape stdout,
  or `--dump-config` introspection. POC #2/#3 confirms current reality first.
- **npm global installs vs `~/.local` prefix**: dsh's launcher is a small bin that
  resolves its deps from the prefix — same shape as codex/opencode, but POC #1
  confirms native addons (`dsh-pty`) don't need extra build tools.
- **Concurrent `load` on two terminals**: second restart re-tokens both (documented);
  P2 can switch to skip-restart-if-active.

## 11. What we are explicitly NOT doing in v1

- No per-workspace dsh wiring anywhere (create pipeline untouched — no new step).
- No template/cloud-init changes (no pinned-hash re-derivation).
- No secret-store → guest-env plumbing for `DEEPSEEK_API_KEY` (the UI paste path is
  native, persistent, and zero-code). Revisit if headless mode becomes a flow.
- No background/detached tunnels, no `asb harness list`, no eager profile install.
