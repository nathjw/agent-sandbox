# 01 — Golden Images & Cloud-Init (vm backend)

Source: `SbxSandbox/Vm/*.user-data.yaml.template`, `SbxSandbox/shared/*`,
`Claude.Sbx.Cli/Services/Vm/TemplateIncludeExpander.cs`, `VmGoldenImageBuilder.cs`.

## What it is

Two cloud-init `#cloud-config` YAML templates (plus a macOS-only pentest variant we do NOT port)
that are rendered per-build and fed to multipass as `--cloud-init`. Every sandbox is a **clone of
a golden image**; cloud-init runs only once during golden-image build, not on clone boots
(runcmd side effects must therefore be either (a) baked into the image by the build, or (b)
re-applied post-clone by the orchestrator). This is the single most important structural fact.

- `golden.user-data.yaml.template` — sandbox VM golden (Ubuntu 24.04, user `agent`)
- `gateway-golden.user-data.yaml.template` — gateway VM golden (Squid ssl_bump + dnsmasq)
- `{{include:shared/<file>}}` directives are expanded at render time with re-indentation into the
  surrounding YAML block scalar (a Dockerfile-COPY-like single-sourcing mechanism; trivially
  portable to Go with a regex + line re-indent).

## Sandbox golden (`golden.user-data.yaml.template`)

Key content (all reusable as-is):

- **User**: `agent` with passwordless sudo, bash shell. (Note: multipass' default `ubuntu` user
  also exists; the CLI connects as `agent`.)
- **Packages**: ca-certificates, curl, git, gnupg, ripgrep, apt-transport-https, unzip,
  netcat-openbsd, **samba** (for `vm mount` SMB; smbd disabled on demand by `vm mount`),
  **htpdate** (SSL build ≥1.3.7-2; clock sync through the proxy, no NTP path exists).
- **`/etc/profile.d/claude-sbx-env.sh`** — static env baked into every login shell:
  - `NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/sandbox-ca.crt`
  - `UV_SYSTEM_CERTS=1`
  - Placeholder tokens that the gateway enforcer overwrites at the proxy:
    `CLAUDE_CODE_OAUTH_TOKEN=claude-sbx-claude-code-oauth-token-injected-by-gateway`,
    `GH_TOKEN`/`GITHUB_TOKEN=claude-sbx-gh-token-injected-by-gateway`
  - `COLORTERM=truecolor`, `DOTNET_ROOT=/usr/share/dotnet`, `~/.dotnet/tools` on PATH,
    `VM_SANDBOX=true`, `SQL_IntegrationTest_{Instance,Username,Password}=localhost/sa/Password01!`
  - arm64-only `PROTOBUF_PROTOC` override guarded on file presence.
- **`/etc/security/pam_env.conf` append** — restates the 2 CA hints (`NODE_EXTRA_CA_CERTS`,
  `UV_SYSTEM_CERTS`) for non-login/non-interactive sessions (`ssh host '<cmd>'`, `sudo -u agent`),
  which never source profile.d. `DEFAULT=` (not OVERRIDE) so caller env wins.
- **`/etc/samba/smb.conf`** — `[data]` share on `/data`, `valid users = agent`, SMB2 min, guest off;
  smbd left disabled (started on demand by `vm mount`); nmbd + samba-ad-dc masked.
- **shared/** single-sourced files staged to `/usr/local/share/claude-sbx/`:
  `setup-sql.sh`, `workspace-CLAUDE.md`, `workspace-CLAUDE.sql-off.md`, plus
  `/etc/profile.d/claude-sbx-sql.sh`.
- **runcmd** (tooling install, order matters):
  1. `install -m 0755 -d /etc/apt/keyrings`
  2. NodeSource Node.js 22 (each pipefail pipeline wrapped in `bash -c` — cloud-init runs runcmd
     under dash which rejects `set -o pipefail`)
  3. .NET SDK 10 via dotnet-install.sh → `/usr/share/dotnet`, symlink to `/usr/local/bin/dotnet`
  4. arm64-only official protoc v30.0 → `/usr/local/lib/protoc-arm64-fix`
  5. `npm install -g pnpm`
  6. uv via astral.sh installer with `UV_UNMANAGED_INSTALL=/usr/local/bin`
  7. HashiCorp APT repo (terraform), GitHub CLI repo, Docker CE repo
  8. coalesced `apt-get update` + install terraform gh docker-ce etc.
  9. `usermod -aG docker agent`, `systemctl enable docker`
  10. best-effort `docker pull mcr.microsoft.com/mssql/server:2022-latest` (pre-warm SQL image)
  11. `systemctl mask nmbd samba-ad-dc`, `systemctl disable smbd`
  12. `systemctl mask htpdate.service`, disable + `timedatectl set-ntp false` systemd-timesyncd
  13. Claude Code install as agent user: `curl -fsSL https://claude.ai/install.sh | bash`
  14. `dotnet tool install -g csharpier` + `powershell` (as agent)
  15. git config: `core.longpaths`, insteadOf rewrite of `git@github.com:` and `ssh://git@github.com/`
      → `https://github.com/`, `credential.helper "!gh auth git-credential"`,
      `gh config set git_protocol https --host github.com`

## Gateway golden (`gateway-golden.user-data.yaml.template`)

Packages: **squid-openssl** (stock squid has no TLS), openssl, ca-certificates, dnsmasq,
iptables-persistent, netfilter-persistent.

Written files:

- `/etc/sysctl.d/99-claude-sbx-forwarding.conf` — `net.ipv4.ip_forward=1` (persists across clone
  boots; runcmd doesn't fire on clones).
- journald size drop-in: `SystemMaxUse=200M SystemKeepFree=500M` (disk budget discipline).
- `/etc/dnsmasq.d/internal.conf`:
  ```
  interface=privnet
  bind-dynamic
  no-resolv
  server=1.1.1.1
  server=8.8.8.8
  cache-size=1000
  ```
  `privnet` is the static netplan interface name the orchestrator assigns to the Internal-vSwitch
  NIC. Upstream is fixed public resolvers over the egress NAT — deliberately NOT the Default
  Switch resolv.conf (drifts on VPN flaps).
- **`/etc/squid/squid.conf`** — the crown jewel, validated "round 13" config:
  - `sslcrtd_program /usr/lib/squid/security_file_certgen -s /var/lib/ssl_db -M 32MB`,
    `sslcrtd_children 32`
  - `http_port 3128 ssl-bump cert=/etc/squid/ssl_cert/sandbox-ca.pem generate-host-certificates=on dynamic_cert_mem_cache_size=32MB`
  - `acl step1 at_step SslBump1; ssl_bump peek step1; ssl_bump bump all` (peek SNI then bump
    EVERYTHING — no splice, blocks domain fronting)
  - `include /etc/squid/allowlist.conf` — the pushed per-sandbox allowlist owns the ENTIRE access
    policy (ACL pairs + http_access rules ending in `deny all`), so allowlist changes land on
    `vm run` without a golden rebuild
  - `include /etc/squid/secret.conf` — pushed 0600 header-injection rules
  - header-EXCLUDING logformat: `logformat sbxnohdr %ts.%03tu %>a %Ss/%03>Hs %<st %rm %ru %mt`
    (no `%>h/%<h`, so injected secrets never reach the access log)
  - persistent-connection tuning: `server_persistent_connections on`,
    `client_persistent_connections on`, `half_closed_clients off`, `pconn_timeout 60 seconds`,
    `pipeline_prefetch 2`
  - caching of immutable artifacts only: `acl cacheable_immutable urlpath_regex -i \.(nupkg|tgz|whl|zip|jar)$`,
    `cache allow cacheable_immutable; cache deny all`; `cache_dir aufs /var/spool/squid 1500 16 256`;
    `cache_swap_low 80/high 90`; `maximum_object_size 64 MB`; refresh_pattern 30-day
    override-expire ignore-no-store for those extensions; default 0/20%/4320 for everything else
  - `shutdown_lifetime 1 second`
  - **Sizing contract**: 1500 MB cache + `GatewayDiskHeadroomMb` must fit inside the gateway disk
    size; squid's eviction is percentage-of-cache_dir, not of free space, so an oversized spool
    FATALs on write.
- **Placeholder allowlist include** (`/etc/squid/allowlist.conf`, fail-closed):
  ```
  acl allowlist dstdomain
  acl wildcard_apex_excluded dstdomain
  acl allowlist_ports port 80 443
  http_access deny wildcard_apex_excluded allowlist_ports
  http_access allow allowlist allowlist_ports
  http_access deny all
  ```
  This mirrors the render contract of the real pushed file — see 05-gateway-policy.
- **Placeholder secret include** (`/etc/squid/secret.conf`, 0600 root:proxy, empty).
- **squid.service drop-in** (`cache-init.conf`): `ExecStartPre=+/usr/sbin/squid -z` +
  `chown -R proxy:proxy /var/spool/squid` — cache spool init runs only when squid actually starts
  (i.e. after the per-sandbox CA cert is pushed).

runcmd:

- `install -d -m 0750 -o root -g proxy /etc/squid/ssl_cert` (CA dir; CA pushed post-clone)
- init leaf-cert DB: `rm -rf /var/lib/ssl_db; security_file_certgen -c -s /var/lib/ssl_db -M 32MB; chown -R proxy:proxy`
- `install -d -m 0750 -o proxy -g proxy /var/spool/squid`
- `chmod 0750 /var/log/squid`
- **INPUT firewall baked via iptables-persistent**: only `privnet tcp/3128` and `privnet udp/53`
  accepted; `netfilter-persistent save` + enable. **NAT MASQUERADE/FORWARD deliberately NOT
  baked** — the egress NIC doesn't exist at golden-build time; applied post-clone by
  `apply-egress-masquerade.sh` (discovers egress iface by MAC, saves ruleset).
- `systemctl enable dnsmasq squid` (enable-not-start: squid needs the CA first).

## Pentest golden (`pentest-golden.user-data.yaml.template`)

macOS-only profile variant — **excluded from the port**. Hyper-V sandbox clones the regular
sandbox golden for every profile; the pentest profile on Hyper-V differs only in
config/allowlist content, not image.

## How the build consumes them (`VmGoldenImageBuilder.cs`, 497 lines)

- Renders template → expands `{{include:}}` → hash input is EXACTLY `"imageKey=<key>\n" +
  <expanded template>` (cpus/mem/disk/CLI-version NOT hashed — CLI upgrades must not trigger
  rebuilds; VERIFIED). Idempotence: re-runs only when hash changes, `--force` overrides. Each
  rebuild uses a fresh suffixed VM name; the suffixed name is persisted in build-info and is what
  the clone step clones from.
- Build runs as the multipass user against the host's direct internet — no Hyper-V cmdlets, no
  ACLs, no per-sandbox CA. The security surface only exists at `vm new` time.
- In Go: `multipass launch --name <golden> --cloud-init <file>` equivalent + hash cache in
  `~/.claude-sbx/`.

## Port notes

- Templates are portable verbatim. Only change: the multipass invocation becomes our own
  image-build path (see 02).
- Keep the golden-vs-clone discipline: cloud-init is golden-time-only; anything per-sandbox is
  pushed by the orchestrator over SSH after clone. Every template comment documents WHY — the
  comments are the spec, keep them.
- The `{{include:}}` expander is ~40 lines of Go (`regexp` + re-indent).
