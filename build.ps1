# build.ps1 — build the asb CLI (repo root).
# Usage:
#   .\build.ps1              # dev build  -> .\bin\asb.exe (version 0.0.0-dev)
#   .\build.ps1 -Version 1.2.3
#   .\build.ps1 -Release     # -trimpath -ldflags "-s -w", stamped version
param(
    [string]$Version = "",
    [switch]$Release,
    [switch]$Test    # run the unit suite before building
)
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

if ($Test) {
    go test ./...
    if ($LASTEXITCODE -ne 0) { throw "tests failed" }
}

$stamp = ""
if (-not $Version) {
    # derive a dev version from git when none is given (0.0.0-dev+<short>)
    $short = ""
    try { $short = (git rev-parse --short HEAD) 2>$null } catch {}
    $Version = if ($short) { "0.0.0-dev+$short" } else { "0.0.0-dev" }
}
$stamp = "-X asb/internal/cli.versionOverride=$Version"

$ldflags = $stamp
$extra = @()
if ($Release) {
    $extra = @("-trimpath")
    $ldflags = "$stamp -s -w"
}

New-Item -ItemType Directory -Force -Path .\bin | Out-Null
go build @extra -ldflags $ldflags -o .\bin\asb.exe ./cmd/asb
if ($LASTEXITCODE -ne 0) { throw "build failed" }
go build @extra -ldflags $ldflags -o .\bin\asb-e2e.exe ./cmd/asb-e2e
if ($LASTEXITCODE -ne 0) { throw "asb-e2e build failed" }

Write-Host "built .\bin\asb.exe + .\bin\asb-e2e.exe"
& .\bin\asb.exe version
