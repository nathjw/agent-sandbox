# Install the latest stable Agent Sandbox desktop and its private CLI for this user.
& {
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
        $url = "$base/download/$tag/$asset"
        $release = Join-Path $root "releases\$tag"
        Write-Host "Downloading Agent Sandbox $tag"
        Invoke-WebRequest -UseBasicParsing -Uri "$url.sha256" -OutFile "$scratch\hash"
        $expected = [IO.File]::ReadAllText("$scratch\hash").Trim()
        Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile "$scratch\archive"
        $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath "$scratch\archive").Hash
        if ($expected -ne "$hash  $asset") { throw 'SHA-256 mismatch.' }
        & "$env:SystemRoot\System32\tar.exe" -xzf "$scratch\archive" -C "$scratch\package"
        if ($LASTEXITCODE) { throw 'Cannot extract desktop archive.' }
        Test-DesktopPackage "$scratch\package"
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
