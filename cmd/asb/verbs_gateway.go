// Verbs: gateway shell/ssh/diag/logs (same TTY hand-off shape as shell).
package main

import (
	"fmt"
	"os"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/state"

	"github.com/spf13/cobra"
)

// ---- asb gateway logs (ssh.exe streaming, colour-coded) ----

// gatewayState loads the sandbox state and returns the gateway VM name.
func gatewayState(id string) (*state.State, error) {
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		return nil, fmt.Errorf("no state for sandbox '%s'", id)
	}
	if st.VMS == nil {
		return nil, fmt.Errorf("sandbox '%s' has no VM record", id)
	}
	return st, nil
}

// verbGatewayShell: interactive login shell on the GATEWAY VM (same TTY
// hand-off shape as `asb shell`; the gateway's agent user owns squid/dnsmasq
// diagnostics via sudo).
func verbGatewayShell(cmd *cobra.Command, args []string) int {
	c := env.Console
	id, err := cli.ResolveID(idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	st, err := gatewayState(id)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	keyPath := keyPathOf(env)
	var target string
	err = c.Task(fmt.Sprintf("Connecting to gateway '%s'", id), func(t *cli.TaskHandle) error {
		var err error
		target, err = app.VMSSHTarget(env, st.VMS.Gateway.Name, st.VMS.Gateway.IP)
		return err
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	return runSSHInteractiveTarget(keyPath, target, "exec bash -l")
}

// verbGatewaySSH prints the gateway ssh one-liner (the direct-connection
// escape hatch for terminals that want their own ssh).
func verbGatewaySSH(cmd *cobra.Command, args []string) int {
	c := env.Console
	id, err := cli.ResolveID(idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	st, err := gatewayState(id)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// IP-first one-liner (the mgmt IP is the reliable dial target); a
	// resolution miss renders the DNS-name fallback instead of failing.
	dialHost := app.SSHDialHost(env, st.VMS.Gateway.Name)
	fmt.Fprintln(c.Out, guest.SSHOneLiner(dialHost, keyPathOf(env)))
	return cli.ExitOK
}

// gatewayDiagTimeoutSecs bounds the gateway diag bundle exec.
// GuestAdapter.ExecCaptured takes SECONDS (it multiplies by time.Second
// internally); a nanosecond-literal value would be read as
// int64-ns and produce a ~380-year timeout — an effectively unbounded hang.
const gatewayDiagTimeoutSecs = 120

// verbGatewayDiag runs the readiness diagnostic bundle on the gateway and
// prints the full output (same script the readiness failure path logs).
func verbGatewayDiag(cmd *cobra.Command, args []string) int {
	c := env.Console
	id, err := cli.ResolveID(idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	st, err := gatewayState(id)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	g := &app.GuestAdapter{VMName: st.VMS.Gateway.Name, Key: loadKey(env), ResolveIP: env.ResolveVMIPSnapshot(st.VMS.Gateway.Name)}
	var out, errOut string
	var exit int
	err = c.Task(fmt.Sprintf("Running gateway diagnostics '%s'", id), func(t *cli.TaskHandle) error {
		var err error
		exit, out, errOut, err = g.ExecCaptured(ctxOf(), guest.RootBashScriptInvocation("readiness-diag", gateway.ReadinessDiagScript()), gatewayDiagTimeoutSecs) // seconds (ExecCaptured multiplies by time.Second)
		return err
	})
	fmt.Fprint(c.Out, out)
	if errOut != "" {
		fmt.Fprint(os.Stderr, errOut)
	}
	if err != nil {
		c.WriteError("diag exec: %v", err)
		return cli.ExitFailure
	}
	if exit != 0 {
		c.WriteError("diag exit %d", exit)
		return cli.ExitFailure
	}
	return cli.ExitOK
}

func verbGatewayLogs(cmd *cobra.Command, args []string) int {
	c := env.Console
	id, err := cli.ResolveID(idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		c.WriteError("no state for sandbox '%s'", id)
		return cli.ExitFailure
	}
	if st.VMS == nil {
		c.WriteError("sandbox '%s' has no VM record", id)
		return cli.ExitFailure
	}
	g := &app.GuestAdapter{VMName: st.VMS.Gateway.Name, Key: loadKey(env), ResolveIP: env.ResolveVMIPSnapshot(st.VMS.Gateway.Name)}
	color := !c.NoColor
	// the task covers the CONNECT only — the stream itself is unbounded
	// (tail -F until Ctrl-C) and must not own the spinner.
	err = c.Task(fmt.Sprintf("Connecting to gateway logs '%s'", id), func(t *cli.TaskHandle) error {
		return g.Reach(ctxOf())
	})
	if err != nil {
		c.WriteError("gateway unreachable: %v", err)
		return cli.ExitFailure
	}
	_, err = g.Stream(ctxOf(),
		"sudo tail -F -n 100 /var/log/squid/access.log",
		func(line string) {
			fmt.Fprintln(os.Stdout, app.ColorAccessLine(line, color))
		})
	if err != nil {
		c.WriteError("log stream: %v", err)
		return cli.ExitFailure
	}
	return cli.ExitOK
}
