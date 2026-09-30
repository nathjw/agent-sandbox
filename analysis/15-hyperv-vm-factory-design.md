# 15 — Go Hyper-V VM Factory Design (replacing multipass launch/clone/set)

This is NEW functionality (today multipass does it all). Design derived from the constraints the
existing pipeline imposes — what the create flow (09) requires of "launch", "clone", "set", "get".

## Constraints inherited from the existing design

1. Golden = an Ubuntu 24.04 VM with cloud-init run ONCE (golden build), then kept **Stopped** forever
   as a clone source; `vm build` rebuilds only when the hash changed.
2. Clone must be fast (~5s today) and must boot WITHOUT cloud-init (clones get no seed; all
   per-sandbox config is pushed over SSH afterwards).
3. Per-clone sizing (cpus/memory/disk) applied while Stopped, disk grow-only.
4. NICs are cold-attached BEFORE start (Hyper-V `Add-VMNetworkAdapter` on a stopped VM) so the guest
   enumerates them on first boot; MACs are then read for the netplan push.
5. A separate dynamic VHDX workspace disk (SCSI) is created + attached while stopped.
6. `cloud-init status --wait` semantics needed only for the golden build (exit 0 clean / 2 degraded /
   other → fail with `--long` diagnostics).
7. VM names must be DNS-label-safe (`.mshome.net`), 6-char suffix per create.

## Proposed design: base VHDX + NoCloud seed + differencing disks

**Golden build (`vm build`):**
1. Download once per host: Ubuntu 24.04 cloud image VHDX (canonical,
   e.g. `noble-server-cloudimg-amd64.vhdx` from cloud-images.ubuntu.com) into
   `~/.agent-sbx/base/` (hash-verified, resumable) — new state root per doc 20.
2. Render the golden cloud-init template → write as NoCloud **cidata ISO**
   (`user-data` + `meta-data` with `instance-id: <golden-name>`, `local-hostname`). In Go:
   build an ISO9660 image (e.g. github.com/kdomanski/iso9660 or a minimal hand-rolled writer —
   the cidata layout is trivial: `/user-data`, `/meta-data`, volume label `cidata`).
3. Create the golden VM:
   ```powershell
   New-VHD -Differencing -ParentPath <base.vhdx> -Path <golden.vhdx> -SizeBytes <disk>
   New-VM -Name <golden> -Generation 2 -MemoryStartupBytes 2G -VHDPath <golden.vhdx>
   Set-VMProcessor -VMName <golden> -Count 2
   Add-VMDvdDrive -VMName <golden> -Path <cidata.iso>          # NoCloud seed
   Add-VMNetworkAdapter -VMName <golden> -SwitchName 'Default Switch'
   Set-VMFirmware -VMName <golden> -EnableSecureBoot Off        # Ubuntu cloud image won't boot with MSFT CA 2011 Secure Boot template — must disable (or use the Microsoft UEFI CA 2023 template on newer hosts)
   Set-VM -Name <golden> -AutomaticCheckpointsEnabled $false    # avoid silent checkpoint storage growth
   Enable-VMIntegrationService -VMName <golden> -TimeSync      # on by default; assert anyway
   Start-VM -Name <golden>
   ```
4. Wait for SSH (Default-Switch hostname `<golden>.mshome.net`), then wait cloud-init:
   `ssh … 'cloud-init status --wait'` (exit 0/2 semantics as today; golden templates bake
   everything, so waiting over SSH replaces the multipass exec channel).
5. `Stop-VM` + persist hash. Golden VHDX (+ its differencing disk) is the clone parent.
   Optionally: `Optimize-VHD` or boot-once-and-shutdown to compact; not required for v1.

**Clone (`vm new` step 4):**
```powershell
New-VHD -Differencing -ParentPath <golden.vhdx> -Path <clone.vhdx> -SizeBytes <disk>   # grow-only: SizeBytes ≥ parent
New-VM -Name <new> -Generation 2 -MemoryStartupBytes <mem> -VHDPath <clone.vhdx>
Set-VMProcessor -VMName <new> -Count <cpus>
Add-VMNetworkAdapter -VMName <new> -SwitchName 'Default Switch'    # management NIC (eth0)
Add-VMNetworkAdapter -VMName <new> -SwitchName <internal-switch>   # privnet (existing script)
# gateway only: egress + host-services NICs (existing script)
Add-VMHardDiskDrive … (workspace VHDX via ensure-workspace-disk.ps1, existing)
Start-VM -Name <new>
```
- Differencing disks boot with the parent's OS state; no seed ISO → cloud-init's per-instance
  state is baked-in-complete from the golden's final boot, so the clone's cloud-init is a no-op
  (it sees the same instance-id; NoCloud caches "instance already initialized"). The existing
  `WaitCloudInitStep` degrades to a quick `cloud-init status` check (or can be dropped for clones).
- IMPORTANT: because cloud-init instance state is keyed by instance-id, DO NOT regenerate a
  cidata ISO per clone — clones must be seedless. All per-sandbox variation (hostname, etc.) is
  set by the orchestrator post-clone over SSH (`hostnamectl set-hostname` optional).
- Clone placement: `~/.agent-sbx/sandboxes/<id>/sandbox.vhdx` / `gateway.vhdx` (NOT inside
  Hyper-V's default VM dir — the CLI owns VM storage like it owns workspace disks today).

**Sizing / get (replaces `multipass set|get local.<vm>.*`):**
- set: `Set-VMProcessor -Count`, `Set-VMMemory -StartupBytes` (Stopped required, same as today),
  disk size is chosen at clone time via `-SizeBytes` on the differencing VHD (grow-only check
  stays in the CLI); later growth: `Resize-VHD -SizeBytes` (Stopped).
- get: read from `Hyper-V\Get-VM | Select ProcessorCount,MemoryStartup,@{...VHD size}` or just
  from CLI state (the CLI already persists sizing intent — recommend state as source of truth,
  with a `Get-VM` reconciliation in `vm ls`).

**List / info (replaces `multipass list|info`):**
- `Get-VM <name>` → state (Running/Off/…), uptime; `Get-VMNetworkAdapter` → IPs (Default-Switch
  NIC's IPv4 = the `.mshome.net` equivalent; also useful for `vm ls` display).
- Note: `Get-VM` returns states Running/Off/Paused/Saved — map to today's multipass vocabulary
  (Running/Stopped/Deleted) at the service boundary.

**Delete (replaces `multipass delete -p`):**
- `Stop-VM -TurnOff` (or graceful `Stop-VM` with timeout then `-TurnOff`) → `Remove-VM`
  → delete the differencing VHDX files (parent golden untouched). No `purge` concept.

**PowerShell invocation**: everything via the existing embedded-.ps1 pattern (03 addendum) —
add ONE new script `scripts/hyperv/create-vm.ps1` (params: Name, DifferencingParentPath,
VhdxPath, SizeBytes, MemoryBytes, Cpus, SwitchNames[]) and a `remove-vm.ps1`; keep
`connect-nic-to-switch.ps1`, `ensure-workspace-disk.ps1` unchanged.

## Risks / decisions to validate on hardware (PoC list)

1. Secure Boot template for Ubuntu noble on Gen 2 — `Off` is the safe default; test Microsoft
   UEFI CA 2023 (Windows Server 2025/Win11 24H2 hosts) as an option.
2. Differencing-disk clone boot time and cloud-init no-op behavior (verify `cloud-init status`
   returns clean quickly on clone first boot, no per-instance re-init).
3. `Get-VMNetworkAdapter` IP discovery on Default Switch (needs DHCP from WinNAT — the VM boots
   on the Default Switch NIC first; wait-for-IP loop like today's first boot). NOTE (coherence):
   this DHCP wait is NEW at golden-build time — the C# build ran as a multipass-internal step
   with no Hyper-V surface, so the Go build path owns a fresh failure mode (Default Switch
   unhealthy/absent → build must fail with the same "Is Hyper-V's Default Switch healthy?"
   diagnostic the lockdown scripts use).
4. Memory startup bytes vs today's "16G" style strings — `Set-VMMemory` uses bytes; also consider
   `Set-VMMemory -DynamicMemory` OFF to match multipass semantics (fixed allocation).
5. Disk resize: differencing VHD `-SizeBytes` must be ≥ parent's *maximum*; enforce grow-only with
   the golden's 15G baseline (already validated in the CLI today).
6. VHDX format: Ubuntu cloud images ship as `.vhdx` natively for Hyper-V — no conversion needed.
7. Concurrent golden builds / concurrent clones — New-VHD on the same parent is fine (read-only
   parent); serialize golden rebuilds with the existing idempotence gate.

## What disappears with multipass

- `MultipassService` (885), `MultipassCloudInitWaiter` (replaced by SSH waiter), timeout policy per
  multipass verb, `MultipassExecTimeoutException` family, `VmEntryGate`'s multipass availability
  check (replaced by Hyper-V availability check: `Get-VMComputerSystem` probe), `not-installed`
  exit code 4 (replaced by "Hyper-V not available / not elevated" gate).
- macos PF backend, TUI — already excluded.
