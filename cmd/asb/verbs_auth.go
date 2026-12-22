package main

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/contract"
	"asb/internal/oauth"

	"github.com/spf13/cobra"
)

func newAuthCmd() *cobra.Command {
	c := gateFree(&cobra.Command{Use: "auth", Short: "host OAuth login and gateway renewal", RunE: parentRun})
	login := &cobra.Command{Use: "login <claude|codex>", Short: "authorize the host CLI locally for gateway-managed authentication", Args: cobra.ExactArgs(1)}
	login.Flags().Bool("force", false, "open a fresh browser login even when the saved session works")
	login.Flags().Bool("import-local", false, "share the host CLI login and let the CLI refresh it")
	login.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
		return handleLoginCommand(contract.LoginCommand{Provider: args[0]}, flagBoolOf(cmd, "force"), flagBoolOf(cmd, "import-local"))
	})
	status := &cobra.Command{Use: "status [claude|codex]", Short: "show OAuth session and renewal status without credentials", Args: cobra.MaximumNArgs(1)}
	status.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
		return handleAuthStatusRequest(contract.AuthStatusRequest{Provider: idOf(args)})
	})
	logout := &cobra.Command{Use: "logout <claude|codex>", Short: "remove the host OAuth login and gateway access tokens", Args: cobra.ExactArgs(1)}
	logout.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
		return handleLogoutCommand(contract.LogoutCommand{Provider: args[0]})
	})
	renewal := &cobra.Command{
		Use:   "ensure-renewal",
		Short: "start or reuse the background gateway renewal worker for existing logins",
		Args:  cobra.NoArgs,
		RunE: runVerb(func(cmd *cobra.Command, args []string) int {
			return handleEnsureRenewalCommand(contract.EnsureRenewalCommand{})
		}),
	}
	c.AddCommand(login, status, logout, renewal)
	return c
}

func handleLoginCommand(req contract.LoginCommand, force, importLocal bool) int {
	p, err := oauth.Lookup(req.Provider)
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitUsage
	}
	if jsonMode() {
		argv := []string{"auth", "login", req.Provider}
		if force {
			argv = append(argv, "--force")
		}
		if importLocal {
			argv = append(argv, "--import-local")
		}
		return launchTerminal(argv...)
	}
	m := oauth.Manager{Root: env.StateRoot, Provider: p}

	if importLocal {
		key := "CLAUDE_CONFIG_DIR"
		if p.Name == "codex" {
			key = "CODEX_HOME"
		}
		dir := os.Getenv(key)
		if dir == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				env.Console.WriteError("%v", err)
				return cli.ExitFailure
			}
			dir = filepath.Join(home, "."+p.Name)
		}
		if err := m.LinkNative(dir); err != nil {
			if p.Name == "codex" && errors.Is(err, oauth.ErrReauthRequired) {
				env.Console.WriteError("Codex requires a file-backed ChatGPT login. Run codex login or asb auth login codex.")
				return cli.ExitFailure
			}
			env.Console.WriteError("%v", err)
			return cli.ExitFailure
		}
	}

	if !force {
		_, err = m.Check(ctxOf())
		if err == nil {
			env.Console.WriteLine("%s OAuth login is ready. Gateways receive it on the next asb start, run or harness launch.", p.DisplayName)
			return cli.ExitOK
		}
		if !errors.Is(err, oauth.ErrReauthRequired) {
			env.Console.WriteError("%v", err)
			return cli.ExitFailure
		}
	}
	err = m.Login(ctxOf(), func(u string) { env.Console.WriteLine("Authorize %s for asb: %s", p.DisplayName, u) }, nil)
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitFailure
	}
	env.Console.WriteLine("%s OAuth login saved. Gateways receive it on the next asb start, run or harness launch.", p.DisplayName)
	return cli.ExitOK
}

func handleLogoutCommand(req contract.LogoutCommand) int {
	p, err := oauth.Lookup(req.Provider)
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
	env.Console.WriteLine("%s OAuth login removed. Stopped gateways converge on their next start.", p.DisplayName)
	return cli.ExitOK
}

func handleAuthStatusRequest(req contract.AuthStatusRequest) int {
	providers := oauth.Providers()
	if req.Provider != "" {
		p, err := oauth.Lookup(req.Provider)
		if err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitUsage
		}
		providers = []oauth.Provider{p}
	}
	response := contract.AuthStatusResponse{}
	configured := false
	exit := cli.ExitOK
	for _, p := range providers {
		t, err := (oauth.Manager{Root: env.StateRoot, Provider: p}).Load()
		if err != nil {
			env.Console.WriteError("%s OAuth: %v", p.DisplayName, err)
			exit = cli.ExitFailure
			continue
		}
		provider := contract.ProviderStatus{Provider: p.Name, Configured: t != nil}
		if t != nil {
			provider.AccessExpires = time.UnixMilli(t.ExpiresAt).UTC().Format(time.RFC3339)
			if t.RefreshTokenExpiresAt > 0 {
				provider.LoginEnds = time.UnixMilli(t.RefreshTokenExpiresAt).UTC().Format(time.RFC3339)
			}
		}
		response.Providers = append(response.Providers, provider)
		if t == nil {
			if jsonMode() {
				continue
			}
			env.Console.WriteLine("%s OAuth: not configured (asb auth login %s)", p.DisplayName, p.Name)
			continue
		}
		configured = true
		if jsonMode() {
			continue
		}
		env.Console.WriteLine("%s OAuth: configured\nAccess expires: %s", p.DisplayName, provider.AccessExpires)
		if t.RefreshTokenExpiresAt > 0 {
			env.Console.WriteLine("Login ends: %s", provider.LoginEnds)
		}
	}
	if !configured || exit != cli.ExitOK {
		if jsonMode() && exit == cli.ExitOK {
			respond(response)
		}
		return exit
	}
	s := app.ReadOAuthWorkerStatus(env.StateRoot)
	running := s.PID > 0 && time.Since(s.Heartbeat) < 20*time.Second
	if jsonMode() {
		response.Renewal = &contract.RenewalStatus{
			Running:  running,
			Stopping: s.Stopping,
			PID:      s.PID,
			Build:    short(s.BuildHash),
			Error:    s.LastError,
		}
		respond(response)
		return exit
	}
	if running {
		if s.Stopping {
			env.Console.WriteLine("Gateway renewal: finishing its current cycle before an upgrade (PID %d)", s.PID)
		} else {
			env.Console.WriteLine("Gateway renewal: running (PID %d)", s.PID)
		}
		if s.BuildHash != "" {
			env.Console.WriteLine("Worker build: %.12s", s.BuildHash)
		}
	} else {
		env.Console.WriteLine("Gateway renewal: stopped (run asb auth ensure-renewal)")
	}
	if s.LastError != "" {
		env.Console.WriteLine("Renewal: %s", s.LastError)
	}
	return exit
}

func handleEnsureRenewalCommand(req contract.EnsureRenewalCommand) int {
	running, err := app.EnsureGatewayRenewal(ctxOf(), env)
	if err != nil {
		env.Console.WriteError("Gateway renewal: %v", err)
		return cli.ExitFailure
	}
	if jsonMode() {
		respond(contract.RenewalResponse{Running: running})
		return cli.ExitOK
	}
	if running {
		env.Console.WriteLine("Gateway renewal: running")
	} else {
		env.Console.WriteLine("Gateway renewal: no OAuth login configured")
	}
	return cli.ExitOK
}
