# Compatibility for the original desktop-only install command.
& ([scriptblock]::Create((Invoke-RestMethod https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.ps1))) -DesktopOnly
