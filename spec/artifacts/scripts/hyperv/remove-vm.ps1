# NEW (this spec; replaces the retired external VM tooling's delete+purge).
# Stops (force after a grace period) and removes a VM, then deletes its differencing VHDX
# file. The template parent VHDX is NEVER touched. Every value arrives as a positional parameter.
#
# Positional parameters:
#   $1 VmName      — VM to remove
#   $2 VhdxPath    — the VM's clone VHDX on the host (deleted only when present and parented
#                    to a template — see the parent guard below)
#   $3 GraceSeconds— graceful Stop-VM wait before the forced Stop-VM -TurnOff
#
# Safety notes:
#   - Teardown step in `vm rm` (best-effort semantics live in the CALLER, which continues
#     through individual failures under --force; this script fails loudly on its own).
#   - The VHDX delete is GUARDED: only delete when the VHD's ParentPath is non-empty (a
#     differencing clone) AND the parent file exists (the template). A workspace/data disk is a
#     separate SCSI drive with its own path — this script never deletes it (the caller owns
#     workspace-disk lifecycle via vm disk).
param(
    [string]$VmName,
    [string]$VhdxPath,
    [int]$GraceSeconds
)
$ErrorActionPreference = 'Stop'

$vm = Get-VM -Name $VmName -ErrorAction SilentlyContinue
if ($vm) {
    if ($vm.State -ne [Microsoft.HyperV.PowerShell.VMState]::Off) {
        # Graceful stop first (guest services flush), then hard off if it lingers.
        Stop-VM -Name $VmName -ErrorAction SilentlyContinue
        $deadline = (Get-Date).AddSeconds($GraceSeconds)
        while ((Get-VM -Name $VmName).State -ne [Microsoft.HyperV.PowerShell.VMState]::Off -and (Get-Date) -lt $deadline) {
            Start-Sleep -Milliseconds 500
        }
        if ((Get-VM -Name $VmName).State -ne [Microsoft.HyperV.PowerShell.VMState]::Off) {
            Stop-VM -Name $VmName -TurnOff -Force | Out-Null
        }
    }
    Remove-VM -Name $VmName -Force | Out-Null
}

# --- Delete the clone VHDX (guarded) ------------------------------------------------------------
if (Test-Path -LiteralPath $VhdxPath) {
    $vhd = Get-VHD -Path $VhdxPath -ErrorAction SilentlyContinue
    $isTemplate = $true
    if ($vhd -and $vhd.ParentPath) {
        # Differencing clone: safe to delete when its parent (the template) still exists.
        $isTemplate = -not (Test-Path -LiteralPath $vhd.ParentPath)
    }
    if ($isTemplate) {
        throw "Refusing to delete '$VhdxPath': it does not look like a sandbox clone (no live template parent). The caller should manage template/base disks explicitly."
    }
    Remove-Item -LiteralPath $VhdxPath -Force
}
