package main

import (
	"asb/internal/app"
	"asb/internal/cli"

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
		id, err := resolveExistingID(env, idOf(args))
		if err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitFailure
		}
		name := flagString(cmd, "workspace")
		if cmd.Flags().Changed("workspace") && name == "" {
			env.Console.WriteError("a workspace name is required with -w")
			return cli.ExitUsage
		}
		if verb == "mount" {
			var path string
			path, err = app.MountWorkspace(cmd.Context(), env, id, name, flagString(cmd, "path"))
			if err == nil {
				env.Console.WriteLine("Mounted %s", path)
			}
		} else {
			err = app.UnmountWorkspace(cmd.Context(), env, id, name)
			if err == nil {
				env.Console.WriteLine("Unmounted %s", id)
			}
		}
		if err != nil {
			env.Console.WriteError("%v", err)
			return cli.ExitFailure
		}
		return cli.ExitOK
	})
	return c
}
