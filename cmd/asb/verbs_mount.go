//go:build !darwin

// Verbs: asb mount / unmount - wired via internal/smbmount.
package main

import (
	"fmt"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/smbmount"
	"asb/internal/state"

	"github.com/spf13/cobra"
)

// ---- asb mount / unmount — wired via internal/smbmount ----

func verbMount(cmd *cobra.Command, verb string, args []string) int {
	c := env.Console
	id, err := resolveExistingID(env, idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if st.VMS == nil {
		c.WriteError("sandbox '%s' has no VM record", id)
		return cli.ExitFailure
	}
	drive := smbmount.NormalizeDrive(flagString(cmd, "drive"))
	// unmount without --drive needs NO letter resolution
	// here - the flow sweeps BOTH UNC forms (name + IP) via MPR enumeration
	// and disconnects every mapping it finds (a Get-SmbMapping name-
	// keyed lookup missed IP-formed mappings entirely, leaving ghosted
	// Explorer entries behind).
	if verb == "mount" {
		if drive == "" {
			drive = smbmount.HighestFreeDrive(driveTaken)
		}
		var mounted bool
		err := c.Task(fmt.Sprintf("Mounting sandbox '%s'", id), func(t *cli.TaskHandle) error {
			if err := app.MountSandbox(ctxOf(), env, st, drive); err != nil {
				return err
			}
			mounted = true
			return nil
		})
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		_ = mounted
		c.WriteLine("heavy IO guidance: builds/npm installs are faster in-VM ('asb code' / 'asb shell'); 'asb mount' is for host-editor/browse.")
		return cli.ExitOK
	}
	var unmapped bool
	err = c.Task(fmt.Sprintf("Unmounting sandbox '%s'", id), func(t *cli.TaskHandle) error {
		if err := app.UnmountSandbox(ctxOf(), env, st, drive); err != nil {
			return err
		}
		unmapped = true
		return nil
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	_ = unmapped
	return cli.ExitOK
}

func newMountCmd(verb string) *cobra.Command {
	c := &cobra.Command{
		Use:   verb + " [<id>]",
		Short: "SMB-map the sandbox /data share to a host drive letter",
		Args:  cobra.MaximumNArgs(1),
	}
	if verb == "mount" {
		c.Short = "SMB-map the sandbox /data share to a host drive letter"
	} else {
		c.Short = "unmap the sandbox /data share (resolves the mapped letter when omitted)"
	}
	c.Flags().String("drive", "", "drive letter (e.g. Z:) — mount: pick the highest free letter when omitted")
	c.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
		return verbMount(cmd, verb, args)
	})
	return c
}
