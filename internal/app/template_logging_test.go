package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"asb/internal/firstrun"
	"asb/internal/guest"
)

type cloudInitLogClient struct {
	started chan struct{}
	status  string
	cancel  bool
}

func (c *cloudInitLogClient) RunStreaming(ctx context.Context, command string, line func(string)) (int, error) {
	line("installer output before failure")
	close(c.started)
	<-ctx.Done()
	return 0, ctx.Err()
}
func (c *cloudInitLogClient) RunCaptured(ctx context.Context, argv []string, _ time.Duration) (guest.RunResult, error) {
	cmd := strings.Join(argv, " ")
	switch {
	case strings.Contains(cmd, "status --wait"):
		<-c.started
		if c.cancel {
			<-ctx.Done()
			return guest.RunResult{}, ctx.Err()
		}
		return guest.RunResult{Stdout: c.status}, nil
	case strings.Contains(cmd, "sudo cat /var/log/"):
		if err := ctx.Err(); err != nil {
			return guest.RunResult{}, err
		}
		return guest.RunResult{Stdout: strings.Repeat("complete guest log\n", 200)}, nil
	case strings.Contains(cmd, "status --long"):
		return guest.RunResult{Stdout: "module scripts_user failed\n"}, nil
	case strings.Contains(cmd, "tail -n 100"):
		return guest.RunResult{Stdout: "PowerShell installation failed\n"}, nil
	}
	return guest.RunResult{}, fmt.Errorf("unexpected command: %s", cmd)
}

func TestTemplateCloudInitLogsSurviveCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, status           string
		cancel, fail, degraded bool
	}{
		{name: "success", status: "status: done\nSTATUS_MARKER_0"},
		{name: "failure", status: "status: error\nSTATUS_MARKER_1", fail: true},
		{name: "degraded", status: "status: degraded\nSTATUS_MARKER_2", degraded: true},
		{name: "timeout", cancel: true, fail: true},
	} {
		for _, debug := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/debug=%t", tc.name, debug), func(t *testing.T) {
				root := t.TempDir()
				log := firstrun.OpenInvLog(root, "build")
				SetInvLog(log)
				defer SetInvLog(nil)
				defer log.Close(0)
				var console strings.Builder
				if debug {
					SetDebugConsole(func(format string, args ...any) { fmt.Fprintf(&console, format+"\n", args...) })
				}
				defer SetDebugConsole(nil)
				g := &GuestAdapter{VMName: "asb-sbx-template-test", TemplateLogDir: filepath.Join(root, "logs")}
				c := &cloudInitLogClient{started: make(chan struct{}), status: tc.status, cancel: tc.cancel}
				timeout := time.Second
				if tc.cancel {
					timeout = 20 * time.Millisecond
				}
				clean, degraded, _, err := g.waitCloudInit(context.Background(), c, g.VMName, timeout)
				if (err != nil) != tc.fail || clean == tc.fail || degraded != tc.degraded {
					t.Fatalf("clean=%t degraded=%t err=%v", clean, degraded, err)
				}
				for _, name := range []string{"cloud-init-output.log", "cloud-init.log"} {
					path := filepath.Join(g.TemplateLogDir, g.VMName+"-"+name)
					data, err := os.ReadFile(path)
					if err != nil || string(data) != strings.Repeat("complete guest log\n", 200) {
						t.Fatalf("log truncated or missing: %s %v", path, err)
					}
					info, _ := os.Stat(path)
					if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
						t.Errorf("log mode=%v", info.Mode())
					}
				}
				logs, _ := filepath.Glob(filepath.Join(root, "logs", "*-build.log"))
				if len(logs) != 1 {
					t.Fatalf("invocation logs: %v", logs)
				}
				data, _ := os.ReadFile(logs[0])
				if !strings.Contains(string(data), "installer output before failure") || !strings.Contains(string(data), "cloud-init-output.log bytes=") {
					t.Fatalf("missing invocation diagnostics: %s", data)
				}
				if strings.Contains(console.String(), "installer output before failure") != debug {
					t.Fatalf("debug console: %s", console.String())
				}
			})
		}
	}
}
