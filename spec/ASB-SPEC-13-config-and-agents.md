# ASB-SPEC-13: Profiles & Agents

Two independent user-owned configuration concepts: **profiles** (network/policy) and
**agents** (how a TUI CLI agent is configured, installed, run, health-checked). They are NOT
linked: a profile shapes the gateway, an agent shapes the workspace. Neither is shipped
built-in beyond the first-install seeds; there are NO defaults layer, NO local overrides, NO
merging — a single profile and a single agent are each used as-is.

## Agents (`~/.agent-sbx/agents/<name>/`) — decoupled from profiles

An agent definition is a directory with `agent.json` (manifest) + `config/` (files seeded into
the workspace's agent home on provision):

```jsonc
// agent.json
{ "name": "claude",
  "install": "claude --version >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash",
  "run": "claude --settings {agentHome}/settings.json {args}",
  "health": "claude --version" }
```

- **install** — idempotent in-guest shell command run through the proxy (agent user). The
  template bakes Claude Code, so the seeded `claude` agent's install is a no-op; other agents
  (e.g. codex) install on first use.
- **run** — launch command with replacement tokens: `{agentHome}` (the workspace's
  `/data/workspace/<name>/agent-home/`), `{workspace}` (launch cwd), `{args}` (POSIX-quoted
  forwarded args; omitted when none).
- **health** — cheap probe (exit 0); run after install and before launch; failure = typed error.
- First install seeds `agents/claude/` (empty config/, version-gated noop install) and
  `profiles/default/`; never touched afterwards. Users create further agents/profiles by hand.
- Per-workspace: NO sandbox-wide agent config (the dotClaude concept is gone — no
  `~agent/.claude` symlink, no `.claude.json`, no settings push). Each workspace's agent home
  lives at `<inVmPath>/agent-home/` on the workspace disk (state survives recreate). The
  workspace record carries `"agent": "<name>"` — set at workspace creation, immutable
  afterwards (different agent = new workspace).
- `vm new --agent <name>` configures the (always-created) default workspace; `-w` is not
  allowed on new. `vm run` launches the workspace's recorded agent; `--agent` not allowed.

## ports.json shape

```jsonc
{
  "publish": [],            // NOT USED by asb (no docker backend) — parsed, ignored
  "hostAccess": [],         // DEPRECATED: [{"port": N}] → {"name":"portN","port":N,"protocol":"tcp"} + warn-once
  "hostServices": [
    {"name": "sql", "port": 1433, "protocol": "tcp"}   // protocol: "http"(default) | "tcp" | "udp"
  ],
  "networkAllow": { "group": ["host", "*.host.com", "host:8443"] }
}
```

## hostServices semantics (resolved set)

- Every service shares hostname `host.agent-sbx.internal` (dnsmasq), distinguished by port;
  `name` is a label (diagnostics + secret binding), not DNS.
- Names and ports must be unique (validated; duplicates → error).
- `protocol http` (default): via Squid — CLI auto-adds the port-scoped allowlist entry
  `host.agent-sbx.internal:<port>`; credential via `--service <name>` binding (port-scoped
  injection). Reached as `ANTHROPIC_BASE_URL=http://host.agent-sbx.internal:4000` style.
- `protocol tcp|udp`: raw guest→host socket over the Default Switch NIC; per-port outbound
  firewall holes (§hyperv-firewall); surfaced in the create banner + `vm list` as a real egress
  exception; HTTP-speaking direct services should use `direct.host.agent-sbx.internal`
  (permanently in NO_PROXY).
- Resolved set = declared hostServices (+ folded hostAccess) validated + ordered by port.
- Direct TCP ports also feed the legacy `hostAccessPorts` field; UDP ports feed the UDP allow.
- Changes take effect next `vm run` (elevated lockdown re-apply; §hyperv-firewall reconcile).
- Gateway-path (http) services additionally need: egress-NIC allow (nat) or host-services-NIC
  grant (`apply-egress-lockdown.ps1` per-port allows) — driven from the same resolved set.

## profile.json (manifest)

```jsonc
{ "injectGitCredentials": true,
  "requireRepoConsent": false }    // refuses git-identity prompt + repo provisioning unless the workspace is host-bound
```

## Effective egress allowlist (union order)

`defaults` (the built-in host list below) ∪ the sandbox's ONE profile's `networkAllow`
groups ∪ gateway-path host-service entries ∪ `state.Allowlist` (per-sandbox adds via
`vm gateway allow add`) → trim/distinct/sort → render (§gateway). The default list (baked into
the CLI): api.anthropic.com, api.github.com, github.com, codeload.github.com,
raw.githubusercontent.com, objects.githubusercontent.com, release-assets.githubusercontent.com,
claude.ai, downloads.claude.ai, platform.claude.com, registry.npmjs.org, pypi.org,
files.pythonhosted.org, archive.ubuntu.com, security.ubuntu.com, deb.nodesource.com,
dot.net, aka.ms, builds.dotnet.microsoft.com, apt.releases.hashicorp.com, cli.github.com,
download.docker.com, auth.docker.io, registry-1.docker.io, production.cloudflare.docker.com,
ghcr.io, mcr.microsoft.com, *.data.mcr.microsoft.com, update.code.visualstudio.com,
vscode.download.prss.microsoft.com, marketplace.visualstudio.com, *.gallerycdn.vsassets.io,
*.vscode-cdn.net, *.vscode-unpkg.net, www.microsoft.com, api.snapcraft.io,
dashboard.snapcraft.io, *.snapcraftcontent.com, login.ubuntu.com.
(Keep the exact list in one table in the code; this is the v1 copy of the retired default set.)
