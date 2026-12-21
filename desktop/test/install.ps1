# Exercise the Windows installer with a tiny archive and an offline release source.
$ErrorActionPreference = 'Stop'
$dir = Join-Path ([IO.Path]::GetTempPath()) ("asb test " + [Guid]::NewGuid())
$asset = 'asb-desktop-windows-amd64.tar.gz'
$originalLocal = $env:LOCALAPPDATA
$originalPath = $env:Path
try {
    $env:LOCALAPPDATA = "$dir\local"
    [void][IO.Directory]::CreateDirectory("$dir\fixture\app")
    # Exercise the actual GUI launcher with a stand-in desktop that records
    # the selected executable. An unchanged copy of the link simulates a pin.
    $archive = Join-Path $PSScriptRoot "..\..\dist\$asset"
    & "$env:SystemRoot\System32\tar.exe" -xzf $archive -C $dir launch.exe
    if ($LASTEXITCODE) { throw 'Missing release launcher.' }
    $programs = & "$dir\launch.exe" --programs | Out-String
    if ($programs.Trim() -ne [Environment]::GetFolderPath('Programs')) { throw 'Wrong Programs folder.' }
    $probe = @'
package main
import ("os"; "path/filepath")
func main() {
    exe, _ := os.Executable()
    if len(os.Args) == 1 {
        _ = os.WriteFile(filepath.Join(filepath.Dir(exe), "started"), []byte(exe), 0600)
    }
}
'@
    [IO.File]::WriteAllText("$dir\probe.go", $probe)
    go build -ldflags "-H=windowsgui" -o "$dir\fixture\app\agent-sandbox.exe" "$dir\probe.go"
    if ($LASTEXITCODE) { throw 'Failed to build desktop probe.' }
    go build -o "$dir\fixture\asb.exe" "$dir\probe.go"
    if ($LASTEXITCODE) { throw 'Failed to build CLI probe.' }
    Set-Variable HOME $dir -Scope Script -Force
    function Invoke-WebRequest([switch] $UseBasicParsing, $Uri, $OutFile) {
        Copy-Item -LiteralPath (Join-Path $dir ($Uri.Split('/')[-1])) -Destination $OutFile
    }
    # Exercise real .lnk creation without touching the runner's Start menu.
    $shortcutPath = Join-Path $dir 'Agent Sandbox.lnk'
    $shortcutShell = Microsoft.PowerShell.Utility\New-Object -ComObject WScript.Shell
    function New-Object($ComObject) {
        if ($ComObject -ne 'WScript.Shell') { throw 'Unexpected COM object' }
        $shell = [PSCustomObject]@{}
        Add-Member -InputObject $shell -MemberType ScriptMethod -Name CreateShortcut -Value {
            if ([IO.Path]::GetFileName($args[0]) -ne 'Agent Sandbox.lnk') { throw 'Wrong shortcut name' }
            return $shortcutShell.CreateShortcut($shortcutPath)
        }
        return $shell
    }
    $oldLink = $shortcutShell.CreateShortcut($shortcutPath)
    $oldLink.TargetPath = "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe"
    $oldLink.Arguments = 'obsolete arguments'
    $oldLink.Save()
    # Keep the user registry out of the fixture. The process PATH still
    # exercises immediate CLI discovery as in a pasted README command.
    # ReadAllText strips a leading BOM. Decoding the raw HTTP bytes as
    # UTF-8 preserves it, matching Invoke-RestMethod on the README path.
    $source = [Text.Encoding]::UTF8.GetString([IO.File]::ReadAllBytes((Join-Path $PSScriptRoot '..\..\install.ps1')))
    if ($source.StartsWith([string][char]0xFEFF, [StringComparison]::Ordinal)) { throw 'Unexpected installer BOM.' }
    $source = $source.Replace("[Environment]::GetEnvironmentVariable('Path', 'User')", '$script:testPath')
    $source = $source.Replace("[Environment]::SetEnvironmentVariable('Path', `$newPath, 'User')", '$script:testPath = $newPath')
    if ($source.Contains('::SetEnvironmentVariable')) { throw 'Unexpected registry access.' }
    function Invoke-RestMethod($Uri) {
        if ($Uri -ne 'https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.ps1') {
            throw 'Unexpected installer URL.'
        }
        return $source
    }
    $script = [scriptblock]::Create($source)
    $cli = "$dir\local\asb\bin\asb.exe"
    $pin = Join-Path $dir 'Pinned.lnk'
    foreach ($version in 'v0.2.0', 'v1.0.0', 'v1.0.0', 'v1.0.1') {
        $files = @('app', 'asb.exe', 'BUILD')
        if ($version -ne 'v0.2.0') {
            [IO.File]::Copy("$dir\launch.exe", "$dir\fixture\launch.exe", $true)
            $files += 'launch.exe'
        }
        [IO.File]::WriteAllText("$dir\VERSION", $version)
        [IO.File]::WriteAllText("$dir\fixture\BUILD", "$version windows-amd64")
        & "$env:SystemRoot\System32\tar.exe" -czf "$dir\$asset" -C "$dir\fixture" @files
        if ($LASTEXITCODE) { throw 'Archive creation failed.' }
        $hash = (Get-FileHash -LiteralPath "$dir\$asset" -Algorithm SHA256).Hash.ToLowerInvariant()
        [IO.File]::WriteAllText("$dir\$asset.sha256", "$hash  $asset")
        if ($version -eq 'v0.2.0') {
            & $script -DesktopOnly
            if (Test-Path $cli) { throw 'Unexpected standalone CLI.' }
        } else {
            & ([scriptblock]::Create((Invoke-RestMethod https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.ps1))) -All
            if ((Get-Command asb.exe).Source -ne $cli -or $script:testPath -ne (Split-Path $cli)) {
                throw 'CLI is missing from PATH.'
            }
            if ((Get-FileHash $cli).Hash -ne (Get-FileHash "$dir\fixture\asb.exe").Hash) {
                throw 'CLI differs from verified archive.'
            }
        }
        $saved = $shortcutShell.CreateShortcut($shortcutPath)
        $exe = "$dir\.asb-desktop\releases\$version\app\agent-sandbox.exe"
        $target = if ($version -eq 'v0.2.0') { $exe } else { "$dir\.asb-desktop\launch.exe" }
        if ($saved.TargetPath -ne $target -or $saved.Arguments -or $saved.WorkingDirectory -ne "$dir\.asb-desktop") {
            throw 'Unexpected shortcut target, arguments or working directory.'
        }
        if ([IO.File]::ReadAllLines("$dir\.asb-desktop\versions")[0] -ne $version) { throw 'Wrong version.' }
        if ($version -eq 'v0.2.0') { continue }
        if (![IO.File]::Exists($pin)) { [IO.File]::Copy($shortcutPath, $pin) }
        $marker = Join-Path ([IO.Path]::GetDirectoryName($exe)) 'started'
        [IO.File]::Delete($marker)
        Start-Process -FilePath $pin
        for ($i = 0; $i -lt 100 -and ![IO.File]::Exists($marker); $i++) { Start-Sleep -Milliseconds 100 }
        if ([IO.File]::ReadAllText($marker) -ne $exe) { throw 'The pinned link opened the wrong app.' }
    }
    [IO.File]::AppendAllText("$dir\$asset", 'corrupt')
    try { & $script -All; throw 'Accepted corrupt archive.' }
    catch { if ($_.Exception.Message -notmatch 'SHA-256 mismatch') { throw } }
} finally {
    $env:LOCALAPPDATA = $originalLocal
    $env:Path = $originalPath
    if (Test-Path -LiteralPath $dir) { Remove-Item -LiteralPath $dir -Force -Recurse }
}
