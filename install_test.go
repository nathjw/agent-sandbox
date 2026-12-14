package asb

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Run only each installer's freshness function against a temporary checkout.
// Never execute the installation steps (packages, groups, registry or copies).
func TestInstallerFreshness(t *testing.T) {
	installers := []struct {
		name, shell, source, declaration, binary, harness string
		args                                              []string
	}{
		{
			name: "linux", shell: "bash", source: "install.sh",
			declaration: "bin_is_stale() {", binary: "bin/asb", harness: "check.sh",
			args: []string{"-c", `set -euo pipefail
SCRIPT_DIR="$1"
BIN_SRC="$SCRIPT_DIR/bin/asb"
source "$SCRIPT_DIR/check.sh"
if bin_is_stale; then printf stale; else printf current; fi`, "--"},
		},
		{
			name: "windows", shell: "pwsh", source: "install.ps1",
			declaration: "function Test-BinStale {", binary: "bin/asb.exe", harness: "check.ps1",
			args: []string{"-NoProfile", "-NonInteractive", "-File"},
		},
	}
	for _, installer := range installers {
		t.Run(installer.name, func(t *testing.T) {
			if installer.name == "linux" && runtime.GOOS == "windows" {
				t.Skip("Linux installer requires a POSIX host")
			}
			shell, err := exec.LookPath(installer.shell)
			if err != nil {
				t.Skipf("%s not available", installer.shell)
			}
			harness := installerFunction(t, installer.source, installer.declaration)
			if installer.name == "windows" {
				harness = `$ErrorActionPreference = 'Stop'
$srcExe = Join-Path $PSScriptRoot 'bin/asb.exe'
$srcUpdate = Join-Path $PSScriptRoot 'bin/asb-update.exe'
` + harness +
					"if (Test-BinStale) { 'stale' } else { 'current' }\n"
			}
			cases := []struct {
				name, newer                           string
				missing, missingUpdater, staleUpdater bool
				want                                  string
			}{
				{name: "up_to_date", want: "current"},
				{name: "missing_binary", missing: true, want: "stale"},
				{name: "missing_updater", missingUpdater: true, want: "stale"},
				{name: "stale_updater", staleUpdater: true, want: "stale"},
				{name: "newer_guest_script", newer: "assets/scripts/guest/setup.sh", want: "stale"},
				{name: "newer_template", newer: "assets/sandbox-template.user-data.yaml.template", want: "stale"},
				{name: "newer_cloud_init", newer: "assets/cloud-init/packages.yaml", want: "stale"},
				{name: "newer_command", newer: "cmd/asb/main.go", want: "stale"},
				{name: "newer_internal_source", newer: "internal/app/app.go", want: "stale"},
				{name: "newer_root_source", newer: "artifacts_embed.go", want: "stale"},
				{name: "newer_module", newer: "go.mod", want: "stale"},
				{name: "newer_module_checksums", newer: "go.sum", want: "stale"},
				{name: "newer_archived_notes", newer: "docs/archive/TASKS.md", want: "current"},
			}
			for _, tc := range cases {
				if installer.name != "windows" && (tc.missingUpdater || tc.staleUpdater) {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					root := filepath.Join(t.TempDir(), "checkout with spaces")
					files := []string{installer.binary, "cmd/asb/main.go", "internal/app/app.go", "go.mod", "go.sum", "artifacts_embed.go",
						"assets/scripts/guest/setup.sh", "assets/sandbox-template.user-data.yaml.template",
						"assets/cloud-init/packages.yaml", "docs/archive/TASKS.md"}
					for _, name := range files {
						path := filepath.Join(root, filepath.FromSlash(name))
						if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, []byte("fixture\n"), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					harnessPath := filepath.Join(root, installer.harness)
					if err := os.WriteFile(harnessPath, []byte(harness), 0o644); err != nil {
						t.Fatal(err)
					}
					old := time.Unix(1600000000, 0)
					// Age directories too: find considers their timestamps, so a
					// fresh parent must not mask the missing asset-file check.
					if err := filepath.WalkDir(root, func(path string, _ os.DirEntry, err error) error {
						if err != nil {
							return err
						}
						return os.Chtimes(path, old, old)
					}); err != nil {
						t.Fatal(err)
					}
					binary := filepath.Join(root, filepath.FromSlash(installer.binary))
					built := old.Add(time.Hour)
					if err := os.Chtimes(binary, built, built); err != nil {
						t.Fatal(err)
					}
					if installer.name == "windows" && !tc.missingUpdater {
						updater := filepath.Join(root, "bin", "asb-update.exe")
						if err := os.WriteFile(updater, nil, 0o644); err != nil {
							t.Fatal(err)
						}
						stamp := built
						if tc.staleUpdater {
							stamp = old.Add(-time.Hour)
						}
						if err := os.Chtimes(updater, stamp, stamp); err != nil {
							t.Fatal(err)
						}
					}
					if tc.missing {
						if err := os.Remove(binary); err != nil {
							t.Fatal(err)
						}
					}
					if tc.newer != "" {
						newer := built.Add(time.Hour)
						if err := os.Chtimes(filepath.Join(root, filepath.FromSlash(tc.newer)), newer, newer); err != nil {
							t.Fatal(err)
						}
					}
					args := append([]string{}, installer.args...)
					if installer.name == "linux" {
						args = append(args, root)
					} else {
						args = append(args, harnessPath)
					}
					out, err := exec.Command(shell, args...).CombinedOutput()
					if err != nil {
						t.Fatalf("freshness check failed: %v\n%s", err, out)
					}
					if got := strings.TrimSpace(string(out)); got != tc.want {
						t.Fatalf("freshness = %q, want %q", got, tc.want)
					}
				})
			}
		})
	}
}

// Extract the function up to its unindented closing brace. Tests never run
// installation steps or access the real scheduler.
func installerFunction(t *testing.T, file, declaration string) string {
	t.Helper()
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(strings.ReplaceAll(string(source), "\r\n", "\n"), declaration+"\n")
	if !ok {
		t.Fatalf("missing %s in %s", declaration, file)
	}
	body, _, ok = strings.Cut(body, "\n}\n")
	if !ok {
		t.Fatalf("unterminated function in %s", file)
	}
	return declaration + "\n" + body + "\n}\n"
}

func TestInstallerUpdatesOnlyMatchingWindowsTasks(t *testing.T) {
	shell, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh not available")
	}
	script := installerFunction(t, "install.ps1", "function Update-ScheduledActions($owner) {") + `
$ErrorActionPreference = 'Stop'
$dstExe = 'C:\ASB Tools\asb.exe'
$dstUpdate = 'C:\ASB Tools\asb-update.exe'
$owner = @{Name='host\user'; User=@{Value='S-1-5-21-123'}}
$tick = 'update --schedule tick --schedule-root QzpcYQ --schedule-binding ' + ('a' * 64) + ' -- dev'
function New-Fixture($n, $user=$owner.Name, $exe=$dstExe, $arguments=$tick) {
    @{TaskName=('asb-orchestrator-' + $n.ToString('x24')); Principal=@{UserId=$user};
      Actions=@(@{Execute=$exe; Arguments=$arguments}); State='Disabled'}
}
$tasks = @(
    New-Fixture 1
    New-Fixture 2 -user $owner.User.Value
    New-Fixture 3 -user 'other\user'
    New-Fixture 4 -exe 'C:\other\asb.exe'
    New-Fixture 5 -arguments 'update dev --schedule run'
    New-Fixture 6
    New-Fixture 7
    New-Fixture 8 -user 'user'
)
$tasks[0].State = 'Ready'
$tasks[5].Actions += @{Execute='other.exe'}
$tasks[6].TaskName = 'unrelated'
function Get-ScheduledTask($TaskPath) { $tasks }
function Set-ScheduledTask($TaskName, $TaskPath, $Action) {
    if ($TaskPath -ne '\' -or $Action.Execute -ne $dstUpdate -or $Action.Arguments -ne $tick -or $args.Count) {
        throw 'unexpected task change'
    }
    $script:changed += $TaskName
}
$changed = @()
Update-ScheduledActions $owner
Update-ScheduledActions $owner
if (($changed -join ',') -ne ($tasks[0,1,7].TaskName -join ',')) { throw "changed tasks: $changed" }
`
	if out, err := exec.Command(shell, "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestWindowsInstallerBinaryRollback(t *testing.T) {
	shell, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh not available")
	}
	script := installerFunction(t, "install.ps1", "function Install-Binaries {") + `
$ErrorActionPreference = 'Stop'
$binDir = (New-Item -ItemType Directory -Path 'installed binaries').FullName
$srcExe = Join-Path $PWD 'asb.exe'
$srcUpdate = Join-Path $PWD 'asb-update.exe'
$dstExe = Join-Path $binDir 'asb.exe'
$dstUpdate = Join-Path $binDir 'asb-update.exe'
Set-Content $srcExe new-cli
Set-Content $srcUpdate new-updater
# Remove a staged file to make the real filesystem replacement fail.
function Copy-Item($LiteralPath, $Destination) {
    Microsoft.PowerShell.Management\Copy-Item -LiteralPath $LiteralPath -Destination $Destination
    if ($LiteralPath -eq $fail) {
        Remove-Item -LiteralPath (Join-Path $Destination ([IO.Path]::GetFileName($LiteralPath)))
    }
}
foreach ($fail in $srcExe, $srcUpdate) {
    Set-Content $dstExe old-cli
    Set-Content $dstUpdate old-updater
    $failed = $false
    try { Install-Binaries } catch { $failed = $_.Exception.GetBaseException() -is [IO.IOException] }
    if (!$failed -or (Get-Content $dstExe) -ne 'old-cli' -or (Get-Content $dstUpdate) -ne 'old-updater') {
        throw "failed to restore both binaries after failure on $fail"
    }
}
$fail = $null
Install-Binaries
if ((Get-Content $dstExe) -ne 'new-cli' -or (Get-Content $dstUpdate) -ne 'new-updater' -or
    @(Get-ChildItem $binDir).Count -ne 2) { throw 'retry did not install a clean pair' }
`
	cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Dir = t.TempDir()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
