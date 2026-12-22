// asb root command.
//
// Root PersistentPreRunE checks configuration and platform support and
// opens the invocation log. Verbs report exit codes via the exitCode sentinel.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/configrepo"
	"asb/internal/contract"
	"asb/internal/firstrun"

	"github.com/spf13/cobra"
)

// env is the invocation environment, wired by the root PersistentPreRunE
// (ResolveEnv applies ASB_STATE_ROOT/ASB_DEBUG + the --debug flag).
var env *app.Env

// theInvLog is the per-invocation file log; main closes it with the
// final exit code.
var theInvLog *firstrun.InvLog

// exitCode is the sentinel carrying the process exit code through cobra/fang to
// main. Verbs and gating report failures via the console BEFORE returning
// the code, so the fang error handler stays silent for these.
type exitCode struct{ code int }

func (e *exitCode) Error() string { return fmt.Sprintf("asb: exit %d", e.code) }

// fail wraps an exit code as the RunE error.
func fail(code int) error { return &exitCode{code} }

// mapExit maps a RunE error to the process exit code: sentinel → its
// code; any framework error (unknown command/flag, flag parse) → usage (2).
func mapExit(err error) int {
	if err == nil {
		return cli.ExitOK
	}
	var ec *exitCode
	if errors.As(err, &ec) {
		return ec.code
	}
	return cli.ExitUsage
}

// runVerb adapts a verb (int exit codes) to the cobra RunE contract.
func runVerb(fn func(cmd *cobra.Command, args []string) int) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if code := finishJSON(fn(cmd, args)); code != cli.ExitOK {
			return fail(code)
		}
		return nil
	}
}

// gateFree marks a command subtree that works WITHOUT the Hyper-V probe
// (list, secret.*, workspace list).
func gateFree(c *cobra.Command) *cobra.Command {
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations["gate"] = "free"
	return c
}

func isGateFree(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations["gate"] == "free" {
			return true
		}
	}
	return false
}

// hostOSWindows marks a command as a Windows HOST-OS feature: on
// any other host OS the verb refuses with the platform exit code before
// running. This is the build-tagged host-OS axis, orthogonal to the
// hypervisor axis: a gateFree verb skips the VM-runtime probe but may still
// be Windows-host-only (`asb host diag` reads the Windows egress stack).
func hostOSWindows(c *cobra.Command) *cobra.Command {
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations["hostos"] = "windows"
	return c
}

// hostOSUnsupported walks to the root looking for a host-OS annotation this
// host does not satisfy.
func hostOSUnsupported(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if want := c.Annotations["hostos"]; want != "" && want != runtime.GOOS {
			return true
		}
	}
	return false
}

// isMeta reports whether the command skips gating + the inv log entirely
// (root → bare `asb` help; fang's man/completion; cobra's help; version).
func isMeta(cmd *cobra.Command) bool {
	if cmd.Parent() == nil {
		return true
	}
	switch cmd.Name() {
	case "version", "upgrade", "man", "completion", "help":
		return true
	}
	return false
}

// invVerb derives the per-invocation log name from the command path
// ("asb vm new" → "vm-new"; "asb workspace list" → "workspace-list").
func invVerb(cmd *cobra.Command) string {
	path := strings.TrimPrefix(cmd.CommandPath(), "asb")
	path = strings.TrimSpace(path)
	if path == "" {
		return "asb"
	}
	return strings.ReplaceAll(path, " ", "-")
}

// parentRun shows child help on a bare parent; an unknown subverb is a usage
// error (exit 2).
func parentRun(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "unknown %s command %q\n", cmd.Name(), args[0])
		_ = cmd.Help()
		return fail(cli.ExitUsage)
	}
	return cmd.Help()
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "asb",
		Short: "agent sandbox — disposable VM pairs with a proxy gateway and workspace agents",
		Long: `asb creates and manages agent sandboxes (Windows + Hyper-V, Linux + KVM/libvirt, macOS + QEMU/HVF).

Each sandbox is a VM pair (gateway + sandbox) on a private network: the
gateway terminates an egress allowlist + secrets injection; the sandbox VM
runs your agent inside a workspace. Sandboxes are disposable — create, run,
sync, delete.

Common flow:
  ` + exampleConfig + `
  asb new --profile development --agent claude
  asb run                                    launch the workspace agent
  asb sync push                              push host repo state into the VM
  asb status                                 gateway readiness + drift checks
  asb stop                                   quiesce the VM pair
  asb delete                                 tear it down (state preserved)`,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
		PersistentPreRunE: func(cmd *cobra.Command, args []string) (result error) {
			top := cmd
			for top.Parent() != nil && top.Parent().Parent() != nil {
				top = top.Parent()
			}
			if isMeta(top) {
				return nil
			}
			debug, _ := cmd.Flags().GetBool("debug")
			// Shell completion requests (`asb __complete …` and the
			// --no-descriptions variant) need only the resolved env: the
			// VM probe, config sync and initialization are irrelevant and would
			// make every TAB slow and side-effecting — and a probe failure
			// on a no-VM-runtime host would kill completions that never
			// touch the runtime.
			if cmd.Name() == cobra.ShellCompRequestCmd || cmd.Name() == cobra.ShellCompNoDescRequestCmd {
				env = app.ResolveEnv(debug)
				return nil
			}
			env = app.ResolveEnv(debug)
			c := env.Console
			if flagBoolOf(cmd, "json") {
				beginJSON(cmd)
				// The terminal child runs normal preflight in its own session.
				switch cmd.CommandPath() {
				case "asb shell", "asb gateway shell", "asb run", "asb auth login":
					return nil
				}
				defer func() {
					if result != nil {
						finishJSON(mapExit(result))
					}
				}()
			}
			// Live samples read existing state without prompting, syncing config,
			// initializing files or opening an invocation log on each refresh.
			if cmd.Name() == "resources" {
				armSignals()
				return nil
			}
			// Desktop startup can precede setup. Renewal uses existing state
			// only, without an upgrade prompt, config pull or VM probe.
			if top.Name() == "auth" && cmd.Name() == "ensure-renewal" {
				armSignals()
				return nil
			}
			// Check local registration before any prompts, VM probes or command
			// work. Config management must also work with missing or bad state.
			var cfg *configrepo.Config
			if top.Name() != "config" {
				var err error
				cfg, err = configrepo.Load(env.StateRoot)
				if err != nil {
					c.WriteError("%v. Run 'asb config set <repo>' to repair the configuration.", err)
					return fail(cli.ExitFailure)
				}
				if cfg == nil {
					c.WriteError(setupHint)
					return fail(cli.ExitUsage)
				}
			}
			offerUpgrade(cmd)
			armSignals() // stop intentionally leaked: the ctx must live for the whole verb
			// Updates use the existing configuration and SSH key. Never
			// implicitly pull configuration or seed files during a software plan.
			if cmd.Name() == "update" {
				return nil
			}
			// Windows host-OS verbs (host diag/natfix) refuse on any
			// other host with the platform exit code — the build-tagged
			// axis, independent of the VM-runtime probe (and checked first so
			// a hostOS-marked gateFree verb can't slip past it).
			if hostOSUnsupported(cmd) {
				c.WriteError("%v (this host is %s)", cli.PlatformError, runtime.GOOS)
				return fail(cli.ExitPlatform)
			}
			// Gating: list/secret/workspace-list work WITHOUT Hyper-V;
			// everything else requires the probe (exit 4 when unavailable).
			if !isGateFree(cmd) {
				if err := app.GuardPlatform(); err != nil {
					c.WriteError("%v", err)
					return fail(cli.ExitPlatform)
				}
				if err := env.ProbeVMRuntime(); err != nil {
					c.WriteError("VM runtime not available: %v", err)
					return fail(cli.ExitNoVMRuntime)
				}
			}
			if cfg != nil {
				if err := autoSyncConfig(env.StateRoot, cfg, c); err != nil {
					c.WriteError("%v", err)
					return fail(cli.ExitFailure)
				}
			}
			if err := env.EnsureFirstRun(); err != nil {
				c.WriteError("state initialization failed: %v", err)
				return fail(cli.ExitFailure)
			}
			// One file log per invocation (<stamp>-<verb>.log under
			// logs/; --debug/ASB_DEBUG raises the level). Nil-safe: a failed
			// open silently disables the file log (console output remains).
			theInvLog = firstrun.OpenInvLog(env.StateRoot, invVerb(cmd))
			if env.Debug {
				theInvLog.Line("debug=1 state_root=%s", env.StateRoot)
				// --debug console mirror: guest-exec + pwsh timing lines ride
				// the Info channel (visible inside the task view)
				app.SetDebugConsole(func(format string, args ...any) {
					env.Console.Info(format, args...)
				})
			}
			app.SetInvLog(theInvLog)
			return nil
		},
	}
	root.PersistentFlags().Bool("json", false, "machine-readable output")
	root.PersistentFlags().Bool("debug", false, "verbose per-step console timing + file-log level")
	wireCommands(root)
	return root
}

// wireCommands attaches the verb tree to root. (The hidden legacy `asb vm`
// shim is gone — the surface is `asb <verb>` everywhere.)
func wireCommands(root *cobra.Command) {
	for _, c := range verbCommands() {
		root.AddCommand(c)
	}
	root.AddCommand(newVersionCmd())
	root.AddCommand(newUpgradeCmd())
	root.AddCommand(newConfigCmd())
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "print the asb version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			version := versionInfo(contract.VersionRequest{})
			if flagBoolOf(cmd, "json") {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(version)
			}
			fmt.Fprintln(cmd.OutOrStdout(), version.Version)
			return nil
		},
	}
}

// idAndForwarded splits the optional <id> positional + post-`--` forwarded
// args (run / exec). dashLen = cmd.Flags().ArgsLenAtDash() (-1 when
// no `--` was given). Post-`--` args are NEVER the sandbox id —
// `asb run -- -c` infers the id from the cwd basename.
func idAndForwarded(args []string, dashLen int) (string, []string) {
	var id string
	var fwd []string
	switch {
	case dashLen < 0:
		if len(args) > 0 {
			id = args[0]
		}
	case dashLen == 0:
		fwd = args
	default:
		if dashLen <= len(args) {
			if dashLen > 0 {
				id = args[0]
			}
			fwd = args[dashLen:]
		}
	}
	return id, fwd
}

func versionInfo(contract.VersionRequest) contract.VersionResponse {
	return contract.VersionResponse{Version: cli.Version()}
}
