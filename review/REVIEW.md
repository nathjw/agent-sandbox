# Adversarial Review — claude-sbx Hyper-V Porting Analysis

Package reviewed: `/data/plans/agent-sandbox/` (analysis/00–17 + reusable/).
Source verified against: `/data/workspace/sbx/SbxSandbox/Claude.Sbx.Cli/`, `SbxSandbox/Vm/`, `SbxSandbox/shared/`, `SbxSandbox/profiles/`, `SbxSandbox/ports.default.json`.
Every factual claim below was checked against the C#/scripts; line references are to the source tree.

---

## 1. Verdict summary

The package is a **good skeleton with real gaps**. The reusable assets are complete and byte-exact
(verified by diff — every one of the 27 embedded LogicalNames in `Claude.Sbx.Cli.csproj` that
belongs to `vm-templates-and-scripts` or `shared` is present and identical; only `macos/*` is
excluded, correctly). The architectural narrative (golden-vs-clone, hash-gated refresh,
validate-before-swap, three-NIC lockdown, detached netplan apply, two-address host-service split)
is accurate and well-told.

However, a competent Go developer **cannot build the app from the analysis + reusable assets
alone**. The docs describe *what* each subsystem does but systematically omit the *contracts*:
exact state-schema field names/types, exact create-context handoffs between the 18 steps, exact
PowerShell argv construction (the docs get this **wrong** in a load-bearing way — see F1), exact
in-guest invocation shapes (three distinct ones, two of which the docs mis-describe), the
`GuestFilePusher`/`SshGuestCommandRunner` dual-transport seam, `VmConnectivityProbe` (its whole
Windows TCP-contract), the bare-`vm` run-vs-TUI dispatch, `vm sync`'s full coordinator semantics,
and roughly a dozen smaller helpers a Go dev would have to reverse-engineer. Overall rating for
the package as an implementation spec: **Thin-to-Sufficient; not yet buildable without re-reading
the C#.**

---

## 2. Per-doc ratings

| Doc | Rating | Notes |
|---|---|---|
| 00-index | Thin | Build order is broadly right but step 5–6 ordering is wrong (gateway readiness probe runs inside step 8, not after step 18; the "key invariants" list omits the two most port-breaking facts — the two-pass secret push defect and the gateway SSH user being `ubuntu`). "the 17 Hyper-V scripts work unchanged" — count is wrong, there are 17 ps1 in `scripts/hyperv` only when you exclude the 2 in `scripts/windows`; the 17 number is correct for hyperv/ (17 files, verified), but the reusable/ tree also carries 2 windows helpers not mentioned in the build order. |
| 01-golden-images | Thin | Content inventory of the templates is accurate (verified against the YAML). But the hash-input description is **wrong** (F2), the golden VM *name is suffixed per build* and persisted (not a fixed `claude-sbx-golden`), the `--timeout` launch flag and per-variant timeouts (900s/1200s) are absent, cloud-init exit 0/2 semantics live in doc 15 not here, and the golden build deletes the previously persisted golden (per-build suffixed names) — the doc implies one fixed golden. |
| 02-multipass-layer | Thin | The multipass command surface table is good, but the Go strategy section underplays the hard part: the C# services still call multipass for *exec/transfer everywhere*, and the docs nowhere give the complete inventory of `IMultipassService` call sites that must be re-pointed at SSH (the actual work item). Timeout policy values (30/120/300/60s) are not listed. |
| 03-hyperv-network | Sufficient (best doc) | Script parameter lists match the `.ps1` param blocks verbatim (verified each). Weight constants verified (AclWeights 1/100, offsets 1/2/10/20, DHCP 67, broadcast, 3600s idle). The addendum PowerShell mechanics is close but the invocation shape is wrong (F1). Missing: `ensure-internal-switch.ps1`/`remove-switch.ps1` param lists (trivial), `reconcile-external-switch` no-args signature, and `get-default-switch-host-ip.ps1` throwing behavior detail. |
| 04-guest-network | Sufficient | Netplan paths/shapes verified (`/tmp/01-private-nic.yaml`, `/etc/netplan/01-private-nic.yaml`, `10-egress`, `20-hostsvc`, mode 0600, metric 50, mtu 1360/1500). DEPRIO sentinel verified in the script. Missing: `WaitForDefaultRouteViaAsync`/`WaitForAnyIpAsync`/`WaitForInterfaceIpAsync` poll contracts (intervals, timeouts, what "settled" means); the masquerade 60s deadline is only in code. |
| 05-gateway-policy | Sufficient | Allowlist rendering contract verified (`allowlist_p<port>`, `allowlist_p8443_ports`, apex-exclusion emission, deny-all tail, dstdomain unquoted). Secret writer verified (0600 root:proxy, `sandbox_src`, `inject_<sanitised>_<seq>`, `_port` suffix). The documented two-pass defect is real (verified `SecretBindingOperations.PushMergedSecretsAsync` — pass 2 rewrites the whole include). Missing: `AllowlistEntry.Parse` full validation message set (URL-shape check runs BEFORE the port split), the `MetadataMarker`-style parse of stderr, and that the CA is a **combined** cert+key PEM at `/etc/squid/ssl_cert/sandbox-ca.pem` mode 0440 root:proxy (doc 05 says `ca.crt`+`ca.key` pushed; the combined PEM push is what Squid reads). |
| 06-sandbox-proxy | Sufficient | File table + htpdate flags verified byte-for-byte against `SandboxProxyConfigInstaller`. Order (mkdir first, daemon-reload, enable --now best-effort, restart docker if unit present) verified. Missing: the template uses composite-format `{0}/{1}/{2}` with **doubled braces** in the docker config.json — a Go port must reproduce the escaped output exactly; the `/etc/skel/.npmrc` target and the `claude-sbx-htpdate.service` unit NAME (not `htpdate.service` — the golden masks the stock one) are in code only. |
| 07-ssh-channel | Thin | The doc says "everything becomes SSH/SFTP" but the C# Windows path actually uses **scp** (not sftp) via `IVmSshInvocationFactory.BuildScpToGuest/BuildScpFromGuest` with staged-then-finalize semantics — doc title and content contradict the code (F3). Key probing is ed25519/rsa/**ecdsa** (doc omits ecdsa). Host-alias is `claude-sbx-<vmName>` (VM name, not id) — stated, good. Missing: `RunInteractiveAsync` for TTY, the `SshTarget.Gateway → ubuntu` user mapping (load-bearing: the gateway golden creates NO agent user — verified the template has no `users:` block), timeout values (scp 60s, finalize 30s). |
| 08-repo-sync | Thin | Model and gates described, but the exact `export-repo-bundle.sh`/`install-repo-bundle.sh` positional-arg lists (7 args each, in `$1..$7` order incl. `metadata_marker`), the `refs/claude-sbx/sync` ref name, sentinel identity (`claude-sbx sync <sync@claude-sbx.local>` — verified), `MetadataMarker = "CLAUDE_SBX_SYNC_METADATA"` (verified), bundle/index temp paths (`/tmp/claude-sbx-sync.bundle`, `/tmp/claude-sbx-sync-index`) and `--full` ⇒ `--force` implication are only in code. The gates list omits the reachability probe and the no-WorkspacePath refusal. |
| 09-create-run-flows | Thin | Step numbering matches the C# (verified all 18 Numbers + descriptions). But the doc's step-8 description is wrong (dnsmasq host-records are pushed in step 13 ApplyFirewallStep, not step 8 — F4); the ImportWorkspaceDiskStep (macOS-only, no header) and SetDebugPasswordStep (unnumbered tail between 17 and 18) insertions are not described; the per-step checkpoint contract (CheckpointAfterRun=false for 1–3, early write after step 3, step 4 stamps GoldenImageHash+WorkspaceDiskPath, step 8 PolicyHash, step 13 HostAccessPorts, step 16 WorkspacePath, step 17 ConfigBundleHash) is in code comments only; VmCreateContext fields (the data handoff!) are never enumerated. |
| 10-commands | Thin | Verb list is good and flags verified (vm new flags exact; `vm resize` has --cpus/--memory/--disk; secret add has --host/--port/--header/--scheme/--username/--service/--stdin/--json; desktop has --de/--desktop-environment/--clipboard; disk rm has --force; logs has --cloud-init-sandbox/--cloud-init-gateway/--follow). Two factual errors: `vm code` invocation (F5) and `vm recover` mechanics (F6). Also missing: bare `vm` run-vs-TUI dispatch rules, `vm gateway allow` exit-code mapping, gateway SSH alias suffix. |
| 11-configuration | Sufficient | Shape + hostServices semantics verified (`HostServiceEntry.Protocol` defaults Http; `IsGatewayMediated` = Http). Missing: exact `ConfigurationProvider` merge rules (doc itself says "check exact merge rules when porting" — acknowledged gap), `pentest` ports.json `targets: []` group, and that profile manifests live in `profiles/<name>/profile.json` with fields `sqlAutoStart`/`injectGitCredentials`/`imageVariant`/`requireRepoConsent` (imageVariant + requireRepoConsent are only in doc 14). |
| 12-host-services | Sufficient | dnsmasq include + hosts-block mechanics verified (`RenderDnsmasqInclude`, `HostsMarker = "# claude-sbx-host-services"`, temp-file+cat rewrite to preserve inode). Readiness probe 4-check contract verified exactly (is-active/ss/squid -k parse/deny-fires 403, 1s interval, 30s deadline). Golden build hash inputs **wrong** (F2). Missing: `GatewayHealthInspector`'s two extra rows (GatewayDiskUndersized warning exists beyond "disk nearly full"). |
| 13-dotclaude | Sufficient | Merge rules, exclusions, hash algorithm (path ∥ content, sorted) verified in `ClaudeConfigBundleService`. Push ownership problem verified. Missing: the bundle hash is TransformBlock streaming over concatenated bytes (trivial), and `IncludedHostClaudeMd` only-when-absent rule is correctly stated. |
| 14-gaps-second-pass | Sufficient | Verified: suffix charset lowercase+digits, 6 chars (`ShortIdGenerator`); state checkpointing after step 3; pentest profile fields; legacy guard semantics (`NetworkTopologyVersion is null` → refuse). Verified missing one detail: the git-identity persisted file is `<LocalDotClaudeDir>/git-identity.json` (not stated). |
| 15-vm-factory-design | Sufficient (for a design doc) | Good PoC list. Missing: NoCloud `meta-data` content shape (instance-id/local-hostname stated, but no sample bytes); what happens to the golden's NoCloud DVD on the clone (differencing disks inherit the DVD attachment — a clone would re-attach the cidata ISO; the C# clone path has no such problem since multipass strips it; the Go design must explicitly detach or the ISO content is harmless — needs a PoC item). Also missing: the actual `create-vm.ps1`/`remove-vm.ps1` scripts (correctly flagged as new work, but their param contract should be pinned here). |
| 16-misc-features | Thin | Remove step order verified (Stop+Delete → Purge → RemoveSwitch → CA → Secrets → State → SshConfig(no-op on Windows) → RdpFile → optional disk). Verified: remove is best-effort per step with `--force` semantics; elevation taken BEFORE the per-step spinners. Factual error: `DeleteSshConfigStep` is macOS-only and the Windows block is intentionally NOT pruned (doc says "go port should prune the marker-delimited block instead" — that's a design decision, fine, but the doc's "VERIFIED: macOS-only no-op on Windows" phrasing plus recommendation is confusing). `vm usage` timeouts (30s list, 120s summary, null for HTML push) only in code. |
| 17-cli-plumbing | Thin | Exit codes: 0/1/2 verified in `VmExitCodes`; **code 3 is missing** (`VmPlatformGuard.NotSupportedExitCode = 3` for unsupported platform) and `EnsureWindowsOnlyFeature` (also 3). Elevation: `vm new` and `vm rm` demand elevation at flow start (verified), **but `vm build` deliberately does NOT** (`VmBuildCommand` doc comment: "Deliberately does NOT call IElevationGuard") — doc 17 says elevation enforced for `vm build`; that is wrong (F7). Id resolution, `vm ls` data, `vm status`, lifecycle service all verified. Missing: `MultipassAvailabilityMarker` contract (persisted positive marker short-circuits the probe) and `VmEntryGate`'s exact exempt list (verified: ls, options, recover, disk.*, gateway.allow.*, secret.* — doc matches). |

---

## 3. Factual corrections (doc claim vs code reality)

**F1. PowerShell invocation mechanics (doc 03 addendum, doc 00 build order) — WRONG in a
load-bearing way.**
Doc: "Flag: `-Command <script> <args...>` — the script body and all positional args are joined with
spaces"; "build one joined string".
Code (`Services/Vm/PowerShellRunner.cs:42-57`): the args are `[-NoProfile, -NonInteractive,
-ExecutionPolicy, Bypass, -Command, "& { " + script + " }", "--", <escaped args...>]` — the script
is wrapped in `& { … }`, and the positional args are passed as **separate process arguments
AFTER a `--` separator**, each escaped with `EscapeForPowerShellCommand` (single-quote wrap with
`''` doubling; empty string → `''`; quoting only when the value contains whitespace, `'`, `"`,
`` ` ``, `,` or `;`). The binary resolution is `pwsh` probed first (with a real
`$PSVersionTable.PSVersion.Major` probe), falling back to `powershell.exe` on Windows only, else
throw "No PowerShell host found…". A Go port that joins script+args into one string will
mishandle empty-string sentinels (`''` = "omit this parameter") and multi-word values.

**F2. Golden build hash inputs (docs 01, 12) — WRONG.**
Doc 01: "hashes inputs (template bytes + included shared files)"; doc 12: "hash = SHA-256 over:
template bytes, ALL `{{include:}}`'d file bytes, image key, cpus/mem/disk, role label, CLI version."
Code (`Services/Vm/VmGoldenImageBuilder.cs:183-197`): the hash is
`Sha256Hex.FromUtf8("imageKey=" + spec.ImageKey + "\n" + expandedTemplate)` — image key and the
**EXPANDED** template body (includes inlined) only. `cpus/mem/disk/role label/CLI version` are
explicitly NOT inputs ("The CLI version is deliberately NOT an input — a CLI upgrade that leaves
the template bytes unchanged must not trigger a multi-minute golden rebuild"). A Go port copying
doc 12's hash inputs would rebuild every golden on every CLI upgrade.

**F3. `SftpGuestFileTransfer` is scp, not SFTP (doc 07).**
Doc: "Push: sftp upload to guest staging → move… use SSH/SFTP for everything".
Code (`Services/Vm/SftpGuestFileTransfer.cs:5-27`): the Windows path uses the **scp** binary via
`BuildScpToGuest`/`BuildScpFromGuest` (60s process deadline, 30s finalize deadlines), with
staging only when mode/owner require it, then `IGuestCommandRunner sudo mv/chmod/chown`. The
macOS path delegates to multipass transfer. There is no SFTP protocol implementation in the C#
at all — the class name is historical. Doc 07's "pull: size-verify" also needs checking: the
size compare lives in the multipass pull path, not in scp. For the Go port the
x/crypto/ssh + pkg/sftp recommendation is fine, but the analysis should say the C# contract is
"scp + staged finalize", and list the `GuestFilePusher` vs `SshGuestCommandRunner`/`SftpGuestFileTransfer`
dual-transport seam (ProxyAwareGuestExec multipass-vs-ssh switching) that collapses in Go.

**F4. dnsmasq host-record push step (doc 09 step 8) — WRONG.**
Doc: "8. ConfigureGatewayProxy — … dnsmasq host-records push (`GatewayHostRecordWriter`…)".
Code: `GatewayHostRecordWriter.WriteAsync` is called from `Steps/Vm/Create/ApplyFirewallStep.cs:158`
(**step 13**) and from `VmRefreshFlow.cs:273` (warm refresh, re-pushed every run when
hostAccess.Services.Count > 0 || state.HostServices.Count > 0). Step 8 pushes the allowlist
include + secrets + waits for gateway readiness. Doc 12's "Pushed in create step 13" is correct;
doc 09 contradicts it.

**F5. `vm code` invocation (doc 10) — WRONG.**
Doc: "`code --folder-uri vscode-remote://ssh-remote+<alias>/<path>`".
Code (`Services/Vm/VsCodeLauncher.cs:58`): `arguments = ["--remote", "ssh-remote+" + alias, remotePath]`
— i.e. `code --remote ssh-remote+<alias> <remotePath>`. No folder-uri, no vscode-remote scheme.
Also missing from doc 10: the `remote.SSH.remotePlatform` pre-seed writer
(`Services/VsCode/VsCodeRemotePlatformWriter.cs`) that stops VS Code prompting for the remote
platform, including its JSONC-preserving edit contract.

**F6. `vm recover` WSL mechanics (doc 10) — WRONG.**
Doc: "`wsl --mount --vhd <path> --partition 1`".
Code (`Services/Vm/WslMounter.cs:98`): `arguments = ["--mount", "--vhd", vhdxPath, "--type", "ext4"]`
— **no `--partition` flag at all**; the filesystem type is ext4 and WSL2-with-a-v2-distro is a
prerequisite (availability probe via `wsl -l -v` VERSION column). Unmount is best-effort
idempotent (`wsl --unmount <path>`, not-mounted tolerated).

**F7. Elevation enforcement set (docs 17, 16) — partially WRONG.**
Doc 17: "Refused verbs: `vm new`, `vm rm`, `vm build`".
Code: `VmCreateFlow.cs:127` and `VmRemoveFlow.cs:77` enforce elevation; **`VmBuildCommand.cs:28`
explicitly does NOT** ("Deliberately does NOT call IElevationGuard: the build itself runs as…").
`vm run` demands elevation only conditionally when `VmRefreshFlow.IsHostAccessChangePending`
(`VmRunFlow.cs:157-163`, comparing BOTH `HostAccessPorts` and the resolved `HostServices` list).
Also the doc omits exit code 3 (platform guard / Windows-only feature guard, `VmPlatformGuard.cs:11`).

**F8. Gateway golden sizing (doc 02) — WRONG cpus count for the doc's own claim.**
Doc 02: "`claude-gw-golden` (2 GiB / 8G / 2 cpus…)" — that matches code. But doc 12 says
"sandbox `claude-sbx-golden` 2 cpu? (GoldenVmCpus — check constant) / 2G / 15G; gateway 2/2G/8G".
Code: `GoldenVmCpus = 2`, `GoldenVmMemory = "2G"`, `GoldenVmDisk = "15G"`; gateway golden tracks
`DefaultGatewayCpus=2 / "2G" / "8G"`. Verified correct; the "(check constant)" hedge in doc 12 is
now answerable: 2 cpus. Pentest golden: 8 cpus / 8G / 30G, launch timeout 1200s vs 900s
(`SandboxConstants.cs:352-368`) — doc 14 states mem/disk but not cpus/timeout.

**F9. Golden VM name is suffixed per build, and the build DELETES the previous golden — missing.**
Doc 01/02 present goldens as fixed names (`claude-sbx-golden`). Code
(`VmGoldenImageBuilder.cs:19-25, 160`): every rebuild launches under a fresh
`<base>-<ShortIdGenerator suffix>` and the suffixed name is persisted in
`VmBuildInfo.GoldenVmName` (`~/.claude-sbx/.vm-build-info.json` keyed `sandbox`/`gateway`/`pentest`
— `VmBuildInfoSet.cs:13,16`). A stale golden name in state would clone from a deleted VM; the
Go port must replicate both the naming and the persisted-name lookup.

**F10. Squid cache sizing contract numbers (doc 01/12) — incomplete.**
Doc 01: "1500 MB cache + GatewayDiskHeadroomMb must fit inside the gateway disk size".
Code adds two more pinned numbers the Go port must preserve and re-assert in a test:
`GatewayDiskHeadroomMb = 2500` and `GatewayBaseImageFootprintMb = 2400`
(`SandboxConstants.cs:481,489`), with the full budget breakdown in the `DefaultGatewayDisk`
remarks. Also `cache_swap_low 80 / cache_swap_high 90`, `maximum_object_size 64 MB`,
`refresh_pattern … 43200 100% 43200 override-expire ignore-no-store` + `0 20% 4320` — all
verified in the template; the doc's "30-day" phrasing maps to 43200 min but the literal is what
matters.

**F11. htpdate unit — the unit NAME and flags are right, but the doc omits the golden-side
masking and the `[Install]` section.**
Code/template: the golden **masks the stock `htpdate.service`** (its symlink target is exactly
where a unit of that name would live) and the per-sandbox unit is
`claude-sbx-htpdate.service` with `After/Wants=network-online.target`, `Type=simple`,
`Restart=always`, `RestartSec=30`, `RuntimeMaxSec=900`, `WantedBy=multi-user.target`
(`SandboxProxyConfigInstaller.cs:289-296`). Doc 06 lists only the ExecStart + Restart block.
Also `-P <gw>:3128` uses the gateway IP and port, and the sources are `https://` URLs
(scheme matters — port 443 via CONNECT).

**F12. `VmConnectivityProbe` — almost entirely missing from the analysis.**
Doc 09 mentions it once. Code (`Services/Vm/VmConnectivityProbe.cs`): Windows probes
`<sandboxVmName>.mshome.net:22` with 6 attempts × 2s connect timeout + 2s delay (~22s worst
case), then best-effort enriches the diagnostic with the Default-Switch IP discovered from
multipass, explicitly excluding `10.42.*` addresses from that discovery
(`InternalVnicIpPrefix`). The unreachable diagnostic format string is pinned (tokens 0-5).
The Go port needs an equivalent TCP probe + diagnostic; the `.mshome.net` name exists only
because the VM is on the Default Switch — the Go design (doc 15) must state what the
equivalent DNS name is for a Hyper-V-native VM (it still is `.mshome.net` if the mgmt NIC is
on the Default Switch, so this survives, but the probe should be re-pointed at whatever the
SSH alias resolves to).

**F13. `GatewayReadinessProbe` proxy host — the doc says "the gateway's privnet IP" — verified
correct, but the poll shape (re-run ALL four checks each cycle, short-circuit at first failure
per cycle) and the "exception during a check = synthetic failing result, keep polling" rule
(`GatewayReadinessProbe.cs:158-170`) are missing. `vm status` runs the same list without
short-circuit — verified in `GatewayChecks.cs` remarks.**

**F14. Secret include value files — doc 05's addendum is right about the two-pass defect but
misses the value-file mechanism.** `SecretBindingOperations.cs:90` documents that secret VALUES
also live on the gateway at `/etc/agent-secrets/<LogicalName>` (keyed by logical name, read by
the include renderer path). The doc's claim that the include inlines values via
`request_header_add` is correct; whether `/etc/agent-secrets` is written by the current writer
needs a follow-up check in the Go port (the constant survives in comments).

**F15. `vm ls` JSON + orphan VMs (doc 17) — incomplete.** Code: `--json` emits the state list
(`VmLsCommand.cs:86-100`); live state comes from `IVmLifecycleService.ListAsync` (state files +
cached lifecycle snapshots), not a direct Get-VM scan. Orphan VM scanning exists for the remove
flow only (doc 17 is right). The Go port's `vm ls` needs the lifecycle-cache TTL (10 min
default, `VmLifecycleCache.cs`) or a Get-VM reconciliation.

**F16. Egress strategy reconcile pairing (doc 04) — verified correct but incomplete.** External
topology: `reconcile-external-switch.ps1` takes ONLY `<Switch>` (verified
`scripts/hyperv/reconcile-external-switch.ps1` param block), so the warm path has no NIC arg —
doc 04 says this; also `ensure-host-nat.ps1` runs in BOTH topologies (external needs the static
192.168.63.1 for the host-services hop; NetNat created-but-unused). Verified. Missing: the
`NatEgressStrategy`/`ExternalEgressStrategy` `EnsureAsync` vs `ReconcileAsync` split (create
vs warm) and that `ReconcileHostUplinkAsync` is best-effort/swallowed in `vm run`
(`VmRunFlow.cs:128`).

**F17. `HostServiceNames` — the doc names both hosts; code adds the exact constants:
`HostServiceNames.HostName = "host.claude-sbx.internal"`,
`DirectHostName = "direct.host.claude-sbx.internal"`, and `GuestShell.NoProxyValue =
"localhost,127.0.0.1," + DirectHostName` — the NO_PROXY constant flows into
`SandboxProxyConfigInstaller` files via `{2}`. Verified. Missing from docs: the dnsmasq include
emits BOTH names in ONE `host-record=` line with the sandbox-side address
(`GatewayHostRecordWriter.cs:87`), plus the two comment lines.**

**F18. `vm gateway allow add/rm` persistence + re-push semantics (doc 10) — incomplete.** Code
(`GatewayAllowlistService.cs`): add validates via `AllowlistEntry.Parse`, persists to
`state.Allowlist` (sandbox extras only — default/profile entries are NOT copied), re-renders +
re-pushes the include via the policy writer; remove refuses with a specific message when the
entry is part of default/profile policy ("it is part of the default/profile policy and can only
be changed in profile config") and refuses when the gateway is not running
(`GatewayAllowlistService.cs:271`). Exit-code mapping: Added/Removed/AlreadyPresent → 0,
NotFound/Rejected/Failed → 1 (`VmGatewayAllowCommand.cs:89-98`). `list` annotates each host by
source (Default/Profile/SandboxAdded) with the profile group. None of this is in the docs.

**F19. Bare `vm` dispatch (doc 10 row "vm [<id>]") — incomplete.** Code
(`Commands/VmCommand.cs:69-150`): subcommand names take precedence over an optional hidden `id`
argument; no id and cwd-basename-uninferable → falls through to the TUI (excluded from the
port, so Go should instead error); no explicit id and no state for the inferred id → TUI (Go:
error or guidance); the bare path runs the entry gate itself because the wrap-decorator never
touches the parent action. `--fast`/`-w` are accepted on bare `vm` for parity but have no
effect when it lands on the TUI.

**F20. `ApplyBootstrapStep` (doc 09 step 12) — the git identity is applied via
`SandboxToolingInstaller.ApplyGitIdentityAsync` as
`git config --global user.name <q> && git config --global user.email <q>` (each value
SingleQuote'd), run as agent through ProxyAwareGuestExec; hash = `Sha256Hex(name + "\n" +
email)` (`VmSeedHashes.cs:43`); persistence is `<LocalDotClaudeDir>/git-identity.json`. Doc 09
says "quoted POSIX single-quote" — right mechanism, missing the hash input and the persisted
file.**

---

## 4. Missing topics (prioritized)

### Blockers (a Go dev would build the wrong thing or stall)

1. **Exact PowerShell argv contract (F1)** — including `--` separator, `& { … }` wrap, the
   escaper's full trigger set (whitespace/`'`/`"`/`` ` ``/`,`/`;`), empty→`''`, and the pwsh
   probe (run a real `-Command $PSVersionTable.PSVersion.Major` probe before deciding the
   binary). Every Hyper-V script call depends on this.
2. **Golden-hash inputs + suffixed golden names + persisted build-info set** (F2, F9): exact
   hash string (`"imageKey=<key>\n" + expandedTemplate`), per-build suffix, per-image keys
   (`sandbox`/`gateway`/`pentest`), `ClaudeSbxVersion` informational-only, selective
   `--images` rebuild preserving unselected entries.
3. **`VmCreateContext` — the 18-step data handoff.** Fields used across steps: Id, VSwitchName,
   Octet, SandboxIp, GatewayIp, SandboxVmName/GatewayVmName (+suffixes), SandboxGolden
   (ContentHash), GatewayGolden, WorkspaceDiskPath, NetworkType, DebugPassword, Input
   (id/workspace/profile/sql/path/repo/branch/sizing/externalNic/…), State (running record),
   CheckpointAsync. Without this enumeration the Go step pipeline cannot be written from doc 09.
4. **The three in-guest invocation shapes and when each applies** (`GuestShell.cs`):
   (a) `RootBashScriptInvocation` = argv `[sudo, bash, -c, <body>, <name>, args…]` — NO login
   shell, NO base64, `$0` labels the script (this is what runs prepare-workspace-disk.sh and the
   masquerade script); (b) `AgentLoginShellCommand` = `sudo -iu agent bash -lc
   <SingleQuote(innerScript)>` — TWO shell layers, inner must be whole-wrapped;
   (c) `WrapScriptWithArgs` = `echo <base64> | base64 -d | bash -s -- 'a1' 'a2'…` — REQUIRED
   whenever a multi-statement body rides `sudo -iu agent bash -lc` (the outer login shell would
   expand `$var` at empty scope). Plus `PythonScriptStdinInvocation` = base64 → `python3 -`
   with SingleQuote'd argv (used by `list-claude-sessions.py`/`merge-claude-json.py`).
   Doc 07 documents only shape (a) and calls it "the" pattern.
5. **`GatewayFilePusher`/transport seam.** `IGuestFilePusher` (multipass exec-based: host temp
   file `claude-sbx-push-<hex>`, optional restricted perms, transfer to `/tmp`, `sudo mv`,
   chmod, chown, plus `RestartUnitIfPresentAsync(vm, unit, daemonReloadFirst)` semantics) vs
   `IGuestCommandRunner` (ssh-based). The Go port collapses both onto SSH but must keep the
   staged-finalize + host-temp-perms contract for secrets.
6. **State schema, field-by-field** (docs 09/17 give a prose list): exact JSON names, defaults,
   and the backing-field guards (`HostAccessPorts`/`HostServices`/`Workspaces` deserialise null
   → must be treated as empty), `Status` + `NetworkType` persisted as **enum names** via
   `JsonStringEnumConverter`, `SchemaVersion = 1`, `NetworkTopologyVersion = 1`, all hash fields
   (CaMaterialHash/ConfigBundleHash/GitIdentityHash/SecretsHash/PolicyHash/GoldenImageHash/
   DesktopToolingHash), `HostVnicIpApplied`, `SqlAutoStart`, `DesktopEnvironment`,
   `HostSyncDirectory`, `MacPf*` (excluded), `LastCompletedStep(Name)`. Plus the atomic-write +
   `.bak` fallback + `.lock` + `.tmp` machinery (`VmStateStore`, `AtomicJsonFile`,
   `AtomicFileLock`) and the `ListAsync` non-recursive `*.json` glob that the dot-prefixed
   `.lifecycle-cache` dir name exists to dodge.
7. **`VmSeedHashes` exact canonical forms** (docs say "canonical-JSON sha256" — they are NOT
   JSON): policy = sha256(renderedBody); CA = sha256(certPem + "\n" + keyPem); git identity =
   sha256(name + "\n" + email); secrets = sha256 over lines
   `{LogicalName}\t{TargetHostPattern}\t{HeaderName}\t{Scheme}\t{BasicUsername}\t{sha256(value)|<missing>}\n`
   sorted Ordinal by (LogicalName, Target, Header). Uppercase hex throughout (`Sha256Hex`).
8. **`vm sync` coordinator full semantics** (doc 08 is a summary): `--full` ⇒ `--force`;
   already-in-sync noop fires even under --force but is BYPASSED by --full; stash-on-force on
   both host and guest with recovery hints; the reachability probe before any transfer; the
   no-WorkspacePath refusal; post-mirror best-effort `git fetch origin`; pull direction
   mirrors VM→host with the same gate set mirrored; inspect-before-apply on BOTH sides
   (`IGuestRepoBundleApplier.InspectAsync`); the marker-block parse contract (lines before the
   marker ignored; missing marker = fail-closed is_git_repo=false).
9. **WaitCloudInitStep + CloudInitDiagnostics contract**: per-VM `cloud-init status --wait`
   exit 0=success / 2=degraded-done warn+continue / else fail with `--long` output; on failure
   dump first 20 lines of the long status + last 100 lines of `/var/log/cloud-init-output.log`
   via `sudo tail -n 100`; `(no output captured …)` note when empty; `CloudInitFailedException`
   message shape ("cloud-init failed on N VM(s): <role> VM '<name>' exit <code>…").
10. **`vm exec` exit-code + option contract** (`VmExecCommand.cs`): NoArgs exit = 2 (not 1),
    elevation gate returns 5, `-w` workspace resolution, captured (not streaming) execution,
    exit code propagation via the ssh runner's result. Also `vm ssh --write` print-vs-write
    modes and the exact block content.

### Important

11. `HyperVHostVnicLockdownGuard` exact behavior: compare `state.HostVnicIpApplied` to
    freshly-resolved Default-Switch IP; heal when drifted AND direct ports exist; outcomes
    Unchanged/Repaired/ElevationRequired; the `vm run` "heal-and-thread-the-marker" pattern
    (`VmRunFlow.cs:108-120` — the state re-save would otherwise revert the marker, which was
    bug #85); the "Re-applied host-access firewall rules (Default Switch host IP changed: {old}
    → {new})." message.
12. `vm new`/`vm rm` flow-level error envelopes: the orchestrator's typed catch blocks
    (`CloudInitFailedException` → rich dump; `ProxyAwareStepFailedException` → step label +
    stderr; catch-all), and `--recreate` = remove-with-disk-preserve then create.
13. The `_global` scope: reserved id `_global`, command-line token `global`
    (`SandboxConstants.cs:378-386`), rejected as a sandbox `--name` via
    `IsReservedSandboxId` (ordinal, case-sensitive); `Vm new` refuses it early
    (`VmCreateFlow.cs:111-118`).
14. `vm desktop` exact install scripts: `XfceDesktopPackages`/`GnomeDesktopPackages`, xsession
    bodies, `adduser xrdp ssl-cert`, `sed max_bpp` (note: `/etc/xrdp/xrdp.ini` — doc 10 says
    `xrdi.ini`, typo), dconf profile + keyfile paths, tracker mask, chpasswd staging file
    `/root/.claude-sbx-desktop-password`, DE switch semantics, `RdpPortWaiter` bounded TCP
    connect. Also the desktop password charset/length (verified `SmbShareConfigurer`-style
    generation for SMB: 24 chars from
    `ABC…abc…0-9-_=+.`; desktop password provider mirrors it — verify charset in port).
15. `vm logs` shapes: `sudo cat /var/log/cloud-init-output.log` (bounded) vs
    `sudo tail -f -n 200 …` (follow) — **the follow form includes `-n 200`** (doc 10 says "tail
    `/var/log/cloud-init-output.log`"); `vm gateway logs` = `sudo tail -F
    /var/log/squid/access.log` (`-F` = rotation-safe), plus the ProxyLogFormatter parse of the
    `sbxnohdr` columns and its verdict/color rules (2xx/3xx green incl. `NONE_NONE/200`
    bumped-CONNECT; `TCP_DENIED`/403 → BLOCKED label; red otherwise).
16. `ElevationGuard` message text (the exact Windows remediation paragraph — operators see it),
    `VmPlatformGuard.EnsureWindowsOnlyFeature(featureName)` for `vm desktop`/`vm mount` (exit 3).
17. `MultipassAvailability` positive marker (`.multipass-available.json`) — Go replacement
    should keep the shape: probe once, persist the marker, skip subsequent probes.
18. `GatewayAllowlistService` (F18) and the `GatewayPolicyWriter.ComputeAllowlist(profileName,
    additionalAllowedHosts)` merge order + hostServices auto-entry
    `host.claude-sbx.internal:<port>` (port-scoped group) — verified in code.
19. `CidrAllocator` exhaustion error message + delegate-to-state-store semantics; octet reuse
    for the egress IP with the `[2,254]` bound and `VmNames.EgressGatewayIp` throw message.
20. Sizing: `VmDiskSizing.TryParseSizeToBytes` (K/M/G/T binary units, bare number = bytes,
    numeric ≤ 0 rejected), `TryDetectDiskShrink` (compare vs the VARIANT golden disk string),
    `ResolveWorkspaceDiskSizeBytes` (unparseable → 50 GiB default, never blocks), the macOS
    `SumSandboxAndWorkspaceDisk` helper (excluded but part of the type).
21. `Free drive letter`/`resolve-local-path` PowerShell helpers (in reusable/) + the MPR
    P/Invoke contract: `WNetUseConnectionW(IntPtr.Zero, ref NETRESOURCE, password.Reveal(),
    userName, dwFlags:0, null, ref bufferSize, out _)`; `WNetCancelConnection2W(name, 0,
    fForce)`; ERROR_SESSION_CREDENTIAL_CONFLICT message; drive-letter scan D..Z.
22. NoCloud seed ISO generation details for doc 15: exact `meta-data` (instance-id must equal
    the golden name; regenerate per golden build, never per clone), volume label `cidata`,
    ISO9660 with Rock Ridge or plain 8.3 names both work with cloud-init's NoCloud datasource.
23. The `TemplateIncludeExpander` regex contract (`^([ \t]*)\{\{include:(.+?)\}\}[ \t]*$`,
    Multiline; indent re-applied per non-empty line; trailing-newline element dropped) and that
    a missing include is a build error.
24. `vm secret` UX: hidden prompt via Spectre (Go: term without echo), `--stdin` alternative,
    never argv; `Secret` wrapper with one-time Reveal; per-scope dirs
    `~/.claude-sbx/vm-secrets/<scope>/<logical>.bin`; MSAL Storage on Windows = DPAPI file
    (with `WithMacKeyChain`/`WithLinuxKeyring` variants — Go needs only the DPAPI path; note
    the factory is `[SupportedOSPlatform("windows")]`-gated).
25. Profile selection UX: prompt on create, skip when a profile is already persisted in state,
    `--profile` flag, `none` profile, `local-overrides` synthetic entry, profile-management
    surface (create/rename/delete) — the TUI parts are excluded but the CLI `profile` verb
    family exists (`ProfileCommand.cs`) and the state stores `ProfileName`.

### Nice-to-have

26. `ConsoleOutput`/`ConsoleHelper` UX (step headers `[N/18]`, SpinAsync, success lines,
    WriteError vs WriteLine channels, `RetryHelper`).
27. `DiagnosticsExportService` contents (verified: logs, system info, merged config, `vm ls` +
    `version` output; local config included with a warning).
28. `VsCodeRemotePlatformWriter` JSONC-preserving settings edit + fail-closed-to-prompt rule.
29. `list-claude-sessions.py` 30s timeout, `VmUsageReportService` 120s summary + null timeout
    for the HTML push, `ScriptsRepoSlug`, cache dir `~agent/.cache/claude-sbx/model-usage`
    wiped each run, ref pin from local dotClaude settings.
30. `EmbeddedResourceCache` (load-once cache; missing resource → InvalidOperationException with
    a loud message) — the Go `go:embed` equivalent is trivial but the missing-resource contract
    is worth keeping for template drift.
31. Timestamps: `SandboxConstants.TimestampFormat = "yyyyMMdd-HHmmss"` (usage/diagnostics),
    `VmTimestampFormat` for state (`DateTimeOffset` in JSON).
32. `HyperVScripts`/`GuestScripts`/`WindowsScripts` loader pattern + the csproj LogicalName
    mapping (the reusable tree's directory layout already matches — keep it).
33. `SessionIndexService` / `SessionsCommand` (docker-backend surface — excluded, but it shares
    `SessionRecord` with the vm usage path; confirm exclusion).
34. `vm stop --all` semantics (authoritative running-VM snapshot; skip confirmed-stopped
    sandboxes; per-sandbox best-effort).
35. `NetworkPolicySource`/`MainPreReleaseOnlySource`/`VersionFilteredSource` — config-source
    plumbing for `networkAllow` (docker-backend oriented; check what the vm path needs).

---

## 5. Reusable-asset issues

- **Completeness: PASS.** Every file under `Vm/scripts/{guest,hyperv,windows}` and all three
  templates plus all four `shared/` files are present in `reusable/` and byte-identical
  (`diff` verified). The two macOS pf resources
  (`macos/claude-sbx-pf-restore.sh`, `macos/com.octopusdeploy.claude-sbx.pf.plist`) are
  correctly excluded per the port scope.
- **pentest-golden template** is present (285 lines, matches the doc 14 claim of 285) and the
  doc's tool list is accurate (26 mentions of nmap/nikto/sqlmap/ffuf/nuclei/httpx/subfinder/
  jwt_tool/awscli etc.). Decision pending (keep/drop) is correctly flagged.
- **Missing from reusable/ but referenced by the analysis**: none for scripts. However the
  docs 15 design requires NEW scripts (`create-vm.ps1`, `remove-vm.ps1`) that are correctly
  described but not drafted — worth drafting in the reusable tree so the Go port can go:embed
  them unchanged.
- Doc 03's claim "796 lines" for `Vm/scripts/hyperv/*.ps1` verified exactly (796 total).
- One nit: `reusable/vm-templates-and-scripts/` mirrors the source layout including the
  `scripts/` level, while `reusable/shared/` mirrors `SbxSandbox/shared/` — consistent, but the
  analysis should pin the go:embed LogicalName mapping (`golden/*.template`,
  `scripts/guest/*`, `scripts/hyperv/*`, `scripts/windows/*`, `shared/*`) because the C#
  loader keys on those exact strings (`HyperVScripts.cs`, `GuestScripts.cs`).

---

## 6. Coherence issues

1. **Doc 09 step 8 vs doc 12** contradict on where dnsmasq host-records are pushed (F4).
2. **Doc 07** calls the channel "SSH/SFTP" throughout while the code (and doc 07's own
   multipass remark) is scp-based; the Go recommendation (x/crypto/ssh + pkg/sftp) is fine but
   the doc should say "the C# contract is scp + staged finalize; SFTP is an acceptable Go
   replacement as long as the staged-finalize and host-temp-perms contract is preserved."
3. **Doc 10's `xrdi.ini`** is a typo for `xrdp.ini` (verified `DesktopInstaller.cs:76`).
4. **Doc 17** exit-code table omits 3 and wrongly includes `vm build` in the elevation set (F7).
5. **Doc 00 build order** step 5 says "CA (05)" and step 6 "gateway policy/secrets" — in the C#
   the CA install (steps 7/11) precedes the policy push (step 8) on the gateway; the Go build
   order should mirror create-step order to avoid pushing a policy include before the CA exists
   (the squid.service drop-in only runs `squid -z` at first start after the CA lands).
6. **Doc 01** says "Build runs as the multipass user against the host's direct internet — no
   Hyper-V cmdlets, no ACLs, no per-sandbox CA." Correct for the C#, but the Go replacement
   (doc 15) needs the Default-Switch NIC + DHCP wait at build time — a new failure surface the
   doc doesn't carry into doc 15's PoC list beyond item 3.
7. **Doc 14 vs doc 16** on `DeleteSshConfigStep`: doc 14 says "macOS `config.d` include
   mechanism excluded", doc 16 says "go port should prune the marker-delimited block instead"
   — both true, but the recommendation contradicts the C# behavior (Windows intentionally does
   not prune). Decide and state it once.
8. **Doc 12** "Per golden (sandbox + gateway, optionally pentest — excluded from port)" vs
   **doc 14** "Go port decision needed: keep pentest variant (2nd golden) or drop." The docs
   should converge on one recommendation; note that `vm build` with `imageKeys: null` builds
   ALL three goldens today (`VmBuildCommand.cs:75-77`), so dropping pentest is a behavior change
   to document.
9. **Doc 11** defers "exact merge rules" to the porter; this is the single most user-visible
   configuration behavior — it should be specified (union per networkAllow group key,
   hostServices/publish concatenate, last-wins scalars; verified shape but not the merge
   function itself — see `ConfigurationProvider`/`NetworkPolicySource`).

---

## 7. Recommended next actions (ordered)

1. **Patch the PowerShell-runner contract** (F1) into doc 03's addendum and doc 00 — it is the
   first thing every Hyper-V call goes through.
2. **Patch the golden-hash inputs + suffixed golden names + build-info set** (F2/F9) into docs
   01/12, and add the pentest keep/drop decision.
3. **Add a new doc (or extend 09) enumerating `VmCreateContext` and the per-step checkpoint
   contributions** (which step stamps which state field; CheckpointAfterRun flags; the early
   post-step-3 write; the ImportWorkspaceDiskStep/SetDebugPasswordStep insert points).
4. **Add the three GuestShell invocation shapes + GuestFilePusher contract** as an addendum to
   doc 07, including base64-shielding rationale and the PythonScriptStdinInvocation form.
5. **Write the state-schema doc**: field-by-field JSON shape, enum-as-string persistence,
   defaults/null-guards, atomic-write/lock/backup mechanics, lifecycle-cache layout.
6. **Correct F5 (vm code), F6 (vm recover), F7 (elevation set + exit code 3), F4 (host-records
   step), xrdp.ini typo.**
7. **Write a `vm sync` doc** covering the coordinator's full gate set, --full semantics, stash
   hints, marker parse, and per-direction differences.
8. **Add the CloudInit wait/diagnostics contract** (exit codes, --long dump, output-log tail)
   to doc 09 or 01.
9. **Add missing services one-pagers**: VmConnectivityProbe, HyperVHostVnicLockdownGuard,
   GatewayAllowlistService (add/rm/list + exit codes), VmDiskSizing parser, ShellQuoting,
   SshKeyInstaller key probing/ecdsa/generation, MultipassTimeoutPolicy values, bare-`vm`
   dispatch, `vm gateway logs` formatter.
10. **Draft the two new Hyper-V scripts** (`create-vm.ps1`, `remove-vm.ps1`) into
    `reusable/vm-templates-and-scripts/scripts/hyperv/` with pinned param blocks, so the Go
    port embeds them like the existing 17+2.
11. **Decide and document the sshd/2222 question for the Go port**: the C# `SandboxSshPort=2222`
    constants belong to the docker backend's `sbx` SSH path, NOT the vm backend (vm backend SSH
    is :22 over .mshome.net) — make sure doc 07/10 don't mislead (they currently don't mention
    2222; keep it that way and note the exclusion).
12. **Re-run the per-doc ratings** after patches; target Sufficient for 07/08/09/10/17 before
    starting the Go build.


---

## 8. Patches applied AFTER this review (2025-09-30 — by the main session)

- F1 → analysis/03 addendum rewritten (full argv incl. `--`, `& { … }`, probe; escaper kept).
- F2/F9 → analysis/01 + 12 corrected (hash = imageKey + expanded template ONLY; suffixed
  golden names + build-info shape).
- F4 → 09 + 12 aligned on step 13.
- F5 → 10 (`code --remote ssh-remote+<alias>`).
- F6 → 10 (no `--partition`; `--type ext4`).
- F7 → 17 (exit 3 added; vm build unelevated).
- F3 → 07 (scp staged-finalize contract; gateway SSH user `ubuntu`; Go recommends `agent`
  everywhere — decision noted).
- xrdp.ini typo → 10 fixed.
- Blockers 1–10 → analysis/18 (PS argv, build-info, VmCreateContext + VmContext fields, four
  guest invocation shapes + ShellQuoting, pusher/runner seam + RestartUnitIfPresent,
  field-by-field state schema + atomic-write/lock, VmSeedHashes canonical forms, full vm sync
  semantics, CloudInit wait/diagnostics contract, vm exec contract, timeout map).
- Important 11–25 + nice-to-haves 26–35 → analysis/19.
- New scripts drafted into reusable/: `scripts/hyperv/create-vm.ps1`, `remove-vm.ps1`.
- Coherence: doc 11 merge rules VERIFIED (deep-merge replaces whole groups/arrays; local
  profile ports.json wins over built-in), doc 14 single source for pentest-keep + ssh-config-
  prune decisions, doc 15 build-time DHCP failure-mode note, doc 00 CA-before-policy order note
  + go:embed logical-name mapping pinned.
- Remaining open user decisions: pentest keep (recommendation: keep — recorded in 14), vm usage
  (recommendation: drop), Velopack replacement.
