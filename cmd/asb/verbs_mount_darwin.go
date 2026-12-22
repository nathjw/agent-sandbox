package main

import (
	"context"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/contract"

	"github.com/spf13/cobra"
)

func newMountCmd(verb string) *cobra.Command {
	c := &cobra.Command{
		Use:  verb + " [<id>]",
		Args: cobra.MaximumNArgs(1),
	}
	if verb == "mount" {
		c.Short = "Mount the sandbox's /data on this Mac using rclone over SFTP"
		c.Flags().StringP("workspace", "w", "", "mount only /data/workspace/<name> instead of all of /data")
		c.Flags().String("path", "", "empty local directory (default ~/asb-mounts/<id>/@data or <workspace> with -w)")
	} else {
		c.Short = "Unmount this sandbox's volumes from the Mac"
		c.Flags().StringP("workspace", "w", "", "unmount just this workspace (default all)")
	}
	c.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
		return verbMount(cmd, verb, args)
	})
	return c
}

func handleMount(ctx context.Context, req contract.MountCommand, unmount bool) int {
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitFailure
	}
	name := req.Workspace
	if !unmount {
		var path string
		path, err = app.MountWorkspace(ctx, env, id, name, req.Path)
		if err == nil {
			env.Console.WriteLine("Mounted %s", path)
		}
	} else {
		err = app.UnmountWorkspace(ctx, env, id, name)
		if err == nil {
			env.Console.WriteLine("Unmounted %s", id)
		}
	}
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitFailure
	}
	return cli.ExitOK
}
