// Verbs: config set/show/remove/pull (centralized configuration).
package main

import (
	"errors"
	"fmt"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/configrepo"
	"asb/internal/contract"
	"asb/internal/distro"
	"asb/internal/state"
	"asb/internal/vmfactory"

	"github.com/spf13/cobra"
)

const exampleConfig = "asb config set nathjw/agent-sandbox-config-example"

const setupHint = `No config repo set. Run 'asb config set <repo>' first.
To use the example configuration, run
  ` + exampleConfig + `
To customize it, clone the example and commit your changes on main.
  git clone https://github.com/nathjw/agent-sandbox-config-example.git my-asb
  cd my-asb
  asb config set "$(pwd)"`

func newConfigCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "config",
		Short: "centralize your profiles/agents/harnesses in a git repo",
		Long: `Centralize your asb configuration in a git repo.

The repo must have agents/, profiles/, and harnesses/ folders at its root
(on main). 'asb config set' verifies access with git, pulls it into ~/.asb,
and most commands then check for changes to main and pull updates.
Local files absent from the repo stay in place.

  ` + exampleConfig + `
  asb config set owner/repo     (GitHub shorthand; full URLs + local paths work)
  asb config show
  asb config pull               (force re-pull; also repairs local edits)
  asb config refresh --all      (push local config and secrets to running sandboxes)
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
	show.Flags().Bool("json", false, "include local profiles, agents, harnesses, sizing defaults and template build history in machine-readable output")
	pull := &cobra.Command{
		Use:   "pull",
		Short: "force re-pull of the configuration repo (also repairs local edits)",
		Args:  cobra.NoArgs,
		RunE:  runVerb(verbConfigPull),
	}
	refresh := &cobra.Command{
		Use:   "refresh <id> | --all",
		Short: "push secrets and local configuration to one running sandbox or all running sandboxes",
		Args:  cobra.MaximumNArgs(1),
		RunE:  runVerb(verbConfigRefresh),
	}
	refresh.Flags().Bool("all", false, "refresh all running sandboxes")
	rm := &cobra.Command{
		Use:   "remove",
		Short: "forget the configuration repo (local profiles/agents/harnesses stay)",
		Args:  cobra.NoArgs,
		RunE:  runVerb(verbConfigRemove),
	}
	c.AddCommand(set, show, pull, refresh, rm,
		configEditorCommand("documents", "view tracked JSON files and publishing access"),
		configEditorCommand("publish", "commit JSON changes from stdin and optionally merge the pull request"),
		configEditorCommand("merge-status", "check whether the published pull request merged into main"),
		configEditorCommand("apply", "pull main and refresh running sandboxes using a repository request on stdin"),
	)
	return gateFree(c)
}

func verbConfigRefresh(cmd *cobra.Command, args []string) int {
	c := env.Console
	all := flagBoolOf(cmd, "all")
	if (all && len(args) != 0) || (!all && (len(args) != 1 || args[0] == "")) {
		c.WriteError("specify one sandbox id or --all")
		return cli.ExitUsage
	}
	scope := idOf(args)
	if all {
		scope = "global"
	}
	return handlePushSecretsCommand(contract.PushSecretsCommand{Scope: scope}, all)
}

func handlePushSecretsCommand(req contract.PushSecretsCommand, all bool) int {
	c := env.Console
	var ids []string
	if all {
		var err error
		ids, err = env.ListSandboxIDs()
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
	} else {
		id, err := resolveExistingID(env, req.Scope)
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitUsage
		}
		ids = []string{id}
	}
	if len(ids) == 0 {
		c.WriteLine("No sandboxes to refresh.")
	}
	code := cli.ExitOK
	for _, id := range ids {
		if err := ctxOf().Err(); err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		applied, err := app.RefreshRunningSandbox(ctxOf(), env, id, true)
		switch {
		case err != nil:
			c.WriteError("Refresh failed for %s: %v", id, err)
			code = cli.ExitFailure
		case applied:
			c.WriteLine("Applied secrets and configuration to %s.", id)
		default:
			c.WriteLine("Skipped %s (not running).", id)
			if !all {
				code = cli.ExitFailure
			}
		}
	}
	return code
}

// verbConfigSet validates access BEFORE persisting: ls-remote (auth +
// main-branch probe), then a forced pull so the tree lands immediately.
func verbConfigSet(cmd *cobra.Command, args []string) int {
	return handleConfigureCommand(contract.ConfigureCommand{Repository: args[0]})
}

func handleConfigureCommand(req contract.ConfigureCommand) int {
	c := env.Console
	url := configrepo.ExpandURL(req.Repository)
	head, err := configrepo.HeadSHA(url)
	if err != nil {
		c.WriteError("cannot read %s (via git): %v", url, err)
		return cli.ExitFailure
	}
	// clone + mirror can take real time (first clone especially) — the task
	// TUI like every other long-running verb.
	if err := c.Task(fmt.Sprintf("Pulling config repo '%s'", url), func(t *cli.TaskHandle) error {
		_, _, _, err := configrepo.Sync(env.StateRoot, url, "", true)
		return err
	}); err != nil {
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

// Each template has its own build record, even when the Ubuntu sandbox
// and gateway share a single upstream observation.
type baseImageView = contract.BaseImage

func recordedBuild(info *state.BuildInfo, key string) *state.TemplateBuildInfo {
	image := info.Get(key)
	if image == nil || image.TemplateVmName == "" || image.ContentHash == "" {
		return nil
	}
	return image
}

func baseImages(info *state.BuildInfo, arch string) []baseImageView {
	var images []baseImageView
	for _, key := range vmfactory.KnownImageKeys() {
		d, err := vmfactory.DistroForImageKey(key)
		if err != nil {
			continue
		}
		if _, err := distro.ImageForArch(d, arch); err != nil {
			continue
		}
		role := "sandbox"
		if key == state.ImageKeyGateway {
			role = "gateway"
		}
		images = append(images, baseImageView{
			Role: role, Distro: d.ID, Name: d.Name,
			Build: recordedBuild(info, key), Upstream: info.Remote[d.ID],
		})
	}
	return images
}

func verbConfigShow(cmd *cobra.Command, args []string) int {
	return handleCatalogRequest(contract.CatalogRequest{}, flagBoolOf(cmd, "json"))
}

func handleCatalogRequest(req contract.CatalogRequest, asJSON bool) int {
	c := env.Console
	cfg, err := configrepo.Load(env.StateRoot)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if asJSON {
		view := contract.CatalogResponse{Repository: cfg, DefaultSizing: state.Sizing(vmfactory.DefaultSizing())}
		for _, kind := range []string{"agents", "profiles", "harnesses"} {
			names, err := cli.ListSubdirs(env.StateRoot, kind)
			if err != nil {
				c.WriteError("cannot list %s: %v", kind, err)
				return cli.ExitFailure
			}
			if names == nil {
				names = []string{}
			}
			switch kind {
			case "agents":
				view.Agents = names
			case "profiles":
				view.Profiles = names
			case "harnesses":
				view.Harnesses = names
			}
			if kind == "profiles" {
				profiles := map[string]string{}
				for _, name := range names {
					if p, err := config.Load(env.StateRoot, name); err == nil {
						profiles[name] = p.Distro.ID
					}
				}
				view.ProfileDistros = profiles
			}
		}
		// Report recorded builds without starting a VM runtime. The build
		// gate still checks the actual disks and freshness before cloning.
		built := []string{}
		if info, err := state.NewBuildInfoStore(env.StateRoot).Load(); err == nil {
			view.BaseImages = baseImages(info, app.GuestArch())
			if recordedBuild(info, state.ImageKeyGateway) != nil {
				for _, id := range distro.IDs() {
					if recordedBuild(info, state.SandboxImageKeyFor(id)) != nil {
						built = append(built, id)
					}
				}
			}
		}
		view.BuiltDistros = built
		respond(view)
		return cli.ExitOK
	}
	if cfg == nil {
		c.WriteLine(setupHint)
		return cli.ExitOK
	}
	c.WriteLine("url:         %s", cfg.URL)
	c.WriteLine("last commit: %s", cfg.LastCommit)
	return cli.ExitOK
}

func verbConfigPull(cmd *cobra.Command, args []string) int {
	return handlePullConfigCommand(contract.PullConfigCommand{})
}

func handlePullConfigCommand(req contract.PullConfigCommand) int {
	c := env.Console
	cfg, err := configrepo.Load(env.StateRoot)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if cfg == nil {
		c.WriteError(setupHint)
		return cli.ExitUsage
	}
	var pulled bool
	var commit string
	var files int
	if err := c.Task(fmt.Sprintf("Pulling config repo '%s'", cfg.URL), func(t *cli.TaskHandle) error {
		var syncErr error
		pulled, commit, files, syncErr = configrepo.Sync(env.StateRoot, cfg.URL, "", true)
		return syncErr
	}); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("config repo pulled (%d files, main @ %s)", files, short(commit))
	_ = pulled
	return cli.ExitOK
}

func verbConfigRemove(cmd *cobra.Command, args []string) int {
	return handleRemoveConfigCommand(contract.RemoveConfigCommand{})
}

func handleRemoveConfigCommand(req contract.RemoveConfigCommand) int {
	c := env.Console
	cfg, err := configrepo.Load(env.StateRoot)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if cfg == nil {
		c.WriteLine(setupHint)
		return cli.ExitOK
	}
	if err := configrepo.Remove(env.StateRoot); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("config repo forgotten (local files stay). Run 'asb config set <repo>' before using asb again.")
	return cli.ExitOK
}

// autoSyncConfig keeps the local copies usable when the remote is offline.
func autoSyncConfig(stateRoot string, cfg *configrepo.Config, c *cli.Console) error {
	pulled, commit, files, err := configrepo.Sync(stateRoot, cfg.URL, cfg.LastCommit, false)
	if err != nil {
		if errors.Is(err, configrepo.ErrUnreachable) {
			c.WriteWarning("config repo check skipped (unreachable): %v", err)
			return nil
		}
		return fmt.Errorf("config repo sync: %w", err)
	}
	if pulled {
		c.Info("config repo updated: %d files from %s (main @ %s)", files, cfg.URL, short(commit))
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
