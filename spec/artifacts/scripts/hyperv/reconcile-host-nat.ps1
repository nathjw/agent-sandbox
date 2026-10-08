param(
    [string]$SwitchName,
    [string]$HostIp,
    [string]$PrefixCidr,
    [string]$NatName
)
# Safety-net repair path for the CLI-owned host NAT stack (see ensure-host-nat.ps1). Where ensure just
# guarantees presence, reconcile ASSERTS and REPAIRS drift observed after a VPN flap or a churn event:
#   1. If the static $HostIp is missing/changed on the switch's host vNIC, re-assert it (clear-then-add on
#      THAT vNIC only — never any other interface, including the Default Switch's).
#   2. Remove any ORPHANED/DUPLICATE NetNat that collides on $PrefixCidr but is NOT $NatName. New-NetNat
#      allows only one NAT per overlapping prefix, so a stale one silently blocks (re)creating ours; we must
#      clear the collision before creating.
#   3. If our NetNat is missing OR bound to the wrong prefix, (re)create it with the correct $PrefixCidr.
# Cribbed from the host-validated PoC's Repair-NatStack (scripts/poc/poc-netnat-vpn-survival.ps1) and
# hardened with the overlap-removal step. Re-running is a clean no-op once the stack is healthy. This script
# NEVER touches the Default Switch or WinNAT and NEVER removes a NetNat whose prefix does not overlap
# $PrefixCidr. It assumes the vSwitch/vNIC already exist (ensure-host-nat.ps1 creates them); it repairs the
# IP + NAT layered on top.
$ErrorActionPreference = 'Stop'

if ($PrefixCidr -notmatch '^(\d+\.\d+\.\d+\.\d+)/(\d+)$') {
    throw "PrefixCidr '$PrefixCidr' is not a valid IPv4 CIDR (expected e.g. '192.168.64.0/24')."
}
$prefixBase = $Matches[1]
$prefixLength = [int]$Matches[2]

# --- 1. Re-assert the static host IP on the switch's vNIC only ----------------------------------
# Only touch the vNIC when the wanted IP is not already present, so a healthy stack is a no-op. When it IS
# missing/changed, clear every IPv4 on THIS vNIC (strictly scoped by alias) and re-add the wanted one.
# Colliding holder first (post-reboot drift in the wild): New-NetIPAddress fails "The object already
# exists" when ANY other interface holds $HostIp — e.g. another product's egress vSwitch took it while
# ours reverted to APIPA. Clear the $HostIp holder from every OTHER interface (never the Default Switch)
# before touching ours.
$vnicAlias = "vEthernet ($SwitchName)"
# DHCP OFF on our vNIC (2026-10-08 cross-host finding — see ensure-network.ps1
# section 4): the churn that APIPA'd the vNIC away cannot recur once disabled.
# -Dhcp is an ENUM parameter (Disabled|Enabled), NOT a switch.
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

# --- 2. Remove orphaned/duplicate NetNat entries that collide on the prefix ----------------------
# New-NetNat permits only ONE NAT per overlapping internal prefix. A stale NAT (e.g. a rename, or a prior
# run under a different name) that overlaps $PrefixCidr will block (re)creating ours, so remove any NetNat
# whose prefix overlaps $PrefixCidr but whose Name is NOT $NatName. Overlap is tested by comparing network
# addresses at the SHORTER of the two prefix lengths (if either network contains the other, they overlap).
# We deliberately match by prefix-overlap (not by exact prefix) so a differently-masked collision is caught.
function Test-PrefixesOverlap {
    param([string]$CidrA, [string]$CidrB)
    if ($CidrA -notmatch '^(\d+\.\d+\.\d+\.\d+)/(\d+)$') { return $false }
    $addrA = [ipaddress]$Matches[1]; $lenA = [int]$Matches[2]
    if ($CidrB -notmatch '^(\d+\.\d+\.\d+\.\d+)/(\d+)$') { return $false }
    $addrB = [ipaddress]$Matches[1]; $lenB = [int]$Matches[2]
    $len = [math]::Min($lenA, $lenB)
    if ($len -eq 0) { return $true }
    $bytesA = $addrA.GetAddressBytes()
    $bytesB = $addrB.GetAddressBytes()
    $fullBytes = [int][math]::Floor($len / 8)
    $remBits = $len % 8
    for ($i = 0; $i -lt $fullBytes; $i++) {
        if ($bytesA[$i] -ne $bytesB[$i]) { return $false }
    }
    if ($remBits -gt 0) {
        $mask = (0xFF -shl (8 - $remBits)) -band 0xFF
        if (($bytesA[$fullBytes] -band $mask) -ne ($bytesB[$fullBytes] -band $mask)) { return $false }
    }
    return $true
}

$allNats = Get-NetNat -ErrorAction SilentlyContinue
foreach ($nat in $allNats) {
    if ($nat.Name -eq $NatName) { continue }
    if (Test-PrefixesOverlap -CidrA $nat.InternalIPInterfaceAddressPrefix -CidrB $PrefixCidr) {
        Remove-NetNat -Name $nat.Name -Confirm:$false
    }
}

# --- 3. (Re)create our NetNat if missing or bound to the wrong prefix ----------------------------
# A NetNat whose prefix has drifted from $PrefixCidr must be dropped and re-created (New-NetNat has no
# in-place prefix edit). A present, correctly-bound NetNat is left untouched (no-op).
$ourNat = Get-NetNat -Name $NatName -ErrorAction SilentlyContinue
if ($ourNat -and $ourNat.InternalIPInterfaceAddressPrefix -ne $PrefixCidr) {
    Remove-NetNat -Name $NatName -Confirm:$false
    $ourNat = $null
}
if (-not $ourNat) {
    New-NetNat -Name $NatName -InternalIPInterfaceAddressPrefix $PrefixCidr | Out-Null
}
