# Removes the auto-created "Query User" Inbound Block rules that Windows Defender
# Firewall silently created for dev binaries (dismissed firewall prompts), which
# drop ALL guest->host inbound traffic to listeners owned by these programs —
# guests cannot reach the hostServices-hop helpers (asb-e2e sink + pwsh/python
# helpers) from VMs, while host-local self-connects work.
# Run ELEVATED once:  sudo pwsh -File scripts/dev/fix-firewall-blocks.ps1
$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path (Split-Path $PSScriptRoot -Parent) -Parent
$targets = @(
  (Join-Path $repoRoot 'bin\asb-e2e.exe'),
  (Join-Path $repoRoot 'bin\asb.exe')
)
foreach ($name in @('python.exe', 'pwsh.exe')) {
  $command = Get-Command $name -CommandType Application -ErrorAction SilentlyContinue |
    Select-Object -First 1
  if ($command) { $targets += $command.Source }
}
foreach ($app in $targets) {
  $rules = Get-NetFirewallApplicationFilter -Program $app -ErrorAction SilentlyContinue |
    Get-NetFirewallRule -ErrorAction SilentlyContinue |
    Where-Object { $_.Direction -eq 'Inbound' -and $_.Action -eq 'Block' }
  foreach ($r in $rules) {
    Remove-NetFirewallRule -Name $r.Name -ErrorAction Stop
    Write-Host "removed block rule: $($r.DisplayName) [$app]"
  }
}
# Add a durable allow rule for the asb toolchain listeners (any port, these
# binaries) so future firewall prompts don't re-create blocks:
foreach ($app in $targets) {
  if (-not (Test-Path $app)) { continue }
  New-NetFirewallRule -DisplayName 'asb dev tools (inbound allow)' -Direction Inbound -Action Allow `
    -Program $app -Protocol TCP -Profile Any -ErrorAction SilentlyContinue | Out-Null
}
Write-Host 'allow rules added'
