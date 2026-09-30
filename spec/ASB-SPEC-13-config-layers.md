# ASB-SPEC-13: Configuration Layers

## Files

| Layer | Path | Gitignored |
|---|---|---|
| Defaults | embedded (`ports.default.json` + base dotClaude) | — |
| Profile | `profiles/<name>/ports.json`, `profiles/<name>/profile.json`, `profiles/<name>/dotClaude-overlay/…` | — |
| Local profile | `~/.agent-sbx/local/profiles/<name>/…` | yes (wins over built-in same-name profile) |
| Local | `~/.agent-sbx/local/ports.json` + `~/.agent-sbx/local/dotClaude/…` | yes |

Profile discovery: built-in + local profile dirs (same-name → local wins at merge time), sorted
case-insensitive for the picker.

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

## Merge (exact semantics)

Deep-JSON merge, base → profile → local: objects recurse; **arrays and scalars are REPLACED
wholesale** (a group named in an overlay replaces the base group's entire list; hostServices
arrays are replaced, not concatenated). Missing base → empty config. Local-profile ports.json
wins over the built-in profile's (file-existence precedence at path resolution).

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
  grant (external) — driven from the same resolved set.

## profile.json (manifest)

```jsonc
{ "sqlAutoStart": true, "injectGitCredentials": true,
  "imageVariant": null,            // null|"default" → sandbox template; "pentest" → pentest template
  "requireRepoConsent": false }    // pentest sets true; --with-repo bypasses
```

## dotClaude layers (§sandbox-config)

Base embedded → profile overlay → local overlay. Merge: settings.json deep-JSON; agents/,
skills/, commands/ file-by-file; status-line.py + CLAUDE.md whole-file replace; host workspace
CLAUDE.md included only when no layer provides one; `.credentials.json` excluded everywhere.
`none` profile = base only.

## Effective egress allowlist (union order)

`defaults` (§secrets preset table? no — the default host list) ∪ profile+local `networkAllow`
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
