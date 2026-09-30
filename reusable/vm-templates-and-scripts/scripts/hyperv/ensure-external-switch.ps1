param(
    [string]$SwitchName,
    [string]$NetAdapterName
)
# Idempotently create-once the shared Hyper-V External vSwitch that backs the `external` egress
# topology: a vSwitch bound to a host PHYSICAL NIC, giving the gateway a real LAN address via DHCP
# (immune to the Default Switch's host-vNIC-IP drift on VPN connect/disconnect, and to the CLI-owned
# NAT's dependency on a single Internal switch). Unlike ensure-host-nat.ps1 (which reconciles drift on
# every call), this switch is CREATE-ONCE: once it exists it is reused as-is and its physical-NIC
# binding is NEVER touched again, because re-binding a live External switch to a different NIC would
# cut host + every sandbox's egress out from under them.
$ErrorActionPreference = 'Stop'

# --- 1. Reuse path: the switch already exists -----------------------------------------------------
# This is the COMMON path once the switch has been created once. Do NOT inspect or touch the physical
# NIC binding here — an operator may have already re-pointed it via Hyper-V Manager, and this script's
# job is only to guarantee presence, not to reconcile drift.
if (Get-VMSwitch -Name $SwitchName -ErrorAction SilentlyContinue) {
    return
}

# --- 2. Resolve the physical NIC to bind ------------------------------------------------------------
# Explicit --external-nic wins outright. Otherwise auto-detect the single connected physical adapter
# (wired or wireless): Get-NetAdapter -Physical excludes virtual/Hyper-V adapters by construction;
# Status -eq 'Up' excludes disconnected/disabled ones. Any connected physical adapter — including Wi-Fi
# — is an eligible bridge target. Zero or multiple candidates is ambiguous, so this throws with the
# candidate list rather than guessing; pass --external-nic to select one explicitly.
if ([string]::IsNullOrWhiteSpace($NetAdapterName)) {
    $candidates = Get-NetAdapter -Physical | Where-Object { $_.Status -eq 'Up' }
    if (-not $candidates -or @($candidates).Count -eq 0) {
        throw "No connected physical network adapter was found to bind the External vSwitch '$SwitchName' to. Pass --external-nic <name> to select one explicitly."
    }
    if (@($candidates).Count -gt 1) {
        $names = ($candidates | ForEach-Object { $_.Name }) -join ', '
        throw "Multiple connected physical network adapters were found ($names); cannot auto-select one for the External vSwitch '$SwitchName'. Pass --external-nic <name> to select one explicitly."
    }
    $nicName = $candidates.Name
}
else {
    $nicName = $NetAdapterName
}

# --- 3. Create the switch, bound to the resolved NIC -------------------------------------------------
# -AllowManagementOS keeps the HOST reachable on this NIC (an External switch without it detaches the
# host's own IP stack from the adapter), matching how the CLI-owned NAT keeps the host addressable on
# its Internal switch.
New-VMSwitch -Name $SwitchName -NetAdapterName $nicName -AllowManagementOS $true | Out-Null
