# 19 — Review Important Gaps Filled (items 11–25)

All VERIFIED against source; file:line where load-bearing.

## 11. HostVnicLockdownGuard exact behavior

- Compare `state.HostVnicIpApplied` (persisted) to freshly-resolved Default-Switch host IP
  (`get-default-switch-host-ip.ps1`). Outcomes: `Unchanged` (persist null/empty + no direct ports
  = nothing to do), `Repaired` (drifted AND direct host-service ports exist → re-apply the sandbox
  Default-Switch lockdown, elevated), `ElevationRequired` (repair needed, process not elevated —
  hard-stop with remediation; NO auto-elevation).
- Unchanged when: no drift, OR no direct ports (no address-dependent rules to re-pin).
- `vm run` "heal-and-thread-the-marker": the guard's repair re-saves state BEFORE the run flow's
  later `state with {…}` writes; the new state record must carry the guard's updated
  `HostVnicIpApplied` or a later save reverts it (this was bug #85-adjacent). Go: guard returns the
  updated state (or the IP) and the run flow threads it into its own save.
- Repair info line: "Re-applied host-access firewall rules (Default Switch host IP changed: {old}
  → {new})." (`(none)` for null prior).

## 12. Error envelopes (vm new / vm rm)

- Orchestrator catch blocks: `CloudInitFailedException` → rich per-VM dump; 
  `ProxyAwareStepFailedException` → step label + shell command + exit code + stderr; catch-all →
  message + mark state `Status=ProvisioningFailed` best-effort (TryMarkProvisioningFailedAsync
  swallows its own errors so the original exception surfaces unmasked).
- `vm rm --force`: skips confirm, continues through individual step failures, cleans orphans
  (suffixed-name scan) when state is missing. `--recreate` = remove flow (disk preserved) then
  full create.

## 13. Reserved global scope id

- `GlobalSecretScopeId = "_global"`; CLI token `global` maps to it; `IsReservedSandboxId`
  (ordinal, case-sensitive) rejects `_global` as a sandbox `--name` — `vm new` refuses early
  (VmCreateFlow :111-118).

## 14. Desktop install exacts (extends 10)

- Packages: xfce `xfce4 xfce4-goodies xrdp dbus-x11`; gnome `ubuntu-desktop xrdp dbus-x11`.
- xsession bodies: `exec startxfce4` / `export XDG_SESSION_TYPE=x11 && export
  XDG_CURRENT_DESKTOP=ubuntu:GNOME && export GNOME_SHELL_SESSION_MODE=ubuntu && exec gnome-session`
  → `~agent/.xsession` (chown agent).
- `adduser xrdp ssl-cert`; `sed 's/^max_bpp=.*/max_bpp=16/' /etc/xrdp/xrdp.ini` (NOTE the
  filename — xrdp.ini, not xrdi.ini); gnome extra: dconf system db keyfile
  `/etc/dconf/db/local.d/00-claude-sbx-gnome-rdp` (disable animations/hot-corners/wallpaper) +
  mask Tracker indexer; `systemctl enable --now xrdp && systemctl restart xrdp`.
- Desktop password: credential name `__desktop`, generated 20 chars from
  `[A-Za-z0-9]` only (no shell metacharacters / rdp-ambiguous chars — DesktopPasswordProvider;
  differs from SMB's 24-char charset incl. `-_=+.`), staged `/root/.claude-sbx-desktop-password`
  (0600) then chpasswd-style apply + shred. Store- lost → recreate/reinstall to resync.
- DE switch: re-run installer for the other DE, restart xrdp; both stay installed; last choice
  persisted (state.DesktopEnvironment) + DesktopToolingHash gates re-provision.
- `RdpPortWaiter`: bounded TCP connect to `<vm>.mshome.net:3389` before launching mstsc.

## 15. Log commands exact forms

- `vm logs [--follow]`: captured = `sudo cat /var/log/cloud-init-output.log`; follow =
  `sudo tail -f -n 200 /var/log/cloud-init-output.log` (the `-n 200` rides the follow form;
  `TailLineCount=200`). Targets: sandbox (default) or gateway (SshTarget.Gateway, `ubuntu` user).
- `vm gateway logs`: `sudo tail -F /var/log/squid/access.log` (`-F` = rotation-safe).
- `ProxyLogFormatter` parses the `sbxnohdr` line format
  `%ts.%03tu %>a %Ss/%03>Hs %<st %rm %ru %mt` → Verdict:
  Allowed = 2xx/3xx (incl. `NONE_NONE/200` bumped-CONNECT success); Blocked = everything else;
  `IsAllowlistDeny` subset = status 403, or result code `TCP_DENIED`, or non-success `NONE_NONE`
  (vs ordinary upstream errors like 404/502). Colors: Allowed green, Blocked red (allowlist-deny
  labelled BLOCKED distinctly in the UI).

## 16. Platform/elevation UX

- `VmPlatformGuard.EnsureWindowsOnlyFeature(featureName)` gates `vm desktop`/`vm mount` (also
  every vm verb on non-Windows hosts) → exit **3** with feature-named message.
- ElevationGuard Windows message (verbatim, operators see it): "claude-sbx vm requires an elevated
  shell. Hyper-V cmdlets (Add-VMNetworkAdapter, Get-VMNetworkAdapter, etc.) need administrator
  privileges on Windows even for users in the Hyper-V Administrators group.\n\nOpen PowerShell as
  Administrator, then re-run the command. Read-only and Multipass-only commands (vm ls, vm exec,
  vm shell, vm logs) do not need elevation." (exit 5). Go: update the verb list wording.

## 17. Availability marker pattern

- Probe once → persist positive marker `.multipass-available.json` (name it e.g.
  `.hyperv-available.json`) → subsequent runs skip the probe. Negative result is NOT persisted
  (retried each run). In-process memo on top. Go: same shape for the Hyper-V availability probe
  (`Get-VMComputerSystem`-style probe or `Get-WindowsOptionalFeature -Online -FeatureName
  Microsoft-Hyper-V`).

## 18. Live allowlist management (`vm gateway allow list|add|rm`)

- `list`: ComputeAllowlist(profile, state.Allowlist) annotated per entry by source — Default /
  Profile(group) / Sandbox (state.Allowlist extras) / HostService (`host.claude-sbx.internal:<port>`
  auto-entries from profile hostServices, port-scoped group).
- `add`: normalize domain (`host.com` / `*.host.com` only — `host:port` REJECTED here; port
  scoping is ports.json's job); reject if already effective; gateway-ready pre-check; add =
  `state.Allowlist ∪ {new}` (prior entries persist inside state.Allowlist — ComputeAllowlist union
  is idempotent); live apply FIRST (validate-swap-reconfigure; parse failure leaves live config
  AND state untouched), then persist `state.Allowlist = newEffective` + `PolicyHash` recomputed
  from `RenderPolicy(same request)` (byte-identical to warm refresh's computation — routing
  through RenderPolicy is the load-bearing detail).
- `rm`: reject default/profile entries ("can only be changed in profile config"); remove from
  state.Allowlist only; same live-apply-then-persist discipline. Mutation results are typed
  (Added/AlreadyPresent/Rejected/Failed) with operator messages.

## 19. CidrAllocator semantics (extends 02)

- Delegates "used" to state store (`ListAsync` → all persisted octets); scan [2..254]; exhaustion
  error: "CIDR allocator exhausted: every octet in [2, 254] is in use."
- Octet 1 reserved because `EgressGatewayIp(octet)` reuses the octet as the gateway's
  192.168.63.<N> address and 192.168.63.1 is the host vNIC; `EgressGatewayIp` throws
  ArgumentOutOfRangeException outside [2,254] naming the reserved .1.

## 20. Sizing grammar (VmDiskSizing)

- `TryParseSizeToBytes`: trailing letter K/k/M/m/G/g/T/t (IEC binary: K=1024, M=1024², G=1024³,
  T=1024⁴); bare number = bytes; numeric ≤ 0 or non-integer → false.
- `TryDetectDiskShrink(requested, goldenDiskString)`: shrink = requested < golden bytes; both
  parsed with the same parser; reported GB = floor(bytes/1GiB).
- `ResolveWorkspaceDiskSizeBytes(null|unparseable)` → 50 GiB default (never blocks).
- `SumSandboxAndWorkspaceDisk` (macOS helper — excluded, but parse it if porting `vm disk export`).

## 21. SMB mount host-side exacts (extends 10)

- Drive letter scan: `free-drive-letter.ps1` (D..Z, highest free).
- MPR P/Invoke contract: `WNetUseConnectionW(IntPtr.Zero, ref NETRESOURCE{lpRemoteName=\\<vm>.mshome.net\data, lpLocalName=<X:>, lpProvider=null}, lpPassword=<revealed>, lpUserName=agent, dwFlags=0, …)`; disconnect `WNetCancelConnection2W(name, 0, fForce: true)`.
- `ERROR_SESSION_CREDENTIAL_CONFLICT` (1219) → "disconnect with 'net use \\\\host /delete' and retry".
- `resolve-local-path.ps1`: convert a host path to its `\\?\`-prefixed local form (used by
  `vm sync`/workspace resolution).
- Go: syscall via `new_SUPER_WNetUseConnectionW` equivalent — declare
  `mpr.WNetUseConnectionW` with a Go struct; or fall back to `net use` subprocess with the
  Explorer-visibility caveat documented in 10.

## 22. NoCloud seed ISO generation (for doc 15's design)

- cidata volume label (ISO9660), files `user-data` (the rendered template) + `meta-data`
  (`instance-id: <golden-name>` + `local-hostname: <golden-name>`).
- instance-id MUST be stable per golden (the golden's cloud-init runs once); NEVER regenerate
  per clone (clones are seedless entirely — see 15).
- Go: build with `github.com/kdomanski/iso9660` (supports Rock Ridge) or minimal ISO9660 writer;
  plain 8.3 names also work with the NoCloud datasource.
- Whole-ISO regeneration per golden BUILD (content changes with the template hash anyway).

## 23. TemplateIncludeExpander contract

Regex `^([ \t]*)\{\{include:(.+?)\}\}[ \t]*$` (Multiline): directive must own its line; group 1
indent re-applied to EVERY non-empty line of the included content (empty source lines emitted as
truly empty); trailing newline produces a trailing empty split element which is dropped. Missing
include = readInclude throws = build-time error (never silent). Go: `regexp.MustCompile` with
(?m) + same re-indent.

## 24. Secret UX + storage

- Value input: hidden prompt (Go: `golang.org/x/term` ReadPassword) or `--stdin`; never argv;
  `Secret` wrapper, one-time Reveal; fingerprint logged (`len=N sha256_8=<8hex>`).
- Storage: `~/.claude-sbx/vm-secrets/<scope>/<logical>.bin`; MSAL Storage on Windows = DPAPI file.
  Go: `CryptProtectData` (CurrentUser) → file bytes; `CryptUnprotectData` on read. Scopes:
  `_global` (token `global`) and per-sandbox ids.

## 25. Profile UX

- Profile selection: interactive prompt at create (skipped when state already persists
  ProfileName; `--recreate` re-prompts; `--profile <name>|none` skips), profile default shown
  with cli-override indicator for --sql.
- `profile` verb family exists (ProfileCommand.cs) for profile management (create/rename/delete
  of local profiles); `local-overrides` is a synthetic `vm ls` entry, not a profile.
- Go: keep prompt + `--profile` + `none`; port the profile verb family only if needed.

## 26–35. Nice-to-haves (compact — port decisions inline)

26. **Console UX**: step headers `[N/18] <desc>`, SpinAsync spinner + live status text, success
    lines; WriteError vs WriteLine channels; RetryHelper. Go: tiny console pkg (fmt + `\r` spinner);
    keep the header format for parity.
27. **Diagnostics export**: logs + system info + merged config (templates, ports, dotClaude,
    profiles) + local overrides + `vm ls`/`version` output → zip `~/.claude-sbx/diagnostics/`;
    "review before sharing" warning (local config included).
28. **VsCodeRemotePlatformWriter**: JSONC-preserving edit of VS Code settings for the
    Remote-SSH platform; fail-closed-to-prompt when unparseable. Port only if `vm code` needs it
    (likely skippable v1).
29. **Usage/sessions**: 30s list timeout, 120s summary, HTML push null timeout, scripts repo
    `OctopusDeploy/Cloud-Authentication-Claude-Plugins`, cache `~agent/.cache/claude-sbx/model-usage`
    wiped each run, ref pin from local dotClaude settings. RECOMMEND: exclude `vm usage` from the
    Go port (private-repo coupling) unless the user wants it.
30. **EmbeddedResourceCache**: missing resource → loud InvalidOperationException. Go: `go:embed`
    compile-time error already covers drift; keep a small loader that panics loudly on bad names.
31. **Timestamps**: `yyyyMMdd-HHmmss` (usage/diagnostics file names); state timestamps are
    RFC3339 DateTimeOffset in JSON.
32. **Loader pattern**: HyperVScripts/GuestScripts/WindowsScripts load-by-stable-name + cache.
    Go: `embed.FS` + `fs.ReadFile` helper with loud missing-file error; reusable tree layout
    already matches.
33. **SessionsCommand / SessionIndexService**: docker-backend surface sharing SessionRecord —
    excluded from the Go port (confirm no vm dependency).
34. **vm stop --all**: covered in 17 addendum.
35. **NetworkPolicySource plumbing** (`MainPreReleaseOnlySource`/`VersionFilteredSource`):
    docker-backend oriented pre-release filtering of `networkAllow` — the vm path needs only the
    plain merged source; exclude.
