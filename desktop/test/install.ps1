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
    # Keep shortcuts out of the runner's Start menu.
    function New-Object($ComObject) {
        if ($ComObject -ne 'WScript.Shell') { throw 'Unexpected COM object' }
        $shell = [PSCustomObject]@{}
        Add-Member -InputObject $shell -MemberType ScriptMethod -Name CreateShortcut -Value {
            $link = [PSCustomObject]@{TargetPath=''; Arguments=''; IconLocation=''}
            Add-Member -InputObject $link -MemberType ScriptMethod -Name Save -Value {
                if (!$this.Arguments.Contains('versions')) { throw 'Missing launch pointer' }
            }
            return $link
        }
        return $shell
    }
    $script = Join-Path $PSScriptRoot '..\..\install-desktop.ps1'
    foreach ($version in 'v1.0.0', 'v1.0.1') {
        [IO.File]::WriteAllText("$dir\VERSION", $version)
        [IO.File]::WriteAllText("$dir\fixture\BUILD", "$version windows-amd64")
        & "$env:SystemRoot\System32\tar.exe" -czf "$dir\$asset" -C "$dir\fixture" app asb.exe BUILD
        if ($LASTEXITCODE) { throw 'Archive creation failed.' }
        $hash = (Get-FileHash -LiteralPath "$dir\$asset" -Algorithm SHA256).Hash.ToLowerInvariant()
        [IO.File]::WriteAllText("$dir\$asset.sha256", "$hash  $asset")
        . $script
        if ([IO.File]::ReadAllLines("$dir\.asb-desktop\versions")[0] -ne $version) { throw 'Wrong version.' }
    }
    [IO.File]::AppendAllText("$dir\$asset", 'corrupt')
    try { . $script; throw 'Accepted corrupt archive.' }
    catch { if ($_.Exception.Message -notmatch 'SHA-256 mismatch') { throw } }
} finally {
    if (Test-Path -LiteralPath $dir) { Remove-Item -LiteralPath $dir -Force -Recurse }
}
