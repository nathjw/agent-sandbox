package main

import (
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
)

// ---- vm run (§11) ----

func verbRun(env *app.Env, args []string) int {
	c := env.Console
	_, flags, _ := splitFlags(args)
	wsName := flagOrEmpty(flags, "w")
	if wsName == "" {
		wsName = "default"
	}
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if err := env.EnsureHostKeyWired(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	id, err := resolveExistingID(env, args)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// -- separates forwarded agent args
	fwd := forwardedArgs(args)
	flow := &app.RunFlow{Env: env, Hyperv: env.NewHyperVService(), Console: env.Console}
	// §11 step 2.5 pinned order: hostServices pre-check BEFORE any VM start.
	// The flow's vmrun implements the full sequence with that ordering.
	st, err := flow.RunInteractive(ctxOf(), app.RunOptions{
		ID: id, Workspace: wsName, AgentArgs: fwd, Launch: true,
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

func forwardedArgs(args []string) []string {
	for i, a := range args {
		if a == "--" {
			return args[i+1:]
		}
	}
	return nil
}

// ---- vm sync (§12) ----

func verbSync(env *app.Env, args []string) int {
	c := env.Console
	if len(args) == 0 {
		c.WriteError("usage: asb vm sync push|pull [<id>] [-w <name>] [--force] [--full]")
		return cli.ExitUsage
	}
	direction, rest := args[0], args[1:]
	if direction != "push" && direction != "pull" {
		c.WriteError("unknown sync direction %q (push|pull)", direction)
		return cli.ExitUsage
	}
	_, flags, flagSet := splitFlags(rest)
	wsName := flagOrEmpty(flags, "w")
	if wsName == "" {
		wsName = "default"
	}
	force := hasFlag(flagSet, "force")
	full := hasFlag(flagSet, "full")
	id, err := resolveExistingID(env, rest)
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

var _ = strings.TrimSpace
