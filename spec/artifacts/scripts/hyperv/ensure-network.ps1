# Ensure the per-sandbox Internal vSwitch AND the shared CLI-owned host NAT stack.
# ONE invocation per `vm new` (step `network`): per-sandbox vSwitch + shared egress stack. All
# values positional (ASB-SPEC §01):
#   $1 PrivateSwitchName  — per-sandbox Internal vSwitch (create-if-absent)
#   $2 EgressSwitchName   — shared egress Internal vSwitch (create-if-absent)
#   $3 HostIp             — static IP on the egress switch's host vNIC (192.168.64.1)
#   $4 EgressCidr         — 192.168.64.0/24
#   $5 NatName            — asb-egress-nat
# Idempotent end-to-end: re-running is a clean no-op. NEVER touches the Default Switch,
# WinNAT, or any resource whose name does not match the passed names.
param(
    [string]$PrivateSwitchName,
    [string]$EgressSwitchName,
    [string]$HostIp,
    [string]$EgressCidr,
    [string]$NatName
)
$ErrorActionPreference = 'Stop'

if ($EgressCidr -notmatch '^\d+\.\d+\.\d+\.\d+/(\d+)$') {
    throw "EgressCidr '$EgressCidr' is not a valid IPv4 CIDR (expected e.g. '192.168.64.0/24')."
}
$prefixLength = [int]$Matches[1]

# --- 1. Per-sandbox private vSwitch --------------------------------------------------------------
if (-not (Get-VMSwitch -Name $PrivateSwitchName -ErrorAction SilentlyContinue)) {
    New-VMSwitch -Name $PrivateSwitchName -SwitchType Internal | Out-Null
}

# --- 2. Shared egress vSwitch --------------------------------------------------------------------
if (-not (Get-VMSwitch -Name $EgressSwitchName -ErrorAction SilentlyContinue)) {
    New-VMSwitch -Name $EgressSwitchName -SwitchType Internal | Out-Null
}

# --- 3. Bounded wait for the egress host vNIC ----------------------------------------------------
$vnicAlias = "vEthernet ($EgressSwitchName)"
$deadline = (Get-Date).AddSeconds(30)
while (-not (Get-NetAdapter -InterfaceAlias $vnicAlias -ErrorAction SilentlyContinue) -and (Get-Date) -lt $deadline) {
    Start-Sleep -Milliseconds 500
}
if (-not (Get-NetAdapter -InterfaceAlias $vnicAlias -ErrorAction SilentlyContinue)) {
    throw "Host vNIC '$vnicAlias' did not appear after creating the vSwitch."
}

# --- 4. Static host IP on the egress vNIC only (clear-then-add when missing/wrong) ---------------
# Colliding holder first: New-NetIPAddress fails with "The object already exists" when ANY
# interface already holds $HostIp — observed in the wild when ANOTHER product's egress
# vSwitch (or a stale post-reboot assignment) owns the address while ours reverted to APIPA
# after a host reboot. Clear the $HostIp holder from every OTHER vEthernet interface (never
# the Default Switch), then clear-then-add on OUR vNIC (APIPA reverts included).
# DHCP OFF on our vNIC (2026-10-08 cross-host finding): an Internal vNIC is DHCP-enabled by
# default; on host network churn (reboot, NIC re-enumeration, ANOTHER tool's vSwitch storm —
# the failing host carried ~10 vEthernet adapters) the vNIC re-requests DHCP, goes APIPA,
# and the STATIC IP is lost — the gateway's default route (via 192.168.64.1) then points at
# nothing and the sandbox has no internet (npm 503 / dig dead). With DHCP disabled the
# static IP cannot be displaced. -Dhcp is an ENUM parameter (Disabled|Enabled), NOT a
# switch — `Enabled:$false` fails the parameter transform (live-verified).
Set-NetIPInterface -InterfaceAlias $vnicAlias -Dhcp Disabled -ErrorAction SilentlyContinue
$hostIpHolder = Get-NetIPAddress -IPAddress $HostIp -AddressFamily IPv4 -ErrorAction SilentlyContinue |
    Where-Object { $_.InterfaceAlias -ne $vnicAlias }
if ($hostIpHolder) {
    $hostIpHolder | Remove-NetIPAddress -Confirm:$false
}
$existingAddrs = Get-NetIPAddress -InterfaceAlias $vnicAlias -AddressFamily IPv4 -ErrorAction SilentlyContinue
if (-not ($existingAddrs | Where-Object { $_.IPAddress -eq $HostIp })) {
    if ($existingAddrs) {
        $existingAddrs | Remove-NetIPAddress -Confirm:$false
    }
    New-NetIPAddress -InterfaceAlias $vnicAlias -IPAddress $HostIp -PrefixLength $prefixLength | Out-Null
}

# --- 5. NetNat (create-if-absent) ----------------------------------------------------------------
if (-not (Get-NetNat -Name $NatName -ErrorAction SilentlyContinue)) {
    New-NetNat -Name $NatName -InternalIPInterfaceAddressPrefix $EgressCidr | Out-Null
}
