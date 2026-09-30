param([string]$VmName, [string]$Path, [long]$Size)
# Idempotently ensure VM $VmName has a workspace VHDX at $Path attached over SCSI. Create the dynamic
# VHD only when the file is absent (New-VHD does NOT create missing parent directories — the C# caller
# mkdir's the parent on the host first), then attach it over SCSI only when no drive already references
# the path. Re-running is a no-op once the disk exists and is attached, so this is safe on every
# create / attach flow. Every value arrives as a positional parameter so the script body carries no
# environment-specific value.
$ErrorActionPreference = 'Stop'
if (-not (Test-Path -LiteralPath $Path)) {
    New-VHD -Path $Path -SizeBytes $Size -Dynamic | Out-Null
}
$attached = Get-VMHardDiskDrive -VMName $VmName | Where-Object { $_.Path -eq $Path } | Select-Object -First 1
if (-not $attached) {
    Add-VMHardDiskDrive -VMName $VmName -Path $Path -ControllerType SCSI | Out-Null
}
