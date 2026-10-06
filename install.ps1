# install.ps1 — asb installer (ASB-SPEC §23 first-run-and-outputs).
# Default: downloads the release zip for the pinned version, extracts asb.exe
# to %LOCALAPPDATA%\asb\bin, adds that dir to the user PATH (registry), prints
# `asb version` to verify. Repo-root artifact; NOT embedded.
# Local:  -Local installs from the repo's own build (bin\asb.exe; built on the
#         spot via `go build` when missing) instead of a GitHub release.
param(
    [string]$Version = "latest",
    [string]$BaseUrl  = "https://github.com/agent-sandbox/asb/releases/download",
    [switch]$Local
)
$ErrorActionPreference = 'Stop'

$binDir  = Join-Path $env:LOCALAPPDATA 'asb\bin'
$zipPath = Join-Path $env:TEMP 'asb-install.zip'

if ($Local) {
    Set-Location $PSScriptRoot
    $srcExe = Join-Path $PSScriptRoot 'bin\asb.exe'
    if (-not (Test-Path $srcExe)) {
        Write-Host "bin\asb.exe missing — building (go build ./cmd/asb)"
        New-Item -ItemType Directory -Force -Path .\bin | Out-Null
        go build -o .\bin\asb.exe ./cmd/asb
        if ($LASTEXITCODE -ne 0) { throw "local build failed" }
    }
    New-Item -ItemType Directory -Force -Path $binDir | Out-Null
    Copy-Item -LiteralPath $srcExe -Destination (Join-Path $binDir 'asb.exe') -Force
} else {
    if ($Version -eq 'latest') {
        # resolve latest release tag via the GitHub API (best-effort; a pinned
        # version needs no network probe)
        try {
            $rel = Invoke-RestMethod 'https://api.github.com/repos/agent-sandbox/asb/releases/latest'
            $Version = $rel.tag_name
        } catch {
            throw "could not resolve the latest release (pass -Version <tag>): $($_.Exception.Message)"
        }
    }

    $asset = "$BaseUrl/v$Version/asb_$($Version)_windows_amd64.zip"
    Write-Host "downloading $asset"
    Invoke-WebRequest -Uri $asset -OutFile $zipPath

    Expand-Archive -Path $zipPath -DestinationPath $binDir -Force
    Remove-Item $zipPath -ErrorAction SilentlyContinue
}

# user PATH (registry; no admin needed)
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($userPath -notlike "*$binDir*") {
    [Environment]::SetEnvironmentVariable('Path', "$userPath;$binDir", 'User')
    Write-Host "added $binDir to the user PATH (new shells pick it up)"
}

# verify
$exe = Join-Path $binDir 'asb.exe'
if (Test-Path $exe) {
    & $exe version
} else {
    throw "install completed but $exe was not found (-Local layout)"
}
