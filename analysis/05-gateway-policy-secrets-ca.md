# 05 — Gateway Policy, Secrets & Per-Sandbox CA

Source: `SquidAllowlistRenderer.cs`, `SquidAllowlistDeduplicator.cs`, `AllowlistEntry.cs`,
`GatewayPolicyWriter.cs`, `GatewaySecretWriter.cs`, `GatewayIncludeDeployer.cs`,
`DefaultAllowlist.cs`, `CertificateAuthority.cs`, `CaInstaller.cs`, `GatewayConstants.cs`,
`CredentialStore.cs` (DPAPI), `GuestFilePusher.cs`.

## Include deployment pattern (both allowlist + secret includes)

Push candidate → validate → swap → reconfigure:
1. Push rendered body to `<final>.candidate` (allowlist 0644 root:root; secret 0600 **root:proxy**, host-temp perms restricted so a transient window can't leak secret bytes).
2. `sudo squid -k parse` — validates the candidate; failure leaves live file untouched and surfaces parser stderr.
3. `sudo mv <candidate> <final>` + chown/chmod.
4. `sudo squid -k reconfigure` (live reload; unit name `squid`).

Constants: allowlist `/etc/squid/allowlist.conf`, secret include `/etc/squid/secret.conf`, CA pem `/etc/squid/ssl_cert/sandbox-ca.pem`, access log `/var/log/squid/access.log`, candidate suffix `.candidate`.

Legacy-golden guard: `grep -qF -- "!allowlist" /etc/squid/squid.conf` exit 0 = pre-port-scoping golden → refuse push with build+recreate guidance.

## Allowlist rendering (port-scoped groups)

Merged from: `DefaultAllowlist.Hosts` ∪ profile `networkAllow` ∪ gateway-path host services
(`host.claude-sbx.internal:<port>` — auto-added, port-scoped) ∪ `--allow-host` additions.
Distinct (ordinal) → sorted → rendered.

Parse `host` / `*.host` / `host:port`; bare = ports 80+443 (port 80 needed for Ubuntu apt over http).
URL-shaped entries rejected with clear messages (looks-like-a-URL, bare `*`, mid-pattern `*`, space, >1 colon, port range). Port-scoped groups: `allowlist_p8443`, ACL names `allowlist` (default group), `allowlist_p<port>`.

Per group: dedup (Squid FATALs on redundant dstdomain entries within ONE ACL — `.X.Y` under `.Y`, or `.X` under `X`; overlap = Squid-shape suffix test, case-insensitive; wildcard pass runs before exact pass; apex-exclusion suppressed when the operator lists the apex exactly) → emit:
```
acl allowlist dstdomain host1
acl allowlist dstdomain .wildcard-apex     # *.host.com → .host.com (subdomains AND apex)
acl wildcard_apex_excluded dstdomain host.com   # only when group has wildcards
acl allowlist_ports port 80 443
http_access deny wildcard_apex_excluded allowlist_ports   # only when apex ACL emitted
http_access allow allowlist allowlist_ports
```
(port groups: `http_access allow allowlist_p8443 allowlist_p8443_ports`, no default-ports mention)
Trailing `http_access deny all`. Body ends with the both-stages comment: enforced at CONNECT (SNI peek step1) AND on the bumped inner request (blocks domain fronting).

**Quoting rule (validated on hardware): dstdomain args MUST be unquoted** — Squid takes quoted tokens literally including the quotes and then matches nothing (silently, `squid -k parse` is happy).

## Secret injection include (0600 root:proxy)

One-time reveal per binding; binding = (logical name, target host pattern, header, scheme, port?).
Rendered per surviving binding (missing credential → warn + skip):
```
acl sandbox_src src <sandbox-ip>                  # once, before first surviving binding
acl inject_<sanitised>_<seq> dstdomain <target>
acl inject_<sanitised>_<seq>_port port <port>     # only when port-scoped
request_header_access <Header> deny inject_...[_port]        # strip client-supplied value
request_header_add <Header> "<rendered>" inject_...[_port] sandbox_src
```
- `<rendered>`: raw → value; bearer → `Bearer <v>`; token → `token <v>`; basic → `Basic base64(user:v)` (default user `x-access-token`). **The value token stays QUOTED** (Squid strips quotes on request_header_add values) — unlike dstdomain.
- Trailing `sandbox_src` scopes injection to the sandbox's own source IP — the guard that makes the external-topology LAN exposure safe.
- ACL name sanitisation: `[A-Za-z0-9_]`, others → `_`, `inject_` prefix + `_seq` suffix for uniqueness.
- Log fingerprint only: `len=<n> sha256_8=<first-8-hex>`.

## Per-sandbox CA (ssl_bump)

- Self-signed RSA-2048, SHA-256, CN=`claude-sbx CA (<id>)`, O=Octopus Deploy, OU=claude-sbx; 365 days; basicConstraints CA+pathlen 0 (critical), keyCertSign|crlSign, SKI. Exported as `ca.crt` + `ca.key` (unencrypted PKCS#1 "RSA PRIVATE KEY") under `~/.claude-sbx/vm-sandboxes/<id>/ca/`, dir ACL'd to current user.
- `CaInstaller` pushes cert+key to gateway `/etc/squid/ssl_cert/` then restarts squid (first start). Sandbox side gets the cert as `NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/sandbox-ca.crt` (VERIFIED: `CaInstaller` pushes cert to `/usr/local/share/ca-certificates/sandbox-ca.crt` mode 0444 + `sudo update-ca-certificates`.)
- Go: stdlib `crypto/x509` + `encoding/pem` reproduces this directly.

## Default allowlist (the built-in hosts — copy verbatim)

`*.gallerycdn.vsassets.io, *.snapcraftcontent.com, *.vscode-cdn.net, *.vscode-unpkg.net, aka.ms, api.anthropic.com, api.github.com, api.snapcraft.io, apt.releases.hashicorp.com, archive.ubuntu.com, auth.docker.io, builds.dotnet.microsoft.com, claude.ai, cli.github.com, codeload.github.com, dashboard.snapcraft.io, deb.nodesource.com, dot.net, downloads.claude.ai, files.pythonhosted.org, ghcr.io, github.com, login.ubuntu.com, marketplace.visualstudio.com, mcr.microsoft.com, objects.githubusercontent.com, platform.claude.com, production.cloudflare.docker.com, pypi.org, raw.githubusercontent.com, registry-1.docker.io, registry.npmjs.org, release-assets.githubusercontent.com, security.ubuntu.com, update.code.visualstudio.com, vscode.download.prss.microsoft.com, www.microsoft.com`

## Credential store (host)

DPAPI CurrentUser-encrypted files under `%LOCALAPPDATA%\claude-sbx\vm-secrets\`, scopes
`global`/`<sandbox-id>`, logical names (`claude`, `gh`, custom). Values: hidden prompt or
`--stdin`, never argv. Go: `CryptProtectData` via syscall, or file-permission-protected JSON
(keep the same on-disk format for compatibility if desired).

## Preset bindings

- `claude`: api.anthropic.com, `Authorization: Bearer …`
- `gh` (VERIFIED from `GitHubAuthBinding`): logical `github-token`, one value → THREE bindings:
  api.github.com `Authorization: token <pat>`; github.com + codeload.github.com `Authorization: Basic base64(x-access-token:<pat>)`.

## Addendum (second pass) — secret push + store details

- **Two-pass push** (`SecretBindingOperations.PushMergedSecretsAsync`): pass 1 renders/pushes the
  include with PER-SANDBOX bindings (scope = sandbox id); pass 2 re-pushes with GLOBAL-only
  bindings (excluding logical names shadowed by a sandbox binding; scope id = `_global`). Same
  sandbox source IP scopes both. So `/etc/squid/secret.conf` is written up to twice per push,
  the last write wins — meaning GLOBAL values are actually the final include when no shadowing
  exists? No: pass 2's WriteAsync REWRITES the whole include with only the global-only bindings,
  Verified: `SwapCandidateOverLiveAsync` REPLACES the live file (mv), so pass 2's include contains
  only the global-only bindings — the per-sandbox include written by pass 1 is discarded whenever
  any global-only binding exists. That is a latent defect in the C# (sandbox overrides silently
  dropped when a global secret exists). Go port: render ONE include from the fully merged set
  (sandbox-over-global on (LogicalName,Target,Header) triple), single validate-swap.
- **Store** (CredentialStore + MsalSecretStorageFactory): each (scope, logicalName) → one file
  `<name>.bin` under `~/.claude-sbx/vm-secrets/<scope>/`. Windows: MSAL `Storage.Create` =
  **DPAPI-encrypted** file. Go: `CryptProtectData` (CurrentUser) → bytes → file, same layout.
  `Secret` type wraps the value (Reveal() once).
- Reserved scope id `_global` (`GlobalSecretScopeId`); user-facing name `global` maps to it.
