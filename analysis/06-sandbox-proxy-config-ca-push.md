# 06 — Sandbox Proxy Config, CA Push & Gateway CA Install (per-sandbox post-clone)

Source: `SandboxProxyConfigInstaller.cs` (492), `GuestFilePusher.cs`, `GuestShell.cs`,
`HostServiceNames.cs`, `CaInstaller.cs`, `InstallSandboxCaStep.cs`, `GatewayChecks.cs`.

## Per-sandbox proxy config (pushed to the sandbox VM on every create/warm refresh)

Files written (gateway IP templated, port 3128; NO_PROXY = `localhost,127.0.0.1,direct.host.claude-sbx.internal`):

| Guest path | Mode | Owner | Content |
|---|---|---|---|
| `/etc/environment` | 0644 | — | `HTTP_PROXY=http://<gw>:3128`, `HTTPS_PROXY=…`, `NO_PROXY=…` |
| `/etc/profile.d/proxy.sh` | 0755 | — | `export` same three |
| `/etc/apt/apt.conf.d/95proxy` | 0644 | — | `Acquire::http(s)::Proxy "http://<gw>:3128";` |
| `/etc/skel/.npmrc` | 0644 | — | `proxy=`, `https-proxy=`, `cafile=/usr/local/share/ca-certificates/sandbox-ca.crt` |
| `/etc/pip.conf` | 0644 | — | `[global] proxy = http://<gw>:3128` |
| `/etc/systemd/system/docker.service.d/proxy.conf` | 0644 | — | `[Service] Environment="HTTP_PROXY=…"` etc. (routes daemon pulls through gateway) |
| `/etc/systemd/system/claude-sbx-htpdate.service` | 0644 | — | htpdate unit (below) |
| `/home/agent/.docker/config.json` | 0644 | agent:agent | `{"proxies":{"default":{"httpProxy":…,"httpsProxy":…,"noProxy":…}}}` (routes container egress) |

htpdate unit (exact flags matter, all hardware-validated):
```
ExecStart=/usr/sbin/htpdate -F -l -s -m 300 -M 900 -P <gw>:3128 https://api.anthropic.com https://github.com https://mcr.microsoft.com
Restart=always  RestartSec=30  RuntimeMaxSec=900
```
- `-F` foreground daemon (NOT `-f` = driftfile); `-l` log to syslog (else silent); `-s` step once at start; `-m/-M` poll bounds; `-P` explicit proxy (htpdate reads lowercase `http_proxy`, /etc/environment is uppercase); RuntimeMaxSec recycles so the startup step re-fires (recovery cadence, 900s).
- Source hosts: api.anthropic.com, github.com, mcr.microsoft.com (three operators, all in allowlist).

Install order: mkdir `/home/agent/.docker` (0700 agent) + `/etc/systemd/system/docker.service.d` (root 0755) FIRST (mv fails without parents) → write files → `systemctl daemon-reload` → `systemctl enable --now claude-sbx-htpdate.service` (best-effort, warn+continue) → `systemctl restart docker.service` if unit present (`list-unit-files` + grep check; exit code alone is unreliable).

## Push mechanics (GuestFilePusher — reusable pattern)

write host temp (`claude-sbx-push-<hex>`, optional restricted perms for secret content) →
transfer to `/tmp/<unique staging>` → `sudo mv` → optional `sudo chmod <mode>` → optional `sudo chown <owner>`.
For Go: SFTP upload then same mv/chmod/chown.

## CA push

- Sandbox: cert PEM → `/usr/local/share/ca-certificates/sandbox-ca.crt` (mode 0444) + `sudo update-ca-certificates` — VERIFIED in CaInstaller; gives node/uv/curl the ssl_bump trust.
- Gateway (`CaInstaller`): push `ca.crt`/`ca.key` → `/etc/squid/ssl_cert/sandbox-ca.{pem,key}` (cert dir created by golden runcmd, root:proxy 0750), then `systemctl restart squid` (first start; golden only `enable`s).
- Placeholder env (`CLAUDE_CODE_OAUTH_TOKEN`, `GH_TOKEN`/`GITHUB_TOKEN` = `…-injected-by-gateway`) baked in golden profile.d; the gateway's header injection overwrites them in-flight.

## Host-service names

- `host.claude-sbx.internal` — shared hostname for all host services (resolved by gateway dnsmasq to the host's NAT address 192.168.63.1)
- `direct.host.claude-sbx.internal` — permanent NO_PROXY name for direct-path services that speak HTTP (raw socket, bypasses proxy)

## Warm-path refresh (what `vm run --fast` skips)

CA presence check, policy include freshness (re-render + compare), enforcer/secret push, git identity, gateway-readiness probe. `--fast` = start VMs + launch Claude only (host-vNIC ACL safety check still runs).

## Go notes

- The proxy-config files are pure string templates — copy verbatim into Go with `%s` substitution.
- Keep `sudo mv`-from-staging + chmod/chown pattern (avoids partial writes, and host-temp perms matter for the secret include).
