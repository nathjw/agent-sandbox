param([string]$VmName, [string]$SwitchName, [int]$Weight)
# Apply the deny-all extended-ACL PAIR (Inbound + Outbound) at $Weight on the sandbox VM's NIC that is
# attached to the named Internal vSwitch. This is the belt-and-braces foundation on the Internal
# vSwitch egress path; the AllowAcl rules layer on top of it at higher weights.
$ErrorActionPreference = 'Stop'
# Per-NIC scoping (SECURITY CONTRACT): scope the rules to the SINGLE NIC attached to $SwitchName, never
# to every NIC on the VM. The sandbox VM has TWO NICs — this Internal vSwitch NIC AND the ssh mgmt tool
# Default Switch NIC that carries ssh mgmt tool's management channel (`vm shell`, `vm exec`, the
# orchestrator's own ssh mgmt tool calls). Selecting all NICs on the VM (e.g. by VM name alone) would lock
# down the management NIC too and break host->guest control. Get-VMNetworkAdapter | Where-Object on
# SwitchName | Select-Object -First 1 picks exactly the one NIC on the target switch.
$nic = Get-VMNetworkAdapter -VMName $VmName | Where-Object { $_.SwitchName -eq $SwitchName } | Select-Object -First 1
if (-not $nic) {
    throw "No NIC on VM '$VmName' is attached to vSwitch '$SwitchName'."
}
# Idempotency: clear any pre-existing extended ACLs on this NIC before re-adding. Re-applying
# a rule at a weight that already exists fails with 0x800700B7 (ERROR_ALREADY_EXISTS). The
# deny-all is the foundation that runs FIRST on the Internal vSwitch NIC, so it clears the
# slate for itself AND for the AllowAcl rules that layer on top — AllowAcl does NOT re-clear,
# or it would wipe these deny-all rules out. The Default-Switch lockdowns each target their
# own NIC and clear independently (see apply-default-switch-lockdown.ps1 /
# apply-gateway-default-switch-lockdown.ps1).
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Inbound -Weight $Weight | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $Weight | Out-Null
