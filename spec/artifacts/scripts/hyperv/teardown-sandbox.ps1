# Tear down a sandbox's VM pair + private vSwitch in ONE invocation (the delete flow's VM+switch teardown).
# Workspace VHDX, CA, secrets, state are HOST-SIDE concerns the CLI handles; this script is
# strictly the Hyper-V teardown. Never touches template/base disks or any switch whose name
# does not match. Positional params:
#   $1 SandboxVm   $2 GatewayVm   $3 PrivateSwitchName   $4 GraceSeconds
param(
    [string]$SandboxVm,
    [string]$GatewayVm,
    [string]$PrivateSwitchName,
    [int]$GraceSeconds
)
$ErrorActionPreference = 'Stop'

function Remove-VmStrict([string]$Name, [int]$Grace) {
    $vm = Get-VM -Name $Name -ErrorAction SilentlyContinue
    if (-not $vm) { return }
    if ($vm.State -ne [Microsoft.HyperV.PowerShell.VMState]::Off) {
        Stop-VM -Name $Name -ErrorAction SilentlyContinue
        $deadline = (Get-Date).AddSeconds($Grace)
        while ((Get-VM -Name $Name).State -ne [Microsoft.HyperV.PowerShell.VMState]::Off -and (Get-Date) -lt $deadline) {
            Start-Sleep -Milliseconds 500
        }
        if ((Get-VM -Name $Name).State -ne [Microsoft.HyperV.PowerShell.VMState]::Off) {
            Stop-VM -Name $Name -TurnOff -Force | Out-Null
        }
    }
    Remove-VM -Name $Name -Force | Out-Null
}

Remove-VmStrict $SandboxVm $GraceSeconds
Remove-VmStrict $GatewayVm $GraceSeconds

# The clone VHDXs are deleted host-side by the CLI (template-parent-guarded); removing the
# VM detaches but does not delete the differencing disks.
if (Get-VMSwitch -Name $PrivateSwitchName -ErrorAction SilentlyContinue) {
    Remove-VMSwitch -Name $PrivateSwitchName -Force
}
