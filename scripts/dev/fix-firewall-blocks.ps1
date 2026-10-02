# Removes the auto-created "Query User" Inbound Block rules that Windows Defender
# Firewall silently created for dev binaries (dismissed firewall prompts), which
# drop ALL guest->host inbound traffic to listeners owned by these programs — the
# root cause of the hostServices-hop E2E failure (asb-e2e sink + pwsh/python
# helpers were unreachable from VMs, while host-local self-connects worked).
# Run ELEVATED once:  sudo pwsh -File scripts/dev/fix-firewall-blocks.ps1
$ErrorActionPreference = 'Stop'
$targets = @(
  'C:\code\agent-sandbox\bin\asb-e2e.exe',
  'C:\code\agent-sandbox\bin\asb.exe',
  'C:\users\nathanw\appdata\local\programs\python\python312\python.exe',
  'C:\program files\windowsapps\microsoft.powershell_7.6.6.0_x64__8wekyb3d8bbwe\pwsh.exe'
)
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
