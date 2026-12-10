# ASB-SPEC-18: Desktop (DEFERRED — design kept for post-v1)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Install-on-demand graphical desktop in the sandbox VM, opened via RDP (`mstsc.exe`).
Never baked into the template. Windows-only.

## Install (first use; per-DE, both stay installed)

Packages: xfce = `xfce4 xfce4-goodies xrdp dbus-x11`; gnome = `ubuntu-desktop xrdp dbus-x11`.
Sequence (proxy-aware apt as agent, `DEBIAN_FRONTEND=noninteractive`):
1. `apt-get update && apt-get install -y <pkgs>`.
2. Write `~agent/.xsession` + chown agent:
   - xfce: `exec startxfce4`
   - gnome: `export XDG_SESSION_TYPE=x11 && export XDG_CURRENT_DESKTOP=ubuntu:GNOME && export
     GNOME_SHELL_SESSION_MODE=ubuntu && exec gnome-session` (xrdp can't host Wayland).
3. `adduser xrdp ssl-cert`.
4. `sed 's/^max_bpp=.*/max_bpp=16/' /etc/xrdp/xrdp.ini` (16-bit colour; xfce only).
5. gnome extras: dconf system db keyfile `/etc/dconf/db/local.d/00-asb-gnome-rdp` (disable
   animations/hot-corners/wallpaper — system defaults, not locks) + mask Tracker indexer.
6. `systemctl enable --now xrdp && systemctl restart xrdp`.
Tooling hash (`state.desktop.toolingHash`) gates re-provisioning; `--de <other>` re-runs the
installer for the new DE; last choice persisted (`state.desktop.environment`).

## Password & connection

- Per-sandbox password: credential `__desktop`, 20 chars `[A-Za-z0-9]` (no shell metacharacters,
  no rdp-ambiguous chars); staged `/root/.asb-desktop-password` (0600) → chpasswd + shred.
- Bounded TCP-connect wait on `<vm>.mshome.net:3389` before launching mstsc.
- `.rdp` file (CRLF; written owner-only; deleted on `vm delete`; deferred artifacts dir):
  ```
  full address:s:<vm>.mshome.net:3389
  username:s:agent
  password 51:b:<DPAPI-CURRENTUSER-HEX-BLOB>
  prompt for credentials:i:0
  authentication level:i:0
  screen mode id:i:2
  smart sizing:i:1
  dynamic resolution:i:1
  audiomode:i:0
  redirectclipboard:i:0        # 1 only with --clipboard (two-way data channel — opt-in)
  ```
  `password 51:b:` = DPAPI CurrentUser blob (inert if copied; plaintext never an argv — no
  cmdkey). `authentication level:i:0` skips the self-signed-cert warning (deliberate for a
  host-only VM; accepted risk documented).
- RDP login-rule (inbound 3389 reply) is carried by the Default-Switch lockdown's stateful TCP
  allow — no extra rule; pre-feature recreates handled by the recreate guidance.
- Credential-store loss → regenerate + reinstall to resync.

## Performance notes

Client tuning hints (mstsc Experience tab, 16-bit colour) printed on first connect; server-side
defaults applied at install (colour depth, gnome animations off, Tracker masked).
