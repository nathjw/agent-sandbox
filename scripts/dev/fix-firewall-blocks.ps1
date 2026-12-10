# Repair dismissed Windows Firewall prompts for development listeners.
# Run from elevated PowerShell; use -WhatIf to preview without making changes.
# Only ASB binaries are selected by default. Additional programs and source
# networks must be explicitly supplied (see docs/development.md).
[CmdletBinding(SupportsShouldProcess = $true)]
param(
    [ValidateNotNullOrEmpty()]
    [string[]]$Program = @(
        (Join-Path (Split-Path (Split-Path $PSScriptRoot -Parent) -Parent) 'bin/asb-e2e.exe'),
        (Join-Path (Split-Path (Split-Path $PSScriptRoot -Parent) -Parent) 'bin/asb.exe')
    ),

    [ValidateNotNullOrEmpty()]
    [string[]]$RemoteAddress = @('192.168.64.0/24')
)

$ErrorActionPreference = 'Stop'
foreach ($target in ($Program | Sort-Object -Unique)) {
    if (-not (Test-Path -LiteralPath $target -PathType Leaf)) {
        Write-Host "skipped missing executable: $target (build the dev binaries first)"
        continue
    }
    $app = (Resolve-Path -LiteralPath $target).ProviderPath
    $blocks = @(Get-NetFirewallApplicationFilter -ErrorAction Stop |
        Where-Object { $_.Program -eq $app } |
        Get-NetFirewallRule -ErrorAction Stop |
        Where-Object {
            $_.Direction -eq 'Inbound' -and $_.Action -eq 'Block' -and
            $_.Name -like 'TCP Query User*'
        })

    # Stable per-program names let repeated runs update an existing allow rule.
    $hasher = [Security.Cryptography.SHA256]::Create()
    try {
        $hash = $hasher.ComputeHash([Text.Encoding]::UTF8.GetBytes($app.ToLowerInvariant()))
        $suffix = [BitConverter]::ToString($hash).Replace('-', '').Substring(0, 16)
    } finally { $hasher.Dispose() }
    $rule = @{
        Name = "asb-dev-$suffix"
        Direction = 'Inbound'
        Action = 'Allow'
        Enabled = 'True'
        Program = $app
        Protocol = 'TCP'
        RemoteAddress = $RemoteAddress
        Profile = 'Any'
        ErrorAction = 'Stop'
    }
    if ($PSCmdlet.ShouldProcess($app, "Allow TCP from $($RemoteAddress -join ', ') and remove $($blocks.Count) automatic prompt block rule(s)")) {
        if (Get-NetFirewallRule -Name $rule.Name -ErrorAction SilentlyContinue) {
            Set-NetFirewallRule @rule -NewDisplayName "asb dev listener: $app" | Out-Null
        } else {
            New-NetFirewallRule @rule -DisplayName "asb dev listener: $app" | Out-Null
        }
        foreach ($block in $blocks) {
            Remove-NetFirewallRule -Name $block.Name -ErrorAction Stop
            Write-Host "removed automatic block rule: $($block.Name) [$app]"
        }
        Write-Host "configured $($rule.Name) [$app]"
    }
}
