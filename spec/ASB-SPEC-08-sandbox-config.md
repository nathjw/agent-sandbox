# ASB-SPEC-08: Sandbox Config (proxy env, htpdate, workspace disk, claude defaults)

Per-sandbox files pushed to the sandbox VM over SSH (staged-finalize per §guest-channel).
Templated with `<gatewayIp>` and port 3128; NO_PROXY = `localhost,127.0.0.1,direct.host.agent-sbx.internal`.

## Files (mode / owner / content)

| Guest path | Mode | Owner | Content |
|---|---|---|---|
| `/etc/environment` | 0644 | root | `HTTP_PROXY=http://<gw>:3128` / `HTTPS_PROXY=…` / `NO_PROXY=…` |
| `/etc/profile.d/proxy.sh` | 0755 | root | same three, `export`ed |
| `/etc/apt/apt.conf.d/95proxy` | 0644 | root | `Acquire::http::Proxy "http://<gw>:3128";` + https |
| `/etc/skel/.npmrc` | 0644 | root | `proxy=` / `https-proxy=` / `cafile=/usr/local/share/ca-certificates/asb-ca.crt` |
| `/etc/pip.conf` | 0644 | root | `[global] proxy = http://<gw>:3128` |
| `/etc/systemd/system/docker.service.d/proxy.conf` | 0644 | root | `[Service] Environment="HTTP_PROXY=…"` ×3 (daemon pulls through gateway) |
| `/etc/systemd/system/asb-htpdate.service` | 0644 | root | unit below |
| `/home/agent/.docker/config.json` | 0644 | agent:agent | `{"proxies":{"default":{"httpProxy":…,"httpsProxy":…,"noProxy":…}}}` (container egress) |

Install order: `mkdir /home/agent/.docker` (0700 agent) + `mkdir /etc/systemd/system/docker.service.d`
(root 0755) FIRST → write files → `systemctl daemon-reload` → `systemctl enable --now
asb-htpdate.service` (best-effort: warn+continue on failure — template pre-htpdate clones) →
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

## Workspace disk (guest prep — `artifacts/scripts/guest/prepare-workspace-disk.sh`)

Run as root (RootBashScriptInvocation, §guest-channel) with positional args
`<disk_label=asb-data> <mount=/data> <fstab=/etc/fstab> <workspace_dir=/data/workspace>
<claude_state_dir=/data/agent> <agent_claude_path=/home/agent/.claude> <owner=agent:agent>`:
1. First-time format: `lsblk` TYPE=disk + empty FSTYPE + not the root disk (skips the sr0
   cidata CD-ROM); `mkfs.ext4 -q -L asb-data` (skipped when `blkid -L` already resolves).
2. fstab append `LABEL=asb-data /data ext4 defaults,nofail 0 2` (idempotent grep) + `mount -a`.
3. mkdir `/data/workspace` + `/data/agent`.
4. Relocate `~agent/.claude` → symlink to `/data/agent` (copy contents across once if real dir).
5. chown agent on all paths.
`~/.claude` on the persistent disk is why history/memory survives `--recreate`.

## `.claude.json` defaults (`artifacts/scripts/guest/merge-claude-json.py`)

`sudo -u agent python3 -c <script> /home/agent/.claude.json '{"autoUpdates": true,
"hasCompletedOnboarding": true}'` — shallow merge, our keys win, file 0600 indent=2, invalid
existing file treated as empty. Run on create + warm refresh when config changed.

## SQL Server auto-start (per-sandbox opt-in; precedence CLI flag > profile default > global OFF)

- Baked: docker + pre-pulled mssql image + `/usr/local/share/asb/setup-sql.sh` +
  `/etc/profile.d/asb-sql.sh` login hook + workspace-CLAUDE.md variants (running / sql-off).
- Marker file (path fixed in the template's login hook; asb default
  `/usr/local/share/asb/sql-autostart`): `SetMarker(vm, bool)` — printf on/off; re-applied on
  EVERY warm load (cheap, ungated; protects against state/template drift).
- Changing an existing sandbox's setting: edit `sqlAutoStart` in the sandbox's state.json
  (or pass `--sql/--no-sql` on a recreate); the next `vm run` re-applies the marker (it is
  re-written on EVERY warm load) — no dedicated verb.
- On login (hook): on → start container (pull if needed) + wait ready + update workspace
  CLAUDE.md to running-variant; off → stop (not remove) the running container + sql-off variant.
- `setup-sql.sh [--down]` fallback inside the sandbox (start idempotent + wait ready / stop+remove).

## Claude config bundle (dotClaude → guest)

- Layers: embedded defaults (base settings.json + agents/skills/commands) → profile overlay →
  local overlay (§config-layers).
- Merge semantics: JSON deep-merge for settings.json (objects recurse; arrays replaced);
  agents/skills/commands file-by-file overlay; status-line.py / CLAUDE.md whole-file replace;
  host workspace CLAUDE.md copied into the bundle ONLY when no layer supplies one;
  `.credentials.json` NEVER copied (skip at copy + final sweep + warn).
- Bundle hash: SHA-256 stream over (relpath ∥ content) for every file, paths sorted ordinal.
- Push: stage /tmp → `sudo mv` → `sudo chown agent:agent` per file under `/home/agent/.claude/`.
- Warm refresh: hash-gated.
- Post-push: `.claude.json` defaults merge + SQL marker.
