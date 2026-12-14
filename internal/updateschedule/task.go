// Package updateschedule manages one user task per ASB state root and sandbox.
package updateschedule

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"asb/internal/cli"
	"asb/internal/hostexec"
)

type Task struct {
	name, exe, args, platform, dir string
	run                            func(context.Context, []string, string, ...string) (string, error)
}

func New(root, id, binding string) (Task, error) {
	if _, err := cli.ResolveID(id); err != nil || id == "" {
		return Task{}, fmt.Errorf("invalid sandbox ID")
	}
	owner, err := user.Current()
	if err != nil {
		return Task{}, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return Task{}, err
	}
	exe, err := os.Executable()
	if err != nil {
		return Task{}, err
	}
	if strings.ContainsAny(exe, "\n\r\x00") || strings.Trim(binding, "0123456789abcdef") != "" {
		return Task{}, fmt.Errorf("invalid scheduler inputs")
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return Task{}, err
	}
	name := fmt.Sprintf("asb-orchestrator-%.24x", sha256.Sum256([]byte(owner.Uid+"\x00"+root+"\x00"+id)))
	// A single safe argument preserves custom roots even with spaces and
	// shell metacharacters. The command never needs a shell or a working directory.
	args := "update --schedule tick --schedule-root " + base64.RawURLEncoding.EncodeToString([]byte(root)) + " --schedule-binding " + binding + " -- " + id
	return Task{name, exe, args, runtime.GOOS, filepath.Join(config, "systemd", "user"), run}, nil
}

func run(ctx context.Context, env []string, exe string, args ...string) (string, error) {
	cmd := hostexec.CommandContext(ctx, exe, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", exe, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func (t Task) Manage(ctx context.Context, action string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch action {
	case "register", "status", "disable", "remove":
	default:
		return "", fmt.Errorf("invalid scheduler action")
	}
	var status string
	var err error
	switch t.platform {
	case "linux":
		status, err = t.linux(ctx, action)
	case "windows":
		// Task Scheduler allocates a console before a console executable
		// can hide it. The GUI-subsystem build runs the same tick directly.
		worker := filepath.Join(filepath.Dir(t.exe), "asb-update.exe")
		env := []string{"ASB_TASK_NAME=" + t.name, "ASB_TASK_EXE=" + worker, "ASB_TASK_ARGS=" + t.args, "ASB_TASK_ACTION=" + action}
		status, err = t.run(ctx, env, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", windowsTask)
	default:
		err = fmt.Errorf("unsupported scheduler platform")
	}
	if err != nil {
		return "", fmt.Errorf("ASB user scheduler unavailable (%s): %w", t.name, err)
	}
	return t.name + " " + status, nil
}

func (t Task) linux(ctx context.Context, action string) (string, error) {
	timer := t.name + ".timer"
	service := t.name + ".service"
	ctl := func(args ...string) (string, error) {
		return t.run(ctx, nil, "systemctl", append([]string{"--user"}, args...)...)
	}
	path := func(name string) string { return filepath.Join(t.dir, name) }
	if action == "register" {
		if err := os.MkdirAll(t.dir, 0700); err != nil {
			return "", err
		}
		exe := strconv.Quote(strings.ReplaceAll(t.exe, "%", "%%"))
		files := map[string]string{
			service: "[Unit]\nDescription=ASB Orchestrator release check\n[Service]\nType=oneshot\nTimeoutStartSec=40min\nExecStart=:" + exe + " " + t.args + "\n",
			timer:   "[Unit]\nDescription=ASB Orchestrator update timer\n[Timer]\nOnCalendar=*-*-* *:*:00\nAccuracySec=10s\nPersistent=true\n[Install]\nWantedBy=timers.target\n",
		}
		for name, body := range files {
			if err := os.WriteFile(path(name), []byte(body), 0600); err != nil {
				return "", err
			}
		}
		if _, err := ctl("daemon-reload"); err != nil {
			return "", err
		}
		return ctl("enable", "--now", timer)
	}
	_, err := os.Stat(path(timer))
	if os.IsNotExist(err) {
		if _, serviceErr := os.Stat(path(service)); action != "remove" || os.IsNotExist(serviceErr) {
			return "absent", nil
		}
	} else if err != nil {
		return "", err
	} else {
		if action == "status" {
			return ctl("show", timer, "-p", "UnitFileState", "-p", "ActiveState", "-p", "NextElapseUSecRealtime")
		}
		if _, err := ctl("disable", "--now", timer); err != nil {
			return "", err
		}
	}
	if action == "remove" {
		for _, name := range []string{timer, service} {
			if err := os.Remove(path(name)); err != nil && !os.IsNotExist(err) {
				return "", err
			}
		}
		return ctl("daemon-reload")
	}
	return "disabled", nil
}

const windowsTask = `
$ErrorActionPreference = 'Stop'
$name = $env:ASB_TASK_NAME
$owner = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
$task = Get-ScheduledTask -TaskPath '\' | Where-Object TaskName -eq $name
if ($env:ASB_TASK_ACTION -eq 'register') {
 if (!(Test-Path -LiteralPath $env:ASB_TASK_EXE -PathType Leaf)) {
  throw "Missing $env:ASB_TASK_EXE. Run build.ps1 or install.ps1 to install the background updater."
 }
 $principal = New-ScheduledTaskPrincipal -UserId $owner -LogonType Interactive -RunLevel Limited
 $trigger = New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(1) -RepetitionInterval (New-TimeSpan -Minutes 1)
 $settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -MultipleInstances IgnoreNew -ExecutionTimeLimit (New-TimeSpan -Minutes 40) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
 $action = New-ScheduledTaskAction -Execute $env:ASB_TASK_EXE -Argument $env:ASB_TASK_ARGS
 Register-ScheduledTask -TaskName $name -TaskPath '\' -Principal $principal -Trigger $trigger -Action $action -Settings $settings -Force | Out-Null
 'registered'
} elseif (!$task) { 'absent' }
elseif ($env:ASB_TASK_ACTION -eq 'disable') { $task | Disable-ScheduledTask | Out-Null; 'disabled' }
elseif ($env:ASB_TASK_ACTION -eq 'remove') { $task | Unregister-ScheduledTask -Confirm:$false; 'removed' }
else { $task.State; $task | Get-ScheduledTaskInfo | Format-List LastRunTime,LastTaskResult,NextRunTime }
`
