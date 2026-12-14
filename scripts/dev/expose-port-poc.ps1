#Requires -Version 7
<#
.SYNOPSIS
  POC: expose a loopback-only port inside an asb sandbox to the local network.

.DESCRIPTION
  Holds a foreground SSH local forward from <BindAddress>:<HostPort> on this
  host to <GuestHost>:<GuestPort> inside the sandbox, with a temporary
  Windows Firewall allow rule scoped to that address/port and the given remote
  addresses. The forward only carries connections from the LAN into the guest.
  The sandbox gets no new outbound path, so the gateway's egress policy still
  applies.

  Steps:
    1. Resolve the sandbox dial host + key from `asb ssh <id>`.
    2. Preflight: guest reachable over SSH, something listening on the guest
       port, host port free, no inbound Block rule on ssh.exe, network
       profile not Public.
    3. Create the firewall rule (self-elevates via UAC when not admin).
    4. Start `ssh -N -L ...` with ExitOnForwardFailure, probe it from the host.
    5. Hold until Ctrl-C, then stop ssh and remove the firewall rule.

.EXAMPLE
  pwsh -File scripts/dev/expose-port-poc.ps1 -Id mysbx
  # 3011 in the guest -> <auto LAN IP>:3011, reachable from the local subnet

.EXAMPLE
  pwsh -File scripts/dev/expose-port-poc.ps1 -Id mysbx -RemoteAddress 192.168.1.20,192.168.1.21
  # only two LAN clients may connect

.EXAMPLE
  pwsh -File scripts/dev/expose-port-poc.ps1 -Id mysbx -BindAddress 127.0.0.1
  # host-only forward (no firewall rule) - a baseline to compare against
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Id,
    [int]$GuestPort = 3011,
    [int]$HostPort = 0,
    [string]$GuestHost = '127.0.0.1',
    [string]$BindAddress = '',
    [string[]]$RemoteAddress = @('LocalSubnet'),
    [switch]$KeepFirewallRule,
    [switch]$AllowPublicNetwork,
    [string]$Asb = ''
)

$ErrorActionPreference = 'Stop'
if ($HostPort -eq 0) { $HostPort = $GuestPort }

function Write-Step($msg) { Write-Host "==> $msg" -ForegroundColor Cyan }
function Write-Ok($msg)   { Write-Host "    ok: $msg" -ForegroundColor Green }
function Write-Warn2($msg) { Write-Host "    warn: $msg" -ForegroundColor Yellow }
function Fail($msg) { Write-Host "ERROR: $msg" -ForegroundColor Red; exit 1 }

function Test-IsAdmin {
    ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
    ).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

# Runs a PowerShell command elevated: inline when already admin, otherwise in a
# UAC-prompted child pwsh (EncodedCommand sidesteps argument quoting).
function Invoke-Elevated([string]$Command) {
    if (Test-IsAdmin) {
        & ([scriptblock]::Create($Command))
        return
    }
    $wrapped = "`$ErrorActionPreference='Stop'; try { $Command; exit 0 } catch { Write-Error `$_; exit 1 }"
    $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($wrapped))
    $pwsh = (Get-Process -Id $PID).Path
    $p = Start-Process -FilePath $pwsh -Verb RunAs -Wait -PassThru -WindowStyle Hidden `
        -ArgumentList '-NoProfile', '-NonInteractive', '-EncodedCommand', $encoded
    if ($p.ExitCode -ne 0) { throw "elevated command failed (exit $($p.ExitCode)): $Command" }
}

# ---- 1. resolve asb, ssh, dial host, key -----------------------------------
Write-Step "Resolving sandbox '$Id'"
if (-not $Asb) {
    $repoAsb = Join-Path $PSScriptRoot '..\..\bin\asb.exe'
    $Asb = (Test-Path $repoAsb) ? (Resolve-Path $repoAsb).Path : 'asb'
}
$ssh = Join-Path $env:WINDIR 'System32\OpenSSH\ssh.exe'
if (-not (Test-Path $ssh)) { $ssh = (Get-Command ssh -ErrorAction Stop).Source }

$sshOut = & $Asb ssh $Id 2>&1 | Out-String
if ($LASTEXITCODE -ne 0) { Fail "'$Asb ssh $Id' failed:`n$sshOut" }
$dialHost = [regex]::Match($sshOut, '(?m)^\s*HostName\s+(\S+)').Groups[1].Value
$keyPath  = [regex]::Match($sshOut, '(?m)^\s*IdentityFile\s+(.+?)\s*$').Groups[1].Value
if (-not $dialHost -or -not $keyPath) { Fail "could not parse HostName/IdentityFile from 'asb ssh' output:`n$sshOut" }
Write-Ok "asb=$Asb"
Write-Ok "ssh=$ssh"
Write-Ok "sandbox dial host=$dialHost key=$keyPath"

$sshOpts = @(
    '-i', "`"$keyPath`"", '-o', 'IdentitiesOnly=yes', '-o', 'BatchMode=yes',
    '-o', 'StrictHostKeyChecking=no', '-o', 'UserKnownHostsFile=NUL', '-o', 'LogLevel=ERROR',
    '-o', 'ConnectTimeout=10', '-o', 'ServerAliveInterval=30', '-o', 'ServerAliveCountMax=6'
)

# ---- 2. preflight -----------------------------------------------------------
Write-Step "Checking the guest listener on port $GuestPort"
$guestCmd = "ss -Hltn 'sport = :$GuestPort'"
$listen = & $ssh @($sshOpts | ForEach-Object { $_.Trim('"') }) "agent@$dialHost" $guestCmd 2>&1 | Out-String
if ($LASTEXITCODE -ne 0) {
    Fail "SSH to the sandbox failed (is it running? try 'asb start $Id'):`n$listen"
}
$listen = $listen.Trim()
if (-not $listen) {
    Write-Warn2 "nothing is listening on guest port $GuestPort yet; the forward will refuse connections until it is"
} else {
    # ss -H columns: State Recv-Q Send-Q Local Peer; Local is "addr:port"
    # with IPv6 in brackets ("[::1]:3011") and "*" for any.
    $locals = ($listen -split "`n") | ForEach-Object { ($_.Trim() -split '\s+')[3] } | Where-Object { $_ }
    Write-Ok "guest listening on: $($locals -join ', ')"
    $guestHostBare = $GuestHost.Trim('[', ']')
    $reachable = $locals | Where-Object {
        $addr = $_.Substring(0, $_.LastIndexOf(':'))
        $addr.Trim('[', ']') -eq $guestHostBare -or $addr -in @('0.0.0.0', '[::]', '*')
    }
    if (-not $reachable) {
        Write-Warn2 "no listener matches -GuestHost $GuestHost (an app bound only to [::1] needs -GuestHost '[::1]')"
    }
}

Write-Step 'Choosing the host bind address'
$isLoopback = $false
if (-not $BindAddress) {
    $route = Get-NetRoute -DestinationPrefix '0.0.0.0/0' -ErrorAction SilentlyContinue |
        Sort-Object { $_.RouteMetric + (Get-NetIPInterface -InterfaceIndex $_.InterfaceIndex -AddressFamily IPv4).InterfaceMetric } |
        Select-Object -First 1
    if (-not $route) { Fail 'no IPv4 default route; pass -BindAddress explicitly' }
    $BindAddress = (Get-NetIPAddress -InterfaceIndex $route.InterfaceIndex -AddressFamily IPv4 |
        Where-Object { $_.AddressState -eq 'Preferred' } | Select-Object -First 1).IPAddress
    if (-not $BindAddress) { Fail "no usable IPv4 on interface $($route.InterfaceAlias); pass -BindAddress" }
}
if ($BindAddress -in @('0.0.0.0', '*', '::')) {
    Fail 'refusing a wildcard bind; pass the specific LAN IP so the port is not exposed on every interface'
}
if ($BindAddress -like '127.*' -or $BindAddress -eq '::1') { $isLoopback = $true }

$ifAddr = Get-NetIPAddress -IPAddress $BindAddress -ErrorAction SilentlyContinue
if (-not $ifAddr) { Fail "$BindAddress is not an address on this host" }
Write-Ok "bind $BindAddress ($($ifAddr.InterfaceAlias))"

Write-Step "Checking host port $HostPort is free"
$busy = Get-NetTCPConnection -State Listen -LocalPort $HostPort -ErrorAction SilentlyContinue |
    Where-Object { $_.LocalAddress -in @($BindAddress, '0.0.0.0', '::') }
if ($busy) {
    $owner = ($busy | ForEach-Object { (Get-Process -Id $_.OwningProcess -ErrorAction SilentlyContinue).ProcessName }) -join ', '
    Fail "host port $HostPort is already in use on $BindAddress (by: $owner); pass -HostPort"
}
Write-Ok 'free'

$fwProfile = $null
if (-not $isLoopback) {
    Write-Step 'Checking the network profile and firewall'
    $category = (Get-NetConnectionProfile -InterfaceIndex $ifAddr.InterfaceIndex -ErrorAction SilentlyContinue).NetworkCategory
    switch ("$category") {
        'Private'             { $fwProfile = 'Private' }
        'DomainAuthenticated' { $fwProfile = 'Domain' }
        'Public' {
            if (-not $AllowPublicNetwork) {
                Fail "$($ifAddr.InterfaceAlias) is on a Public network profile; switch it to Private or pass -AllowPublicNetwork"
            }
            Write-Warn2 'exposing on a Public network profile (-AllowPublicNetwork)'
            $fwProfile = 'Public'
        }
        default { Write-Warn2 "unknown network category '$category'; using profile Any"; $fwProfile = 'Any' }
    }
    Write-Ok "network profile: $category -> rule profile $fwProfile"

    # An inbound Block rule on ssh.exe (left by a dismissed firewall prompt)
    # beats any Allow rule, so the port rule alone would not open the path.
    $sshBlocks = Get-NetFirewallApplicationFilter -ErrorAction SilentlyContinue |
        Where-Object { $_.Program -and [Environment]::ExpandEnvironmentVariables($_.Program) -ieq $ssh } |
        Get-NetFirewallRule -ErrorAction SilentlyContinue |
        Where-Object { $_.Direction -eq 'Inbound' -and $_.Action -eq 'Block' -and $_.Enabled -eq 'True' }
    if ($sshBlocks) {
        Write-Warn2 "inbound Block rule(s) exist for ${ssh}: $(($sshBlocks.DisplayName | Sort-Object -Unique) -join '; ')"
        Write-Warn2 'LAN clients will be dropped until those are removed (elevated):'
        Write-Host  "      Get-NetFirewallApplicationFilter -Program '$ssh' | Get-NetFirewallRule | ? { `$_.Direction -eq 'Inbound' -and `$_.Action -eq 'Block' } | Remove-NetFirewallRule"
    } else {
        Write-Ok 'no inbound Block rules on ssh.exe'
    }
}

# ---- 3-5. firewall rule, forward, probe, hold -------------------------------
$ruleName = "asb-poc-expose-$HostPort"
$ruleCreated = $false
$proc = $null
try {
    if (-not $isLoopback) {
        if (Get-NetFirewallRule -Name $ruleName -ErrorAction SilentlyContinue) {
            Write-Step "Firewall rule '$ruleName' already exists; reusing it"
            Get-NetFirewallRule -Name $ruleName | Get-NetFirewallAddressFilter |
                Format-Table LocalAddress, RemoteAddress -AutoSize | Out-String | Write-Host
        } else {
            Write-Step "Creating firewall rule '$ruleName' (UAC prompt if not elevated)"
            $remote = ($RemoteAddress | ForEach-Object { "'$_'" }) -join ','
            Invoke-Elevated ("New-NetFirewallRule -Name '$ruleName' -DisplayName 'asb POC expose $HostPort' " +
                "-Direction Inbound -Action Allow -Protocol TCP -LocalPort $HostPort " +
                "-LocalAddress '$BindAddress' -RemoteAddress $remote -Profile $fwProfile | Out-Null")
            $ruleCreated = $true
            Write-Ok "allow TCP $BindAddress`:$HostPort from $($RemoteAddress -join ', ') (profile $fwProfile)"
        }
    }

    $forward = "${BindAddress}:${HostPort}:${GuestHost}:${GuestPort}"
    if ($BindAddress.Contains(':')) { $forward = "[${BindAddress}]:${HostPort}:${GuestHost}:${GuestPort}" }
    Write-Step "Starting forward $forward via agent@$dialHost"
    $sshArgs = @('-N', '-L', $forward, '-o', 'ExitOnForwardFailure=yes') + $sshOpts + @("agent@$dialHost")
    $proc = Start-Process -FilePath $ssh -ArgumentList $sshArgs -NoNewWindow -PassThru

    $up = $false
    $deadline = (Get-Date).AddSeconds(15)
    while ((Get-Date) -lt $deadline -and -not $proc.HasExited) {
        $client = [Net.Sockets.TcpClient]::new()
        try {
            if ($client.ConnectAsync($BindAddress, $HostPort).Wait(1000) -and $client.Connected) { $up = $true; break }
        } catch { } finally { $client.Dispose() }
        Start-Sleep -Milliseconds 500
    }
    if ($proc.HasExited) { Fail "ssh exited with code $($proc.ExitCode) before the forward came up" }
    if (-not $up) { Fail "the forward did not accept connections on ${BindAddress}:${HostPort} within 15 s" }
    Write-Ok "listening on ${BindAddress}:${HostPort} (ssh pid $($proc.Id))"

    Write-Step 'Probing over HTTP from this host'
    $url = "http://${BindAddress}:${HostPort}/"
    try {
        $r = Invoke-WebRequest -Uri $url -TimeoutSec 5 -SkipHttpErrorCheck -MaximumRedirection 0 -ErrorAction Stop
        Write-Ok "$url -> HTTP $($r.StatusCode)"
    } catch {
        Write-Warn2 "HTTP probe failed ($($_.Exception.Message)); fine if the app is not HTTP, otherwise check the guest app"
    }

    Write-Host ''
    Write-Host "Exposed. From another device on the LAN:" -ForegroundColor Green
    Write-Host "    curl -v $url"
    Write-Host "    (PowerShell: Test-NetConnection $BindAddress -Port $HostPort)"
    Write-Host ''
    Write-Host 'Ctrl-C to stop (closes the forward and removes the firewall rule).'
    while (-not $proc.WaitForExit(500)) { }
    Write-Warn2 "ssh exited with code $($proc.ExitCode)"
}
finally {
    if ($proc -and -not $proc.HasExited) {
        Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
        Write-Host 'forward closed'
    }
    if ($ruleCreated -and -not $KeepFirewallRule) {
        try {
            Invoke-Elevated "Remove-NetFirewallRule -Name '$ruleName'"
            Write-Host "firewall rule '$ruleName' removed"
        } catch {
            Write-Host "could not remove firewall rule; remove it elevated: Remove-NetFirewallRule -Name '$ruleName'" -ForegroundColor Yellow
        }
    }
}
