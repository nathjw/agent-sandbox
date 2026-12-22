package main

import (
	"os"
	"os/exec"
	"runtime"

	"asb/internal/cli"
	"asb/internal/contract"
)

// A JSON caller owns a pipe, so interactive sessions need a separate TTY.
// The response acknowledges launch, independent of the session lifetime.
func launchTerminal(args ...string) int {
	binary, err := os.Executable()
	if err == nil {
		name, argv := terminalCommand(runtime.GOOS, binary, args)
		cmd := exec.Command(name, argv...)
		if runtime.GOOS == "linux" {
			err = cmd.Start()
			if err == nil {
				_ = cmd.Process.Release()
			}
		} else {
			cmd.Stderr = os.Stderr
			err = cmd.Run()
		}
	}
	if err != nil {
		env.Console.WriteError("Could not open a terminal: %v", err)
		return cli.ExitFailure
	}
	respond(contract.TerminalResponse{Launched: true})
	return cli.ExitOK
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
