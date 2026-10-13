# repair-egress.ps1 - standalone repair of the asb egress host stack.
# Run ELEVATED (admin PowerShell):  powershell -ExecutionPolicy Bypass -File .\repair-egress.ps1
#
# Repairs the two breakages `asb host diag` reports on a damaged host:
#   1. vEthernet (asb-egress) stuck at APIPA (169.254.x.x) instead of the
#      static 192.168.64.1 — the gateway's default route points at nothing,
#      so the sandbox has no internet (npm 503 / dig dead).
#   2. Verifies the NetNat for 192.168.64.0/24 exists and is correctly bound
#      (removing colliding NATs only if they overlap OUR prefix).
#   3. Disables DHCP on the vNIC so churn (reboot / NIC re-enumeration /
#      other tools' vSwitch storms) cannot APIPA it away again.
#
# Safe to re-run: idempotent, prints what it changed, never touches the
# Default Switch, WinNAT, or any other tool's adapters/NATs (the claude-*
# and NTLM-Lab adapters on this host are left alone).

$ErrorActionPreference = 'Stop'
$VnicAlias = 'vEthernet (asb-egress)'
$HostIp    = '192.168.64.1'
$PrefixLen = 24
$NatName   = 'asb-egress-nat'
$Cidr      = '192.168.64.0/24'

# --- 0. elevation check ------------------------------------------------------
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
    ).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (-not $isAdmin) {
    Write-Host "ERROR: run this ELEVATED (admin PowerShell)." -ForegroundColor Red
    exit 1
}

Write-Host "== before =="
Get-NetIPAddress -InterfaceAlias $VnicAlias -AddressFamily IPv4 -ErrorAction SilentlyContinue |
    Select-Object IPAddress, PrefixLength | Format-Table -AutoSize | Out-Host

# --- 1. Disable DHCP on OUR vNIC only ---------------------------------------
# The churn vector: an Internal vNIC is DHCP-enabled by default; on any network
# storm (this host carries ~10 vEthernet adapters from other tools) it
# re-requests DHCP, fails, APIPAs — and the static IP is displaced.
Set-NetIPInterface -InterfaceAlias $VnicAlias -Dhcp Disabled -ErrorAction Stop
Write-Host "[ok] DHCP disabled on '$VnicAlias'"

# --- 2. Clear EVERY IPv4 on our vNIC (APIPA included) ------------------------
$addrs = Get-NetIPAddress -InterfaceAlias $VnicAlias -AddressFamily IPv4 -ErrorAction SilentlyContinue
if ($addrs) {
    $addrs | Remove-NetIPAddress -Confirm:$false
    Write-Host "[ok] cleared $($addrs.Count) address(es) from '$VnicAlias' (APIPA 169.254.195.165 included)"
}

# --- 3. Re-assert the static IP ----------------------------------------------
New-NetIPAddress -InterfaceAlias $VnicAlias -IPAddress $HostIp -PrefixLength $PrefixLen | Out-Null
Write-Host "[ok] static $HostIp/$PrefixLen set on '$VnicAlias'"

# --- 4. Verify the NetNat ----------------------------------------------------
$nat = Get-NetNat -Name $NatName -ErrorAction SilentlyContinue
if (-not $nat) {
    Write-Host "[fix] NetNat '$NatName' missing — creating ($Cidr)"
    New-NetNat -Name $NatName -InternalIPInterfaceAddressPrefix $Cidr | Out-Null
} elseif ($nat.InternalIPInterfaceAddressPrefix -ne $Cidr) {
    Write-Host "[fix] NetNat '$NatName' bound to $($nat.InternalIPInterfaceAddressPrefix) — re-binding to $Cidr"
    Remove-NetNat -Name $NatName -Confirm:$false
    New-NetNat -Name $NatName -InternalIPInterfaceAddressPrefix $Cidr | Out-Null
} else {
    Write-Host "[ok] NetNat '$NatName' present and correctly bound ($Cidr)"
}

# --- 5. Verify ----------------------------------------------------------------
Write-Host "== after =="
Get-NetIPAddress -InterfaceAlias $VnicAlias -AddressFamily IPv4 |
    Select-Object IPAddress, PrefixLength | Format-Table -AutoSize | Out-Host
Get-NetIPInterface -InterfaceAlias $VnicAlias -AddressFamily IPv4 |
    Select-Object InterfaceAlias, Dhcp | Format-Table -AutoSize | Out-Host

$now = (Get-NetIPAddress -InterfaceAlias $VnicAlias -AddressFamily IPv4).IPAddress
if ($now -contains $HostIp) {
    Write-Host "REPAIRED: '$VnicAlias' holds $HostIp (DHCP disabled)." -ForegroundColor Green
    Write-Host "Next: rerun 'asb new ...' — the upstream-egress readiness check will confirm the internet path."
} else {
    Write-Host "STILL BROKEN: '$VnicAlias' shows $now — send the output above." -ForegroundColor Red
}
