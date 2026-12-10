# Configuration

Use the [public example](https://github.com/nathjw/agent-sandbox-config-example)
as a starting point. It contains a `development` profile, terminal agents,
and a DSH service harness. The built-in `default` profile and agent manifests
are seeded on first use without overwriting existing files.

## Three separate concepts

| Directory | Purpose |
|---|---|
| `profiles/<name>/profile.json` | Guest distro, Git credential policy and optional global agent mapping |
| `profiles/<name>/ports.json` | Network allowlist, host services, direct egress and WebSocket grants |
| `agents/<name>/agent.json` | Install, launch and health commands for a workspace agent |
| `agents/<name>/config/` | Portable settings copied to that workspace's persistent agent home |
| `harnesses/<name>/harness.json` | Install, serve and health commands for a sandbox-wide service |
| `harnesses/<name>/config/` | Optional portable settings for the service's persistent home |

Local copies live under `~/.asb/`. Override this root with `ASB_STATE_ROOT` when
testing separate configuration. This does not by itself isolate live VM or
disk names; use distinct sandbox IDs and storage for live tests.

## Own your configuration

Fork or copy the example into a repository you control, keep its default branch
named `main`, and retain all three root directories. Then:

```sh
asb config set YOUR-ACCOUNT/YOUR-CONFIG-REPO
asb config show
asb config pull
```

Replace `YOUR-ACCOUNT/YOUR-CONFIG-REPO` with the actual repository. Full Git URLs
and absolute local Git repository paths also work. A local repo must have a
committed `main` branch; unstaged working files are not the sync source.
Private repo access uses the host's Git credentials.

Each command checks whether remote `main` has changed and refreshes the local
copies when necessary. A failed automatic change check warns and continues
with the cached config; explicit `config set`/`pull` reports failure.
Config sync adds/replaces files and never deletes local files absent from the
repo. Removing a definition upstream therefore does not remove its local copy.
Back up local edits before changing config sources or pulling: tracked seed
files are owned by the selected repository.

`asb config remove` stops tracking the repo and leaves the local config in place.
An empty directory is not tracked by Git: a harness-free repo still needs a
file such as `harnesses/README.md` to preserve the required folder.

Agent and harness manifests contain executable commands. Use a config repo
you trust and control who can push to it; updates are picked up automatically.
Keep credentials and runtime state out of Git, including `.env`, auth stores,
account files, sessions and private provider endpoints.

## Profiles

A minimal Ubuntu manifest is:

```json
{
  "distro": "ubuntu",
  "injectGitCredentials": true
}
```

`distro` is required. It selects the guest at creation; editing it does not
convert an existing VM. `injectGitCredentials: true` enables injection of
configured host-stored GitHub tokens, including sandbox-scoped overrides.
The example enables this so authenticated GitHub operations remain usable;
no token is included. See [authentication](authentication.md).

`ports.json` is the complete policy, not an overlay on a hidden default list:

```json
{
  "hostServices": [],
  "networkAllow": {
    "python": ["pypi.org", "files.pythonhosted.org"]
  }
}
```

Group names are labels only. Include the agent's install and model endpoints
as well as the project's package sources. The example is ready for the
documented first run; add destinations deliberately as your project needs them.
Profile changes are applied to a sandbox on warm refresh, such as the next
`asb run`. See [network policy](networking.md) for direct egress and WebSockets.

## Agents and shared homes

An agent manifest supports `{agentHome}`, `{workspace}` and `{args}`. Its
`config/` seed is copied into the persistent per-workspace home. First use
installs and checks the agent; later runs reuse it. Configuration changes
refresh seeded files, while runtime files remain on the workspace disk.

`globalAgents` is optional. It maps a CLI name to an agent definition for tools
launched outside the normal workspace launcher. The example maps all four
CLIs so direct launches also receive their configured defaults:

```json
{
  "distro": "ubuntu",
  "injectGitCredentials": true,
  "globalAgents": {
    "claude": "claude",
    "codex": "codex",
    "opencode": "opencode",
    "dsh": "dsh"
  }
}
```

Its DSH agent references `globalConfigHarness: dsh`, so Web and CLI launches
share one persistent home. See [DSH shared configuration](dsh-global-config.md).

[Documentation index](README.md) · [Getting started](../README.md)
