# Exercise the Windows installer with a tiny archive and an offline release source.
$ErrorActionPreference = 'Stop'
$dir = Join-Path ([IO.Path]::GetTempPath()) ("asb test " + [Guid]::NewGuid())
$asset = 'asb-desktop-windows-amd64.tar.gz'
try {
    [void][IO.Directory]::CreateDirectory("$dir\fixture\app")
    [IO.File]::WriteAllText("$dir\fixture\app\agent-sandbox.exe", 'desktop')
    [IO.File]::WriteAllText("$dir\fixture\asb.exe", 'cli')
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
    $script = Join-Path $PSScriptRoot '..\..\install-desktop.ps1'
    foreach ($version in 'v1.0.0', 'v1.0.0', 'v1.0.1') {
        [IO.File]::WriteAllText("$dir\VERSION", $version)
        [IO.File]::WriteAllText("$dir\fixture\BUILD", "$version windows-amd64")
        & "$env:SystemRoot\System32\tar.exe" -czf "$dir\$asset" -C "$dir\fixture" app asb.exe BUILD
        if ($LASTEXITCODE) { throw 'Archive creation failed.' }
        $hash = (Get-FileHash -LiteralPath "$dir\$asset" -Algorithm SHA256).Hash.ToLowerInvariant()
        [IO.File]::WriteAllText("$dir\$asset.sha256", "$hash  $asset")
        . $script
        $saved = $shortcutShell.CreateShortcut($shortcutPath)
        $exe = "$dir\.asb-desktop\releases\$version\app\agent-sandbox.exe"
        if ($saved.TargetPath -ne $exe -or $saved.Arguments -or $saved.WorkingDirectory -ne "$dir\.asb-desktop") {
            throw 'The Start menu shortcut must open the installed desktop directly without arguments.'
        }
        if ([IO.File]::ReadAllLines("$dir\.asb-desktop\versions")[0] -ne $version) { throw 'Wrong version.' }
    }
    [IO.File]::AppendAllText("$dir\$asset", 'corrupt')
    try { . $script; throw 'Accepted corrupt archive.' }
    catch { if ($_.Exception.Message -notmatch 'SHA-256 mismatch') { throw } }
} finally {
    if (Test-Path -LiteralPath $dir) { Remove-Item -LiteralPath $dir -Force -Recurse }
}
