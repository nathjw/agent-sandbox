package main

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/oauth"

	"github.com/spf13/cobra"
)

func newAuthCmd() *cobra.Command {
	c := gateFree(&cobra.Command{Use: "auth", Short: "host OAuth login and gateway renewal", RunE: parentRun})
	login := &cobra.Command{Use: "login claude", Short: "authorize Claude locally for gateway-managed authentication", Args: cobra.ExactArgs(1)}
	login.Flags().Bool("force", false, "open a fresh browser login even when the saved session works")
	login.Flags().Bool("import-local", false, "share the host Claude Code login; Claude Code owns its refresh")
	login.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
		p, err := oauth.Lookup(args[0])
		if err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitUsage
		}
		m := oauth.Manager{Root: env.StateRoot, Provider: p}
		importLocal, _ := cmd.Flags().GetBool("import-local")
		if importLocal {
			dir := os.Getenv("CLAUDE_CONFIG_DIR")
			if dir == "" {
				home, err := os.UserHomeDir()
				if err != nil {
					env.Console.WriteError("%v", err)
					return cli.ExitFailure
				}
				dir = filepath.Join(home, ".claude")
			}
			if err := m.LinkClaude(dir); err != nil {
				env.Console.WriteError("%v", err)
				return cli.ExitFailure
			}
		}
		force, _ := cmd.Flags().GetBool("force")
		if !force {
			_, err = m.Check(ctxOf())
			if err == nil {
				env.Console.WriteLine("Claude OAuth login is ready. Gateways receive it on the next asb start or run.")
				return cli.ExitOK
			}
			if !errors.Is(err, oauth.ErrReauthRequired) {
				env.Console.WriteError("%v", err)
				return cli.ExitFailure
			}
		}
		err = m.Login(ctxOf(), func(u string) { env.Console.WriteLine("Authorize Claude for asb: %s", u) }, nil)
		if err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitFailure
		}
		env.Console.WriteLine("Claude OAuth login saved in the encrypted host store. Gateways receive it on the next asb start or run.")
		return cli.ExitOK
	})
	status := &cobra.Command{Use: "status [claude]", Short: "show OAuth session and renewal status without credentials", Args: cobra.MaximumNArgs(1)}
	status.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
		name := "claude"
		if len(args) > 0 {
			name = args[0]
		}
		p, err := oauth.Lookup(name)
		if err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitUsage
		}
		t, err := (oauth.Manager{Root: env.StateRoot, Provider: p}).Load()
		if err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitFailure
		}
		if t == nil {
			env.Console.WriteLine("Claude OAuth: not configured (asb auth login claude)")
			return cli.ExitOK
		}
		env.Console.WriteLine("Claude OAuth: configured\nAccess expires: %s", time.UnixMilli(t.ExpiresAt).UTC().Format(time.RFC3339))
		if t.RefreshTokenExpiresAt > 0 {
			env.Console.WriteLine("Login ends: %s", time.UnixMilli(t.RefreshTokenExpiresAt).UTC().Format(time.RFC3339))
		}
		s := app.ReadOAuthWorkerStatus(env.StateRoot)
		if s.PID > 0 && time.Since(s.Heartbeat) < 20*time.Second {
			if s.Stopping {
				env.Console.WriteLine("Gateway renewal: finishing its current cycle before an upgrade (PID %d)", s.PID)
			} else {
				env.Console.WriteLine("Gateway renewal: running (PID %d)", s.PID)
			}
			if s.BuildHash != "" {
				env.Console.WriteLine("Worker build: %.12s", s.BuildHash)
			}
		} else {
			env.Console.WriteLine("Gateway renewal: starts with asb start or run")
		}
		if s.LastError != "" {
			env.Console.WriteLine("Renewal: %s", s.LastError)
		}
		return cli.ExitOK
	})
	logout := &cobra.Command{Use: "logout claude", Short: "remove the host OAuth login and gateway access tokens", Args: cobra.ExactArgs(1)}
	logout.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
		p, err := oauth.Lookup(args[0])
		if err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitUsage
		}
		if err := (oauth.Manager{Root: env.StateRoot, Provider: p}).Remove(); err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitFailure
		}
		if err := app.ClearOAuthGateways(ctxOf(), env); err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitFailure
		}
		env.Console.WriteLine("Claude OAuth login removed. Stopped gateways converge on their next start.")
		return cli.ExitOK
	})
	c.AddCommand(login, status, logout)
	return c
}
