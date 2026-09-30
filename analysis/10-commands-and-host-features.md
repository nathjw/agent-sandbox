# 10 — Command Surface & Host-Side Features (SMB, desktop, disks, SQL, logs)

Source: `Commands/Vm/*.cs`, `SmbShareConfigurer.cs`, `SmbHostMounter.cs`, `SmbMprClient.cs`,
`DesktopInstaller.cs`, `VmDesktopRunner.cs`, `RdpLauncher.cs`, `RdpPasswordProtector.cs`,
`WorkspaceDiskStore.cs`, `VmRecoverCommand.cs`, `SqlAutoStartMarkerInstaller.cs`,
`ClaudeSessionLister.cs`, `VmUsageReportService.cs`, `GatewayLogCommands.cs`, `Secrets`.

## Full verb list (Hyper-V/Windows)

| Verb | Notes |
|---|---|
| `vm [<id>]` | shorthand `run`; forwards args after `--` to in-guest claude |
| `vm new` | 18-step create (09); options: `--name -w --profile --sql/--no-sql --path --repo --branch --cpus --memory --disk --workspace-disk-size --no-launch-claude --recreate --reuse-disk --fresh-disk --debug-password --network external\|nat --external-nic --fast` |
| `vm build [--force]` | golden image build (01) |
| `vm ls [--json]` | state-store scan + multipass/Get-VM state; shows workspaces + Network column |
| `vm start/stop` | gateway first on start, sandbox first on stop |
| `vm rm [--force] [--delete-disk]` | remove flow: stop+delete VMs, remove vSwitch, delete CA, secrets, ssh config, rdp file, state; workspace disk preserved unless `--delete-disk` |
| `vm run [--fast] [-w]` | warm path (09) |
| `vm resize <id> --cpus/--memory/--disk` | Stopped-only; grow-only disk; Hyper-V: Set-VMProcessor/Set-VMMemory/Resize-VHD (today via multipass set) |
| `vm shell [-w]` | interactive `ssh -t` as agent (direct, not multipass) |
| `vm exec [-w] -- <cmd>` | captured ssh exec (as `agent`), exit code propagated |
| `vm ssh [--write]` | print/write ~/.ssh/config block |
| `vm code [-w]` | VS Code Remote-SSH (ensure config, then `code --remote ssh-remote+<alias> <remotePath>` — VERIFIED VsCodeLauncher.cs:58; `--folder-uri` form is wrong) |
| `vm desktop [--de xfce\|gnome] [--clipboard]` | see below |
| `vm logs [--cloud-init-sandbox\|--cloud-init-gateway] [--follow]` | tail `/var/log/cloud-init-output.log` via ssh |
| `vm gateway logs` | stream Squid access log (header-excluding), colour-coded by status class |
| `vm gateway allow list/add/remove` | live allowlist management (`--allow-host` equivalents; persists to state.Allowlist + re-push) |
| `vm mount [--drive Z:]` / `vm unmount` | SMB (below) |
| `vm sync push/pull [--path] [--force] [--full]` | git-bundle mirror (08) |
| `vm secret add/list/remove` | presets `claude`, `gh`; custom `--host --port --header --scheme raw\|bearer\|token\|basic --username --service` |
| `vm options [--sql\|--no-sql]` | view/set SQL auto-start (persisted, best-effort live push) |
| `vm disk ls/rm/prune` | orphaned workspace-VHDX management (filesystem only; `--json` on ls) |
| `vm recover [--unmount]` | WSL2 `wsl --mount --vhd` of an orphaned workspace disk (elevated; refuses attached disk) |
| `vm usage` | usage report service (session enumeration via `list-claude-sessions.py`) |
| `vm status` | health: sandbox health inspector + gateway health inspector (VM states, squid reachable, dnsmasq) |

## SMB mount (`vm mount`)

- Guest: share `data` on `/data` already baked (01). On demand: per-sandbox generated password
  (24 chars from a fixed charset), stored in credential store under logical name `__smb`, applied
  via `smbpasswd -s -a agent < /root/.claude-sbx-smbpasswd && shred -u <file>` (0600 root file),
  `systemctl enable --now smbd` (masked/diabled otherwise), stop on unmount.
- Host: free drive letter D..Z (PowerShell script `free-drive-letter.ps1`); UNC path
  `\\<vmName>.mshome.net\data`; mapping via **Win32 MPR** `WNetUseConnectionW` (dwFlags=0,
  non-persistent) — NOT `New-SmbMapping` (CIM-managed, Explorer doesn't enumerate) and not
  `net use` subprocess. ERROR_SESSION_CREDENTIAL_CONFLICT → message to disconnect first.
- Password carried as SecureString/Secret end-to-end; never argv/log.

## Desktop (`vm desktop`)

- Packages: xfce = `xfce4 xfce4-goodies xrdp dbus-x11`; gnome = `ubuntu-desktop xrdp dbus-x11`.
- Install (on demand, proxy-aware apt): `apt-get update && apt-get install -y <pkgs>` →
  write `~agent/.xsession` (`exec startxfce4` / gnome: force X11 via
  `XDG_SESSION_TYPE=x11 XDG_CURRENT_DESKTOP=ubuntu:GNOME GNOME_SHELL_SESSION_MODE=ubuntu; exec gnome-session`)
  → chown → `adduser xrdp ssl-cert` → `sed 's/^max_bpp=.*/max_bpp=16/'` in `/etc/xrdp/xrdp.ini` (16-bit colour) →
  gnome extras: dconf system defaults disabling animations/hot-corners/wallpaper + mask Tracker →
  `systemctl enable --now xrdp && restart xrdp`.
- Password: per-sandbox generated, stored in credential store + set on guest `agent` via chpasswd
  pattern (`/root/.claude-sbx-desktop-password` 0600). Reconnect with lost store = recreate.
- `.rdp` file template (CRLF):
  ```
  full address:s:<vm>.mshome.net:3389
  username:s:agent
  password 51:b:<DPAPI-hex-blob>
  prompt for credentials:i:0
  authentication level:i:0
  screen mode id:i:2
  smart sizing:i:1
  dynamic resolution:i:1
  audiomode:i:0
  redirectclipboard:i:0|1
  ```
  DPAPI CurrentUser blob (inert if copied); file owner-only; deleted on `vm rm`. Launch `mstsc.exe <file>`.
- DE choice persisted in state (last selection wins).

## Workspace disks

- Path: `~/.claude-sbx/vm-sandboxes/workspaces/<id>.vhdx` (WorkspaceDiskStore). Dynamic VHDX,
  SCSI-attached. Survives rm (default), adoptable via `--reuse-disk`.
- `vm disk ls`: scan dir + match against live sandboxes (attached vs orphaned) + sizes.
- `vm disk rm/prune`: confirm, refuse attached.
- `vm recover` (VERIFIED WslMounter.cs): `wsl --mount --vhd <path> --type ext4` (NO `--partition`; requires WSL2 v2 distro), unmount via `wsl --unmount`.

## SQL Server auto-start

- Baked: docker + pre-pulled mssql image, `/usr/local/share/claude-sbx/setup-sql.sh`,
  login hook `/etc/profile.d/claude-sbx-sql.sh` consults a marker file; workspace CLAUDE.md
  swapped between running/sql-off variants on every login.
- Marker: `SqlAutoStartMarkerInstaller.SetMarkerAsync` writes on/off to the guest (best-effort,
  every warm load). Precedence CLI flag > profile default > global off.

## Gateway logs / sessions / usage

- `vm gateway logs`: ssh tail -F `/var/log/squid/access.log`, filter to header-excluding format,
  colour by status class (2xx/3xx green, 4xx yellow, 5xx/`TCP_DENIED` red), `sudo` needed (0750 dir).
- `list-claude-sessions.py`: enumerate `~/.claude/projects/**/.jsonl` sessions for usage reporting.

## Debug password

- `--debug-password <pw>`: sets `agent` console-login password for Hyper-V VM Connect fallback
  (SSH stays key-only). (SetDebugPasswordStep.)

## Claude config bundle

- `dotClaude` merge service: base defaults + profile + local → file map; pushed into
  `~agent/.claude/` per-file with ownership fix (ubuntu→agent problem: stage /tmp + sudo mv + chown).
- Hash-gated on warm runs (`ConfigBundleHash`).

## Go notes

- MPR mount: Go needs syscall (`wtsapi`-style P/Invoke equivalent — `golang.org/x/sys/windows`
  + custom proc for WNetUseConnectionW). Feasible; else shell `net use` as fallback with
  documented caveat (Explorer visibility).
- DPAPI blob for .rdp: `CryptProtectData` with CurrentUser scope; hex uppercase.
- Everything else is process execution + SSH — straightforward in Go.
