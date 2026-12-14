package updateschedule

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserTaskAdapters(t *testing.T) {
	for _, platform := range []string{"linux", "windows"} {
		t.Run(platform, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state ' $%")
			task, err := New(root, "dev", "abcd")
			if err != nil {
				t.Fatal(err)
			}
			other, _ := New(root, "dev2", "abcd")
			renewed, _ := New(root, "dev", "ff")
			if task.name == other.name || task.name != renewed.name || task.args == renewed.args {
				t.Fatal("task identity")
			}
			task.platform, task.dir, task.exe = platform, t.TempDir(), "/user/ASB $%/asb"
			var calls []string
			task.run = func(ctx context.Context, env []string, exe string, args ...string) (string, error) {
				if platform == "windows" {
					worker := filepath.FromSlash("/user/ASB $%/asb-update.exe")
					if exe != "powershell.exe" || len(env) != 4 || env[0] != "ASB_TASK_NAME="+task.name ||
						env[1] != "ASB_TASK_EXE="+worker || env[2] != "ASB_TASK_ARGS="+task.args {
						t.Fatal(exe, env)
					}
					for _, want := range []string{
						"Test-Path -LiteralPath $env:ASB_TASK_EXE",
						"New-ScheduledTaskAction -Execute $env:ASB_TASK_EXE -Argument $env:ASB_TASK_ARGS",
						"WindowsIdentity", "Interactive", "Limited", "IgnoreNew", "StartWhenAvailable",
						"Register-ScheduledTask", "Unregister-ScheduledTask", "Disable-ScheduledTask", "Get-ScheduledTaskInfo",
					} {
						if !strings.Contains(args[len(args)-1], want) {
							t.Error(want)
						}
					}
					calls = append(calls, env[3])
				} else {
					if exe != "systemctl" || args[0] != "--user" {
						t.Fatal(exe, args)
					}
					calls = append(calls, strings.Join(args, " "))
				}
				return "ok", nil
			}
			for _, action := range []string{"register", "register", "status", "disable", "remove", "remove"} {
				if _, err := task.Manage(t.Context(), action); err != nil {
					t.Fatal(err)
				}
				if platform == "linux" && action == "register" {
					files, _ := os.ReadDir(task.dir)
					if len(files) != 2 {
						t.Fatal(files)
					}
					service, err := os.ReadFile(filepath.Join(task.dir, task.name+".service"))
					if err != nil || !strings.Contains(string(service), task.args) || strings.Contains(string(service), root) || !strings.Contains(string(service), "%%") {
						t.Fatal(err, string(service))
					}
				}
			}
			if platform == "linux" {
				files, _ := os.ReadDir(task.dir)
				if len(files) != 0 || !strings.Contains(strings.Join(calls, " "), "disable --now") {
					t.Fatal(files, calls)
				}
			} else if len(calls) != 6 {
				t.Fatal(calls)
			}
			task.run = func(context.Context, []string, string, ...string) (string, error) { return "", errors.New("offline") }
			if _, err := task.Manage(t.Context(), "register"); err == nil || !strings.Contains(err.Error(), "unavailable") {
				t.Fatal(err)
			}
		})
	}
}
