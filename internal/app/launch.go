// Interactive launch: the run's effective agent rides ssh.exe with a forced
// PTY; the dial target comes from the invocation snapshot.
package app

import (
	"asb/internal/agents"
	"asb/internal/guest"
	"asb/internal/state"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// ---- interactive launch via ssh.exe ----

// LaunchAgentTTY launches the run's agent through ssh.exe (login shell env
// is deliberate; exit code propagated). agent is the effective agent name —
// the workspace default, or the per-run override. snap (nullable) routes the
// dial-target IP through the invocation snapshot — a nil snap builds a
// one-VM snapshot (one spawn) rather than a per-call query.
func LaunchAgentTTY(env *Env, st *state.State, ws *state.Workspace, agent string, args []string, snap *VMSnapshot) int {
	manifest, _, err := agents.Load(env.StateRoot, agent)
	if err != nil {
		// A silent return 1 would leave `asb run` failing with zero output;
		// the error is the diagnosis (unknown agent / bad manifest) - print it.
		fmt.Fprintf(os.Stderr, "error: agent '%s' launch prep: %v\n", agent, err)
		return 1
	}
	agentHome := ws.AgentHomePath(agent)
	runShape := manifest.RenderRun(agentHome, ws.InVmPath, args, guest.POSIXSingleQuote)
	inner := launchInnerCommand(agent, agentHome, ws.InVmPath, runShape)
	ssh := findSSHExe()
	keyPath := filepath.Join(env.StateRoot, "ssh", "id_ed25519")
	// seedless clones keep the template hostname — the provider's
	// management DNS-suffix name is unreliable for the transport;
	// dial the resolved mgmt IP.
	target, err := VMSSHTargetWith(ensureSnapshot(env, st, snap), env, st.VMS.Sandbox.Name, st.VMS.Sandbox.IP)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	cmd := exec.Command(ssh, append([]string{"-t", "-i", keyPath}, append(SSHInteractiveOpts(), "agent@"+target,
		"bash", "-lc", guest.POSIXSingleQuote(inner))...)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	// leave a blank line after the agent session so the next shell prompt
	// starts clean (the agent may leave the cursor mid-line).
	fmt.Fprintln(os.Stdout)
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}

// launchInnerCommand renders the inner bash -lc string for the TTY launch:
// the agent env exports, the cd into the workspace, and the manifest's run
// shape. CLAUDE_USER_DIR points the agent's own env-reference convention
// (${CLAUDE_USER_DIR:-$HOME/.claude}) at the per-agent home so config files
// riding the seed (status-line.py etc.) resolve by relative reference —
// existing seeds depend on that name; ASB_AGENT_HOME/ASB_AGENT_NAME carry
// the same home + agent under an agent-neutral convention for future seeds
// (a -i bash login shell would otherwise leave them unset). Every value
// rides POSIXSingleQuote'd.
func launchInnerCommand(agent, agentHome, workspace, runShape string) string {
	return fmt.Sprintf(
		"export CLAUDE_USER_DIR=%s ASB_AGENT_HOME=%s ASB_AGENT_NAME=%s && cd %s && %s",
		guest.POSIXSingleQuote(agentHome), guest.POSIXSingleQuote(agentHome),
		guest.POSIXSingleQuote(agent), guest.POSIXSingleQuote(workspace), runShape)
}

// SSHInteractiveOpts is the ssh option set for TTY hand-offs (run/shell/
// gateway shell). Single source of truth so the spawn sites stay in
// lockstep. LogLevel=ERROR suppresses ssh's WARNING-level chatter ("Warning:
// Permanently added … to the list of known hosts") — that warning fires on
// EVERY interactive verb because the CLI dials bare IPs with a CLI-managed
// key and a null known-hosts file (NUL on Windows, /dev/null elsewhere);
// real errors (connection refused, auth failure) are ERROR level and still
// print.
func SSHInteractiveOpts() []string {
	return []string{
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=" + nullDevice(),
		"-o", "LogLevel=ERROR",
		"-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=6",
	}
}

// nullDevice is the OS-appropriate sink for ssh's known-hosts file: NUL on
// Windows (the Win32 null device), /dev/null elsewhere.
func nullDevice() string {
	if runtime.GOOS == "windows" {
		return "NUL"
	}
	return "/dev/null"
}

func findSSHExe() string {
	if runtime.GOOS != "windows" {
		// Non-Windows hosts have no System32\OpenSSH convention — plain
		// "ssh" from PATH, and exec reports the missing binary if absent.
		return "ssh"
	}
	for _, p := range []string{"ssh", `C:\Windows\System32\OpenSSH\ssh.exe`} {
		if p == "ssh" {
			if _, err := exec.LookPath("ssh"); err == nil {
				return "ssh"
			}
			continue
		}
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "ssh"
}
