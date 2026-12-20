# Use -Release for the latest stable Windows x64 binary. Without arguments,
# install this checkout, rebuilding bin/asb.exe when missing or stale.
param([switch]$Release)
$ErrorActionPreference = 'Stop'
if ($args.Count -gt 0) { throw "usage: install.ps1 [-Release]" }

function Get-AsbRelease {
    param([string]$Destination)
    $base = 'https://github.com/nathjw/agent-sandbox/releases'
    $asset = 'asb-windows-amd64.exe'
    Invoke-WebRequest -UseBasicParsing -Uri "$base/latest/download/VERSION" -OutFile $Destination
    $tag = [IO.File]::ReadAllText($Destination).Trim()
    if ($tag -cnotmatch '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$') {
        throw "Invalid release tag"
    }
    Write-Host "Downloading asb $tag"
    $url = "$base/download/$tag/$asset"
    Invoke-WebRequest -UseBasicParsing -Uri "$url.sha256" -OutFile $Destination
    $expected = [IO.File]::ReadAllText($Destination).Trim()
    Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $Destination
    $actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $Destination).Hash
    if ($expected -ne "$actual  $asset") { throw "SHA-256 mismatch for $asset" }
}

$binDir = Join-Path (Join-Path $env:LOCALAPPDATA 'asb') 'bin'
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

if ($Release) {
    if (($env:PROCESSOR_ARCHITECTURE -ne 'AMD64') -and ($env:PROCESSOR_ARCHITEW6432 -ne 'AMD64')) {
        throw "Releases require Windows x64"
    }
} else {
    if (-not $PSScriptRoot) { throw "run install.ps1 from a checkout or specify -Release" }
    $srcExe = Join-Path (Join-Path $PSScriptRoot 'bin') 'asb.exe'
    if (Test-BinStale) {
        Write-Host "CLI is missing or older than the sources - building"
        & (Join-Path $PSScriptRoot 'build.ps1')
    }
    if (-not (Test-Path -LiteralPath $srcExe)) { throw "build.ps1 did not produce $srcExe" }
}

New-Item -ItemType Directory -Force -Path $binDir | Out-Null
$stage = Join-Path $binDir ([IO.Path]::GetRandomFileName())
try {
    if ($Release) {
        $ProgressPreference = 'SilentlyContinue'
        Get-AsbRelease $stage
    } else {
        Copy-Item -LiteralPath $srcExe -Destination $stage
    }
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
Write-Host "First setup: asb config set nathjw/agent-sandbox-config-example"
