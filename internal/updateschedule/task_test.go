package updateschedule

import (
	"context"
	"os"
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
