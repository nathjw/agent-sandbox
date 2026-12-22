# -All installs the stable desktop and CLI. -Release installs just the CLI.
# Without arguments, install this checkout, rebuilding a missing or stale CLI.
param([switch]$Release, [switch]$All, [switch]$DesktopOnly)
$ErrorActionPreference = 'Stop'
if ($args.Count -gt 0 -or $PSBoundParameters.Count -gt 1) {
    throw "usage: install.ps1 [-All | -Release | -DesktopOnly]"
}

function Get-GitHubDigest($Tag, $Name) {
    $metadata = Invoke-RestMethod "https://api.github.com/repos/nathjw/agent-sandbox/releases/tags/$Tag"
    $files = @($metadata.assets | Where-Object { $_.name -ceq $Name -and $_.state -ceq 'uploaded' })
    if (!$true.Equals($metadata.immutable) -or !$false.Equals($metadata.draft) -or !$false.Equals($metadata.prerelease) -or
        $metadata.tag_name -cne $Tag -or $files.Count -ne 1 -or $files[0].digest -cnotmatch '^sha256:[a-f0-9]{64}$') {
        throw 'Expected an immutable stable GitHub release with a SHA-256 digest.'
    }
    return $files[0].digest
}

function Install-AsbDesktop([string]$CliStage) {
    $ErrorActionPreference = 'Stop'
    if ([Environment]::OSVersion.Platform -ne 'Win32NT' -or
        [Runtime.InteropServices.RuntimeInformation]::OSArchitecture -ne 'X64') {
        throw 'Agent Sandbox Desktop requires Windows x64.'
    }
    $root = Join-Path $HOME '.asb-desktop'
    $base = 'https://github.com/nathjw/agent-sandbox/releases'
    $asset = 'asb-desktop-windows-amd64.tar.gz'
    $stable = '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
    $scratch = Join-Path $root ('.install-' + [Guid]::NewGuid())
    $lock = Join-Path $root '.activate'
    $locked = $false
    $pointer = Join-Path $root 'versions'
    function Test-DesktopPackage($folder) {
        if (!(Test-Path -LiteralPath "$folder\app\agent-sandbox.exe" -PathType Leaf) -or
            !(Test-Path -LiteralPath "$folder\asb.exe" -PathType Leaf) -or
            ($tag -ne 'v0.2.0' -and !(Test-Path -LiteralPath "$folder\launch.exe" -PathType Leaf)) -or
            [IO.File]::ReadAllText("$folder\BUILD").Trim() -cne "$tag windows-amd64") {
            throw 'Invalid desktop package.'
        }
    }
    try {
        [void][IO.Directory]::CreateDirectory("$root\releases")
        [void][IO.Directory]::CreateDirectory("$scratch\package")
        Invoke-WebRequest -UseBasicParsing -Uri "$base/latest/download/VERSION" -OutFile "$scratch\VERSION"
        $tag = [IO.File]::ReadAllText("$scratch\VERSION").Trim()
        if ($tag -cnotmatch $stable) { throw 'Invalid release version.' }
        $digest = Get-GitHubDigest $tag $asset
        $url = "$base/download/$tag/$asset"
        $release = Join-Path $root "releases\$tag"
        Write-Host "Downloading Agent Sandbox $tag"
        Invoke-WebRequest -UseBasicParsing -Uri "$url.sha256" -OutFile "$scratch\hash"
        $expected = [IO.File]::ReadAllText("$scratch\hash").Trim()
        Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile "$scratch\archive"
        $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath "$scratch\archive").Hash
        if ($digest -ne "sha256:$hash" -or $expected -ne "$hash  $asset") { throw 'SHA-256 mismatch.' }
        & "$env:SystemRoot\System32\tar.exe" -xzf "$scratch\archive" -C "$scratch\package"
        if ($LASTEXITCODE) { throw 'Cannot extract desktop archive.' }
        Test-DesktopPackage "$scratch\package"
        if ($CliStage) {
            [IO.File]::Copy("$scratch\package\asb.exe", $CliStage)
        }
        # v0.2.0 predates the native launcher. Keep its repair path usable
        # until a release containing the launcher is available.
        $target = "$release\app\agent-sandbox.exe"
        if (Test-Path -LiteralPath "$scratch\package\launch.exe" -PathType Leaf) {
            $target = "$root\launch.exe"
            [IO.File]::Copy("$scratch\package\launch.exe", "$scratch\launch.exe")
        }
        New-Item -ItemType Directory -Path $lock | Out-Null
        $locked = $true
        $old = ''
        if (Test-Path -LiteralPath $pointer) {
            $old = [IO.File]::ReadAllLines($pointer)[0]
            if ($old -cnotmatch $stable -or [version]$old.Substring(1) -gt [version]$tag.Substring(1)) {
                throw 'Invalid installed version or downgrade.'
            }
        }
        if (Test-Path -LiteralPath $release) {
            Test-DesktopPackage $release
        } else {
            [IO.Directory]::Move("$scratch\package", $release)
        }
        if ([IO.File]::Exists("$scratch\launch.exe")) {
            if ([IO.File]::Exists($target)) {
                [IO.File]::Replace("$scratch\launch.exe", $target, "$scratch\previous.exe")
            } else {
                [IO.File]::Move("$scratch\launch.exe", $target)
            }
        }
        if ($old -ne $tag) {
            $versions = "$tag`n"
            if ($old) { $versions += "$old`n" }
            [IO.File]::WriteAllText("$scratch\versions", $versions)
            if ($old) { [IO.File]::Replace("$scratch\versions", $pointer, "$scratch\previous") }
            else { [IO.File]::Move("$scratch\versions", $pointer) }
        }
        $shell = New-Object -ComObject WScript.Shell
        $link = $shell.CreateShortcut((Join-Path ([Environment]::GetFolderPath('Programs')) 'Agent Sandbox.lnk'))
        # A reinstall also clears any command saved in an older shortcut.
        $link.TargetPath = $target
        $link.Arguments = ''
        $link.WorkingDirectory = $root
        $link.WindowStyle = 1
        $link.IconLocation = "$target,0"
        $link.Save()
        Write-Host "Installed Agent Sandbox $tag. Open Agent Sandbox from Start."
    } finally {
        if ($locked) { [IO.Directory]::Delete($lock) }
        if (Test-Path -LiteralPath $scratch) { Remove-Item -LiteralPath $scratch -Force -Recurse }
    }
}

if ($DesktopOnly) {
    Install-AsbDesktop
    return
}

function Get-AsbRelease {
    param([string]$Destination)
    $base = 'https://github.com/nathjw/agent-sandbox/releases'
    $asset = 'asb-windows-amd64.exe'
    Invoke-WebRequest -UseBasicParsing -Uri "$base/latest/download/VERSION" -OutFile $Destination
    $tag = [IO.File]::ReadAllText($Destination).Trim()
    if ($tag -cnotmatch '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$') {
        throw "Invalid release tag"
    }
    $digest = Get-GitHubDigest $tag $asset
    Write-Host "Downloading asb $tag"
    $url = "$base/download/$tag/$asset"
    Invoke-WebRequest -UseBasicParsing -Uri "$url.sha256" -OutFile $Destination
    $expected = [IO.File]::ReadAllText($Destination).Trim()
    Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $Destination
    $actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $Destination).Hash
    if ($digest -ne "sha256:$actual" -or $expected -ne "$actual  $asset") { throw "SHA-256 mismatch for $asset" }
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

if ($Release -or $All) {
    if (($env:PROCESSOR_ARCHITECTURE -ne 'AMD64') -and ($env:PROCESSOR_ARCHITEW6432 -ne 'AMD64')) {
        throw "Releases require Windows x64"
    }
} else {
    if (-not $PSScriptRoot) { throw "run install.ps1 from a checkout or specify -All or -Release" }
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
    if ($All) {
        $ProgressPreference = 'SilentlyContinue'
        Install-AsbDesktop $stage
    } elseif ($Release) {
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

# user PATH (registry) - exact, normalized compare so a sibling path such as
# ...\asb\bin2 does not read as "already installed"; empty entries are dropped
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$entries = @($userPath -split ';' | Where-Object { $_ })
$present = $entries | Where-Object { $_.TrimEnd('\') -ieq $binDir.TrimEnd('\') }
if (-not $present) {
    $newPath = (@($entries) + $binDir) -join ';'
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
    Write-Host "added $binDir to the user PATH (new shells pick it up)"
}

if ($binDir -notin ($env:Path -split ';')) {
    $env:Path = "$binDir;$env:Path"
}

# verify
& $dstExe version
if ($LASTEXITCODE -ne 0) { throw "installed binary did not answer 'asb version'" }
if ($All) {
    Write-Host "Open Agent Sandbox from Start to choose your configuration and build VM templates."
} else {
    Write-Host "First setup: asb config set nathjw/agent-sandbox-config-example"
}
