# build.ps1 — build the asb CLI, background updater and e2e harness from this checkout.
#
#   .\build.ps1
#
# No options: the version is always 0.0.0-dev+<git short SHA>, plus
# -dirty-<fingerprint> when the working tree has uncommitted or untracked
# changes. The binaries land in bin\.
$ErrorActionPreference = 'Stop'

if (-not $PSScriptRoot) { throw "run build.ps1 from a checkout: .\build.ps1" }
if ($args.Count -gt 0) { throw "build.ps1 takes no arguments" }
Set-Location $PSScriptRoot

# Fingerprint of the dirty state: the diff against HEAD plus the blobs of
# untracked (non-ignored) files, hashed by git itself. Staging, rebuilds and
# platforms therefore agree on the same state, and any single edit changes it.
function Get-DirtyFingerprint {
    $diffHash = @(git diff HEAD --binary --no-color --no-ext-diff --no-textconv 2>$null |
        git hash-object --stdin)[0]
    $manifest = @(foreach ($f in (git ls-files --others --exclude-standard)) {
        $blob = ""
        try { $blob = (git hash-object -- $f) } catch {}
        "$blob $f"
    })
    $text = "$diffHash"
    if ($manifest.Count -gt 0) { $text += "`n" + ($manifest -join "`n") }
    $hash = @($text | git hash-object --stdin)[0]
    if (-not $hash) { return "unknown" }
    return $hash.Substring(0, [Math]::Min(12, $hash.Length))
}

$version = "0.0.0-dev"
$short = ""
try { $short = (git rev-parse --short HEAD) 2>$null } catch {}
if ($short) {
    $version = "0.0.0-dev+$short"
    # Uncommitted (or untracked) sources compile into the binary, so the
    # commit alone would overstate what is running.
    try {
        if (git status --porcelain 2>$null) {
            $version += "-dirty-" + (Get-DirtyFingerprint)
        }
    } catch {}
} else {
    Write-Warning "no git commit available - stamping $version"
}

$outDir = Join-Path $PSScriptRoot 'bin'
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
$asbExe = Join-Path $outDir 'asb.exe'
$updateExe = Join-Path $outDir 'asb-update.exe'
$e2eExe = Join-Path $outDir 'asb-e2e.exe'
$ldflags = "-X asb/internal/cli.versionOverride=$version"

go build -ldflags $ldflags -o $asbExe ./cmd/asb
if ($LASTEXITCODE -ne 0) { throw "asb build failed" }
# Task Scheduler starts the update command without allocating a console.
go build -ldflags "$ldflags -H=windowsgui" -o $updateExe ./cmd/asb
if ($LASTEXITCODE -ne 0) { throw "asb-update build failed" }
go build -ldflags $ldflags -o $e2eExe ./cmd/asb-e2e
if ($LASTEXITCODE -ne 0) { throw "asb-e2e build failed" }

Write-Host "built bin\asb.exe + bin\asb-update.exe + bin\asb-e2e.exe ($version)"
& $asbExe version
if ($LASTEXITCODE -ne 0) { throw "bin\asb.exe did not answer 'asb version'" }
