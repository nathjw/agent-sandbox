# Helper for a separately provisioned Hyper-V development VM.
# Setup: docs/agent-testing.md, "Cross-OS testing via a VM".
# Override -VmName, -User, -Key and -RepoRoot for your own setup.
#
# Usage:
#   .\scripts\devvm\vm.ps1 ip                 print the VM's current IPv4
#   .\scripts\devvm\vm.ps1 ssh [args...]      passthrough ssh session (also flags)
#   .\scripts\devvm\vm.ps1 exec <cmd...>      run a command in a login shell (bash -lc)
#   .\scripts\devvm\vm.ps1 sync               tar -> scp -> untar the repo into ~/asb-src
#   .\scripts\devvm\vm.ps1 health             kvm-ok, virsh uri, nwfilter-list, net/pool list
#   .\scripts\devvm\vm.ps1 wait               block until ssh answers (boot polling)
#
# Key: .e2e-run\devvm\id_ed25519 (gitignored scratch). The VM is named
# devkvm-host deliberately WITHOUT the asb- prefix so orphan-sweeps never eat it.
[CmdletBinding(PositionalBinding = $false)]
param(
    [Parameter(Position = 0)]
    [ValidateSet('ip', 'ssh', 'exec', 'sync', 'health', 'wait')]
    [string]$Command,

    [Parameter(Position = 1, ValueFromRemainingArguments = $true)]
    [string[]]$Rest,

    [ValidateNotNullOrEmpty()]
    [string]$VmName = 'devkvm-host',

    [ValidateNotNullOrEmpty()]
    [string]$User = 'asb',

    [string]$Key,

    [ValidateNotNullOrEmpty()]
    [string]$RepoRoot = (Split-Path -Parent (Split-Path -Parent $PSScriptRoot))
)

$ErrorActionPreference = 'Stop'

if (-not $Key) { $Key = Join-Path $RepoRoot '.e2e-run\devvm\id_ed25519' }
if ($VmName -like 'asb-*') {
    throw "Choose a dev VM name without the 'asb-' prefix; ASB reserves that prefix for managed VMs."
}

function Get-DevVmIP {
    if (-not (Get-VM -Name $VmName -ErrorAction SilentlyContinue)) {
        throw "VM '$VmName' does not exist. Create it using docs/agent-testing.md (Cross-OS testing via a VM), or pass -VmName."
    }
    # @() forces an array: a single passing IP would otherwise assign a
    # scalar String, and $ips[0] would index its first CHARACTER ("1"), not
    # the address.
    $ips = @((Get-VMNetworkAdapter -VMName $VmName).IPAddresses |
        Where-Object { $_ -match '^\d+\.\d+\.\d+\.\d+$' })
    if ($ips) { return $($ips[0]) }
    # Fallback: the Default Switch DNS proxy resolves <vm>.mshome.net even
    # when the guest KVP daemon is lagging (asb's own pre-KVP ssh-wait path).
    return "$VmName.mshome.net"
}

function Get-SshOpts {
    @('-i', $Key,
      '-o', 'StrictHostKeyChecking=accept-new',
      '-o', 'BatchMode=yes',
      '-o', 'ConnectTimeout=10')
}

function Invoke-Remote {
    param([string]$RemoteCmd)
    $ip = Get-DevVmIP
    # Stream output straight to the host console (Out-Host); otherwise it
    # would land in this function's output pipeline and be swallowed by
    # callers that assign the result.
    & ssh (Get-SshOpts) "$User@$ip" $RemoteCmd 2>&1 | Out-Host
    return $LASTEXITCODE
}

if ($Command -and $Command -ne 'ip' -and -not (Test-Path -LiteralPath $Key -PathType Leaf)) {
    throw "SSH key not found: $Key. Pass -Key with the private key for the dev VM."
}

switch ($Command) {
    'ip' {
        Get-DevVmIP
    }
    'wait' {
        $deadline = (Get-Date).AddMinutes(30)
        while ((Get-Date) -lt $deadline) {
            $ip = $null
            try { $ip = Get-DevVmIP } catch {}
            if ($ip) {
                & ssh (Get-SshOpts) -o 'ConnectTimeout=5' "$User@$ip" 'echo ready' 2>$null
                if ($LASTEXITCODE -eq 0) { exit 0 }
            }
            Start-Sleep -Seconds 10
        }
        throw "ssh to '$VmName' not ready within 30 min."
    }
    'ssh' {
        $ip = Get-DevVmIP
        & ssh (Get-SshOpts) "$User@$ip" @Rest
        exit $LASTEXITCODE
    }
    'exec' {
        if (-not $Rest) { throw 'exec requires a command, e.g. .\vm.ps1 exec go version' }
        # Re-join into one string, single-quote-escaped for the remote shell,
        # and run via bash -lc so /usr/local/go/bin (login PATH) is present.
        $joined  = ($Rest -join ' ')
        $escaped = "'" + ($joined -replace "'", "'\''") + "'"
        $code = Invoke-Remote "bash -lc $escaped"
        exit $code
    }
    'sync' {
        $ip = Get-DevVmIP
        $tarball = Join-Path ([IO.Path]::GetTempPath()) "asb-src-$(Get-Date -Format 'yyyyMMdd-HHmmss').tar.gz"
        Push-Location $RepoRoot
        try {
            # libarchive matches slash-free patterns against basenames, so these
            # prune every .git / .e2e-* / bin / .vs component anywhere in the tree.
            tar -czf $tarball --exclude='.git' --exclude='.e2e-*' --exclude='bin' --exclude='.vs' .
            if ($LASTEXITCODE -ne 0) { throw "tar failed with exit $LASTEXITCODE" }
        } finally { Pop-Location }
        try {
            & scp (Get-SshOpts) $tarball "${User}@${ip}:/tmp/asb-src.tar.gz"
            if ($LASTEXITCODE -ne 0) { throw "scp failed with exit $LASTEXITCODE" }
            $code = Invoke-Remote 'mkdir -p ~/asb-src && tar -xzf /tmp/asb-src.tar.gz -C ~/asb-src && rm -f /tmp/asb-src.tar.gz && { chmod +x ~/asb-src/install.sh 2>/dev/null || true; }'
            if ($code -ne 0) { throw "remote untar failed with exit $code" }

            Write-Host "synced $RepoRoot -> ${User}@${ip}:~/asb-src"
        } finally {
            Remove-Item $tarball -ErrorAction SilentlyContinue
        }
    }
    'health' {
        $sections = [ordered]@{
            'kvm-ok'        = 'sudo kvm-ok'
            'virsh uri'     = 'virsh -c qemu:///system uri'
            'nwfilter-list' = 'virsh -c qemu:///system nwfilter-list'
            'net-list'      = 'virsh -c qemu:///system net-list --all'
            'pool-list'     = 'virsh -c qemu:///system pool-list --all'
        }
        $failed = $false
        foreach ($name in $sections.Keys) {
            Write-Host "=== $name ==="
            $code = Invoke-Remote $sections[$name]
            if ($code -ne 0) { $failed = $true; Write-Host "(exit $code)" }
        }
        exit ($(if ($failed) { 1 } else { 0 }))
    }
    default {
        Write-Host "usage: .\vm.ps1 [-VmName <name>] [-User <user>] [-Key <path>] [-RepoRoot <path>] {ip|ssh [args]|exec <cmd...>|sync|health|wait}"
        exit 2
    }
}
