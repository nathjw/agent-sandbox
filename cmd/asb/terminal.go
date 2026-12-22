package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"

	"asb/internal/cli"
	"asb/internal/contract"
)

// Resolve the default ID here because the terminal may start in another directory.
func launchSandboxTerminal(verbs []string, id string, options ...string) int {
	resolved, err := cli.ResolveID(id)
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitUsage
	}
	if strings.HasPrefix(resolved, "-") {
		env.Console.WriteError("cannot pass sandbox id %q as a terminal argument", resolved)
		return cli.ExitUsage
	}
	args := append(verbs, resolved)
	return launchTerminal(append(args, options...)...)
}

// A JSON caller owns a pipe, so interactive sessions need a separate TTY.
// The response acknowledges launch, independent of the session lifetime.
func launchTerminal(args ...string) int {
	if err := openTerminal(args); err != nil {
		env.Console.WriteError("Could not open a terminal: %v", err)
		return cli.ExitFailure
	}
	respond(contract.TerminalResponse{Launched: true})
	return cli.ExitOK
}

var openTerminal = func(args []string) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	name, argv := terminalCommand(runtime.GOOS, binary, args)
	cmd := exec.Command(name, argv...)
	if runtime.GOOS == "linux" {
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		return nil
	}
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func terminalCommand(platform, binary string, args []string) (string, []string) {
	switch platform {
	case "windows":
		return "wt.exe", append([]string{"new-tab", binary}, args...)
	case "darwin":
		const script = `on run argv
 set cmd to ""
 repeat with arg in argv
 set cmd to cmd & " " & quoted form of (contents of arg)
 end repeat
 tell application "Terminal"
 activate
 do script cmd
 end tell
 end run`
		return "/usr/bin/osascript", append([]string{"-e", script, binary}, args...)
	default:
		return "x-terminal-emulator", append([]string{"-e", binary}, args...)
	}
}
