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
#   $6 MemoryBytes       — fixed startup memory in bytes (dynamic memory OFF)
#   $7 CpuCount          — virtual processor count
#   $8 DefaultSwitchName — literal "Default Switch" passed in (management NIC, DHCP)
#   $9 InternalSwitchName— per-sandbox Internal vSwitch (privnet NIC)
#   $10 ExtraSwitchNames — comma-separated additional switch names (the gateway's egress NIC;
#                          '' = none). Each becomes its own NIC, in order.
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
    [string]$ExtraSwitchNames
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

# Fixed memory (ssh mgmt tool semantics: what you set is what the VM gets).
Set-VMMemory -VMName $VmName -DynamicMemoryEnabled $false -StartupBytes $MemoryBytes | Out-Null
Set-VMProcessor -VMName $VmName -Count $CpuCount | Out-Null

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
