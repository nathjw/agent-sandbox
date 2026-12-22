# Compatibility for the original desktop-only install command.
& {
    $ErrorActionPreference = 'Stop'
    $api = 'https://api.github.com/repos/nathjw/agent-sandbox/releases'
    $r = Invoke-RestMethod "$api/latest"
    $a = @($r.assets | Where-Object { $_.name -ceq 'install.ps1' -and $_.state -ceq 'uploaded' })
    if (!$true.Equals($r.immutable) -or $a.Count -ne 1) { throw 'Expected an immutable GitHub release' }
    $file = New-TemporaryFile
    try {
        Invoke-WebRequest "$api/assets/$([long]$a[0].id)" -Headers @{Accept='application/octet-stream'} -OutFile $file.FullName
        if ("sha256:$((Get-FileHash $file.FullName).Hash)" -ne $a[0].digest) { throw 'Installer digest mismatch' }
        & ([scriptblock]::Create([IO.File]::ReadAllText($file.FullName))) -DesktopOnly
    } finally { $file.Delete() }
}
