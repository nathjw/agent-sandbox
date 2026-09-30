param(
    [string]$SwitchName,
    [string]$HostIp,
    [string]$PrefixCidr,
    [string]$NatName
)
# Idempotently create/reconcile the CLI-owned host NAT stack that replaces the Default Switch + WinNAT
# egress path (whose DHCP host IP drifts on VPN flaps, wedging outbound internet). The stack is three
# host artifacts, all named by the CALLER (no environment-specific literal is baked in here):
#   1. An Internal Hyper-V vSwitch named $SwitchName (host-only segment, no external uplink).
#   2. The STATIC IPv4 $HostIp/<prefix-of-$PrefixCidr> on that switch's host vNIC 'vEthernet ($SwitchName)'.
#   3. A New-NetNat named $NatName bound to $PrefixCidr, which NATs guest traffic on that /24 to the host.
# The host vNIC alias 'vEthernet ($SwitchName)' is an INTRINSIC Hyper-V name (the host always names an
# Internal switch's host vNIC exactly this), so it is the one derived value that legitimately appears here.
# The logic is cribbed from the host-validated PoC (scripts/poc/poc-netnat-vpn-survival.ps1): create the
# switch if absent, bounded-wait for the host vNIC to appear, clear-then-add the static IP on THAT vNIC
# only, then create the NetNat if absent. Re-running is a clean no-op: every step guards already-exists so
# it is safe to call on every create / attach / heal flow. This script NEVER touches the Default Switch or
# WinNAT and NEVER removes a resource whose name does not match the passed $SwitchName / $NatName.
$ErrorActionPreference = 'Stop'

# The prefix length is derived from the caller-supplied CIDR (e.g. '192.168.63.0/24' -> 24). New-NetIPAddress
# takes -PrefixLength as an int, so we parse it out of $PrefixCidr rather than accepting a second parameter
# that could drift out of sync with the NAT prefix.
if ($PrefixCidr -notmatch '^\d+\.\d+\.\d+\.\d+/(\d+)$') {
    throw "PrefixCidr '$PrefixCidr' is not a valid IPv4 CIDR (expected e.g. '192.168.63.0/24')."
}
$prefixLength = [int]$Matches[1]

# --- 1. Ensure the Internal vSwitch exists (mirror ensure-internal-switch.ps1) ---------------------
if (-not (Get-VMSwitch -Name $SwitchName -ErrorAction SilentlyContinue)) {
    New-VMSwitch -Name $SwitchName -SwitchType Internal | Out-Null
}

# --- 2. Bounded wait for the host vNIC to appear -------------------------------------------------
# The host vNIC for a freshly created Internal switch can take a moment to materialise. Wait up to ~30s
# (matching the PoC) before failing, so a first-create call does not race the vNIC's appearance.
$vnicAlias = "vEthernet ($SwitchName)"
$deadline = (Get-Date).AddSeconds(30)
while (-not (Get-NetAdapter -InterfaceAlias $vnicAlias -ErrorAction SilentlyContinue) -and (Get-Date) -lt $deadline) {
    Start-Sleep -Milliseconds 500
}
if (-not (Get-NetAdapter -InterfaceAlias $vnicAlias -ErrorAction SilentlyContinue)) {
    throw "Host vNIC '$vnicAlias' did not appear after creating the vSwitch."
}

# --- 3. Ensure the STATIC host IP on that vNIC only ---------------------------------------------
# Only assign when the wanted IP is not already present. If it is present, this is a no-op (re-run safety).
# If a DIFFERENT IPv4 is present on THIS vNIC, clear every IPv4 on THIS vNIC (never any other interface,
# including the Default Switch's) and re-assign, so a drifted address is corrected. New-NetIPAddress throws
# on an already-existing address, so the guard is required for idempotency.
$existingAddrs = Get-NetIPAddress -InterfaceAlias $vnicAlias -AddressFamily IPv4 -ErrorAction SilentlyContinue
if (-not ($existingAddrs | Where-Object { $_.IPAddress -eq $HostIp })) {
    if ($existingAddrs) {
        $existingAddrs | Remove-NetIPAddress -Confirm:$false
    }
    New-NetIPAddress -InterfaceAlias $vnicAlias -IPAddress $HostIp -PrefixLength $prefixLength | Out-Null
}

# --- 4. Ensure the NetNat exists ---------------------------------------------------------------
# New-NetNat throws on an already-existing name, so create only when absent. (Prefix reconciliation and
# orphan/duplicate removal are the reconcile script's job; ensure just guarantees presence.)
if (-not (Get-NetNat -Name $NatName -ErrorAction SilentlyContinue)) {
    New-NetNat -Name $NatName -InternalIPInterfaceAddressPrefix $PrefixCidr | Out-Null
}
