// PoC: charmbracelet bubbletea/bubbles v2 components graduated into the asb
// CLI (plan: docs/PLAN-charm-tui.md). Demos the real Console surfaces:
//   1. Console.Task — spinner + progress + status lines (uses the actual
//      cli.Task machinery that backs `asb new`/`asb build`)
//   2. Console.Banner — lipgloss panel (tty) / exact §23 plain layout
// Run: go run ./cmd/asb-poc-tui
package main

import (
	"fmt"
	"os"
	"time"

	"asb/internal/cli"
)

func main() {
	c := cli.NewConsole()

	// 1. task: fake SSH wait (spinner only) then fake download (spinner+bar)
	err := c.Task("Preparing template images", func(t *cli.TaskHandle) error {
		t.Line("fetching SHA256SUMS")
		time.Sleep(1500 * time.Millisecond)
		for pct := 0; pct <= 100; pct += 10 {
			t.Line("%s", fmt.Sprintf("downloading %d/600 MiB (%d%%)", pct*6, pct))
			time.Sleep(120 * time.Millisecond)
		}
		t.Line("%s", "converting (50.00/100%)")
		time.Sleep(600 * time.Millisecond)
		return nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "poc: %v\n", err)
		os.Exit(1)
	}

	// 2. banner (mock §23 data)
	c.Banner(cli.BannerData{
		ID:            "demo-01",
		Profile:       "default",
		Agent:         "claude",
		SandboxVM:     "asb-sbx-demo-01-abc123",
		SandboxIP:     "10.42.0.10",
		GatewayVM:     "asb-gw-demo-01-abc123",
		GatewayIP:     "10.42.0.1",
		WorkspacePath: "/data/workspace/default",
		HostPath:      "C:\\Code\\demo",
		SSHLine:       "ssh -i C:\\Users\\x\\.asb\\ssh\\id_ed25519 -o StrictHostKeyChecking=no agent@asb-sbx-demo-01.mshome.net",
		NextCmds: []string{
			"asb run demo-01            (launch the workspace agent)",
			"asb run demo-01 -- -c      (forward args to the agent)",
			"asb code demo-01           (VS Code Remote-SSH)",
		},
	})
}
