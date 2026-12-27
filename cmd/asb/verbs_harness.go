// Verb: harness — global harness install/start + foreground ssh tunnel.
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/contract"
	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"

	"github.com/spf13/cobra"
)

// ---- asb harness ----

// verbHarness loads a global harness (positional 1 = harness name,
// positional 2 = sandbox id with the cwd-basename default): LoadHarness
// starts the VM pair, installs/seeds/starts the service, and returns the
// tokenized launch URL; the verb then holds a foreground ssh local forward
// to it.
func verbHarness(cmd *cobra.Command, args []string) int {
	c := env.Console
	// The harness name is REQUIRED — a bare `asb harness` shows help + the
	// usage exit (args[0] is NOT the sandbox id).
	if len(args) == 0 {
		_ = cmd.Help()
		return cli.ExitUsage
	}
	harness := args[0]
	ctx := ctxOf()
	desktop := flagBoolOf(cmd, "desktop") || jsonMode()
	if desktop {
		session, cancel := harnessContext(ctx, cmd.InOrStdin())
		defer cancel()
		ctx = session
		// Only connection details go to stdout, never the mirrored console log.
		output := c.Out
		c.Out = c.Err
		defer func() { c.Out = output }()
	}
	opts := harnessOptionsFrom(flagBoolOf(cmd, "force-harness-install"), flagBoolOf(cmd, "reseed"))
	opts.Desktop = desktop
	opts.BundlePath, _ = cmd.Flags().GetString("bundle")
	opts.Rollback = flagBoolOf(cmd, "rollback")
	return handleHarnessCommand(ctx, contract.HarnessCommand{
		Sandbox: contract.Sandbox{ID: idOf(args[1:])}, Harness: harness}, opts, flagBoolOf(cmd, "no-tunnel"))
}

func handleHarnessCommand(ctx context.Context, req contract.HarnessCommand, opts app.LoadOptions, noTunnel bool) int {
	c := env.Console
	harness, desktop := req.Harness, opts.Desktop
	// Early validation: an unknown/invalid harness fails BEFORE any VM
	// work — the error already names the available set.
	manifest, _, err := harnesses.Load(env.StateRoot, harness)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if manifest.Tailnet != nil {
		if req.ID != "" || desktop || opts.BundlePath != "" || opts.Rollback || opts.Reseed || opts.ForceInstall || noTunnel {
			c.WriteError("use asb harness %s in the foreground without a sandbox id or install options", harness)
			return cli.ExitUsage
		}
		return launchTailnet(ctx, manifest)
	}
	// The managed daemon release and its bundle verifier require Linux x64.
	if app.GuestArch() == "arm64" && (manifest.Release != nil || manifest.Name == "orchestrator" && opts.BundlePath != "") {
		c.WriteError("the Orchestrator daemon release requires a Linux amd64 guest")
		return cli.ExitUsage
	}
	if err := app.ValidateHarnessBundleOptions(manifest, opts); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	if err := env.EnsureHostKeyWired(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// The tunnel dials the sandbox VM by name — the record must carry it.
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if st.VMS == nil {
		c.WriteError("sandbox '%s' has no VM record — recreate with 'asb new'", id)
		return cli.ExitFailure
	}
	flow := &app.RunFlow{Env: env, Hyperv: env.VMRuntime(), Console: env.Console}
	// The task TUI (same UX as `asb run`): spinner + live phase lines —
	// the flow's [preflight]/[gateway]/[sandbox]/[harness] steps render
	// inside the active task view (--debug / non-TTY degrade to plain
	// lines via Task's own fallback).
	var res app.LoadResult
	err = env.Console.Task(fmt.Sprintf("Preparing harness '%s'", harness), func(t *cli.TaskHandle) error {
		var taskErr error
		res, taskErr = flow.LoadHarness(ctx, id, harness, opts)
		return taskErr
	})
	if err != nil {
		if elev, ok := err.(*app.ElevationRequired); ok {
			c.WriteError("%s", elev.Remediation)
			return cli.ExitNotElevated
		}
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// Dial target AFTER the flow (it just started the pair): the same
	// resolver the shell/run hand-offs use, one snapshot spawn.
	target, err := app.VMSSHTarget(env, st.VMS.Sandbox.Name, st.VMS.Sandbox.IP)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// The tokenized URL rides RAW stdout only — console writes mirror into
	// the per-invocation log, and the token must never land there.
	if desktop {
		var out io.Writer = os.Stdout
		if jsonMode() {
			out = c.JSON.Writer
		}
		if err := desktopHarness(ctx, res, target, keyPathOf(env), out); err != nil && ctx.Err() == nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		if jsonMode() {
			c.JSON.Sent = true
		}
		return cli.ExitOK
	}
	fmt.Fprint(os.Stdout, harnessResultText(res, id))
	if noTunnel {
		fmt.Fprintf(os.Stdout, "\nTunnel yourself:\n\n  %s\n",
			sshForwardOneLiner(res.HostPort, res.GuestPort, keyPathOf(env), target))
		return cli.ExitOK
	}
	return runSSHForward(res.HostPort, res.GuestPort, keyPathOf(env), target)
}

// harnessOptionsFrom maps the harness flags onto the flow's LoadOptions
// (pure — the flag wiring is testable without a VM).
func harnessOptionsFrom(forceInstall, reseed bool) app.LoadOptions {
	return app.LoadOptions{ForceInstall: forceInstall, Reseed: reseed}
}

// flagBoolOf is a nil-tolerant bool flag read (the flagString shape).
func flagBoolOf(cmd *cobra.Command, name string) bool {
	v, _ := cmd.Flags().GetBool(name)
	return v
}

// harnessResultText renders the stdout launch banner: the tokenized URL (or
// the address + pairing credential for a desktop-client harness), the
// tunnel note, and a copy-pasteable reopen hint (it names the RESOLVED id,
// so it works from any directory). The credential rides stdout only.
func harnessResultText(res app.LoadResult, id string) string {
	if res.Credential != "" {
		return fmt.Sprintf("%s is up. Connect:\n\n  Address: %s\n  Pairing code: %s\n\nCtrl-C closes the tunnel — the harness keeps running in the sandbox.\nReopen later with: asb harness %s %s\n",
			res.Harness, res.URL, res.Credential, res.Harness, id)
	}
	return fmt.Sprintf("%s is up. Open:\n\n  %s\n\nCtrl-C closes the tunnel — the harness keeps running in the sandbox.\nReopen later with: asb harness %s %s\n",
		res.Harness, res.URL, res.Harness, id)
}

// sshForwardOneLiner renders the manual-tunnel command for --no-tunnel
// (PowerShell- and POSIX-safe: the key path rides double-quoted; the
// option set rides verbatim from app.SSHInteractiveOpts).
func sshForwardOneLiner(hostPort, guestPort int, keyPath, target string) string {
	opts := strings.Join(app.SSHInteractiveOpts(), " ")
	return fmt.Sprintf(`ssh -N -L %d:127.0.0.1:%d -i "%s" %s %s`,
		hostPort, guestPort, keyPath, opts, strings.Join(guest.SSHDestination(target), " "))
}

// runSSHForward holds the foreground local forward (the LaunchAgentTTY
// spawn shape: the CLI-managed key + SSHInteractiveOpts, stdio inherited).
// Ctrl-C closes the tunnel — the harness keeps running in the guest — and
// ssh's exit code propagates.
func runSSHForward(hostPort, guestPort int, keyPath, target string) int {
	args := []string{"-N", "-L", fmt.Sprintf("%d:127.0.0.1:%d", hostPort, guestPort),
		"-i", keyPath}
	args = append(args, app.SSHInteractiveOpts()...)
	args = append(args, guest.SSHDestination(target)...)
	cmd := exec.Command(findSSH(), args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return cli.ExitFailure
	}
	return cli.ExitOK
}

func newUpdateCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "update [<id>]", Short: "inspect or upgrade sandbox software without opening a workspace",
		Example: `  asb update dev --check
  asb update dev --agent codex
  asb update dev --harness dsh
  asb update dev --all`, Args: cobra.MaximumNArgs(1), RunE: runVerb(verbUpdate)}
	cmd.Flags().Bool("json", false, "return software plans and per-tool results as JSON")
	cmd.Flags().String("confirm-plan", "", "apply the exact plan reviewed with --check --json (requires --all --json)")
	cmd.Flags().Bool("check", false, "preview versions and activity without switching software (start the sandbox first for CLI probes)")
	cmd.Flags().String("harness", "", "managed harness to check or update")
	cmd.Flags().String("agent", "", "agent definition or global CLI name to check or update")
	cmd.Flags().Bool("all", false, "confirm and apply updates to installed profile, workspace and harness tools")
	cmd.Flags().Bool("adopt", false, "take ownership of a verified legacy npm link for one selected tool")
	cmd.MarkFlagsMutuallyExclusive("agent", "harness", "all")
	cmd.MarkFlagsMutuallyExclusive("adopt", "all")
	cmd.Flags().Bool("resume", false, "retry the exact interrupted deployment with its retained backup")
	cmd.MarkFlagsMutuallyExclusive("resume", "check")
	return cmd
}

func verbUpdate(cmd *cobra.Command, args []string) int {
	c := env.Console
	name, _ := cmd.Flags().GetString("harness")
	check := flagBoolOf(cmd, "check")
	agent, _ := cmd.Flags().GetString("agent")
	all := flagBoolOf(cmd, "all")
	asJSON := flagBoolOf(cmd, "json")
	approval, _ := cmd.Flags().GetString("confirm-plan")
	if asJSON || cmd.Flags().Changed("confirm-plan") {
		preview := check && !all && !cmd.Flags().Changed("confirm-plan")
		apply := all && !check && approval != ""
		if !asJSON || (!preview && !apply) || flagBoolOf(cmd, "resume") {
			c.WriteError("use --check --json to review or --all --json --confirm-plan PLAN to apply")
			return cli.ExitUsage
		}
	}
	adopt := flagBoolOf(cmd, "adopt")
	if cmd.Flags().Changed("agent") && agent == "" || cmd.Flags().Changed("harness") && name == "" {
		c.WriteError("a selector requires a non-empty name")
		return cli.ExitUsage
	}
	if flagBoolOf(cmd, "resume") && name != "orchestrator" {
		c.WriteError("use --resume only with --harness orchestrator")
		return cli.ExitUsage
	}
	if adopt && (name == "orchestrator" || name == "" && agent == "") {
		c.WriteError("use --adopt with one npm tool")
		return cli.ExitUsage
	}
	if name == "" && agent == "" && !all && !check {
		c.WriteError("specify --agent NAME, --harness NAME, --all or --check")
		return cli.ExitUsage
	}
	if asJSON {
		selection := app.SoftwareSelection{Agent: agent, Harness: name, Adopt: adopt}
		if check {
			return handleCheckUpdatesRequest(contract.CheckUpdatesRequest{ID: idOf(args)}, selection)
		}
		return handleApplyUpdatesCommand(contract.ApplyUpdatesCommand{Sandbox: contract.Sandbox{ID: idOf(args)}, Plan: approval}, selection)
	}
	id, err := resolveExistingID(env, idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	flow := &app.RunFlow{Env: env, Console: c}
	if !flagBoolOf(cmd, "resume") {
		plans, err := flow.PlanSoftware(ctxOf(), id, app.SoftwareSelection{Agent: agent, Harness: name, Adopt: adopt})
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		apply := func(p app.SoftwarePlan) (string, error) { return flow.ApplySoftware(ctxOf(), id, p) }

		return executePlans(cmd, plans, check, all, apply)
	}
	flow.Hyperv = env.VMRuntime()
	err = flow.ResumeHarness(ctxOf(), id)
	if err != nil {
		if elev, ok := err.(*app.ElevationRequired); ok {
			c.WriteError("%s", elev.Remediation)
			return cli.ExitNotElevated
		}
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.WriteLine("Bundle recovery complete")
	return cli.ExitOK
}

func executePlans(cmd *cobra.Command, plans []app.SoftwarePlan, check, all bool, apply func(app.SoftwarePlan) (string, error)) int {
	c := env.Console
	if len(plans) == 0 {
		c.WriteLine("No selected software.")
		return cli.ExitOK
	}
	code := cli.ExitOK
	ready := 0
	for _, p := range plans {
		c.WriteLine("%s", p)
		if p.Err != nil {
			code = cli.ExitFailure
		}
		if p.Ready() {
			ready++
		}
	}
	if check || ready == 0 {
		return code
	}
	if all {
		fmt.Fprintf(c.Out, "Apply %d planned change(s)? [y/N] ", ready)
		line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
		default:
			c.WriteLine("Cancelled, no changes applied.")
			return code
		}
	}
	for _, p := range plans {
		if !p.Ready() {
			continue
		}
		result, err := apply(p)
		if err != nil {
			c.WriteError("%s — failed: %v", p.Name(), err)
			code = cli.ExitFailure
			continue
		}
		c.WriteLine("%s — %s", p.Name(), result)
	}
	return code
}

type softwareRow = contract.SoftwareRow

func executeJSONPlans(id string, plans []app.SoftwarePlan, approval string, apply func(app.SoftwarePlan) (string, error)) int {
	plan := app.SoftwarePlanID(id, plans)
	if approval != "" && approval != plan {
		env.Console.WriteError("Software plan changed. Check for updates again before applying.")
		return cli.ExitFailure
	}
	rows := make([]softwareRow, 0, len(plans))
	code := cli.ExitOK
	for _, p := range plans {
		row := softwareRow{Name: p.Name(), Installed: p.Installed, Available: p.Available, Source: p.Source, Pin: p.Pin, Busy: p.Busy, Restart: p.Restart, Action: p.Action, Ready: p.Ready()}
		err := p.Err
		if approval != "" && p.Ready() {
			row.Result, err = apply(p)
		}
		if err != nil {
			row.Error = err.Error()
			code = cli.ExitFailure
		}
		rows = append(rows, row)
	}
	respond(contract.SoftwareResponse{Plan: plan, Tools: rows})
	return code
}

func handleCheckUpdatesRequest(req contract.CheckUpdatesRequest, selection app.SoftwareSelection) int {
	return softwareReport(req.ID, selection, "")
}

func handleApplyUpdatesCommand(req contract.ApplyUpdatesCommand, selection app.SoftwareSelection) int {
	return softwareReport(req.ID, selection, req.Plan)
}

func softwareReport(target string, selection app.SoftwareSelection, approval string) int {
	id, err := resolveExistingID(env, target)
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitFailure
	}
	flow := &app.RunFlow{Env: env, Console: env.Console}
	plans, err := flow.PlanSoftware(ctxOf(), id, selection)
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitFailure
	}
	return executeJSONPlans(id, plans, approval, func(p app.SoftwarePlan) (string, error) { return flow.ApplySoftware(ctxOf(), id, p) })
}
