// Command asb-desktop-launcher gives Windows shortcuts a stable GUI target.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/windows"
)

func main() {
	// The desktop uses the same Programs folder as the installer, including
	// when Windows redirects the Start menu to a different location.
	if len(os.Args) == 2 && os.Args[1] == "--programs" {
		dir, err := windows.KnownFolderPath(windows.FOLDERID_Programs, 0)
		if err != nil {
			os.Exit(1)
		}
		fmt.Print(dir)
		return
	}
	if err := launch(); err != nil {
		title, _ := windows.UTF16PtrFromString("Agent Sandbox")
		message, _ := windows.UTF16PtrFromString("Cannot open the active desktop. Run the Agent Sandbox desktop installer again.\n\n" + err.Error())
		_, _ = windows.MessageBox(0, message, title, windows.MB_ICONERROR)
		os.Exit(1)
	}
}

func launch() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd, err := desktopCommand(filepath.Dir(self))
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

const number = "(0|[1-9][0-9]*)"

var stable = regexp.MustCompile("^v" + number + "[.]" + number + "[.]" + number + "$")

func desktopCommand(root string) (*exec.Cmd, error) {
	data, err := os.ReadFile(filepath.Join(root, "versions"))
	if err != nil {
		return nil, err
	}
	// The optional second line is the previous release, never a candidate.
	lines := strings.Split(string(data), "\n")
	if (len(lines) != 2 && len(lines) != 3) || lines[len(lines)-1] != "" ||
		!stable.MatchString(lines[0]) || (len(lines) == 3 && !stable.MatchString(lines[1])) {
		return nil, errors.New("invalid desktop versions file")
	}
	cmd := exec.Command(filepath.Join(root, "releases", lines[0], "app", "agent-sandbox.exe"))
	cmd.Dir = root
	return cmd, nil
}
