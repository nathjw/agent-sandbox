// Verbs: run + sync.
package main

import (
	"fmt"
	"os"

	"asb/internal/agents"
	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/state"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

// ---- asb run ----

func verbRun(cmd *cobra.Command, args []string) int {
	c := env.Console
	id, fwd := idAndForwarded(args, cmd.Flags().ArgsLenAtDash())
	wsName := flagString(cmd, "workspace")
	if wsName == "" {
		wsName = "default"
	}
	agentOverride := flagString(cmd, "agent")
	// --agent validates EARLY: an unknown agent fails before any flow
	// construction or VM start (the launch path would only surface it
	// after the pair is already up). agents.Load's error names the
	// available agents.
	if agentOverride != "" {
		if _, _, err := agents.Load(env.StateRoot, agentOverride); err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
	}
	if err := env.EnsureHostKeyWired(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	idResolved, err := resolveExistingID(env, id)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	flow := &app.RunFlow{Env: env, Hyperv: env.VMRuntime(), Console: env.Console}
	// run is the only verb that probes upstream for a newer base image (at
	// most once a day); start/stop warn from the cached observation only.
	flow.CheckBaseUpdate = true
	if force, _ := cmd.Flags().GetBool("force-agent-install"); force {
		flow.ForceAgentInstall = true
	}
	// Pinned order: hostServices pre-check BEFORE any VM start.
	// The flow's RunInteractive implements the full sequence with that
	// ordering; a tty gets the task TUI (spinner + live [step-id] lines),
	// pipes get the plain step lines as before.
	st, err := runInteractiveTask(c, flow, idResolved, wsName, agentOverride, fwd)
	if err != nil {
		if elev, ok := err.(*app.ElevationRequired); ok {
			c.WriteError("%s", elev.Remediation)
			return cli.ExitNotElevated
		}
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// interactive launch rides ssh.exe; the flow prepared everything — the
	// launch dial target rides the flow's snapshot (no separate IP spawn)
	ws := st.WorkspaceByName(wsName)
	// the SAME resolution RunInteractive used (the flow provisioned this
	// agent): the override wins; "" rides the workspace default
	agent := app.EffectiveAgent(ws, agentOverride)
	// Tabs are the default on an interactive terminal. Pipes (the e2e
	// harness, redirected output) keep the plain agent launch: tmux needs a
	// client terminal, and a non-TTY attach would fail after all the setup.
	noTabs, _ := cmd.Flags().GetBool("no-tabs")
	interactive := term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd())
	if !noTabs && interactive {
		// "" = the shared default session (every plain run attaches there);
		// an id names an extra session for the same workspace.
		session := flagString(cmd, "tmux")
		if session == "" {
			c.WriteLine("\nlaunching %s + shell tabs in workspace '%s' …\n", agent, wsName)
		} else {
			c.WriteLine("\nlaunching %s + shell tabs in workspace '%s' (tmux session '%s') …\n", agent, wsName, session)
		}
		return app.LaunchAgentTabs(env, st, ws, agent, fwd, flow.Snap, session)
	}
	c.WriteLine("\nlaunching %s in workspace '%s' …\n", agent, wsName)
	return app.LaunchAgentTTY(env, st, ws, agent, fwd, flow.Snap)
}

// runInteractiveTask wraps RunInteractive in the cli task TUI. agent is the
// per-run agent override ("" = the workspace's default agent).
func runInteractiveTask(c *cli.Console, flow *app.RunFlow, id, ws, agent string, fwd []string) (*state.State, error) {
	var st *state.State
	err := c.Task(fmt.Sprintf("Preparing sandbox '%s'", id), func(t *cli.TaskHandle) error {
		var err error
		st, err = flow.RunInteractive(ctxOf(), app.RunOptions{
			ID: id, Workspace: ws, Agent: agent, AgentArgs: fwd, Launch: true,
		})
		return err
	})
	return st, err
}

// ---- asb sync ----

func verbSync(cmd *cobra.Command, direction string, args []string) int {
	c := env.Console
	f := cmd.Flags()
	wsName := flagString(cmd, "workspace")
	if wsName == "" {
		wsName = "default"
	}
	force, _ := f.GetBool("force")
	full, _ := f.GetBool("full")
	id, err := resolveExistingID(env, idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// the task TUI (same UX as `asb new`): spinner + live phase lines;
	// --debug / non-TTY degrade to plain lines (Task's own fallback), so the
	// [sync.*] timing lines stay visible under --debug.
	err = c.Task(fmt.Sprintf("Syncing sandbox '%s'", id), func(t *cli.TaskHandle) error {
		return app.SyncRun(ctxOf(), env, id, wsName, direction, force, full, app.TaskConsole(t))
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("sync %s complete", direction)
	return cli.ExitOK
}
