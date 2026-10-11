// Verbs: asb mount / unmount (§16) - wired via internal/smbmount.
package main

import (
	"fmt"
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/guest"
	"asb/internal/smbmount"
	"asb/internal/state"

	"github.com/spf13/cobra"
)

// ---- asb mount / unmount (§16) — wired via internal/smbmount ----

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
	// §16 (2026-10-10): unmount without --drive needs NO letter resolution
	// here - the flow sweeps BOTH UNC forms (name + IP) via MPR enumeration
	// and disconnects every mapping it finds (the old Get-SmbMapping name-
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

// renderExecCommand composes the forwarded `asb exec -- <command…>` argv into
// the single bash -lc command line the shape-2 guest contract requires. Each
// element is POSIX-single-quoted so the user's argv boundaries survive the
// join (F-36-adjacent: a bare space-join collapsed `sh -c 'a; b'` payloads
// into bare words - pipes, quoting and `\n` never reached the guest).
func renderExecCommand(fwd []string) string {
	// One forwarded element = a whole command LINE (legacy contract: the
	// guest shell parses it - `asb exec -- sh -c '...'`, pipes, ;, \n all
	// work). Multiple elements = argv words (F: the bare space-join destroyed
	// argv boundaries) - POSIX-quote each so the user's shell-provided
	// boundaries survive the shape-2 join.
	if len(fwd) == 1 {
		return fwd[0]
	}
	quoted := make([]string, len(fwd))
	for i, a := range fwd {
		quoted[i] = guest.POSIXSingleQuote(a)
	}
	return strings.Join(quoted, " ")
}
