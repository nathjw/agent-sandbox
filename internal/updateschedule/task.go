// Package updateschedule retires per-sandbox tasks created by older ASB builds.
package updateschedule

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"asb/internal/cli"
	"asb/internal/hostexec"
)

type Task struct {
	name, platform, dir string
	run                 func(context.Context, []string, string, ...string) (string, error)
}

func New(root, id string) (Task, error) {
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
	config, err := os.UserConfigDir()
	if err != nil {
		return Task{}, err
	}
	name := fmt.Sprintf("asb-orchestrator-%.24x", sha256.Sum256([]byte(owner.Uid+"\x00"+root+"\x00"+id)))
	return Task{name, runtime.GOOS, filepath.Join(config, "systemd", "user"), run}, nil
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

func (t Task) Remove(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch t.platform {
	case "windows":
		_, err := t.run(ctx, []string{"ASB_TASK_NAME=" + t.name}, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", windowsTask)
		return err
	case "linux":
		_, err := t.linux(ctx)
		return err
	default:
		return fmt.Errorf("unsupported scheduler platform")
	}
}

func (t Task) linux(ctx context.Context) (string, error) {
	timer := t.name + ".timer"
	service := t.name + ".service"
	ctl := func(args ...string) (string, error) {
		return t.run(ctx, nil, "systemctl", append([]string{"--user"}, args...)...)
	}
	path := func(name string) string { return filepath.Join(t.dir, name) }
	_, err := os.Stat(path(timer))
	if os.IsNotExist(err) {
		if _, serviceErr := os.Stat(path(service)); os.IsNotExist(serviceErr) {
			return "absent", nil
		}
	} else if err != nil {
		return "", err
	} else {
		if _, err := ctl("disable", "--now", timer); err != nil {
			return "", err
		}
	}
	for _, name := range []string{timer, service} {
		if err := os.Remove(path(name)); err != nil && !os.IsNotExist(err) {
			return "", err
		}
	}
	return ctl("daemon-reload")
}

const windowsTask = `
$ErrorActionPreference = 'Stop'
$name = $env:ASB_TASK_NAME
$owner = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
$task = Get-ScheduledTask -TaskPath '\' | Where-Object TaskName -eq $name
if ($task) {
 if ($task.Principal.UserId -notin @($owner.Name,$owner.User.Value,$owner.Name.Split('\')[-1])) { throw "Unexpected task owner" }
 $task | Unregister-ScheduledTask -Confirm:$false
}
`
