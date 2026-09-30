# Build ONE template VM in ONE invocation (template-build 3a-c + 3g, ASB-SPEC §vm-factory):
# differencing VHDX from the base image, Gen-2 VM, fixed memory/cpus, Secure Boot off,
# seed ISO attached, ONE Default-Switch NIC, TimeSync on, STARTED. The Go caller then does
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
Set-VM -Name $LiveName -AutomaticCheckpointsEnabled $false | Out-Null
Set-VMMemory -VMName $LiveName -DynamicMemoryEnabled $false -StartupBytes $MemoryBytes | Out-Null
Set-VMProcessor -VMName $LiveName -Count $CpuCount | Out-Null
# Ubuntu cloud images will not boot under the default Windows secure-boot template.
Set-VMFirmware -VMName $LiveName -EnableSecureBoot Off
Add-VMDvdDrive -VMName $LiveName -Path $SeedIsoPath | Out-Null
Add-VMNetworkAdapter -VMName $LiveName -SwitchName 'Default Switch' | Out-Null
Enable-VMIntegrationService -VMName $LiveName -TimeSync | Out-Null

Start-VM -Name $LiveName | Out-Null
