# install.ps1 — asb installer (local checkout only).
#
#   .\install.ps1
#
# Builds the CLI when missing or older than the
# sources, copies it to %LOCALAPPDATA%\asb\bin, adds that dir to the user PATH
# (registry; no admin needed), and prints `asb version` to verify. There is no
# download path and no version option.
$ErrorActionPreference = 'Stop'

if (-not $PSScriptRoot) { throw "run install.ps1 from a checkout: .\install.ps1" }
if ($args.Count -gt 0) { throw "install.ps1 takes no arguments" }
Set-Location $PSScriptRoot

$binDir = Join-Path (Join-Path $env:LOCALAPPDATA 'asb') 'bin'
$srcExe = Join-Path (Join-Path $PSScriptRoot 'bin') 'asb.exe'
$dstExe = Join-Path $binDir 'asb.exe'

function Test-BinStale {
    if (!(Test-Path -LiteralPath $srcExe)) { return $true }
    $built = (Get-Item -LiteralPath $srcExe).LastWriteTime
    $roots = @('cmd', 'internal', 'assets', 'go.mod', 'go.sum') |
        ForEach-Object { Join-Path $PSScriptRoot $_ }
    $newer = Get-ChildItem -Path $roots -Recurse -File -ErrorAction SilentlyContinue |
        Where-Object { $_.LastWriteTime -gt $built } | Select-Object -First 1
    if ($newer) { return $true }
    $rootGo = Get-ChildItem -Path $PSScriptRoot -Filter *.go -File |
        Where-Object { $_.LastWriteTime -gt $built } | Select-Object -First 1
    return [bool]$rootGo
}

if (Test-BinStale) {
    Write-Host "CLI is missing or older than the sources - building"
    & (Join-Path $PSScriptRoot 'build.ps1')
}
if (-not (Test-Path -LiteralPath $srcExe)) { throw "build.ps1 did not produce $srcExe" }

New-Item -ItemType Directory -Force -Path $binDir | Out-Null
$stage = Join-Path $binDir ([IO.Path]::GetRandomFileName())
try {
    Copy-Item -LiteralPath $srcExe -Destination $stage
    if ([IO.File]::Exists($dstExe)) {
        [IO.File]::Replace($stage, $dstExe, "$stage.old")
        [IO.File]::Delete("$stage.old")
    } else {
        [IO.File]::Move($stage, $dstExe)
    }
} finally {
    if ([IO.File]::Exists($stage)) { [IO.File]::Delete($stage) }
}
Write-Host "installed $dstExe"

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
