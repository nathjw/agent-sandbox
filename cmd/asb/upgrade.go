package main

import (
	"fmt"
	"os"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/contract"
	"asb/internal/selfupdate"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

func newUpgradeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "install the latest stable asb CLI release",
		Args:  cobra.NoArgs,
		RunE: runVerb(func(cmd *cobra.Command, args []string) int {
			req := contract.UpgradeCommand{Check: flagBoolOf(cmd, "check")}
			env = app.ResolveEnv(false)
			if flagBoolOf(cmd, "json") {
				beginJSON(cmd)
			}
			if err := selfupdate.Run(cmd.Context(), env.StateRoot, cli.Version(), false, req.Check); err != nil {
				if jsonMode() {
					env.Console.WriteError("%v", err)
				} else {
					fmt.Fprintln(cmd.ErrOrStderr(), err)
				}
				return cli.ExitFailure
			}
			return cli.ExitOK
		}),
	}
	cmd.Flags().Bool("check", false, "check for a newer CLI without installing it")
	return cmd
}

func offerUpgrade(cmd *cobra.Command) {
	json, _ := cmd.Flags().GetBool("json")
	if json || os.Getenv("CI") != "" || os.Getenv("ASB_NO_UPDATE_CHECK") == "1" ||
		!term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) || !term.IsTerminal(os.Stderr.Fd()) {
		return
	}
	// Avoid consuming input intended for a credential or a forwarded command.
	for c := cmd; c != nil; c = c.Parent() {
		switch c.Name() {
		case "auth", "secret", "exec", "completion", "update":
			return
		}
	}
	if err := selfupdate.Run(cmd.Context(), env.StateRoot, cli.Version(), true, false); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "asb upgrade: %v\n", err)
	}
}
