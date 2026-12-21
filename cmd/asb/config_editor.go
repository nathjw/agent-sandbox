package main

import (
	"encoding/json"
	"fmt"
	"io"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/configrepo"

	"github.com/spf13/cobra"
)

func configEditorCommand(name, desc string) *cobra.Command {
	cmd := &cobra.Command{Use: name, Short: desc, Args: cobra.NoArgs, RunE: runVerb(verbConfigEditor)}
	cmd.Flags().Bool("json", false, "machine-readable output (required)")
	return cmd
}

func verbConfigEditor(cmd *cobra.Command, _ []string) int {
	if !flagBoolOf(cmd, "json") {
		env.Console.WriteError("use --json for this operation")
		return cli.ExitUsage
	}
	var output any
	var err error
	root := env.StateRoot
	switch cmd.Name() {
	case "documents":
		output, err = configrepo.Open(root)
	case "merge-status":
		var input configrepo.Published
		if err := json.NewDecoder(cmd.InOrStdin()).Decode(&input); err != nil {
			env.Console.WriteError("expected pull request metadata on stdin")
			return cli.ExitUsage
		}
		output, err = configrepo.CheckMerge(root, input)
	case "publish", "apply":
		body, readErr := io.ReadAll(cmd.InOrStdin())
		var c configrepo.Change
		if readErr != nil || json.Unmarshal(body, &c) != nil {
			env.Console.WriteError("expected a JSON change request on stdin")
			return cli.ExitUsage
		}
		if cmd.Name() == "publish" {
			output, err = configrepo.Publish(root, c)
		} else {
			var commit string
			commit, err = configrepo.PullForApply(root, c.Repository, c.Base)
			if err == nil {
				var results []app.ConfigRefresh
				results, err = app.RefreshRunning(ctxOf(), env)
				output = map[string]any{"commit": commit, "sandboxes": results}
			}
		}
	}
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitFailure
	}
	// Documents can include private configuration. Bypass the log mirror.
	fmt.Fprintln(env.Console.Out, jsonOut(output))
	return cli.ExitOK
}
