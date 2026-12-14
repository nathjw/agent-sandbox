// Verb: harness — global harness install/start + foreground ssh tunnel.
package main

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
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
	// Early validation: an unknown/invalid harness fails BEFORE any VM
	// work — the error already names the available set.
	manifest, _, err := harnesses.Load(env.StateRoot, harness)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	opts := harnessOptionsFrom(flagBoolOf(cmd, "force-harness-install"), flagBoolOf(cmd, "reseed"))
	opts.BundlePath, _ = cmd.Flags().GetString("bundle")
	opts.Rollback = flagBoolOf(cmd, "rollback")
	if err := app.ValidateHarnessBundleOptions(manifest, opts); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	if err := env.EnsureHostKeyWired(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	id, err := resolveExistingID(env, idOf(args[1:]))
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
		res, taskErr = flow.LoadHarness(ctxOf(), id, harness, opts)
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
	fmt.Fprint(os.Stdout, harnessResultText(res, id))
	if flagBoolOf(cmd, "no-tunnel") {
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
	return fmt.Sprintf(`ssh -N -L %d:127.0.0.1:%d -i "%s" %s agent@%s`,
		hostPort, guestPort, keyPath, opts, target)
}

// runSSHForward holds the foreground local forward (the LaunchAgentTTY
// spawn shape: the CLI-managed key + SSHInteractiveOpts, stdio inherited).
// Ctrl-C closes the tunnel — the harness keeps running in the guest — and
// ssh's exit code propagates.
func runSSHForward(hostPort, guestPort int, keyPath, target string) int {
	args := []string{"-N", "-L", fmt.Sprintf("%d:127.0.0.1:%d", hostPort, guestPort),
		"-i", keyPath}
	args = append(args, app.SSHInteractiveOpts()...)
	args = append(args, "agent@"+target)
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
	cmd.Flags().String("schedule", "", "Orchestrator user task: register, status, run, disable or remove")
	cmd.Flags().String("schedule-binding", "", "scheduled installation identity")
	cmd.Flags().String("schedule-root", "", "encoded ASB state root")
	_ = cmd.Flags().MarkHidden("schedule-binding")
	_ = cmd.Flags().MarkHidden("schedule-root")

	cmd.Flags().Bool("check", false, "preview versions and activity without switching software (start the sandbox first for CLI probes)")
	cmd.Flags().String("harness", "", "managed harness to check or update")
	cmd.Flags().String("agent", "", "agent definition or global CLI name to check or update")
	cmd.Flags().Bool("all", false, "confirm and apply updates to installed profile, workspace and harness tools")
	cmd.Flags().Bool("adopt", false, "take ownership of a verified legacy npm link for one selected tool")
	cmd.MarkFlagsMutuallyExclusive("agent", "harness", "all")
	cmd.MarkFlagsMutuallyExclusive("adopt", "all")
	cmd.Flags().Bool("stable", false, "explicitly switch a pinned bundle to the stable release")
	cmd.Flags().Bool("resume", false, "retry the exact interrupted deployment with its retained backup")
	for _, flag := range []string{"check", "resume", "stable", "harness", "agent", "all", "adopt"} {
		cmd.MarkFlagsMutuallyExclusive("schedule", flag)
	}
	cmd.MarkFlagsMutuallyExclusive("resume", "check")
	cmd.MarkFlagsMutuallyExclusive("resume", "stable")
	return cmd
}

func verbUpdate(cmd *cobra.Command, args []string) int {
	c := env.Console
	action, _ := cmd.Flags().GetString("schedule")
	if action != "" {
		if len(args) != 1 || args[0] == "" {
			c.WriteError("--schedule requires an explicit sandbox id")
			return cli.ExitUsage
		}
		id, err := cli.ResolveID(args[0])
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitUsage
		}
		binding, _ := cmd.Flags().GetString("schedule-binding")
		if action == "tick" {
			encoded, _ := cmd.Flags().GetString("schedule-root")
			root, err := base64.RawURLEncoding.DecodeString(encoded)
			if err != nil || !filepath.IsAbs(string(root)) {
				c.WriteError("invalid scheduled state root")
				return cli.ExitUsage
			}
			env.StateRoot = string(root)
		}
		flow := &app.RunFlow{Env: env, Console: c}
		info, err := flow.DaemonSchedule(ctxOf(), id, action, binding)
		if info != "" {
			c.WriteLine("%s", info)
		}
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		return cli.ExitOK
	}
	name, _ := cmd.Flags().GetString("harness")
	check := flagBoolOf(cmd, "check")
	stable := flagBoolOf(cmd, "stable")
	agent, _ := cmd.Flags().GetString("agent")
	all := flagBoolOf(cmd, "all")
	adopt := flagBoolOf(cmd, "adopt")
	if cmd.Flags().Changed("agent") && agent == "" || cmd.Flags().Changed("harness") && name == "" {
		c.WriteError("a selector requires a non-empty name")
		return cli.ExitUsage
	}
	if (stable || flagBoolOf(cmd, "resume")) && name != "orchestrator" {
		c.WriteError("use --stable or --resume only with --harness orchestrator")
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
	id, err := resolveExistingID(env, idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	flow := &app.RunFlow{Env: env, Console: c}
	if name != "orchestrator" || check {
		plans, err := flow.PlanSoftware(ctxOf(), id, app.SoftwareSelection{Agent: agent, Harness: name, Adopt: adopt, Stable: stable})
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		return executePlans(cmd, plans, check, all, func(p app.SoftwarePlan) (string, error) { return flow.ApplySoftware(ctxOf(), id, p) })
	}
	flow.Hyperv = env.VMRuntime()
	plan, err := flow.UpdateHarness(ctxOf(), id, name, app.HarnessUpdateOptions{Stable: stable, Resume: flagBoolOf(cmd, "resume")})
	if err != nil {
		if elev, ok := err.(*app.ElevationRequired); ok {
			c.WriteError("%s", elev.Remediation)
			return cli.ExitNotElevated
		}
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.WriteLine("%s", plan)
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
