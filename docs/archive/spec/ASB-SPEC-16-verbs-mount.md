# ASB-SPEC-16: SMB Mount (`vm mount` / `vm unmount`)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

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
  "credentials conflict - disconnect with 'net use \\\\<host> /delete' and retry".
- Mapping resilience (2026-10-10): `WNetUseConnectionW` can reject VALID
  credentials with 1326/86 on some Windows builds (observed live; `net use`
  and `WNetAddConnection2W` accept the same credentials) → fall back to
  `WNetAddConnection2W` before reporting auth failure. Transient netpath/
  name-resolution failures (53/67/121/1231/2250) retry once per candidate
  UNC, then fall back name-UNC → IP-UNC (the KVP mgmt IP). A stale mapping
  on the target letter (ERROR_ALREADY_ASSIGNED, 85) is disconnected and the
  mount retried once (self-healing; no manual `net use X: /delete` needed).
  The final line reports which UNC form won (`via name` / `via ip`).
- UX (2026-10-10): mount/unmount run under the Console task spinner with
  per-sub-step status lines (credentials -> smbd -> SMB connect); ONE
  invocation-scoped `VMSnapshot` serves the mgmt-IP resolution AND both
  guest SSH dials (the old flow spawned 3 Get-VMNetworkAdapter queries).
- Idempotency (2026-10-10): `mount` checks MPR for an existing mapping of
  EITHER UNC form BEFORE any guest work; an ALIVE mapping short-circuits
  ("already mounted on X:", zero SSH dials) and a STALE one (transport dead)
  is disconnected in place and remounted. `unmount` sweeps BOTH UNC forms
  (name + IP) via MPR enumeration - the old Get-SmbMapping name-keyed lookup
  missed IP-formed mappings, which is what left ghosted Explorer entries.
  Disconnect = forced `WNetCancelConnection2W` on the letter AND the remote
  name (both connection records), VERIFIED gone (bounded re-sweep; the cancel
  of one record can briefly wedge the enumeration of another - observed live).
  Unmount of a not-mapped sandbox is a visible no-op.
- Retry budget (2026-10-10): transient failures get an escalating schedule
  (2s/4s/6s, 4 attempts per candidate) instead of a single retry; a name host
  that does not resolve at all is skipped after one DNS probe (the
  `.mshome.net` name is NRPT-dependent and absent on some hosts - burning
  retries on it was pure waste).
- Go: declare `WNetUseConnectionW` / `WNetAddConnection2W` /
  `WNetCancelConnection2W` from `mpr.dll` via
  `golang.org/x/sys/windows` NewLazySystemDLL + syscall.NETRESOURCE struct.
- Heavy IO guidance printed: builds/npm installs are faster in-VM (`vm code`/`vm shell`);
  `vm mount` is for host-editor/browse.
- Password carried end-to-end as the Secret type; never argv/log. Credential-store loss →
  next mount regenerates (smbpasswd -a updates the guest entry).
