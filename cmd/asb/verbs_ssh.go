// Verbs: ssh / code / shell / exec (interactive hand-offs) + shared helpers (ssh.exe locator, drive pickers, flagString).
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/guest"
	"asb/internal/state"

	"github.com/spf13/cobra"
)

// ---- asb ssh / code / shell / exec ----

func verbSSH(cmd *cobra.Command, args []string) int {
	return verbInteractive(cmd, "ssh", args)
}

func verbCode(cmd *cobra.Command, args []string) int {
	return verbInteractive(cmd, "code", args)
}

func verbShell(cmd *cobra.Command, args []string) int {
	return verbInteractive(cmd, "shell", args)
}

func verbExec(cmd *cobra.Command, args []string) int {
	return verbInteractive(cmd, "exec", args)
}

func verbInteractive(cmd *cobra.Command, verb string, args []string) int {
	c := env.Console
	wsName, _ := cmd.Flags().GetString("workspace")
	if wsName == "" {
		wsName = "default"
	}
	// dash-aware id extraction: post-`--` args are forwarded command args
	// (exec), NEVER the sandbox id — `asb exec -- ls` infers the
	// id from the cwd basename.
	idArg, fwd := idAndForwarded(args, cmd.Flags().ArgsLenAtDash())
	id, err := resolveExistingID(env, idArg)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if st.VMS == nil {
		c.WriteError("sandbox '%s' has no VM record — recreate with 'asb new'", id)
		return cli.ExitFailure
	}
	ws := st.WorkspaceByName(wsName)
	if ws == nil {
		c.WriteError("workspace '%s' does not exist; run 'asb workspace new %s -w %s --agent <agent>' first", wsName, id, wsName)
		return cli.ExitFailure
	}
	keyPath := keyPathOf(env)
	alias := "asb-" + st.VMS.Sandbox.Name
	switch verb {
	case "ssh":
		// IP-first: the block/one-liner carry the resolved mgmt IP (the
		// Default-Switch DNS name is unreliable; libvirt registers no
		// name). A resolution miss renders the DNS-name fallback - never
		// fails the verb.
		dialHost := app.SSHDialHost(env, st.VMS.Sandbox.Name)
		block := guest.RenderSSHBlock(alias, dialHost, keyPath)
		if write, _ := cmd.Flags().GetBool("write"); write {
			cfgPath := sshConfigPath()
			if err := guest.UpsertSSHBlock(cfgPath, block); err != nil {
				c.WriteError("%v", err)
				return cli.ExitFailure
			}
			c.Success("ssh config block written to %s", cfgPath)
			return cli.ExitOK
		}
		fmt.Fprintln(c.Out, block)
		fmt.Fprintln(c.Out, guest.SSHOneLiner(dialHost, keyPath))
		return cli.ExitOK
	case "code":
		// ensure ssh block → launch code --remote ssh-remote+<alias>
		// (IP-first dial host: VS Code's Remote-SSH rides the same block)
		if err := guest.UpsertSSHBlock(sshConfigPath(), guest.RenderSSHBlock(alias, app.SSHDialHost(env, st.VMS.Sandbox.Name), keyPath)); err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		// Presence + launch BOTH resolve from PATH (exec.LookPath): a
		// per-user VS Code install lives outside Program Files, so a
		// hardcoded os.Stat would reject it while the launch would succeed.
		if _, err := exec.LookPath("code"); err != nil {
			c.WriteError("the VS Code CLI ('code') was not found on PATH")
			return cli.ExitFailure
		}
		c.Success("opening VS Code → ssh-remote+%s (%s)", alias, ws.InVmPath)
		return runTTY("code", "--remote", "ssh-remote+"+alias, ws.InVmPath)
	case "shell":
		// ssh -t <target> direct login shell as agent (no fallback).
		// Seedless clones keep the template hostname — the provider's
		// management DNS-suffix name does not register; dial the
		// resolved mgmt IP.
		// The agent env exports ride the shell too (default agent; shell has
		// no --agent): CLAUDE_USER_DIR keeps config-relative refs
		// (${CLAUDE_USER_DIR:-...} in settings) resolving inside the shell,
		// and ASB_AGENT_HOME/ASB_AGENT_NAME carry the same home + agent under
		// the agent-neutral convention — matching the launch exports.
		inner := app.ShellInnerCommand(ws, ws.Agent)
		var target string
		err := c.Task(fmt.Sprintf("Connecting to sandbox '%s'", id), func(t *cli.TaskHandle) error {
			var err error
			target, err = app.VMSSHTarget(env, st.VMS.Sandbox.Name, st.VMS.Sandbox.IP)
			return err
		})
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		return runSSHInteractiveTarget(keyPath, target, inner)
	case "exec":
		// captured exec as agent (shape 2); the command rides AFTER a literal
		// `--` — `asb exec <id>` alone is a usage error (exit 2)
		if len(fwd) == 0 {
			c.WriteError("asb exec requires a command after '--'")
			return cli.ExitUsage
		}
		var exit int
		var stdout, stderr string
		err := c.TaskQuiet(fmt.Sprintf("Running on sandbox '%s'", id), func(t *cli.TaskHandle) error {
			g := &app.GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadKey(env), ResolveIP: env.ResolveVMIPSnapshot(st.VMS.Sandbox.Name)}
			inner := fmt.Sprintf("cd %s && %s", guest.POSIXSingleQuote(ws.InVmPath), renderExecCommand(fwd))
			var err error
			exit, stdout, stderr, err = g.ExecCaptured(ctxOf(), guest.DirectAgentArgs(inner), 0)
			return err
		})
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		fmt.Fprint(os.Stdout, stdout)
		fmt.Fprint(os.Stderr, stderr)
		return exit
	}
	c.WriteError("unreachable verb %q", verb)
	return cli.ExitFailure
}

func sshConfigPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".ssh", "config")
}

// sshInteractiveOpts is the ssh.exe option set for TTY hand-offs (run/shell/
// gateway shell). Single source of truth so the spawn sites stay in
// lockstep. LogLevel=ERROR suppresses ssh's WARNING-level chatter ("Warning:
// Permanently added … to the list of known hosts") — that warning fires on
// EVERY interactive verb because the CLI dials bare IPs with a CLI-managed
// key and a NUL known-hosts file; real errors (connection refused, auth
// failure) are ERROR level and still print.
func sshInteractiveOpts() []string {
	return []string{
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=NUL",
		"-o", "LogLevel=ERROR",
		"-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=6",
	}
}

func runSSHInteractiveTarget(keyPath, target, inner string) int {
	if err := guest.ProtectHostKey(keyPath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return cli.ExitFailure
	}
	ssh := findSSH()
	// ServerAlive 30s×6 keeps the mgmt-NIC stateful ACL entry alive (the
	// 3600 s idle-session timeout) so an idle shell/run session never freezes,
	// and detects a dead VM within ~3 min.
	args := append([]string{"-t", "-i", keyPath}, app.SSHInteractiveOpts()...)
	cmd := execCmd(ssh, append(append(args, guest.SSHDestination(target)...), "bash -lc "+guest.POSIXSingleQuote(inner))...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(interface{ ExitCode() int }); ok {
			return ee.ExitCode()
		}
		return cli.ExitFailure
	}
	return cli.ExitOK
}

// runTTY launches a host-side TTY program with stdio inherited.
func runTTY(name string, args ...string) int {
	cmd := execCmd(name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(interface{ ExitCode() int }); ok {
			return ee.ExitCode()
		}
		return cli.ExitFailure
	}
	return cli.ExitOK
}

// findSSH / execCmd / jsonOut helpers (ssh.exe locator).
func findSSH() string { return app.FindSSH() }

func execCmd(name string, args ...string) *exec.Cmd { return exec.Command(name, args...) }

func jsonOut(v any) string {
	raw, _ := json.MarshalIndent(v, "", "  ")
	return string(raw)
}

// driveTaken reports whether a drive letter is in use (WMI-free check via
// GetDriveType on candidate letters).
func driveTaken(letter string) bool {
	// '\\?\X:' query via Windows; a simple heuristic: path exists check
	_, err := os.Stat(letter + string(os.PathSeparator))
	return err == nil
}

// flagString is a nil-tolerant flag read (some verbs share readers).
func flagString(cmd *cobra.Command, name string) string {
	v, _ := cmd.Flags().GetString(name)
	return v
}

// renderExecCommand composes the forwarded `asb exec -- <command…>` argv into
// the single bash -lc command line the shape-2 guest contract requires. Each
// element is POSIX-single-quoted so the user's argv boundaries survive the
// join (a bare space-join collapses `sh -c 'a; b'` payloads
// into bare words - pipes, quoting and `\n` never reached the guest).
func renderExecCommand(fwd []string) string {
	// One forwarded element = a whole command LINE (legacy contract: the
	// guest shell parses it - `asb exec -- sh -c '...'`, pipes, ;, \n all
	// work). Multiple elements = argv words (F: the bare space-join destroyed
	// argv boundaries) - POSIX-quote each so the user's shell-provided
	// boundaries survive the shape-2 join.
	if len(fwd) == 1 {
		return fwd[0]
	}
	quoted := make([]string, len(fwd))
	for i, a := range fwd {
		quoted[i] = guest.POSIXSingleQuote(a)
	}
	return strings.Join(quoted, " ")
}
