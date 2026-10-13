# uninstall.ps1 — asb uninstaller.
# Removes the PATH entry + the bin dir. Does NOT touch ~/.asb/ (state,
# secrets, disks survive; explicit `asb delete --forget` / disk cleanup is
# the operator's act).
$ErrorActionPreference = 'Stop'

$binDir = Join-Path $env:LOCALAPPDATA 'asb\bin'

# user PATH (registry) — remove EVERY entry that points at the asb bin dir
# (string-compare after normalization so trailing slashes / case don't strand
# the entry; a substring -like match would leave path variants behind)
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($userPath) {
    $entries = $userPath -split ';' | Where-Object {
        $_ -and ($_.TrimEnd('\') -ine $binDir.TrimEnd('\'))
    }
    $newPath = $entries -join ';'
    if ($newPath -ne $userPath) {
        [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
        Write-Host "removed $binDir from the user PATH"
    }
}

if (Test-Path $binDir) {
    Remove-Item $binDir -Recurse -Force
    Write-Host "removed $binDir"
}

Write-Host "asb uninstalled. ~/.asb/ (state, secrets, workspace disks) was NOT touched;"
Write-Host "clean it explicitly with 'asb delete <id> --forget --delete-disk' if desired."
