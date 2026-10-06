// Verbs: config set/show/remove/pull (§26 centralized configuration).
package main

import (
	"errors"
	"fmt"
	"strings"

	"asb/internal/cli"
	"asb/internal/configrepo"

	"github.com/spf13/cobra"
)

func newConfigCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "config",
		Short: "centralize your profiles/agents in a git repo (works without Hyper-V)",
		Long: `Centralize your asb configuration in a git repo.

The repo must have agents/ and profiles/ folders at its root (on main).
'asb config set' verifies access with git, pulls it into ~/.asb, and every
later command re-checks the repo (cheap ls-remote) and pulls when main moved.
Files are added/replaced — local files not in the repo are never deleted.

  asb config set owner/repo     (GitHub shorthand; full URLs + local paths work)
  asb config show
  asb config pull               (force re-pull; also repairs local edits)
  asb config remove             (forget the repo; local files stay)`,
		RunE: parentRun,
	}
	set := &cobra.Command{
		Use:   "set <owner/repo | url | path>",
		Short: "point asb at a configuration repo (verifies access, pulls immediately)",
		Args:  cobra.ExactArgs(1),
		RunE:  runVerb(verbConfigSet),
	}
	show := &cobra.Command{
		Use:   "show",
		Short: "show the configured configuration repo + last pulled commit",
		Args:  cobra.NoArgs,
		RunE:  runVerb(verbConfigShow),
	}
	pull := &cobra.Command{
		Use:   "pull",
		Short: "force re-pull of the configuration repo (also repairs local edits)",
		Args:  cobra.NoArgs,
		RunE:  runVerb(verbConfigPull),
	}
	rm := &cobra.Command{
		Use:   "remove",
		Short: "forget the configuration repo (local profiles/agents stay)",
		Args:  cobra.NoArgs,
		RunE:  runVerb(verbConfigRemove),
	}
	c.AddCommand(set, show, pull, rm)
	return gateFree(c)
}

// verbConfigSet validates access BEFORE persisting: ls-remote (auth +
// main-branch probe), then a forced pull so the tree lands immediately.
func verbConfigSet(cmd *cobra.Command, args []string) int {
	c := env.Console
	url := configrepo.ExpandURL(args[0])
	head, err := configrepo.HeadSHA(url)
	if err != nil {
		c.WriteError("cannot read %s (via git): %v", url, err)
		return cli.ExitFailure
	}
	if _, _, _, err := configrepo.Sync(env.StateRoot, url, "", true); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if err := configrepo.Save(env.StateRoot, &configrepo.Config{URL: url, LastCommit: head}); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("config repo set to %s (main @ %s)", url, short(head))
	return cli.ExitOK
}

func verbConfigShow(cmd *cobra.Command, args []string) int {
	c := env.Console
	cfg, err := configrepo.Load(env.StateRoot)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if cfg == nil {
		c.WriteLine("no config repo set ('asb config set owner/repo' to centralize profiles/agents)")
		return cli.ExitOK
	}
	c.WriteLine("url:         %s", cfg.URL)
	c.WriteLine("last commit: %s", cfg.LastCommit)
	return cli.ExitOK
}

func verbConfigPull(cmd *cobra.Command, args []string) int {
	c := env.Console
	cfg, err := configrepo.Load(env.StateRoot)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if cfg == nil {
		c.WriteError("no config repo set ('asb config set owner/repo' first)")
		return cli.ExitUsage
	}
	pulled, commit, files, err := configrepo.Sync(env.StateRoot, cfg.URL, "", true)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("config repo pulled (%d files, main @ %s)", files, short(commit))
	_ = pulled
	return cli.ExitOK
}

func verbConfigRemove(cmd *cobra.Command, args []string) int {
	c := env.Console
	cfg, err := configrepo.Load(env.StateRoot)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if cfg == nil {
		c.WriteLine("no config repo set")
		return cli.ExitOK
	}
	if err := configrepo.Remove(env.StateRoot); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("config repo forgotten (local profiles/agents stay)")
	return cli.ExitOK
}

// autoSyncConfig is the implicit per-command config-repo check (§26): when
// configured, a cheap ls-remote compare against the recorded commit; a moved
// main pulls + mirrors. Not-configured → silent no-op. Transport failures
// (offline, auth hiccups) warn + continue with the local copies; an explicit
// `asb config pull` is the hard-error path.
func autoSyncConfig(stateRoot string, c *cli.Console) error {
	cfg, err := configrepo.Load(stateRoot)
	if err != nil {
		c.WriteWarning("config repo state unreadable: %v", err)
		return nil
	}
	if cfg == nil {
		return nil
	}
	pulled, commit, files, err := configrepo.Sync(stateRoot, cfg.URL, cfg.LastCommit, false)
	if err != nil {
		if errors.Is(err, configrepo.ErrUnreachable) {
			c.WriteWarning("config repo check skipped (unreachable): %v", err)
			return nil
		}
		return fmt.Errorf("config repo sync: %w", err)
	}
	if pulled {
		c.WriteWarning("config repo updated: %d files from %s (main @ %s)", files, cfg.URL, short(commit))
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return strings.TrimSuffix(sha, "")
}
