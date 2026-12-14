# install.ps1 — asb installer (local checkout only).
#
#   .\install.ps1
#
# Builds the CLI and background updater when missing or older than the
# sources, copies them to %LOCALAPPDATA%\asb\bin, adds that dir to the user PATH
# (registry; no admin needed), and prints `asb version` to verify. There is no
# download path and no version option.
$ErrorActionPreference = 'Stop'

if (-not $PSScriptRoot) { throw "run install.ps1 from a checkout: .\install.ps1" }
if ($args.Count -gt 0) { throw "install.ps1 takes no arguments" }
Set-Location $PSScriptRoot

$binDir = Join-Path (Join-Path $env:LOCALAPPDATA 'asb') 'bin'
$srcExe = Join-Path (Join-Path $PSScriptRoot 'bin') 'asb.exe'
$srcUpdate = Join-Path (Join-Path $PSScriptRoot 'bin') 'asb-update.exe'
$dstExe = Join-Path $binDir 'asb.exe'
$dstUpdate = Join-Path $binDir 'asb-update.exe'

function Test-BinStale {
    if (!(Test-Path -LiteralPath $srcExe) -or !(Test-Path -LiteralPath $srcUpdate)) { return $true }
    $built = (Get-Item -LiteralPath $srcExe, $srcUpdate | Sort-Object LastWriteTime | Select-Object -First 1).LastWriteTime
    $roots = @('cmd', 'internal', 'assets', 'go.mod', 'go.sum') |
        ForEach-Object { Join-Path $PSScriptRoot $_ }
    $newer = Get-ChildItem -Path $roots -Recurse -File -ErrorAction SilentlyContinue |
        Where-Object { $_.LastWriteTime -gt $built } | Select-Object -First 1
    if ($newer) { return $true }
    $rootGo = Get-ChildItem -Path $PSScriptRoot -Filter *.go -File |
        Where-Object { $_.LastWriteTime -gt $built } | Select-Object -First 1
    return [bool]$rootGo
}

# Update only the action of this installation's existing user tasks. Keep
# triggers, disabled state, and the original root and installation binding.
function Update-ScheduledActions($owner) {
    $userIds = @($owner.Name, $owner.User.Value, $owner.Name.Split('\')[-1])
    $tasks = Get-ScheduledTask -TaskPath '\' | Where-Object {
        $_.TaskName -match '^asb-orchestrator-[0-9a-f]{24}$' -and
        $_.Principal.UserId -in $userIds -and
        $_.Actions.Count -eq 1 -and $_.Actions[0].Execute -eq $dstExe -and
        $_.Actions[0].Arguments -match '^update --schedule tick --schedule-root [a-zA-Z0-9_-]+ --schedule-binding [0-9a-f]{64} -- [a-zA-Z0-9._-]+$'
    }
    foreach ($task in $tasks) {
        $action = $task.Actions[0]
        $action.Execute = $dstUpdate
        Set-ScheduledTask -TaskPath '\' -TaskName $task.TaskName -Action $action | Out-Null
    }
}

if (Test-BinStale) {
    Write-Host "CLI or background updater is missing or older than the sources - building"
    & (Join-Path $PSScriptRoot 'build.ps1')
}
if (-not (Test-Path -LiteralPath $srcExe)) { throw "build.ps1 did not produce $srcExe" }
if (-not (Test-Path -LiteralPath $srcUpdate)) { throw "build.ps1 did not produce $srcUpdate" }

New-Item -ItemType Directory -Force -Path $binDir | Out-Null
Copy-Item -LiteralPath $srcExe -Destination $dstExe -Force
Copy-Item -LiteralPath $srcUpdate -Destination $dstUpdate -Force
Write-Host "installed $dstExe and $dstUpdate"

try {
    Update-ScheduledActions ([System.Security.Principal.WindowsIdentity]::GetCurrent())
} catch {
    Write-Warning "Could not refresh scheduled updates. Run 'asb update <id> --schedule register' for each enabled sandbox. $_"
}

# user PATH (registry) — exact, normalized compare so a sibling path such as
# ...\asb\bin2 does not read as "already installed"; empty entries are dropped
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$entries = @($userPath -split ';' | Where-Object { $_ })
$present = $entries | Where-Object { $_.TrimEnd('\') -ieq $binDir.TrimEnd('\') }
if (-not $present) {
    $newPath = (@($entries) + $binDir) -join ';'
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
    Write-Host "added $binDir to the user PATH (new shells pick it up)"
}

# verify
& $dstExe version
if ($LASTEXITCODE -ne 0) { throw "installed binary did not answer 'asb version'" }
