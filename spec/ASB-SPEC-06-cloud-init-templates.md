# ASB-SPEC-06: Cloud-Init Templates

Three embedded templates in `artifacts/`:
`sandbox-template.user-data.yaml.template` (sandbox), `gateway-sandbox-template.user-data.yaml.template` (gateway),
`pentest-sandbox-template.user-data.yaml.template` (pentest sandbox variant). The templates' inline
comments are normative — they carry the WHY for every line; do not trim them.

## Include mechanism

`{{include:shared/<file>}}` on its own line expands to the referenced file's content, re-indented
to the directive's indentation (every non-empty line prefixed; empty lines emitted empty).
Regex: `(?m)^([ \t]*)\{\{include:(.+?)\}\}[ \t]*$`; trailing-newline split element dropped.
Missing include = build-time error (never silent). Included files:
`shared/asb-sql.sh`, `shared/workspace-CLAUDE.md`, `shared/workspace-CLAUDE.sql-off.md`.

## Template-vs-clone discipline (the cardinal rule)

Cloud-init runs ONLY during the template build. A clone boots with NO seed and NO cloud-init
activity. Therefore:
- Anything needed on every sandbox must be (a) baked in the template, or (b) pushed over SSH by
  the CLI after clone. Nothing per-sandbox may rely on runcmd.
- `write_files`/`packages`/`runcmd` in the templates are template-time-only.
- Per-sandbox values (gateway IP, proxy env, htpdate unit, CA, marker files) are CLI-pushed
  (§sandbox-config, §gateway).

## Sandbox template (`sandbox-template.user-data.yaml.template`)

Bakes (summary; the template is the source of truth):
- User `agent` (passwordless sudo, bash).
- Packages: ca-certificates, curl, git, gnupg, ripgrep, apt-transport-https, unzip, samba,
  htpdate (SSL build ≥ 1.3.7-2).
- `/etc/profile.d/asb-sbx-env.sh`: static env — `NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/asb-ca.crt`,
  `UV_SYSTEM_CERTS=1`, placeholder tokens (`ASB_CLAUDE_CODE_OAUTH_TOKEN`-style names preserved
  from the template: the gateway overwrites the header values in-flight, the env values are
  placeholders named `…-injected-by-gateway`), `COLORTERM=truecolor`, `DOTNET_ROOT`,
  `~/.dotnet/tools` on PATH, `ASB_SANDBOX=true` (template constant; was VM_SANDBOX),
  `SQL_IntegrationTest_{Instance,Username,Password}` = `localhost` / `sa` / `Password01!`,
  arm64-only PROTOBUF_PROTOC guard.
- `/etc/security/pam_env.conf` append: the two CA hints for non-login sessions (pam_env syntax,
  `DEFAULT=`).
- `/etc/samba/smb.conf`: `[data]` share on `/data`, `valid users = agent`, SMB2 min, guest off;
  smbd disabled on demand (nmbd + samba-ad-dc masked).
- `/usr/local/share/asb/`: setup-sql.sh + workspace CLAUDE.md variants; `/etc/profile.d/asb-sql.sh`.
- runcmd tooling: NodeSource Node 22; .NET SDK 10 (dotnet-install.sh → `/usr/share/dotnet` +
  `/usr/local/bin/dotnet` symlink); arm64 protoc workaround; pnpm; uv (astral.sh, UV_UNMANAGED_INSTALL);
  HashiCorp + GitHub CLI + Docker CE apt repos; coalesced update+install (terraform gh docker-ce…);
  `usermod -aG docker agent`; `systemctl enable docker`; best-effort `docker pull
  mcr.microsoft.com/mssql/server:2022-latest`; mask nmbd/samba-ad-dc, disable smbd; mask packaged
  htpdate.service, disable systemd-timesyncd, `timedatectl set-ntp false`; Claude Code install
  (`curl -fsSL https://claude.ai/install.sh | bash` as agent); dotnet tools (csharpier, powershell);
  git config (longpaths, insteadOf https rewrite of ssh URLs, `credential.helper "!gh auth
  git-credential"`, gh git_protocol https).
- NOTE: dash runs runcmd — pipefail pipelines wrapped in `bash -c`.

## Gateway template (`gateway-sandbox-template.user-data.yaml.template`)

- NEW (asb decision): user `agent` with passwordless sudo (one SSH user everywhere); no `ubuntu` user.
- Packages: squid-openssl (NOT stock squid — no TLS), openssl, ca-certificates, dnsmasq,
  iptables-persistent, netfilter-persistent.
- Writes: ip_forward sysctl; journald size cap (200M/500M); `/etc/dnsmasq.d/internal.conf`
  (`interface=privnet`, `bind-dynamic`, `no-resolv`, `server=1.1.1.1`, `server=8.8.8.8`,
  `cache-size=1000`); `/etc/squid/squid.conf` (§gateway for the full contract: sslcrtd sizing,
  `http_port 3128 ssl-bump cert=/etc/squid/ssl_cert/asb-ca.pem …`, peek-step1 + bump-all,
  includes for allowlist + secret, header-excluding logformat `asbnohdr`, persistent-connection
  tuning, immutable-artifact caching + sizing contract, shutdown_lifetime 1s); fail-closed
  placeholder allowlist include; empty placeholder secret include (0600 root:proxy);
  squid.service drop-in (`ExecStartPre=+/usr/sbin/squid -z` + chown spool) so cache init fires
  only when squid starts AFTER the CA lands.
- runcmd: `install -d -m 0750 -o root -g proxy /etc/squid/ssl_cert`; init ssl_db
  (`security_file_certgen -c -s /var/lib/ssl_db -M 32MB` + chown); create spool dir; chmod log
  dir; bake INPUT rules (privnet tcp/3128, udp/53) + `netfilter-persistent save` + enable;
  enable dnsmasq + squid (enable-not-start — squid needs the per-sandbox CA first).

## Pentest template (`pentest-sandbox-template.user-data.yaml.template`)

Same base shape as the sandbox template minus .NET/protoc; plus nmap, nikto, sqlmap, python3-venv;
runcmd installs AWS CLI v2, ffuf, nuclei (+httpx/subfinder/jwt_tool per the template), all
best-effort (`|| true`-wrapped, warnings non-fatal). Nuclei templates NOT pre-downloaded
(egress-scoped). Sizing: mem 8G / disk 30G; content-hash key `pentest-sandbox`.

## Template rendering (CLI side)

1. Load embedded template by logical name (`template/<file>.template`).
2. Expand includes from the SAME embedded tree (`shared/*`).
3. Hash: `sha256("imageKey=<key>\n" + expanded)` (§host-layout).
4. Write to the cidata ISO's `user-data`.
