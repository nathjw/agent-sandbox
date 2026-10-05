// Throwaway probe #53: final visual check — capture the footer frame to see
// the actual rendered status line content.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"asb/internal/guest"
)

func main() {
	host := os.Args[1]
	keyPath := os.Getenv("USERPROFILE") + `\.asb\ssh\id_ed25519`
	key, err := os.ReadFile(keyPath)
	if err != nil {
		panic(err)
	}
	ctx := context.Background()
	c, err := guest.Dial(ctx, host, 22, "agent", key)
	if err != nil {
		panic(err)
	}
	defer c.Close()

	run := func(label string, argv []string, timeout time.Duration) {
		start := time.Now()
		res, err := c.RunCaptured(ctx, argv, timeout)
		out := strings.TrimSpace(res.Stdout)
		fmt.Printf("=== %s (exit=%d err=%v took=%s)\n%s\n", label, res.ExitCode, err, time.Since(start).Round(time.Millisecond), out)
	}

	run("tui-run", guest.DirectAgentArgs("timeout 12 script -qec 'opencode' /dev/null > /tmp/ocA.log 2>&1; echo done"), 2*time.Minute)
	run("frame", guest.DirectAgentArgs("grep -oE '(BAREPKG|asb.statusline|🤖|no-model|litellm[^ ]*)' /tmp/ocA.log | sort | uniq -c | head; grep -oE '\\[23;[0-9]+H[^\\[]*' /tmp/ocA.log | tail -6"), 60*time.Second)
}
