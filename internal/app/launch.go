// Interactive launch: the run's effective agent rides ssh.exe with a forced
// PTY; the dial target comes from the invocation snapshot.
package app

import (
	"asb/internal/agents"
	"asb/internal/guest"
	"asb/internal/state"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ---- interactive launch via ssh.exe ----

// LaunchAgentTTY launches the run's agent through ssh.exe (login shell env
// is deliberate; exit code propagated). agent is the effective agent name —
// the workspace default, or the per-run override. snap (nullable) routes the
// dial-target IP through the invocation snapshot — a nil snap builds a
// one-VM snapshot (one spawn) rather than a per-call query.
func LaunchAgentTTY(env *Env, st *state.State, ws *state.Workspace, agent string, args []string, snap *VMSnapshot) int {
	inner, err := agentInnerFor(env, ws, agent, args)
	if err != nil {
		// A silent return 1 would leave `asb run` failing with zero output;
		// the error is the diagnosis (unknown agent / bad manifest) - print it.
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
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

// agentInnerFor renders the agent's inner bash -lc string (env exports + cd +
// the manifest run shape). Shared by the single-session and tmux-tabs launches
// so both run the agent under exactly the same environment.
func agentInnerFor(env *Env, ws *state.Workspace, agent string, args []string) (string, error) {
	manifest, _, err := agents.Load(env.StateRoot, agent)
	if err != nil {
		return "", fmt.Errorf("agent '%s' launch prep: %w", agent, err)
	}
	agentHome := ws.AgentHomePath(agent)
	runShape := manifest.RenderRun(agentHome, ws.InVmPath, args, guest.POSIXSingleQuote)
	return launchInnerCommand(agent, agentHome, ws.InVmPath, runShape), nil
}

// LaunchAgentTabs attaches a tmux session inside the sandbox with two
// windows: "agent" (the effective agent's TUI) and "shell" (a login shell in
// the workspace). It is the single-terminal answer to "run the agent and also
// shell in": one ssh PTY, two tabs, no second terminal. An existing session is
// reattached (and any missing window recreated), so detaching with Ctrl-b d
// keeps the pair alive for the next `asb run`. `session` names an EXTRA session
// for the same workspace ("" = the shared default one every plain run attaches
// to), so several independent agent+shell pairs can run side by side. A sandbox
// whose template
// predates tmux falls back to the plain single-session launch with a warning.
func LaunchAgentTabs(env *Env, st *state.State, ws *state.Workspace, agent string, args []string, snap *VMSnapshot, session string) int {
	agentInner, err := agentInnerFor(env, ws, agent, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	script := tmuxTabsScript(tmuxSessionName(ws.Name, session), ws.InVmPath, agentInner, ShellInnerCommand(ws, agent))
	ssh := findSSHExe()
	keyPath := filepath.Join(env.StateRoot, "ssh", "id_ed25519")
	target, err := VMSSHTargetWith(ensureSnapshot(env, st, snap), env, st.VMS.Sandbox.Name, st.VMS.Sandbox.IP)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	cmd := exec.Command(ssh, append([]string{"-t", "-i", keyPath}, append(SSHInteractiveOpts(), "agent@"+target,
		"bash", "-lc", guest.POSIXSingleQuote(script))...)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	fmt.Fprintln(os.Stdout)
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}

// ShellInnerCommand is the interactive shell's inner command: the same agent
// env exports the agent launch carries (so config-relative references resolve)
// and the workspace as cwd, then a login shell. agent is the effective agent
// for the invocation — a run-level --agent override must not leave the shell
// pointing at a different agent's home.
func ShellInnerCommand(ws *state.Workspace, agent string) string {
	agentHome := ws.AgentHomePath(agent)
	return fmt.Sprintf(
		"export CLAUDE_USER_DIR=%s ASB_AGENT_HOME=%s ASB_AGENT_NAME=%s && cd %s && exec bash -l",
		guest.POSIXSingleQuote(agentHome), guest.POSIXSingleQuote(agentHome),
		guest.POSIXSingleQuote(agent), guest.POSIXSingleQuote(ws.InVmPath))
}

// tmuxSessionName maps a workspace name to a tmux session name. tmux target
// syntax treats ':' and '.' specially, so everything outside [A-Za-z0-9_-]
// becomes '-'. A name that needed sanitizing gets a short hash suffix: the
// mapping alone could otherwise collide (workspace "a.b" and "a-b" both
// become "asb-a-b") and put two workspaces in one session.
func tmuxSessionName(workspace, session string) string {
	name := workspace
	if session != "" {
		name = workspace + "-" + session
	}
	var b strings.Builder
	b.WriteString("asb-")
	sanitized := false
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
			continue
		}
		sanitized = true
		b.WriteByte('-')
	}
	if sanitized {
		sum := sha256.Sum256([]byte(name))
		fmt.Fprintf(&b, "-%x", sum[:2])
	}
	return b.String()
}

// tmuxTabsScript is the remote shell script that creates (or reattaches) the
// two-window session. Window commands ride as single argv elements
// (`bash -lc '<inner>'`) because tmux runs a command string through the
// user's shell. TERM is defaulted for Windows Terminal's ssh client, whose
// TERM can be absent/dumb; tmux needs a terminfo entry.
//
// The status bar is dark grey (#2B2B2B) with a near-black badge carrying
// 🤖 Agent Sandbox and a lighter-grey active-window chip. tmux is told the
// outer terminal does 24-bit colour (`terminal-features ...:RGB`) and the
// pane commands export COLORTERM=truecolor: without both, Windows Terminal's
// truecolor output is downsampled to the washed-out 256-colour palette.
//
// The agent window kills the session when the agent exits: the pair is the
// run, so Ctrl-C/quit in the agent returns straight to the host instead of
// leaving the client parked in the shell tab. Ctrl-b X asks first, for
// quitting from either tab without switching back.
func tmuxTabsScript(session, workspace, agentInner, shellInner string) string {
	q := guest.POSIXSingleQuote
	agentCmd := "bash -lc " + q(agentInner)
	agentPaneCmd := "export COLORTERM=truecolor; " + agentCmd +
		"; tmux kill-session -t " + q(session) + " 2>/dev/null || true"
	shellPaneCmd := "export COLORTERM=truecolor; " + "bash -lc " + q(shellInner)
	return fmt.Sprintf(`case "${TERM:-}" in
  ""|dumb|unknown|cygwin|msys) export TERM=xterm-256color ;;
esac
if ! command -v tmux >/dev/null 2>&1; then
  echo "asb: tmux is not installed in this sandbox; launching a single agent session (install it with 'sudo apt-get install -y tmux', or rebuild templates with 'asb build' and recreate)" >&2
  exec %[1]s
fi
asb_tmux() {
  tmux set-option -g mouse on
  # 24-bit colour, three ways — each covers a different gap:
  #  * APPEND (never replace) the *:RGB terminal feature: replacing the array
  #    would drop the outer terminal's clipboard/ccolour/cstyle entries, and
  #    ccolour is part of how tmux drives colour.
  #  * default-terminal tmux-256color: what programs INSIDE the panes see.
  #  * COLORTERM in the server's global environment: tmux hands the global env
  #    to every pane, so a program that checks COLORTERM (opencode/OpenTUI does)
  #    sees truecolor even when the pane command does not export it.
  tmux show-options -gv terminal-features 2>/dev/null | grep -q ':RGB' || tmux set-option -as terminal-features ',*:RGB'
  tmux set-option -g default-terminal tmux-256color
  tmux set-environment -g COLORTERM truecolor
  tmux set-option -g status-style 'bg=#2B2B2B,fg=#D0D0D0'
  tmux set-option -g status-left '#[bg=#1E1E1E,fg=#FFFFFF,bold] 🤖 Agent Sandbox #[bg=#2B2B2B,fg=#D0D0D0] '
  tmux set-option -g status-left-length 40
  tmux set-option -g status-right '#[fg=#A0A0A0]C-b n next | C-b d detach | C-b X exit'
  tmux set-option -g window-status-style 'bg=#2B2B2B,fg=#A0A0A0'
  tmux set-option -g window-status-current-style 'bg=#4D4D4D,fg=#FFFFFF,bold'
  tmux bind-key X confirm-before -p 'exit asb workspace? (y/n)' kill-session
}
if tmux has-session -t %[2]s 2>/dev/null; then
  asb_tmux
  tmux list-windows -t %[2]s -F '#{window_name}' | grep -qx agent || tmux new-window -t %[2]s -n agent -c %[3]s %[4]s
  tmux list-windows -t %[2]s -F '#{window_name}' | grep -qx shell || tmux new-window -t %[2]s -n shell -c %[3]s %[5]s
  tmux select-window -t %[2]s:agent 2>/dev/null || true
  exec tmux attach-session -t %[2]s
fi
tmux new-session -d -s %[2]s -n agent -c %[3]s %[4]s
asb_tmux
tmux new-window -t %[2]s -n shell -c %[3]s %[5]s
tmux select-window -t %[2]s:agent
exec tmux attach-session -t %[2]s
`, agentCmd, q(session), q(workspace), q(agentPaneCmd), q(shellPaneCmd))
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
