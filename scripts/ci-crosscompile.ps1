# P3 cross-compile gate (docs/plan-hypervisor-abstraction.md, section P3).
#
# Builds AND vets the module for GOOS=windows and GOOS=linux. The host-OS
# axis (C8/C10) is build-tagged: every Windows-only service (DPAPI, MPR
# mount, elevation, lock, hostgit, ssh discovery) must carry a complete
# non-windows counterpart, so the linux build must stay green. go vet also
# runs because it is the only check that typechecks *_test.go for the target
# GOOS (plain `go build` skips test files) — untagged tests referencing
# windows-only symbols would otherwise slip through. Exits 1 with a
# per-target summary on any failure.
#
# No CI config exists in this repo yet; this script plus the root-package
# crosscompile_test.go keep the gate enforceable locally (the test runs as
# part of `go test ./...`).
#
# Usage:  pwsh ./scripts/ci-crosscompile.ps1 [-RepoRoot <path>]

[CmdletBinding()]
param(
    # Repo root; defaults to the parent of this script's directory.
    [string]$RepoRoot = (Split-Path $PSScriptRoot -Parent)
)

$ErrorActionPreference = 'Stop'
Push-Location $RepoRoot
try {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        Write-Error 'go toolchain not on PATH'
    }
    $rows = @()
    $failed = $false
    foreach ($goos in @('windows', 'linux')) {
        $env:GOOS = $goos
        foreach ($stage in @('build', 'vet')) {
            $sw = [System.Diagnostics.Stopwatch]::StartNew()
            $out = & go $stage ./... 2>&1
            $ok = ($LASTEXITCODE -eq 0)
            $sw.Stop()
            $rows += [pscustomobject]@{
                Target  = "GOOS=$goos $stage"
                Verdict = if ($ok) { 'OK' } else { 'FAIL' }
                Seconds = [math]::Round($sw.Elapsed.TotalSeconds, 1)
            }
            if (-not $ok) {
                $failed = $true
                Write-Host "--- GOOS=$goos go $stage output ---" -ForegroundColor Red
                $out | ForEach-Object { Write-Host "$_" }
            }
        }
        Remove-Item Env:GOOS -ErrorAction SilentlyContinue
    }
    $rows | Format-Table -AutoSize | Out-String | Write-Host
    if ($failed) {
        Write-Host 'cross-compile gate: FAIL' -ForegroundColor Red
        exit 1
    }
    Write-Host 'cross-compile gate: PASS (windows + linux: build + vet)' -ForegroundColor Green
    exit 0
}
finally {
    Remove-Item Env:GOOS -ErrorAction SilentlyContinue
    Pop-Location
}
