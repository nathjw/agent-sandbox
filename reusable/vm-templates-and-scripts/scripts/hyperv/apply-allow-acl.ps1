param(
    [string]$VmName,
    [string]$SwitchName,
    [string]$Direction,
    [int]$Weight,
    [string]$Protocol,
    [string]$LocalPort,
    [string]$RemotePort,
    [string]$RemoteIPAddress,
    [string]$Stateful
)
# Add a SINGLE allow extended-ACL rule on the sandbox VM's NIC attached to the named Internal vSwitch.
# This layers on top of the deny-all foundation (apply-deny-all-acl.ps1) at a higher weight so the
# allowed traffic wins by Hyper-V's highest-weight-takes-priority evaluation. Every rule field arrives
# as a positional parameter; optional fields are passed as '' and conditionally added to the splat.
$ErrorActionPreference = 'Stop'
# Per-NIC scoping (SECURITY CONTRACT): identical to apply-deny-all-acl.ps1 — scope to the SINGLE NIC on
# $SwitchName so the multipass Default Switch management NIC stays untouched. The cmdlet receives the
# NIC via the pipeline (no VM-name parameter), so the rule cannot fan out across every NIC on the VM.
$nic = Get-VMNetworkAdapter -VMName $VmName | Where-Object { $_.SwitchName -eq $SwitchName } | Select-Object -First 1
if (-not $nic) {
    throw "No NIC on VM '$VmName' is attached to vSwitch '$SwitchName'."
}
# Build the rule via a splat so each OPTIONAL field is included only when supplied. The C# caller passes
# '' for any field that is null; '' is the sentinel for 'omit this parameter'. LocalPort/RemotePort are
# cast to [int] because they arrive as strings across the positional boundary. Stateful is only added
# when the caller passed the literal 'true' (so a non-stateful rule omits the parameter entirely).
# NOTE: this script does NOT clear existing ACLs — the deny-all foundation already cleared the NIC once,
# and a re-clear here would wipe the deny-all plus any earlier allows on the same NIC.
$params = @{
    Action = 'Allow'
    Direction = $Direction
    Weight = $Weight
}
if ($Protocol -ne '') { $params['Protocol'] = $Protocol }
if ($LocalPort -ne '') { $params['LocalPort'] = [int]$LocalPort }
if ($RemotePort -ne '') { $params['RemotePort'] = [int]$RemotePort }
if ($RemoteIPAddress -ne '') { $params['RemoteIPAddress'] = $RemoteIPAddress }
if ($Stateful -eq 'true') { $params['Stateful'] = $true }
$nic | Add-VMNetworkAdapterExtendedAcl @params | Out-Null
