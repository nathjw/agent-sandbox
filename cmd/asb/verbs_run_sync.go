// Verbs: run (§11) + sync (§12).
package main

import (
	"asb/internal/app"
	"asb/internal/cli"

	"github.com/spf13/cobra"
)

// ---- asb run (§11) ----

func verbRun(cmd *cobra.Command, args []string) int {
	c := env.Console
	id, fwd := idAndForwarded(args, cmd.Flags().ArgsLenAtDash())
	wsName := flagString(cmd, "workspace")
	if wsName == "" {
		wsName = "default"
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
	flow := &app.RunFlow{Env: env, Hyperv: env.NewHyperVService(), Console: env.Console}
	// §11 step 2.5 pinned order: hostServices pre-check BEFORE any VM start.
	// The flow's vmrun implements the full sequence with that ordering.
	st, err := flow.RunInteractive(ctxOf(), app.RunOptions{
		ID: idResolved, Workspace: wsName, AgentArgs: fwd, Launch: true,
	})
	if err != nil {
		if elev, ok := err.(*app.ElevationRequired); ok {
			c.WriteError("%s", elev.Remediation)
			return cli.ExitNotElevated
		}
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// interactive launch rides ssh.exe; the flow prepared everything
	ws := st.WorkspaceByName(wsName)
	c.WriteLine("launching %s in workspace '%s' …", ws.Agent, wsName)
	return app.LaunchAgentTTY(env, st, ws, fwd)
}

// ---- asb sync (§12) ----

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
	if err := app.SyncRun(ctxOf(), env, id, wsName, direction, force, full, c); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("sync %s complete", direction)
	return cli.ExitOK
}
