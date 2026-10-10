// Verbs: ssh/code/shell/exec (§15), gateway logs, secret (§14),
// mount/unmount (§16).
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/secrets"
	"asb/internal/smbmount"
	"asb/internal/state"

	"github.com/spf13/cobra"
)

// ---- asb ssh / code / shell / exec (§15) ----

func verbSSH(cmd *cobra.Command, args []string) int {
	return verbInteractive(cmd, "ssh", args)
}

func verbCode(cmd *cobra.Command, args []string) int {
	return verbInteractive(cmd, "code", args)
}

func verbShell(cmd *cobra.Command, args []string) int {
	return verbInteractive(cmd, "shell", args)
}

func verbExec(cmd *cobra.Command, args []string) int {
	return verbInteractive(cmd, "exec", args)
}

func verbInteractive(cmd *cobra.Command, verb string, args []string) int {
	c := env.Console
	wsName, _ := cmd.Flags().GetString("workspace")
	if wsName == "" {
		wsName = "default"
	}
	// dash-aware id extraction: post-`--` args are forwarded command args
	// (§15 exec), NEVER the sandbox id (F-21) — `asb exec -- ls` infers the
	// id from the cwd basename.
	idArg, fwd := idAndForwarded(args, cmd.Flags().ArgsLenAtDash())
	id, err := resolveExistingID(env, idArg)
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
		c.WriteError("sandbox '%s' has no VM record — recreate with 'asb new'", id)
		return cli.ExitFailure
	}
	ws := st.WorkspaceByName(wsName)
	if ws == nil {
		c.WriteError("workspace '%s' does not exist; run 'asb workspace new %s -w %s --agent <agent>' first", wsName, id, wsName)
		return cli.ExitFailure
	}
	keyPath := keyPathOf(env)
	alias := "asb-" + st.VMS.Sandbox.Name
	switch verb {
	case "ssh":
		block := guest.RenderSSHBlock(alias, st.VMS.Sandbox.Name, keyPath)
		if write, _ := cmd.Flags().GetBool("write"); write {
			cfgPath := sshConfigPath()
			if err := guest.UpsertSSHBlock(cfgPath, block); err != nil {
				c.WriteError("%v", err)
				return cli.ExitFailure
			}
			c.Success("ssh config block written to %s", cfgPath)
			return cli.ExitOK
		}
		fmt.Fprintln(c.Out, block)
		fmt.Fprintln(c.Out, guest.SSHOneLiner(keyPath, st.VMS.Sandbox.Name))
		return cli.ExitOK
	case "code":
		// ensure ssh block → launch code --remote ssh-remote+<alias> (§15)
		if err := guest.UpsertSSHBlock(sshConfigPath(), guest.RenderSSHBlock(alias, st.VMS.Sandbox.Name, keyPath)); err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		if _, err := os.Stat(codePath()); err != nil {
			c.WriteError("the VS Code CLI ('code') was not found on PATH")
			return cli.ExitFailure
		}
		c.Success("opening VS Code → ssh-remote+%s (%s)", alias, ws.InVmPath)
		return runTTY("code", "--remote", "ssh-remote+"+alias, ws.InVmPath)
	case "shell":
		// ssh -t <target> direct login shell as agent (§15; no fallback).
		// Seedless clones keep the template hostname — the .mshome.net DNS
		// name does not register (§04); dial the KVP-reported mgmt IP.
		// CLAUDE_USER_DIR exports the agent-home so config-relative refs
		// (${CLAUDE_USER_DIR:-...} in settings) resolve inside the shell too.
		inner := fmt.Sprintf("export CLAUDE_USER_DIR=%s && cd %s && exec bash -l",
			guest.POSIXSingleQuote(ws.AgentHomePath()), guest.POSIXSingleQuote(ws.InVmPath))
		var target string
		err := c.Task(fmt.Sprintf("Connecting to sandbox '%s'", id), func(t *cli.TaskHandle) error {
			var err error
			target, err = app.VMSSHTarget(env, st.VMS.Sandbox.Name, st.VMS.Sandbox.IP)
			return err
		})
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		return runSSHInteractiveTarget(keyPath, target, inner)
	case "exec":
		// captured exec as agent (shape 2); the command rides AFTER a literal
		// `--` — `asb exec <id>` alone is a usage error (§15: exit 2)
		if len(fwd) == 0 {
			c.WriteError("asb exec requires a command after '--'")
			return cli.ExitUsage
		}
		var exit int
		var stdout, stderr string
		err := c.Task(fmt.Sprintf("Running on sandbox '%s'", id), func(t *cli.TaskHandle) error {
			g := &app.GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadKey(env), ResolveIP: env.ResolveVMIPSnapshot(st.VMS.Sandbox.Name)}
			inner := fmt.Sprintf("cd %s && %s", guest.POSIXSingleQuote(ws.InVmPath), renderExecCommand(fwd))
			var err error
			exit, stdout, stderr, err = g.ExecCaptured(ctxOf(), guest.DirectAgentArgs(inner), 0)
			return err
		})
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		fmt.Fprint(os.Stdout, stdout)
		fmt.Fprint(os.Stderr, stderr)
		return exit
	}
	c.WriteError("unreachable verb %q", verb)
	return cli.ExitFailure
}

func sshConfigPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".ssh", "config")
}

func codePath() string {
	return filepath.Join("C:", "Program Files", "Microsoft VS Code", "bin", "code.cmd")
}

// runSSHInteractive launches ssh.exe with a forced PTY (§09: ssh.exe
// subprocess for interactive TTY only; exit code propagated). The dial target
// rides verbatim (the caller resolves the mgmt IP; the .mshome.net DNS name
// does not register for seedless clones — §04).
func runSSHInteractive(keyPath, vmName, inner string) int {
	return runSSHInteractiveTarget(keyPath, vmName+".mshome.net", inner)
}

// sshInteractiveOpts is the ssh.exe option set for TTY hand-offs (run/shell/
// gateway shell). Single source of truth so the spawn sites stay in
// lockstep. LogLevel=ERROR suppresses ssh's WARNING-level chatter ("Warning:
// Permanently added … to the list of known hosts") — that warning fires on
// EVERY interactive verb because the CLI dials bare IPs with a CLI-managed
// key and a NUL known-hosts file; real errors (connection refused, auth
// failure) are ERROR level and still print.
func sshInteractiveOpts() []string {
	return []string{
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=NUL",
		"-o", "LogLevel=ERROR",
		"-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=6",
	}
}

func runSSHInteractiveTarget(keyPath, target, inner string) int {
	ssh := findSSH()
	// ServerAlive 30s×6 keeps the mgmt-NIC stateful ACL entry alive (§05
	// IdleSessionTimeout 3600) so an idle shell/run session never freezes,
	// and detects a dead VM within ~3 min.
	args := append([]string{"-t", "-i", keyPath}, app.SSHInteractiveOpts()...)
	cmd := execCmd(ssh, append(args, "agent@"+target, "bash -lc "+guest.POSIXSingleQuote(inner))...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(interface{ ExitCode() int }); ok {
			return ee.ExitCode()
		}
		return cli.ExitFailure
	}
	return cli.ExitOK
}

// runTTY launches a host-side TTY program with stdio inherited.
func runTTY(name string, args ...string) int {
	cmd := execCmd(name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(interface{ ExitCode() int }); ok {
			return ee.ExitCode()
		}
		return cli.ExitFailure
	}
	return cli.ExitOK
}

// findSSH / execCmd / jsonOut helpers (ssh.exe locator per §09).
func findSSH() string { return app.FindSSH() }

func execCmd(name string, args ...string) *exec.Cmd { return exec.Command(name, args...) }

func jsonOut(v any) string {
	raw, _ := json.MarshalIndent(v, "", "  ")
	return string(raw)
}

// driveTaken reports whether a drive letter is in use (WMI-free check via
// GetDriveType on candidate letters).
func driveTaken(letter string) bool {
	// '\\?\X:' query via Windows; a simple heuristic: path exists check
	_, err := os.Stat(letter + string(os.PathSeparator))
	return err == nil
}

// flagString is a nil-tolerant flag read (some verbs share readers).
func flagString(cmd *cobra.Command, name string) string {
	v, _ := cmd.Flags().GetString(name)
	return v
}

// ---- asb gateway logs (§15; ssh.exe streaming, colour-coded) ----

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

// verbGatewayShell: interactive login shell on the GATEWAY VM (§15 same TTY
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
	target, err := app.VMSSHTarget(env, st.VMS.Gateway.Name, st.VMS.Gateway.IP)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	fmt.Fprintln(c.Out, guest.SSHOneLiner(keyPathOf(env), target))
	return cli.ExitOK
}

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
		exit, out, errOut, err = g.ExecCaptured(ctxOf(), guest.RootBashScriptInvocation("readiness-diag", gateway.ReadinessDiagScript()), 120_000_000_000) // 120s (int64-ns timeout alias, §guest-channel)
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

// ---- asb secret (§14) ----

func verbSecretAdd(cmd *cobra.Command, args []string) int {
	c := env.Console
	store := secrets.NewStore(env.StateRoot)
	f := cmd.Flags()
	if len(args) == 0 || (args[0] != "claude" && args[0] != "gh" && len(args) < 2) {
		// generic form needs <scope> <name>; presets need only the preset name
		c.WriteError("usage: asb secret add claude|gh | add <scope> <name> --host <h> [--port <n>] [--header <h>] [--scheme <s>] [--username <u>] | add <scope> <name> --service <name>")
		return cli.ExitUsage
	}
	// presets: global scope only (§14)
	switch args[0] {
	case "claude", "gh":
		value, err := readSecretValue()
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitUsage
		}
		var logical string
		var bindings []state.BindingRecord
		if args[0] == "claude" {
			logical, bindings = secrets.PresetClaude()
		} else {
			logical, bindings = secrets.PresetGH()
		}
		if err := store.Set(secrets.GlobalScope, logical, secrets.NewSecret(value), bindings); err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		c.Success("secret '%s' stored (applies to every sandbox on next run/new)", logical)
		return cli.ExitOK
	}
	// generic form
	scope := args[0]
	logical := args[1]
	host, _ := f.GetString("host")
	svcName, _ := f.GetString("service")
	if host == "" && svcName == "" {
		c.WriteError("--host or --service is required (or use the claude/gh presets)")
		return cli.ExitUsage
	}
	port, _ := f.GetInt("port")
	if svcName != "" {
		// §14: resolve the profile-declared service → host.agent-sbx.internal:<port>.
		// The scope IS the sandbox id; its profile's ports.json owns the port.
		if port == 0 {
			st, err := state.NewStore(env.SandboxDir(scope)).Load()
			if err != nil {
				c.WriteError("cannot resolve --service: no state for sandbox '%s': %v", scope, err)
				return cli.ExitFailure
			}
			profile, err := config.Load(env.StateRoot, st.Config.ProfileName)
			if err != nil {
				c.WriteError("cannot resolve --service: %v", err)
				return cli.ExitFailure
			}
			for _, s := range profile.HostServices {
				if s.Name == svcName {
					port = s.Port
					break
				}
			}
			if port == 0 {
				c.WriteError("service '%s' not declared in profile '%s' hostServices", svcName, st.Config.ProfileName)
				return cli.ExitUsage
			}
		}
		host = gateway.HostServicesHostname
	}
	if host == "" {
		c.WriteError("--host is required (or use the claude/gh presets)")
		return cli.ExitUsage
	}
	// host:port in --host splits into pattern+port (§14: `--host <h>` where h
	// may carry the port). Without the split the pattern rides verbatim into
	// the Squid dstdomain — which matches HOSTNAMES only — and the binding
	// silently never fires (e2e-verified 2026-10-07).
	if port == 0 {
		if i := strings.LastIndexByte(host, ':'); i >= 0 {
			if p, err := strconv.Atoi(host[i+1:]); err == nil && p >= 1 && p <= 65535 {
				port = p
				host = host[:i]
			}
		}
	}
	header, _ := f.GetString("header")
	if header == "" {
		header = "Authorization"
	}
	scheme, _ := f.GetString("scheme")
	if scheme == "" {
		scheme = "bearer"
	}
	username, _ := f.GetString("username")
	binding := state.BindingRecord{
		LogicalName: logical, HeaderName: header,
		TargetHostPattern: host, TargetPort: port, Scheme: scheme,
		BasicUsername: username,
	}
	value, err := readSecretValue()
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	if err := store.Set(scope, logical, secrets.NewSecret(value), []state.BindingRecord{binding}); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("secret '%s' stored in scope '%s' (takes effect on next run/new)", logical, scope)
	return cli.ExitOK
}

// ---- asb secret list / remove ----

func verbSecretList(cmd *cobra.Command, args []string) int {
	c := env.Console
	store := secrets.NewStore(env.StateRoot)
	scope := scopeOf(args)
	bindings, err := store.List(scope)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		type jsonBinding struct {
			TargetHostPattern string `json:"targetHostPattern"`
			HeaderName        string `json:"headerName"`
			Scheme            string `json:"scheme"`
			BasicUsername     string `json:"basicUsername,omitempty"`
		}
		type jsonSecret struct {
			LogicalName string        `json:"logicalName"`
			Bindings    []jsonBinding `json:"bindings"`
		}
		out := map[string]any{"scope": scope, "secrets": []jsonSecret{}}
		// pointers SLICE: build the full list first, then store the deref'd
		// values — appending *js before Bindings is filled produced
		// `bindings: null` for every secret (bug #14, found by the e2e
		// secrets suite's §23 binding-metadata assertion).
		order := []*jsonSecret{}
		seen := map[string]*jsonSecret{}
		for _, b := range bindings {
			js, ok := seen[b.LogicalName]
			if !ok {
				js = &jsonSecret{LogicalName: b.LogicalName}
				seen[b.LogicalName] = js
				order = append(order, js)
			}
			js.Bindings = append(js.Bindings, jsonBinding{
				TargetHostPattern: b.TargetHostPattern, HeaderName: b.HeaderName,
				Scheme: b.Scheme, BasicUsername: b.BasicUsername,
			})
		}
		secretList := make([]jsonSecret, 0, len(order))
		for _, js := range order {
			secretList = append(secretList, *js)
		}
		out["secrets"] = secretList
		fmt.Fprintln(c.Out, jsonOut(out))
		return cli.ExitOK
	}
	byLogical := map[string][]state.BindingRecord{}
	for _, b := range bindings {
		byLogical[b.LogicalName] = append(byLogical[b.LogicalName], b)
	}
	if len(byLogical) == 0 {
		c.WriteLine("no secrets in scope '%s' (add with 'asb secret add <scope> <name> ...')", scopeToken(scope))
		return cli.ExitOK
	}
	for name, bs := range byLogical {
		c.WriteLine("%s (%d bindings)", name, len(bs))
		for _, b := range bs {
			c.WriteLine("  %s → %s [%s]", b.HeaderName, b.TargetHostPattern, b.Scheme)
		}
	}
	return cli.ExitOK
}

func verbSecretRemove(cmd *cobra.Command, args []string) int {
	c := env.Console
	store := secrets.NewStore(env.StateRoot)
	scope, name := args[0], args[1]
	if err := store.Remove(scopeToken(scope), name); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("secret '%s' removed from %s", name, scope)
	return cli.ExitOK
}

// scopeOf: the first positional names the scope unless it is a preset name
// (§14 global scope default).
func scopeOf(args []string) string {
	if len(args) > 0 && args[0] != "global" && args[0] != "claude" && args[0] != "gh" {
		return args[0]
	}
	return secrets.GlobalScope
}

func scopeToken(s string) string {
	if s == "global" {
		return secrets.GlobalScope
	}
	return s
}

// readSecretValue reads the value from stdin (never argv; §14 UX).
func readSecretValue() (string, error) {
	fi, err := os.Stdin.Stat()
	if err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
		// hidden prompt fallback via stdlib (term.ReadPassword without x/term)
		fmt.Fprint(os.Stderr, "secret value: ")
		reader := bufio.NewReader(os.Stdin)
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(raw), "\r\n"), nil
}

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
	if verb == "unmount" && drive == "" {
		// §16: unmount without --drive resolves the currently-mapped letter
		// from the UNC via Get-SmbMapping (embedded resolve-local-path.ps1);
		// nothing mapped → idempotent no-op (still stops smbd guest-side).
		unc := fmt.Sprintf("\\\\%s.mshome.net\\data", st.VMS.Sandbox.Name)
		drive = app.ResolveMappedDrive(unc)
	}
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
