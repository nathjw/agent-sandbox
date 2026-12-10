# ASB-SPEC-06: Cloud-Init Templates

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Two embedded templates in `artifacts/`:
`sandbox-template.user-data.yaml.template` (sandbox) and
`gateway-template.user-data.yaml.template` (gateway). The templates' inline
comments are normative — they carry the WHY for every line; do not trim them.

## Substitution tokens

- `{{include:shared/<file>}}` — include directive (below).
- `{{ASB_HOST_SSH_PUBKEY}}` — replaced at render time with the host's CLI-managed ed25519
  PUBLIC key (the `~/.asb/ssh/id_ed25519.pub` body, one line). Both templates seed it into the
  `agent` user (`ssh_authorized_keys`) so the template build can SSH in (§vm-factory
  `ssh-wait`) and every clone inherits a working authorized_keys. The substitution happens
  BEFORE the content hash, so it is part of the hash input (§host-layout): a regenerated host
  key correctly rebuilds both templates.

## Include mechanism

`{{include:shared/<file>}}` on its own line expands to the referenced file's content.
Contract (the regex + rules the Go expander must implement exactly):

- Regex: `(?m)^([ \t]*)\{\{include:(.+?)\}\}[ \t]*$` — the directive MUST own its whole
  line (optional leading indent, the directive, optional trailing spaces).
- Group 1 (leading indentation) is re-applied to EVERY non-empty line of the included content,
  so the substitution nests correctly inside a `content: |` block scalar.
- Empty source lines are emitted as truly empty lines (no trailing indentation).
- A trailing newline in the source produces a trailing empty split element, which is DROPPED.
- A missing include (unresolvable path) is a BUILD-TIME ERROR — never silently empty.

Included files (all under `artifacts/shared/`): `asb-sql.sh`, `setup-sql.sh`,
`workspace-CLAUDE.md` (SQL Server guidance; agent config seeding is per-workspace at provision
time, NOT template-baked).

## Template-vs-clone discipline (the cardinal rule)

Cloud-init runs ONLY during the template build. A clone boots with NO seed and NO cloud-init
activity. Therefore:
- Anything needed on every sandbox must be (a) baked in the template, or (b) pushed over SSH by
  the CLI after clone. Nothing per-sandbox may rely on runcmd.
- `write_files`/`packages`/`runcmd` in the templates are template-time-only.
- Per-sandbox values (gateway IP, proxy env, htpdate unit, CA) are CLI-pushed (§sandbox-config,
  §gateway).

## Sandbox template (`sandbox-template.user-data.yaml.template`)

Bakes (the template is the source of truth; summary):
- User `agent` (passwordless sudo, bash) seeded with `{{ASB_HOST_SSH_PUBKEY}}`.
- Packages: ca-certificates, curl, git, gnupg, ripgrep, apt-transport-https, unzip, samba,
  htpdate (SSL build ≥ 1.3.7-2), linux-cloud-tools-common + linux-cloud-tools-virtual
  (the metapackage tracks future kernels' daemons; without it a kernel upgrade boots
  without a KVP daemon and the sandbox reports no mgmt IP).
- Clone-stable `/etc/netplan/01-asb-sandbox.yaml` matches only `eth0` by name for DHCP and is
  optional; `99-asb-disable-network-config.cfg` prevents future cloud-init MAC-pinned renders.
- `/etc/profile.d/asb-env.sh`: static env — `NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/asb-ca.crt`,
  `UV_SYSTEM_CERTS=1`, placeholder tokens (`…-injected-by-gateway` — the gateway overwrites the
  header values in-flight), `COLORTERM=truecolor`, `DOTNET_ROOT`, `~/.dotnet/tools` on PATH,
  `VM_SANDBOX=true`, `SQL_IntegrationTest_{Instance,Username,Password}` = `localhost`/`sa`/
  `Password01!`, arm64-only PROTOBUF_PROTOC guard.
- `/etc/security/pam_env.conf` append: the two CA hints for non-login sessions (pam_env syntax,
  `DEFAULT=`).
- `/etc/samba/smb.conf`: `[data]` share on `/data`, `valid users = agent`, SMB2 min, guest off;
  smbd disabled on demand (nmbd + samba-ad-dc masked).
- `/usr/local/share/asb/`: setup-sql.sh + workspace CLAUDE.md (SQL guidance); `/etc/profile.d/asb-sql.sh`.
- runcmd tooling: NodeSource Node 22; .NET SDK 10 (→ `/usr/share/dotnet` + symlink); arm64
  protoc workaround; pnpm; uv (astral.sh, UV_UNMANAGED_INSTALL); HashiCorp + GitHub CLI +
  Docker CE apt repos; coalesced update+install; `usermod -aG docker agent`; enable docker;
  best-effort `docker pull mcr.microsoft.com/mssql/server:2022-latest`; mask nmbd/samba-ad-dc +
  disable smbd; mask packaged htpdate.service + disable systemd-timesyncd; Claude Code install
  (claude.ai/install.sh as agent); dotnet tools (csharpier, powershell); git config (longpaths,
  https insteadOf rewrite, gh credential helper).
- runcmd first removes the first boot's `50-cloud-init.yaml`, installs
  `linux-cloud-tools-$(uname -r)`, reloads/triggers/settles udev, and enables+starts KVP.
  It does NOT clean cloud-init state; the post-wait finalizer owns that operation.
- Guest diagnostics: `asb-diag-capture.sh` + `asb-diag-capture.{service,timer}` +
  `/etc/asb/diag.conf`, timer armed in runcmd (clones inherit it). Captures at boot
  (45 s) + every 15 min into `/data/logs/diag/<utc-stamp>/report.txt` — `/data` is the
  persistent workspace disk, so a wedged guest's evidence survives delete/recreate.
  Bounded + rotated (`KEEP=144`) + skipped on a nearly-full `/data`; atomic publish.
  Per-sandbox switch `ENABLED` (`asb new --diag-capture=false`); reads no secrets.
  The service deliberately has NO `ConditionPathIsMountPoint=/data`: on a fresh
  clone the create pipeline mounts the workspace disk minutes after boot, and a
  systemd start condition is evaluated once and latched — it would eat the boot
  capture (§21 2026-10-23). The script waits (bounded 300 s — a fresh clone's
  create pipeline mounts the disk ~188 s into boot) and exits 0 when `/data` is
  absent; the unit's `TimeoutStartSec` is 360 s.
- Periodic guest upgrades are DISABLED (`20auto-upgrades` both `"0"`): freshness is
  hash-driven; a self-upgrading guest booted a kernel without cloud-tools and wedged
  the KVP/IP channel (§21 2026-10-22).
- NOTE: dash runs runcmd — pipefail pipelines wrapped in `bash -c`.
- Toolchain pins: the Go SDK and rustup-init are SHA-256-verified downloads. Their
  URLs MUST be immutable for the pinned version — Go's versioned tarball
  (`go1.27.1.linux-<arch>.tar.gz`) and rustup's release archive
  (`/rustup/archive/<version>/<triple>/rustup-init`). rustup's `/dist/<triple>/`
  path always serves the LATEST build, so a hash pinned there breaks the template
  build on every upstream release (§21 2026-10-23); `TestPinnedDownloadsUseImmutableURLs`
  enforces this.

## Gateway template (`gateway-template.user-data.yaml.template`)

- User `agent` with passwordless sudo + `{{ASB_HOST_SSH_PUBKEY}}` (one SSH user on every VM).
- Packages: squid-openssl (stock squid has no TLS), openssl, ca-certificates, dnsmasq,
  iptables-persistent, netfilter-persistent, linux-cloud-tools-common +
  linux-cloud-tools-virtual (same future-kernel coverage as the sandbox template).
- Writes: ip_forward sysctl; journald size cap (200M/500M); clone-stable
  `/etc/netplan/01-asb-gateway.yaml` (name-match only `eth0`, DHCP, optional,
  use-routes/use-dns false) plus `99-asb-disable-network-config.cfg`;
  `/etc/dnsmasq.d/internal.conf`
  (`interface=privnet`, `bind-dynamic`, `no-resolv`, `server=1.1.1.1`, `server=8.8.8.8`,
  `cache-size=1000`); `/etc/squid/squid.conf` (§gateway for the full contract: sslcrtd sizing,
  `http_port 3128 ssl-bump cert=/etc/squid/ssl_cert/asb-ca.pem …`, peek-step1 + bump-all,
  includes for allowlist + secret, header-excluding logformat `asbnohdr`,
  persistent-connection tuning, immutable-artifact caching + the 1500 MB + 2500 MB ≤ 8 GiB
  sizing contract, `shutdown_lifetime 1s`); fail-closed placeholder allowlist include; empty
  placeholder secret include (0600 root:proxy); the constant `/etc/hosts` entry
  (`192.168.64.1 host.agent-sbx.internal`, marker `# asb-host-services`); squid.service drop-in
  (`ExecStartPre=+/usr/sbin/squid -z` + spool chown) so cache init fires only when squid starts
  AFTER the CA lands.
- runcmd: remove the first boot's MAC-pinned netplan; install/start running-kernel KVP; create
  `/etc/squid/ssl_cert` (0750 root:proxy); init ssl_db; create spool dir; chmod
  log dir; bake INPUT rules (privnet tcp/3128, udp/53) + `netfilter-persistent save` + enable;
  enable dnsmasq + squid (enable-not-start — squid needs the per-sandbox CA first). Cloud-init
  cleanup remains the post-wait finalizer's responsibility.

## Pentest template — REMOVED

No pentest variant exists; `imageVariant` does not exist in asb (§config-and-agents).

## Template rendering (CLI side)

1. Load the embedded template by logical name (`templates/<file>`).
2. Substitute `{{ASB_PROVIDER}}` with the backend's `virt.Provider.ID()` (P4 two-stage render:
   the token rides include PATHS — e.g. `cloud-init/packages.sandbox.{{ASB_PROVIDER}}.yaml` — so
   it MUST be replaced BEFORE expansion; an unresolved token is a loud render error).
3. Expand includes from the SAME embedded tree (the per-provider fragments select the
   guest-agent story: Hyper-V bakes the KVP daemon, libvirt qemu-guest-agent).
4. Substitute `{{ASB_HOST_SSH_PUBKEY}}`.
5. Hash: `sha256("imageKey=<key>\n" + expanded)` (§host-layout).
6. Write to the cidata ISO's `user-data` (§vm-factory).

After cloud-init succeeds, the builder runs `artifacts/scripts/guest/finalize-template.sh`
before graceful shutdown (§vm-factory). This is a separate lifecycle artifact, not runcmd.
