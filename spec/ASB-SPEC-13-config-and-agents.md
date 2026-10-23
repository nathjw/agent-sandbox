# ASB-SPEC-13: Profiles & Agents

Two independent user-owned configuration concepts: **profiles** (network/policy) and
**agents** (how a TUI CLI agent is configured, installed, run, health-checked). They are NOT
linked: a profile shapes the gateway, an agent shapes the workspace. Neither is shipped
built-in beyond the first-install seeds; there are NO defaults layer, NO local overrides, NO
merging — a single profile and a single agent are each used as-is.

## Agents (`~/.asb/agents/<name>/`) — decoupled from profiles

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
  `/data/.config/workspace/<name>/agent-home/`), `{workspace}` (launch cwd), `{args}` (POSIX-quoted
  forwarded args; omitted when none).
- **health** — cheap probe (exit 0); run after install and before launch; failure = typed error.
- First install seeds `agents/{claude,codex,opencode}/` (claude: empty config/, install via claude.ai; codex+opencode: empty config/, npm --prefix ~/.local) and
  `profiles/default/`; never touched afterwards (exact seeded content: §first-run-and-outputs).
  Users create further agents/profiles by hand.
- Per-workspace: each workspace's agent home lives at `/data/.config/workspace/<name>/agent-home/` on the
  workspace disk (survives the delete→new recreate path) but OUTSIDE the synced repo tree — the
  original `<inVmPath>/agent-home` location sat inside the checkout (protected only by
  `.git/info/exclude`, which a stray host-side `agent-home/` would defeat during the §12 `cp -a`
  merge) and was relocated 2026-10-10; legacy sandboxes migrate on the next warm run (§11). There
  is NO sandbox-wide agent
  config. The workspace record carries `"agent": "<name>"` - set at workspace creation,
  immutable afterwards (different agent = new workspace).
- `vm new --agent <name>` configures the (always-created) default workspace; `-w` is not
  allowed on new. `vm run` launches the workspace's recorded agent; `--agent` not allowed.

## ports.json shape

```jsonc
{
  "hostServices": [
    {"name": "litellm", "port": 4000}   // gateway-path (via Squid) ONLY — no tcp/udp services
  ],
  "networkAllow": {
    "team-apis": ["api.example.com", "api.example.com:8443"]   // group key = LABEL ONLY
  }
}
```

`networkAllow` is an OBJECT whose keys are LABELS (for operator organization + `vm list`
annotations), never port groups and never matched on. Semantics: entries from ALL keys are
POOLED into one flat list (union across keys, dedup by entry string), then port-grouped exactly
as §gateway's renderer describes. Ordering across keys is irrelevant (the pool is sorted
before rendering). The seeded default is a safe toolchain-adjacent set on top of the baked
defaults — Anthropic endpoints, certificate authorities, NuGet/feedz/Terraform/Go-proxy,
MCP catalogs, tool docs (§23 pins the exact body).

## hostServices semantics

- Every service is GATEWAY-PATH (via Squid): the sandbox reaches it as
  `host.agent-sbx.internal:<port>` through the proxy; the CLI auto-adds the port-scoped
  allowlist entry and the gateway's egress lockdown carries the per-port hop to `192.168.64.1`.
  Credential injection is port-scoped (`vm secret add … --service <name>`).
- Names unique; ports unique. `name` is a label (diagnostics + secret binding), not DNS.
- There are NO direct (tcp/udp) host services: raw guest→host sockets are not supported.
  Anything that can't traverse the proxy runs INSIDE the sandbox (e.g. the baked SQL Server
  container) — not on the host.
- NO_PROXY is the fixed `localhost,127.0.0.1` (the `direct.` hostname does not exist).
- Changes take effect next `vm run`: the hostServices pre-check (§warm-run step 2.5) compares
  the resolved set to the persisted one and re-runs `apply-firewall.ps1` (elevated) before the
  VMs start; the allowlist include is re-pushed every run.

## profile.json (manifest)

```jsonc
{ "injectGitCredentials": true }
```

## Effective egress allowlist (union order)

`defaults` (the built-in host list below) ∪ the sandbox's ONE profile's `networkAllow`
groups ∪ gateway-path host-service entries → trim/distinct/sort → render (§gateway). The default list (baked into
the CLI): api.anthropic.com, api.github.com, github.com, codeload.github.com,
raw.githubusercontent.com, objects.githubusercontent.com, release-assets.githubusercontent.com,
claude.ai, downloads.claude.ai, platform.claude.com, registry.npmjs.org, pypi.org,
files.pythonhosted.org, archive.ubuntu.com, security.ubuntu.com, deb.nodesource.com,
dot.net, aka.ms, builds.dotnet.microsoft.com, apt.releases.hashicorp.com, cli.github.com,
download.docker.com, auth.docker.io, registry-1.docker.io, production.cloudfront.docker.com,
production.cloudflare.docker.com,
ghcr.io, mcr.microsoft.com, *.data.mcr.microsoft.com, update.code.visualstudio.com,
vscode.download.prss.microsoft.com, marketplace.visualstudio.com, *.gallerycdn.vsassets.io,
*.vscode-cdn.net, *.vscode-unpkg.net, www.microsoft.com, api.snapcraft.io,
dashboard.snapcraft.io, *.snapcraftcontent.com, login.ubuntu.com.
(Keep the exact list in one table in the code.)
**DoH/DoT rule (2026-10-07)**: DNS-over-HTTPS/TLS provider domains (cloudflare-dns.com,
dns.google, one.one.one.one, … — the `validateNoDohDoT` table) are NEVER allowlistable: both
renderers (HTTP + DNS) fail loudly on them. A DoH entry would re-open the arbitrary-resolution
channel over TLS (bypasses the dnsmasq gate entirely; indistinguishable from allowed HTTPS at
the MITM except by SNI). Sandbox-side DoH is rejected by policy; gateway-side resolution is
the asb answer if a component ever needs it. The same entry set renders the default-deny DNS
gate (§gateway) — HTTP and DNS policy cannot drift apart.
