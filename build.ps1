# build.ps1 — build the asb CLI and e2e harness from this checkout.
#
#   .\build.ps1
#
# No options: the version is always 0.0.0-dev+<git short SHA> and the binaries
# land in bin\.
$ErrorActionPreference = 'Stop'

if (-not $PSScriptRoot) { throw "run build.ps1 from a checkout: .\build.ps1" }
if ($args.Count -gt 0) { throw "build.ps1 takes no arguments" }
Set-Location $PSScriptRoot

$version = "0.0.0-dev"
$short = ""
try { $short = (git rev-parse --short HEAD) 2>$null } catch {}
if ($short) {
    $version = "0.0.0-dev+$short"
    # Uncommitted (or untracked) sources compile into the binary, so the
    # commit alone would overstate what is running.
    try {
        if (git status --porcelain 2>$null) { $version += "-dirty" }
    } catch {}
} else {
    Write-Warning "no git commit available - stamping $version"
}

$outDir = Join-Path $PSScriptRoot 'bin'
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
$asbExe = Join-Path $outDir 'asb.exe'
$e2eExe = Join-Path $outDir 'asb-e2e.exe'
$ldflags = "-X asb/internal/cli.versionOverride=$version"

go build -ldflags $ldflags -o $asbExe ./cmd/asb
if ($LASTEXITCODE -ne 0) { throw "asb build failed" }
go build -ldflags $ldflags -o $e2eExe ./cmd/asb-e2e
if ($LASTEXITCODE -ne 0) { throw "asb-e2e build failed" }

Write-Host "built bin\asb.exe + bin\asb-e2e.exe ($version)"
& $asbExe version
if ($LASTEXITCODE -ne 0) { throw "bin\asb.exe did not answer 'asb version'" }
