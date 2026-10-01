# ASB-SPEC-16: SMB Mount (`vm mount` / `vm unmount`)

## Preconditions

- The sandbox VM must be RUNNING (smbd is enabled in-guest at mount time).
- Flags: `--drive X:` (explicit letter) — default is the highest free letter D..Z.

## Guest side (share already baked in the sandbox template)

- Share `data` on `/data`; smbd installed but DISABLED in the template (nmbd + samba-ad-dc MASKED).
- On mount: per-sandbox password — 24 chars from
  `ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_=+.`, crypto-random;
  stored in the credential store under logical name `__smb`; applied via staged file
  `/root/.asb-smbpasswd` (0600) → `smbpasswd -s -a agent < /root/.asb-smbpasswd && shred -u
  /root/.asb-smbpasswd` (password never argv); `systemctl enable --now smbd` (list-unit-files +
  grep presence check first).
- On unmount: `systemctl stop smbd` (leave disabled; state remains).
- Network exposure is gated by the Default-Switch ACL (stateful inbound TCP = SMB replies OK;
  guest-initiated outbound denied), so binding 0.0.0.0 carries no exposure beyond the
  host↔guest link.

## Host side

- UNC: `\\<sandboxVmName>.mshome.net\data`; user `agent`.
- Drive letter: `artifacts/scripts/windows/free-drive-letter.ps1` (scan Z→D for first free;
  `--drive X:` explicit override). `resolve-local-path.ps1` resolves a UNC remote name to its currently-mapped DRIVE LETTER
  via `Get-SmbMapping` (the `vm unmount` lookup).
- Mapping via **Win32 MPR** — `WNetUseConnectionW(IntPtr.Zero, ref NETRESOURCE{dwType=RESOURCETYPE_DISK,
  lpRemoteName=UNC, lpLocalName="<X:>", lpProvider=null}, lpPassword=<revealed>, lpUserName="agent",
  dwFlags=0, …)`. NOT `New-SmbMapping` (CIM-managed — Explorer doesn't enumerate it) and not a
  `net use` subprocess. Non-persistent; Explorer picks it up via the MPR registration.
- Disconnect: `WNetCancelConnection2W(<drive>, 0, fForce: true)`.
- `ERROR_SESSION_CREDENTIAL_CONFLICT` (1219) → operator message:
  "credentials conflict — disconnect with 'net use \\\\<host> /delete' and retry".
- Go: declare `WNetUseConnectionW` / `WNetCancelConnection2W` from `mpr.dll` via
  `golang.org/x/sys/windows` NewLazySystemDLL + syscall.NETRESOURCE struct.
- Heavy IO guidance printed: builds/npm installs are faster in-VM (`vm code`/`vm shell`);
  `vm mount` is for host-editor/browse.
- Password carried end-to-end as the Secret type; never argv/log. Credential-store loss →
  next mount regenerates (smbpasswd -a updates the guest entry).
