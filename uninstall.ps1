# uninstall.ps1 — asb uninstaller (ASB-SPEC §first-run-and-outputs).
# Removes the PATH entry + the bin dir. Does NOT touch ~/.asb/ (state,
# secrets, disks survive; explicit `asb vm delete --forget` / disk cleanup is
# the operator's act).
$ErrorActionPreference = 'Stop'

$binDir = Join-Path $env:LOCALAPPDATA 'asb\bin'

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($userPath -like "*$binDir*") {
    $newPath = ($userPath -split ';' | Where-Object { $_ -and $_ -ne $binDir }) -join ';'
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
    Write-Host "removed $binDir from the user PATH"
}

if (Test-Path $binDir) {
    Remove-Item $binDir -Recurse -Force
    Write-Host "removed $binDir"
}

Write-Host "asb uninstalled. ~/.asb/ (state, secrets, workspace disks) was NOT touched;"
Write-Host "clean it explicitly with 'asb vm delete <id> --forget --delete-disk' if desired."
