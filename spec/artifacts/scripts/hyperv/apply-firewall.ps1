# Apply the FULL per-sandbox firewall composition in ONE invocation (create step `firewall`):
#   sandbox privnet NIC:   deny-all foundation + proxy(3128/tcp)/DNS(53/udp) stateful allows
#                          + per-target direct-TCP allows (directAllow)
#   sandbox mgmt NIC:      address-free Default-Switch lockdown
#   gateway mgmt NIC:      address-free Default-Switch lockdown
#   gateway egress NIC:    egress lockdown + per-port host-service allows
# Weight discipline (ASB-SPEC §hyperv-firewall): weights unique per direction, highest wins;
# each section CLEARS only the NIC it owns (the section's scripts were merged, not their
# ownership) — clear-then-add per section preserves idempotency. Stateful rules require
# -Protocol; -IdleSessionTimeout 3600. Positional params (all from §01 constants):
#   $1 SandboxVm  $2 GatewayVm  $3 PrivateSwitch  $4 GatewayIp  $5 EgressSwitch
#   $6 EgressPrefix (192.168.64.0/24)  $7 HostIp (192.168.64.1)
#   $8 HostServiceTcpPortsCsv ('' = none)
#   $9 DirectTcpCsv ('ip:port,ip:port' — '' = proxy-only posture)
param(
    [string]$SandboxVm,
    [string]$GatewayVm,
    [string]$PrivateSwitch,
    [string]$GatewayIp,
    [string]$EgressSwitch,
    [string]$EgressPrefix,
    [string]$HostIp,
    [string]$HostServiceTcpPortsCsv,
    [string]$DirectTcpCsv
)
$ErrorActionPreference = 'Stop'
# The literal 'Default Switch' below is Hyper-V's INTRINSIC name for that switch (the one
# legitimate hardcoded literal, per ASB-SPEC §constants) — never a passed-in environment value.

function Get-SectionNic([string]$VmName, [string]$SwitchName) {
    $nic = Get-VMNetworkAdapter -VMName $VmName | Where-Object { $_.SwitchName -eq $SwitchName } | Select-Object -First 1
    if (-not $nic) { throw "No NIC on VM '$VmName' is attached to vSwitch '$SwitchName'." }
    return $nic
}
$Base = 100; $Deny = 1; $UdpOffset = 1; $TcpOffset = 2; $Idle = 3600
$DhcpPort = 67; $DhcpBcast = '255.255.255.255'
$InternetOffset = 10; $PrefixDenyOffset = 20
$ProxyPort = 3128; $DnsPort = 53

# --- Section 1: sandbox privnet (deny-all + proxy/DNS + direct allows) --------------------------
# Parse the direct-egress tokens BEFORE touching the NIC: a malformed entry must abort the
# step with the policy untouched, never leave a half-cleared ACL (the Go side validates the
# same shape at profile load — this is the script's own guard, so a hand-run invocation
# cannot install a partial policy either).
$directTargets = @()
foreach ($token in ($DirectTcpCsv -split ',' | Where-Object { $_ -ne '' })) {
    $parts = $token.Split(':')
    if ($parts.Count -ne 2) {
        throw "DirectTcpCsv token '$token' is not ip:port"
    }
    $ip = $null
    if (-not [System.Net.IPAddress]::TryParse($parts[0], [ref]$ip) -or $ip.AddressFamily -ne [System.Net.Sockets.AddressFamily]::InterNetwork) {
        throw "DirectTcpCsv token '$token' does not carry an IPv4 address"
    }
    $port = 0
    if (-not [int]::TryParse($parts[1], [ref]$port) -or $port -lt 1 -or $port -gt 65535) {
        throw "DirectTcpCsv token '$token' does not carry a TCP port in 1-65535"
    }
    $directTargets += [pscustomobject]@{ IP = $ip.ToString(); Port = $port }
}

$nic = Get-SectionNic $SandboxVm $PrivateSwitch
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Inbound -Weight $Deny | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $Deny | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol TCP -RemotePort $ProxyPort -RemoteIPAddress $GatewayIp -Stateful $true -IdleSessionTimeout $Idle -Weight $Base | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol UDP -RemotePort $DnsPort -RemoteIPAddress $GatewayIp -Stateful $true -IdleSessionTimeout $Idle -Weight ($Base + $UdpOffset) | Out-Null
# Direct (non-proxy) egress: one stateful outbound allow per (ip, port). The deny-all
# foundation sits at weight 1, so every allow must sit above it — the direct weights start
# above the proxy/DNS pair and stay unique per rule (highest wins; ties are undefined).
$directWeight = $Base + $TcpOffset
foreach ($t in $directTargets) {
    $directWeight = $directWeight + 1
    $nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol TCP -RemotePort $t.Port -RemoteIPAddress $t.IP -Stateful $true -IdleSessionTimeout $Idle -Weight $directWeight | Out-Null
}

# --- Section 2: sandbox mgmt (Default Switch, address-free) -------------------------------------
$nic = Get-SectionNic $SandboxVm 'Default Switch'
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Weight $Base | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Protocol UDP -Stateful $true -IdleSessionTimeout $Idle -Weight ($Base + $UdpOffset) | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Protocol TCP -Stateful $true -IdleSessionTimeout $Idle -Weight ($Base + $TcpOffset) | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $Deny | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol UDP -RemotePort $DhcpPort -RemoteIPAddress $DhcpBcast -Weight $Base | Out-Null

# --- Section 3: gateway mgmt (Default Switch, address-free) -------------------------------------
$nic = Get-SectionNic $GatewayVm 'Default Switch'
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Weight $Base | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Protocol UDP -Stateful $true -IdleSessionTimeout $Idle -Weight ($Base + $UdpOffset) | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Protocol TCP -Stateful $true -IdleSessionTimeout $Idle -Weight ($Base + $TcpOffset) | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $Deny | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol UDP -RemotePort $DhcpPort -RemoteIPAddress $DhcpBcast -Weight $Base | Out-Null

# --- Section 4: gateway egress (internet allow, /24 isolate, host-service ports) ----------------
$nic = Get-SectionNic $GatewayVm $EgressSwitch
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Weight $Base | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -RemoteIPAddress $EgressPrefix -Weight ($Base + $PrefixDenyOffset) | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Weight ($Base + $InternetOffset) | Out-Null
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $Deny | Out-Null
$hsWeight = $Base + $PrefixDenyOffset
foreach ($portToken in ($HostServiceTcpPortsCsv -split ',' | Where-Object { $_ -ne '' })) {
    $hsWeight = $hsWeight + 1
    $nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol TCP -RemotePort ([int]$portToken) -RemoteIPAddress $HostIp -Weight $hsWeight | Out-Null
}
