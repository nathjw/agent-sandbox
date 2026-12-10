# Build ONE template VM in ONE invocation (template-build 3a-c + 3g, ASB-SPEC §vm-factory):
# differencing VHDX from the base image, Gen-2 VM, fixed memory/cpus, Secure Boot off,
# seed ISO attached, ONE Default-Switch NIC, Time Synchronization on, STARTED. The Go caller then does
# the SSH wait + cloud-init wait + Stop + build-info persist (those need the guest channel).
# Positional params:
#   $1 LiveName    $2 BaseVhdx  $3 TemplateVhdx  $4 SizeBytes  $5 MemoryBytes
#   $6 CpuCount    $7 SeedIsoPath
param(
    [string]$LiveName,
    [string]$BaseVhdx,
    [string]$TemplateVhdx,
    [long]$SizeBytes,
    [long]$MemoryBytes,
    [int]$CpuCount,
    [string]$SeedIsoPath
)
$ErrorActionPreference = 'Stop'

if (Get-VM -Name $LiveName -ErrorAction SilentlyContinue) {
    throw "A VM named '$LiveName' already exists. Refusing to create a duplicate."
}

# Differencing VHDX from the base image (size >= parent maximum enforced by New-VHD).
New-VHD -Differencing -ParentPath $BaseVhdx -Path $TemplateVhdx -SizeBytes $SizeBytes | Out-Null

New-VM -Name $LiveName -Generation 2 -MemoryStartupBytes $MemoryBytes -VHDPath $TemplateVhdx | Out-Null
Set-VM -Name $LiveName -AutomaticCheckpointsEnabled $false -AutomaticStartAction Nothing | Out-Null
# Dynamic memory (the only mode): startup = minimum = the requested size, max
# double. Templates are never nested, so the nested exception cannot apply.
Set-VMMemory -VMName $LiveName -DynamicMemoryEnabled $true -StartupBytes $MemoryBytes -MinimumBytes $MemoryBytes -MaximumBytes ($MemoryBytes * 2) | Out-Null
Set-VMProcessor -VMName $LiveName -Count $CpuCount | Out-Null
# Secure Boot stays off for cross-host compatibility. The PoC confirmed current Noble also
# boots with both Microsoft templates, so a future opt-in can enable it.
Set-VMFirmware -VMName $LiveName -EnableSecureBoot Off
Add-VMDvdDrive -VMName $LiveName -Path $SeedIsoPath | Out-Null
# New-VM auto-creates one NOT-CONNECTED NIC (blank SwitchName); the guest enumerates it as
# eth0, where it DHCPs forever against nothing. Remove it before adding the real NIC.
Get-VMNetworkAdapter -VMName $LiveName | Where-Object { -not $_.SwitchName } | Remove-VMNetworkAdapter
Add-VMNetworkAdapter -VMName $LiveName -SwitchName 'Default Switch' | Out-Null
Enable-VMIntegrationService -VMName $LiveName -Name 'Time Synchronization' | Out-Null

Start-VM -Name $LiveName | Out-Null
