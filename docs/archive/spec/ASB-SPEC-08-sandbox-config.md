# ASB-SPEC-08: Sandbox Config (proxy env, htpdate, workspace disk, claude defaults)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Per-sandbox files pushed to the sandbox VM over SSH (staged-finalize per §guest-channel).
Templated with `<gatewayIp>` and port 3128; NO_PROXY = `localhost,127.0.0.1` (fixed; the `direct.` hostname does not exist).

**BOTH env cases (2026-10-07)**: the proxy + no-proxy vars are set in UPPERCASE **and**
lowercase in every env file and exec wrapper. curl honors `http_proxy` ONLY in lowercase
(uppercase `HTTP_PROXY` is ignored for `http://` URLs — a deliberate CGI-security measure);
`HTTPS_PROXY`/`NO_PROXY` work in both; other tools read one case or the other (wget/gem/
older Unix tools read lowercase; many Java/Go/Python tools read uppercase). Both cases carry
the SAME value so every proxy-honoring tool routes through the gateway regardless of
convention.

## Files (mode / owner / content)

| Guest path | Mode | Owner | Content |
|---|---|---|---|
| `/etc/environment` | 0644 | root | `http_proxy=http://<gw>:3128` / `https_proxy=…` / `HTTP_PROXY=…` / `HTTPS_PROXY=…` / `no_proxy=…` / `NO_PROXY=…` |
| `/etc/profile.d/proxy.sh` | 0755 | root | same six, `export`ed |
| `/etc/apt/apt.conf.d/95proxy` | 0644 | root | `Acquire::http::Proxy "http://<gw>:3128";` + https |
| `/etc/skel/.npmrc` | 0644 | root | `proxy=` / `https-proxy=` / `cafile=/usr/local/share/ca-certificates/asb-ca.crt` |
| `/etc/pip.conf` | 0644 | root | `[global] proxy = http://<gw>:3128` |
| `/etc/systemd/system/docker.service.d/proxy.conf` | 0644 | root | `[Service] Environment="…"` ×6: http_proxy/https_proxy/HTTP_PROXY/HTTPS_PROXY/no_proxy/NO_PROXY (daemon pulls through gateway) |
| `/etc/systemd/system/asb-htpdate.service` | 0644 | root | unit below |
| `/home/agent/.docker/config.json` | 0644 | agent:agent | `{"proxies":{"default":{"httpProxy":…,"httpsProxy":…,"noProxy":…}}}` (container egress) |

Install order: `mkdir /home/agent/.docker` (0700 agent) + `mkdir /etc/systemd/system/docker.service.d`
(root 0755) FIRST → write files → `systemctl daemon-reload` → `systemctl enable --now
asb-htpdate.service` (best-effort: warn+continue on failure) →
`RestartUnitIfPresent docker.service` (daemon-reload NOT repeated — one reload covers both units).

## htpdate unit (exact flags — hardware-validated; do not change without re-validation)

```ini
[Unit]
Description=asb HTTP time synchronisation (via egress gateway)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/sbin/htpdate -F -l -s -m 300 -M 900 -P <gw>:3128 https://api.anthropic.com https://github.com https://mcr.microsoft.com
Restart=always
RestartSec=30
RuntimeMaxSec=900

[Install]
WantedBy=multi-user.target
```
- `-F` foreground daemon (NOT `-f` — driftfile swallow); `-l` syslog (else silent);
  `-s` step once at startup (host-sleep recovery); `-m/-M` poll bounds; `-P` explicit proxy
  (htpdate reads lowercase `http_proxy`; /etc/environment is uppercase); RuntimeMaxSec recycles
  so the startup step re-fires (15-min recovery cadence).
- Source hosts: api.anthropic.com, github.com, mcr.microsoft.com (all in the default allowlist).
- The guest has NO NTP path by design; on Hyper-V the Time Sync integration service is primary —
  htpdate + the host clock push are belt-and-braces.

## CA trust (§gateway) + placeholder env

Baked env placeholders (`…-injected-by-gateway`) + the real CA cert (`asb-ca.crt`) land in the
template/pushed files; the gateway injects real credentials in-flight. Node/uv/curl trust the CA
via `NODE_EXTRA_CA_CERTS` + system trust (`update-ca-certificates`) + pam_env for non-login shells.

## Egress hardening (2026-10-07 audit — template-baked)

- **IPv6 off (defense-in-depth, Finding 2)**: `/etc/sysctl.d/99-asb-hardening.conf` sets
  `net.ipv6.conf.{all,default}.disable_ipv6=1`, `all.forwarding=0`, `eth0.{accept_ra,autoconf}=0`;
  applied in runcmd at bake (asserted hard — a non-applying sysctl fails the template build).
  At audit time v6 was inert only BY ACCIDENT (no global addr, no route, empty ip6tables) —
  any drift (docker `ipv6:true`, an IPv6 compose net, accept_ra flipped) would silently bypass
  the IPv4 posture. If v6 is ever genuinely needed: mirror the full IPv4 ruleset into ip6tables
  with FORWARD policy DROP FIRST — the rules must exist before v6 traffic can.
- **Docker IPv6 pinned off**: `/etc/docker/daemon.json` bakes `{"ipv6": false}` (validated at
  bake; merge-key for operators extending it).
- **Mgmt NIC contributes no resolver**: `01-asb-sandbox.yaml` sets `dhcp4-overrides.use-dns:
  false` — DNS rides the privnet resolver (gateway dnsmasq, DNS-gated §gateway) exclusively.
- **Egress-guard hook**: `/etc/profile.d/asb-guard.sh` (best-effort, never breaks login; bounded
  5s probes) asserts on every login and writes `/var/log/asb/egress-guard.log` (marker file,
  last-run verdict): no global v6 addr / no v6 default route / forwarding 0; DNS allowlisted
  resolves + random name NXDOMAIN + direct `@8.8.8.8` dropped; HTTP 403 (non-allowlisted) /
  200 (allowlisted). Probe domains pinned to the §13 seed (github.com, mcr.microsoft.com).

## Workspace disk (guest prep — `artifacts/scripts/guest/prepare-disks.sh`)

Run as root (RootBashScriptInvocation, §guest-channel) with positional args
`<disk_label=asb-data> <mount=/data> <fstab=/etc/fstab> <workspace_dir=/data/workspace>
<owner=agent:agent>` (5 args):

0. Grow the ROOT partition + filesystem into the clone VHDX (grow-only, idempotent). The
   template is built at the 15 GiB baseline and cloud-init's `cc_growpart` grows `sda1` to
   fill it at TEMPLATE BUILD only — clones are seedless (finalization removed cloud-init
   state) and `create-vm.ps1` re-maxes their differencing VHDX to the sandbox size, so
   without this pass the root fs stays at the template's ~14G on every fresh clone and
   fills (ENOSPC) under provisioning writes. Derivation: `findmnt -no SOURCE /` → `lsblk
   -no PKNAME` → the partition number from sysfs; sda1 is the last partition in table
   order (the 14/15/16 BIOS-boot/EFI/kernel partitions sit before it), so it grows in
   place. `growpart` exit 1 (NOCHANGE — already full-size) is tolerated; 2+ fails the prep
   (a failed root grow starves every later step). `resize2fs` on the mounted / is online
   and a no-op when already full-size. Template-sized clones and `vm resize` re-preps
   re-run this as a no-op.
1. First-time format: `lsblk` TYPE=disk + empty FSTYPE + not the root disk (skips the sr0
   cidata CD-ROM); `mkfs.ext4 -q -L asb-data` (skipped when `blkid -L` already resolves).
2. fstab append `LABEL=asb-data /data ext4 defaults,nofail 0 2` (idempotent grep) + `mount -a`.
3. mkdir `/data/workspace`.
4. chown agent on all paths.
5. grow-only `resize2fs` on the mount point (idempotent; expands the fs after
   `vm resize --workspace-disk`).
Agent state lives per-workspace at `/data/.config/workspace/<name>/agent-home/` (§config-and-agents; OUTSIDE the synced repo tree - relocated 2026-10-10, legacy dirs migrate on the next warm run).
The grow-only
`resize2fs` step (§vm-factory --workspace-disk resize) runs here, idempotent.

## SQL Server (always-on)

- Baked: docker + pre-pulled mssql image + `/usr/local/share/asb/setup-sql.sh` +
  `/etc/profile.d/asb-sql.sh` login hook + workspace CLAUDE.md (single variant).
- ALWAYS starts on login (backgrounded; the template pre-pulls the image so clones start
  instantly). No marker file, no per-sandbox opt-out, no CLI flags.
- `setup-sql.sh [--down]` fallback inside the sandbox (start idempotent + wait ready / stop+remove)
  for manual control. On first login the hook stages the helpers to `/data/workspace/sandbox/`
  (`setup-sql.sh` copy-once) and refreshes `/data/workspace/CLAUDE.md`.
