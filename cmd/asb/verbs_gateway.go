// Verbs: gateway shell/ssh/diag/logs (same TTY hand-off shape as shell).
package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/contract"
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
	return handleGatewayShellCommand(contract.GatewayShellCommand{ID: idOf(args)})
}

func handleGatewayShellCommand(req contract.GatewayShellCommand) int {
	if jsonMode() {
		return launchSandboxTerminal([]string{"gateway", "shell"}, req.ID)
	}
	c := env.Console
	id, err := cli.ResolveID(req.ID)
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
	return handleGatewaySSHRequest(contract.GatewaySSHRequest{ID: idOf(args)})
}

func handleGatewaySSHRequest(req contract.GatewaySSHRequest) int {
	c := env.Console
	id, err := cli.ResolveID(req.ID)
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
	view := contract.SSHResponse{Command: guest.SSHOneLiner(dialHost, keyPathOf(env))}
	if jsonMode() {
		respond(view)
	} else {
		fmt.Fprintln(c.Out, view.Command)
	}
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
	return handleGatewayDiagnosticsRequest(contract.GatewayDiagnosticsRequest{ID: idOf(args)})
}

func handleGatewayDiagnosticsRequest(req contract.GatewayDiagnosticsRequest) int {
	c := env.Console
	id, err := cli.ResolveID(req.ID)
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
	if !jsonMode() {
		fmt.Fprint(c.Out, out)
	}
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
	if jsonMode() {
		respond(contract.DiagnosticsResponse{Output: out + errOut})
	}
	return cli.ExitOK
}

func verbGatewayLogs(cmd *cobra.Command, args []string) int {
	return handleGatewayLogsRequest(contract.GatewayLogsRequest{ID: idOf(args)})
}

func handleGatewayLogsRequest(req contract.GatewayLogsRequest) int {
	c := env.Console
	id, err := cli.ResolveID(req.ID)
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
	// the task covers the CONNECT only — the stream itself is unbounded
	// (tail -F until Ctrl-C) and must not own the spinner.
	err = c.Task(fmt.Sprintf("Connecting to gateway logs '%s'", id), func(t *cli.TaskHandle) error {
		return g.Reach(ctxOf())
	})
	if err != nil {
		c.WriteError("gateway unreachable: %v", err)
		return cli.ExitFailure
	}
	return streamGatewayLogs(g.Stream)
}

func streamGatewayLogs(stream func(context.Context, string, func(string)) (int, error)) int {
	c := env.Console
	status, err := stream(ctxOf(),
		"sudo tail -F -n 100 /var/log/squid/access.log",
		func(line string) {
			if jsonMode() {
				respond(accessRecord(line))
			} else {
				fmt.Fprintln(os.Stdout, app.ColorAccessLine(line, !c.NoColor))
			}
		})
	if err != nil {
		c.WriteError("log stream: %v", err)
		return cli.ExitFailure
	}
	if status != 0 {
		c.WriteError("log stream: remote tail exited with status %d", status)
		return cli.ExitFailure
	}
	return cli.ExitOK
}

// accessRecord decodes the gateway Squid format at its source. Unrecognised
// lines remain copyable notes without invented traffic fields.
func accessRecord(line string) contract.GatewayLogResponse {
	entry := contract.GatewayLogResponse{Line: line}
	f := strings.Fields(line)
	if len(f) < 6 {
		return entry
	}
	ts, err := strconv.ParseFloat(f[0], 64)
	if err != nil || math.IsNaN(ts) || math.IsInf(ts, 0) {
		return entry
	}
	verdict, status, ok := strings.Cut(f[2], "/")
	if !ok {
		return entry
	}
	code, _ := strconv.Atoi(status)
	entry.Traffic = &contract.Traffic{
		Timestamp: ts, Client: f[1], Result: f[2], Bytes: f[3], Method: f[4], Destination: f[5],
		Denied:  verdict == "TCP_DENIED" || verdict == "NONE_NONE" && code >= 400 && code < 600,
		Success: code >= 200 && code < 400,
	}
	return entry
}
