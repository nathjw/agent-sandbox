package updateschedule

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoveLegacyTask(t *testing.T) {
	for _, platform := range []string{"windows", "linux"} {
		t.Run(platform, func(t *testing.T) {
			task, err := New(t.TempDir(), "dev")
			if err != nil {
				t.Fatal(err)
			}
			task.platform, task.dir = platform, t.TempDir()
			for _, ext := range []string{".timer", ".service"} {
				if err := os.WriteFile(filepath.Join(task.dir, task.name+ext), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			task.run = func(_ context.Context, env []string, exe string, args ...string) (string, error) {
				calls = append(calls, exe+" "+strings.Join(args, " "))
				return "", nil
			}
			if err := task.Remove(t.Context()); err != nil {
				t.Fatal(err)
			}
			if platform == "windows" {
				if len(calls) != 1 || !strings.Contains(calls[0], "Unregister-ScheduledTask") {
					t.Fatal(calls)
				}
			} else {
				if len(calls) != 2 || !strings.Contains(calls[0], "disable --now "+task.name+".timer") || !strings.Contains(calls[1], "daemon-reload") {
					t.Fatal(calls)
				}
				if err := task.Remove(t.Context()); err != nil || len(calls) != 2 {
					t.Fatal(err, calls)
				}
			}
		})
	}
}

func TestWindowsTaskOwnership(t *testing.T) {
	shell, err := exec.LookPath("pwsh")
	if err != nil {
		shell, err = exec.LookPath("powershell.exe")
		if err != nil {
			t.Skip("PowerShell is unavailable")
		}
	}
	// Substitute only the Windows identity lookup and task cmdlets. Exercise
	// the production PowerShell property accesses and pipeline on either OS.
	const lookup = "[System.Security.Principal.WindowsIdentity]::GetCurrent()"
	if !strings.Contains(windowsTask, lookup) {
		t.Fatal("missing identity lookup")
	}
	script := `
$ErrorActionPreference = 'Stop'
$env:ASB_TASK_NAME = 'test-sandbox'
$identity = [pscustomobject]@{Name='DOMAIN\agent'; User=[pscustomobject]@{Value='S-1-5-21-123'}}
function Get-ScheduledTask($TaskPath) {
  if ($TaskPath -ne '\') { throw 'Unexpected task path' }
  if ($principal) {
    [pscustomobject]@{TaskName='test-sandbox'; Principal=@{UserId=$principal}}
  }
}
function Unregister-ScheduledTask {
  [CmdletBinding(SupportsShouldProcess)]
  param([Parameter(ValueFromPipeline)]$Task)
  process {
    if ($Task.TaskName -ne 'test-sandbox' -or $PSBoundParameters.Confirm -ne $false) { throw 'Unexpected removal' }
    $script:removed++
  }
}
function Remove-TestTask {
` + strings.Replace(windowsTask, lookup, "$identity", 1) + `
}
foreach ($principal in @('DOMAIN\agent','agent','S-1-5-21-123','OTHER\agent','')) {
  $script:removed = 0
  $rejected = $false
  try { Remove-TestTask } catch {
    if ($_.Exception.Message -ne 'Unexpected task owner') { throw }
    $rejected = $true
  }
  if ($rejected -ne ($principal -eq 'OTHER\agent')) { throw "Wrong decision for $principal" }
  $expected = if ($principal -and !$rejected) { 1 } else { 0 }
  if ($script:removed -ne $expected) { throw "Wrong removal count for $principal" }
}
`
	if out, err := exec.CommandContext(t.Context(), shell, "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
