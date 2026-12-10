# Creates a clone VM from a template base VHDX (ASB-SPEC §vm-factory).
# Creates a clone VM from a template base VHDX with NO cloud-init seed (clones are seedless:
# template finalization removed cloud-init instance state, so ds-identify disables it and all
# per-clone config is pushed over SSH afterwards). Every environment-specific value arrives as
# a positional parameter so
# the script body carries no hardcoded values (matches the existing scripts' contract).
#
# Positional parameters:
#   $1 VmName            — new VM name (DNS-label safe; .mshome.net)
#   $2 Differencing      — "true" = create a differencing VHD whose parent is $3; "false" = copy $3 (unused v1)
#   $3 ParentVhdxPath    — template VHDX the clone is based on (differencing parent)
#   $4 VhdxPath          — host path for the clone's VHDX (parent dirs must exist — like ensure-workspace-disk)
#   $5 SizeBytes         — target max size for the clone VHDX (grow-only: must be >= parent max)
#   $6 MemoryBytes       — memory ceiling in bytes. Dynamic memory is the ONLY
#                          mode: startup = minimum = this value and the maximum is
#                          DOUBLE it, so the host reclaims idle guest memory down
#                          to what was asked for and a busy guest may burst. The
#                          one exception is nested virtualization, which Hyper-V
#                          rejects with dynamic memory: then memory is fixed at
#                          this value (see $11).
#   $7 CpuCount          — virtual processor count
#   $8 DefaultSwitchName — literal "Default Switch" passed in (management NIC, DHCP)
#   $9 InternalSwitchName— per-sandbox Internal vSwitch (privnet NIC)
#   $10 ExtraSwitchNames — comma-separated additional switch names (the gateway's egress NIC;
#                          '' = none). Each becomes its own NIC, in order.
#   $11 NestedVirt       — "true" = expose hardware virtualization extensions to the guest
#                          (the sandbox can run its own hypervisor) AND enable MAC address
#                          spoofing on the management adapter (nested guests' frames cross two
#                          virtual switches; without spoofing the outer switch drops every
#                          source MAC that is not the adapter's own, so the inner VMs boot with
#                          dead networking). Hyper-V requires the VM to be OFF when the
#                          processor setting changes — this script runs before Start-VM, so the
#                          ordering is already correct.
#
# Security/idempotency notes:
#   - Called ONCE per create (deliberately NO existence
#     guard — a name collision means the caller's state is wrong; fail loudly).
#   - SecureBoot is DISABLED for cross-host compatibility. The PoC confirmed current Noble
#     boots under both Microsoft templates; a future option may enable either explicitly.
#   - AutomaticCheckpointsEnabled is OFF so the CLI's disk budget is not silently consumed.
#   - AutomaticStartAction is NOTHING so a host reboot does NOT resurrect the
#     pair on its own: the VMs stay Off until `asb start`/`asb run` starts
#     them (the start-then-dial contract owns boot ordering; a surprise
#     boot-time start would also re-arm the KVP device-shows-late race with
#     nobody watching).
#   - Time Synchronization integration service asserted ON (belt-and-braces clock path; §warm-run).
param(
    [string]$VmName,
    [string]$Differencing,
    [string]$ParentVhdxPath,
    [string]$VhdxPath,
    [long]$SizeBytes,
    [long]$MemoryBytes,
    [int]$CpuCount,
    [string]$DefaultSwitchName,
    [string]$InternalSwitchName,
    [string]$ExtraSwitchNames,
    [string]$NestedVirt
)
$ErrorActionPreference = 'Stop'

if (Get-VM -Name $VmName -ErrorAction SilentlyContinue) {
    throw "A VM named '$VmName' already exists. Refusing to create a duplicate."
}

# --- 1. Clone disk ---------------------------------------------------------------------------
if ($Differencing -eq 'true') {
    # Differencing disk: near-instant clone; parent stays read-only.
    # -SizeBytes must be >= the parent's MAXIMUM (grow-only contract enforced here too).
    $parent = Get-VHD -Path $ParentVhdxPath
    # NOTE: the VHDX object has no MaximumSize member (verified against the real
    # module) - for a dynamic parent disk, Size IS the maximum growable size.
    if ($SizeBytes -lt $parent.Size) {
        throw "Clone size $SizeBytes bytes is smaller than the template parent's maximum $($parent.Size) bytes. Disks are grow-only."
    }
    New-VHD -Differencing -ParentPath $ParentVhdxPath -Path $VhdxPath -SizeBytes $SizeBytes | Out-Null
}
else {
    # Full-copy fallback (slower; used only if differencing is rejected by hardware PoC).
    Copy-Item -LiteralPath $ParentVhdxPath -Destination $VhdxPath
    Resize-VHD -Path $VhdxPath -SizeBytes $SizeBytes
}

# --- 2. Create the VM ------------------------------------------------------------------------
New-VM -Name $VmName -Generation 2 -MemoryStartupBytes $MemoryBytes -VHDPath $VhdxPath | Out-Null
Set-VM -Name $VmName -AutomaticCheckpointsEnabled $false -AutomaticStartAction Nothing | Out-Null
# New-VM auto-creates one NOT-CONNECTED NIC (blank SwitchName); the guest enumerates it as
# eth0, where it DHCPs forever against nothing. Remove it before adding the real NICs.
Get-VMNetworkAdapter -VMName $VmName | Where-Object { -not $_.SwitchName } | Remove-VMNetworkAdapter

# Dynamic memory — the only mode, and the reason a host can run more than a
# couple of these at once. Startup = MinimumBytes = the requested size, so the
# guest BOOTS with exactly what was asked for (no balloon-inflation lag at boot)
# and the host can then reclaim down to the minimum as the guest idles; Maximum
# is double the request, so a busy guest bursts instead of swapping.
#
# Nested virtualization is the ONE exception: Hyper-V rejects dynamic memory on
# a VM with ExposeVirtualizationExtensions, so a nested sandbox keeps fixed
# memory (set below, after the processor setting).
Set-VMMemory -VMName $VmName -DynamicMemoryEnabled $true -StartupBytes $MemoryBytes -MinimumBytes $MemoryBytes -MaximumBytes ($MemoryBytes * 2) | Out-Null
Set-VMProcessor -VMName $VmName -Count $CpuCount | Out-Null

# --- 2b. Nested virtualization (only when the caller asks) ----------------------------------
# Exposing the virtualization extensions is what lets the guest load kvm_intel/kvm_amd and
# create /dev/kvm, i.e. run its OWN hypervisor. It is set while the VM is still Off, which is
# a hard Hyper-V requirement (the parameter is rejected on a running VM). MAC spoofing is
# enabled in lockstep on the management adapter: nested guests sit behind a second virtual
# switch, and the outer switch drops frames whose source MAC is not the adapter's own unless
# spoofing is on. Both settings are inert for a normal sandbox.
if ($NestedVirt -eq 'true') {
    # Hyper-V REFUSES dynamic memory together with exposed virtualization
    # extensions, so a nested host gets fixed memory at the requested size.
    Set-VMMemory -VMName $VmName -DynamicMemoryEnabled $false -StartupBytes $MemoryBytes | Out-Null
    Set-VMProcessor -VMName $VmName -ExposeVirtualizationExtensions $true | Out-Null
    # Every adapter, not just the management one: the guest may attach its own bridges/vNICs
    # to any of them (a nested gateway's egress NIC and an inner sandbox's private NIC both
    # live behind the outer adapter of the same switch).
    Get-VMNetworkAdapter -VMName $VmName | Set-VMNetworkAdapter -MacAddressSpoofing On | Out-Null
}

# --- 3. Firmware / boot ----------------------------------------------------------------------
# Secure Boot stays off for cross-host compatibility. The PoC confirmed current Noble also
# boots with both Microsoft templates, so a future opt-in can enable it.
Set-VMFirmware -VMName $VmName -EnableSecureBoot Off
# Boot from the SCSI-attached VHDX (Gen 2 default boot order is fine once secure boot is off).

# --- 4. NICs (cold-attached BEFORE start so first boot enumerates them) -----------------------
Add-VMNetworkAdapter -VMName $VmName -SwitchName $DefaultSwitchName | Out-Null
Add-VMNetworkAdapter -VMName $VmName -SwitchName $InternalSwitchName | Out-Null
if ($ExtraSwitchNames -ne '') {
    foreach ($switchName in $ExtraSwitchNames.Split(',')) {
        if ($switchName -ne '') {
            Add-VMNetworkAdapter -VMName $VmName -SwitchName $switchName | Out-Null
        }
    }
}

# --- 5. Integration services -----------------------------------------------------------------
Enable-VMIntegrationService -VMName $VmName -Name 'Time Synchronization' | Out-Null

# --- 6. Start + wait Running (caller's overall deadline applies; this wait is bounded) --------
Start-VM -Name $VmName | Out-Null
$deadline = (Get-Date).AddSeconds(300)
while ((Get-VM -Name $VmName).State -ne [Microsoft.HyperV.PowerShell.VMState]::Running -and (Get-Date) -lt $deadline) {
    Start-Sleep -Milliseconds 500
}
if ((Get-VM -Name $VmName).State -ne [Microsoft.HyperV.PowerShell.VMState]::Running) {
    throw "VM '$VmName' did not reach Running within 300 s."
}
