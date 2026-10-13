// Verb command tree (flattened).
//
// Every constructor returns a FRESH *cobra.Command — wireCommands attaches
// each one to both the root and the hidden legacy `vm` shim. Verbs keep the
// int exit-code contract; runVerb adapts them to RunE.
package main

import (
	"encoding/base64"
	"fmt"
	"os/exec"
	"strings"
	"unicode/utf16"

	"asb/internal/app"
	"asb/internal/cli"

	"github.com/spf13/cobra"
)

func verbCommands() []*cobra.Command {
	return []*cobra.Command{
		newNewCmd(),
		newBuildCmd(),
		newListCmd(),
		newStartCmd(),
		newStopCmd(),
		newDeleteCmd(),
		newStatusCmd(),
		newRunCmd(),
		newHarnessCmd(),
		newWorkspaceCmd(),
		newResizeCmd(),
		newShellCmd(),
		newCodeCmd(),
		newSSHCmd(),
		newExecCmd(),
		newGatewayCmd(),
		newHostCmd(),
		newSyncCmd(),
		newSecretCmd(),
		newMountCmd("mount"),
		newMountCmd("unmount"),
	}
}

func newNewCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "new",
		Short: "create a sandbox (VM pair + gateway + default workspace)",
		Long: `Create a sandbox from a profile.

The sandbox id comes ONLY from --name; without it the current directory's
basename is used. --profile and --agent are required.`,
		Args: cobra.NoArgs,
	}
	f := c.Flags()
	f.String("profile", "", "profile to build the sandbox from (required)")
	f.String("agent", "", "agent to seed the default workspace with (required)")
	f.String("name", "", "sandbox id (default: current directory basename)")
	f.Int64("cpus", 0, "VM cpu count override")
	f.String("memory", "", "VM memory override (e.g. 4G)")
	f.String("disk", "", "sandbox disk override (e.g. 80G)")
	f.String("workspace-disk", "", "workspace disk override (e.g. 60G)")
	c.RunE = runVerb(verbNew)
	return c
}

func newBuildCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "build",
		Short: "build the sandbox/gateway base image + templates (idempotent)",
		Args:  cobra.NoArgs,
	}
	f := c.Flags()
	f.Bool("force", false, "rebuild even when the content hash is unchanged")
	f.String("images", "", "comma-separated subset of template keys to build (default: all)")
	c.RunE = runVerb(verbBuild)
	return c
}

func newListCmd() *cobra.Command {
	c := gateFree(&cobra.Command{
		Use:   "list",
		Short: "list sandboxes",
		Args:  cobra.NoArgs,
	})
	c.Flags().Bool("json", false, "machine-readable output")
	c.RunE = runVerb(verbList)
	return c
}

func newStartCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "start [<id>]",
		Short: "start a sandbox's VM pair",
		Args:  cobra.MaximumNArgs(1),
	}
	c.RunE = runVerb(verbStart)
	return c
}

func newStopCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "stop [<id>]",
		Short: "stop a sandbox's VM pair (sandbox first, then gateway)",
		Args:  cobra.MaximumNArgs(1),
	}
	c.Flags().Bool("all", false, "stop every sandbox (skips already-stopped pairs)")
	c.RunE = runVerb(verbStop)
	return c
}

func newDeleteCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "delete [<id>]",
		Short: "tear a sandbox down (state, CA and workspace disk preserved by default)",
		Args:  cobra.MaximumNArgs(1),
	}
	f := c.Flags()
	f.Bool("force", false, "proceed on teardown errors + clean up orphan clones")
	f.Bool("forget", false, "also delete state.json, the CA and sandbox secrets")
	f.Bool("delete-disk", false, "also delete the workspace VHDX")
	c.RunE = runVerb(verbDelete)
	return c
}

func newStatusCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "status [<id>]",
		Short: "VM states + the four gateway readiness checks + drift advisories",
		Args:  cobra.MaximumNArgs(1),
	}
	c.RunE = runVerb(verbStatus)
	return c
}

func newRunCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "run [<id>] [-- <agent args…>]",
		Short: "start the VM pair (if needed) and launch the workspace agent",
		Long: `Start the VM pair (if needed) and launch the workspace agent.

Everything after -- is forwarded verbatim to the agent, e.g.:
  asb run -- -c          claude with -c (continue)
  asb run sbx -- --model claude-opus-4-5`,
		Args: cobra.ArbitraryArgs,
	}
	c.Flags().StringP("workspace", "w", "", "workspace to launch (default: default)")
	c.Flags().Bool("force-agent-install", false, "re-run agent install + health even if already verified (stamped) on this VM")
	c.RunE = runVerb(verbRun)
	return c
}

func newHarnessCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "harness <harness> [<id>]",
		Short: "install/start a global harness (web UI) and tunnel to it",
		Long: `Install/start a global harness in the sandbox and open it on the host.

A global harness is a sandbox-wide web service (e.g. dsh): it installs
once per sandbox VM, runs under systemd on the guest loopback, and is
reached through a foreground ssh tunnel. The tokenized launch URL prints
to stdout.

The tunnel rides the foreground: Ctrl-C closes it and the harness keeps
running in the sandbox. --no-tunnel prints the URL + ssh one-liner so you
can hold the tunnel yourself.`,
		Args: cobra.MaximumNArgs(2),
	}
	f := c.Flags()
	f.Bool("no-tunnel", false, "print the URL + ssh one-liner and exit (tunnel yourself)")
	f.Bool("force-harness-install", false, "re-run install+health even when stamped")
	f.Bool("reseed", false, "re-push the config seed and re-run the first-boot dance")
	c.RunE = runVerb(verbHarness)
	return c
}

func newWorkspaceCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "workspace",
		Short: "provision / delete / list sandboxes workspaces",
		RunE:  parentRun,
	}
	list := gateFree(&cobra.Command{
		Use:   "list [<id>]",
		Short: "list a sandbox's workspaces",
		Args:  cobra.MaximumNArgs(1),
	})
	list.RunE = runVerb(verbWorkspaceList)
	wn := &cobra.Command{
		Use:   "new [<id>]",
		Short: "provision a workspace (repo + agent-home + config seed)",
		Args:  cobra.MaximumNArgs(1),
	}
	wn.Flags().StringP("workspace", "w", "", "workspace name (required)")
	wn.Flags().String("agent", "", "agent to seed the workspace with (required)")
	_ = wn.MarkFlagRequired("workspace")
	_ = wn.MarkFlagRequired("agent")
	wn.RunE = runVerb(verbWorkspaceNew)
	wd := &cobra.Command{
		Use:   "delete [<id>]",
		Short: "delete a workspace (its repo stays on the host)",
		Args:  cobra.MaximumNArgs(1),
	}
	wd.Flags().StringP("workspace", "w", "", "workspace name (required)")
	wd.Flags().Bool("force", false, "delete without the confirmation guard")
	_ = wd.MarkFlagRequired("workspace")
	wd.RunE = runVerb(verbWorkspaceDelete)
	c.AddCommand(wn, wd, list)
	return c
}

func newResizeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "resize [<id>]",
		Short: "resize a stopped sandbox (disks grow-only; cpus/memory free)",
		Long: `Resize a stopped sandbox: disk and workspace disk are GROW-ONLY
(a VHDX cannot shrink); cpus and memory may move up or down.

With no sizing flags, prints the current sizing.`,
		Args: cobra.MaximumNArgs(1),
	}
	f := c.Flags()
	f.Int64("cpus", 0, "VM cpu count")
	f.String("memory", "", "VM memory (e.g. 4G)")
	f.String("disk", "", "sandbox disk (e.g. 80G)")
	f.String("workspace-disk", "", "workspace disk (e.g. 60G)")
	c.RunE = runVerb(verbResize)
	return c
}

func newShellCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "shell [<id>]",
		Short: "interactive ssh login shell in the workspace (as the agent user)",
		Args:  cobra.MaximumNArgs(1),
	}
	c.Flags().StringP("workspace", "w", "", "workspace to cd into (default: default)")
	c.RunE = runVerb(verbShell)
	return c
}

func newCodeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "code [<id>]",
		Short: "open the workspace in VS Code Remote-SSH",
		Args:  cobra.MaximumNArgs(1),
	}
	c.Flags().StringP("workspace", "w", "", "workspace to open (default: default)")
	c.RunE = runVerb(verbCode)
	return c
}

func newSSHCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "ssh [<id>]",
		Short: "print the ssh config block + one-liner for the sandbox VM",
		Args:  cobra.MaximumNArgs(1),
	}
	c.Flags().Bool("write", false, "upsert the block into ~/.ssh/config instead of printing")
	c.RunE = runVerb(verbSSH)
	return c
}

func newExecCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "exec [<id>] -- <command…>",
		Short: "run a captured command in the workspace (as the agent user)",
		Long: `Run a captured command inside the workspace, as the agent user.

The command rides AFTER a literal --:
  asb exec -- go test ./...
  asb exec sbx -- systemctl --user status smbd`,
		Args: cobra.ArbitraryArgs,
	}
	c.Flags().StringP("workspace", "w", "", "workspace to run in (default: default)")
	c.RunE = runVerb(verbExec)
	return c
}

func newGatewayCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "gateway",
		Short: "gateway VM operations",
		RunE:  parentRun,
	}
	logs := &cobra.Command{
		Use:   "logs [<id>]",
		Short: "colour-coded live stream of the squid access log",
		Args:  cobra.MaximumNArgs(1),
	}
	logs.RunE = runVerb(verbGatewayLogs)
	c.AddCommand(logs)
	shell := &cobra.Command{
		Use:     "shell [<id>]",
		Aliases: []string{"sh"},
		Short:   "interactive login shell on the gateway VM (agent user)",
		Long: `Interactive login shell on the GATEWAY VM (as agent). For inspecting
squid/dnsmasq state: config files under /etc/squid + /etc/dnsmasq.d, the
journal (journalctl -u dnsmasq / -u squid), dig probes on 127.0.0.1, and the
access log tail.`,
		Args: cobra.MaximumNArgs(1),
	}
	shell.RunE = runVerb(verbGatewayShell)
	c.AddCommand(shell)
	ssh := &cobra.Command{
		Use:   "ssh [<id>]",
		Short: "print the ssh one-liner for the gateway VM",
		Args:  cobra.MaximumNArgs(1),
	}
	ssh.RunE = runVerb(verbGatewaySSH)
	c.AddCommand(ssh)
	diag := &cobra.Command{
		Use:   "diag [<id>]",
		Short: "run the DNS/proxy diagnostic bundle on the gateway VM",
		Long: `Runs the readiness diagnostic bundle on the gateway and prints it:
dnsmasq unit/listeners/config-test, the asb-allowlist include, the journal
tail, and live dig probes (include-derived domain, github.com, a random name,
direct-to-upstream). Use when gateway readiness or DNS behaviour looks wrong.`,
		Args: cobra.MaximumNArgs(1),
	}
	diag.RunE = runVerb(verbGatewayDiag)
	c.AddCommand(diag)
	return c
}

// newHostCmd groups the HOST-side diagnostics and repairs (the egress stack
// lives on the host: vEthernet (asb-egress) vNIC + NetNat — the known
// multi-NIC failure mode is host routing, where WinNAT follows the wrong
// egress interface).
func newHostCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "host",
		Short: "host-side diagnostics and egress-stack repairs",
		RunE:  parentRun,
	}
	// host diag is GATE-FREE — a pure host-side read (vNIC/NAT/routes +
	// one ICMP probe, no Hyper-V module). natfix stays gated (it mutates the
	// host stack). BOTH are Windows host-OS features — on any other host OS
	// the root PersistentPreRunE refuses them with exit 3 (platform) before
	// the verb body runs.
	diag := hostOSWindows(gateFree(&cobra.Command{
		Use:   "diag",
		Short: "dump the host egress stack state (vNIC, NAT, routes, adapters)",
		Long: `Dumps everything that governs the gateway's internet path on the HOST:
the asb-egress vNIC and its IP, the NetNat entries (ours + collisions), the
egress route, all physical adapters (default route metrics — on multi-NIC
hosts WinNAT follows the wrong interface), and an ICMP probe to an upstream.
Read-only; safe to run anytime. Elevation is required for the full picture.`,
		Args: cobra.NoArgs,
		RunE: runVerb(func(cmd *cobra.Command, args []string) int { return verbHostDiag(cmd) }),
	}))
	c.AddCommand(diag)
	natfix := hostOSWindows(&cobra.Command{
		Use:   "natfix",
		Short: "repair the host egress stack (vNIC IP, NAT, prefix) — elevated",
		Long: `Runs reconcile-host-nat.ps1 against the shared host egress stack:
re-asserts the static IP on vEthernet (asb-egress) after host churn (APIPA
steals it on multi-vSwitch hosts), removes colliding NetNat entries, and
re-binds the NAT prefix. Run this when egress is dead and 'asb host diag'
shows the vNIC IP or NAT drifted. Elevation is required.`,
		Args: cobra.NoArgs,
		RunE: runVerb(func(cmd *cobra.Command, args []string) int { return verbHostNATFix(cmd) }),
	})
	c.AddCommand(natfix)
	return c
}

// verbHostNATFix runs the host egress-stack repair (`asb host natfix`):
// re-assert the static vNIC IP after host churn, remove colliding NetNats,
// re-bind the NAT prefix. Elevated (NetNat/Set-NetIPAddress need it) — the
// same surface `asb host diag` reads. A host-churn repair is not a per-run
// hot-path step; create still reconciles at its network step.
func verbHostNATFix(cmd *cobra.Command) int {
	c := env.Console
	err := c.Task("Repairing host egress stack (vNIC IP, NAT, prefix)", func(t *cli.TaskHandle) error {
		return app.RunHostNATFix(ctxOf(), env)
	})
	if err != nil {
		c.WriteError("host NAT repair failed: %v", err)
		return cli.ExitFailure
	}
	c.Success("host egress stack reconciled (vNIC IP, NAT, prefix)")
	return cli.ExitOK
}

func verbHostDiag(cmd *cobra.Command) int {
	c := env.Console
	c.WriteLine("%s", "=== vEthernet (asb-egress) vNIC ===")
	c.WriteLine("%s", runPS("Get-NetIPAddress -InterfaceAlias 'vEthernet (asb-egress)' -AddressFamily IPv4 -ErrorAction SilentlyContinue | Select-Object IPAddress,PrefixLength,InterfaceAlias | Format-Table -AutoSize | Out-String"))
	c.WriteLine("%s", "=== NetNat entries ===")
	c.WriteLine("%s", runPS("Get-NetNat -ErrorAction SilentlyContinue | Select-Object Name,InternalIPInterfaceAddressPrefix | Format-Table -AutoSize | Out-String"))
	c.WriteLine("%s", "=== route to 1.1.1.1 (the egress path WinNAT uses) ===")
	c.WriteLine("%s", runPS("Find-NetRoute -RemoteIPAddress 1.1.1.1 -ErrorAction SilentlyContinue | Select-Object -First 4 | Out-String"))
	c.WriteLine("%s", "=== physical adapters (default-route metrics; multi-NIC hosts) ===")
	c.WriteLine("%s", runPS("Get-NetIPConfiguration | Where-Object { $_.NetAdapter.Status -eq 'Up' } | ForEach-Object { [pscustomobject]@{ Alias=$_.InterfaceAlias; IPv4=($_.IPv4DefaultGateway.NextHop -join ','); Metric=$_.NetAdapter.InterfaceMetric; LinkSpeed=$_.NetAdapter.LinkSpeed } } | Format-Table -AutoSize | Out-String"))
	c.WriteLine("%s", "=== ICMP probe (host -> upstream) ===")
	c.WriteLine("%s", runPS("$r = Test-Connection 1.1.1.1 -Count 1 -Quiet -ErrorAction SilentlyContinue; \"ping 1.1.1.1: $r\""))
	return cli.ExitOK
}

// runPS runs one read-only PowerShell snippet DIRECTLY (host diag needs no
// Hyper-V module and should work without the gate; fang/cobra already handle
// elevation for the IP/NAT reads). Returns trimmed stdout; a failure prints
// the error line inline (one dead section must not kill the whole dump).
func runPS(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, v := range u {
		b[2*i] = byte(v)
		b[2*i+1] = byte(v >> 8)
	}
	enc := base64.StdEncoding.EncodeToString(b)
	c := exec.Command("pwsh", "-NoProfile", "-NonInteractive", "-EncodedCommand", enc)
	out, err := c.Output()
	if err != nil {
		if len(out) > 0 {
			return strings.TrimSpace(string(out)) // partial output beats nothing
		}
		return fmt.Sprintf("(ps error: %v)", err)
	}
	return strings.TrimSpace(string(out))
}

func newSyncCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "sync",
		Short: "git-bundle repo sync between host workspaces and the sandbox VM",
		RunE:  parentRun,
	}
	for _, dir := range []string{"push", "pull"} {
		s := &cobra.Command{
			Use:   dir + " [<id>]",
			Short: "sync host→sandbox (push) or sandbox→host (pull)",
			Args:  cobra.MaximumNArgs(1),
		}
		f := s.Flags()
		f.StringP("workspace", "w", "", "workspace to sync (default: default)")
		f.Bool("force", false, "sync even when the dirty/divergence gates refuse")
		f.Bool("full", false, "ignore the incremental thin-bundle base")
		s.RunE = runVerb(func(cmd *cobra.Command, args []string) int {
			return verbSync(cmd, dir, args)
		})
		c.AddCommand(s)
	}
	return c
}

func newSecretCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "secret",
		Short: "credential store + gateway injection bindings",
		RunE:  parentRun,
	}
	add := &cobra.Command{
		Use:   "add claude|gh | <scope> <name>",
		Short: "store a secret (value read from stdin; never argv)",
		Long: `Store a secret in the DPAPI-encrypted store. The value is read from
stdin (piped or prompted).

Presets (global scope):
  asb secret add claude      ANTHROPIC_AUTH_TOKEN → api.anthropic.com
  asb secret add gh          GITHUB_PAT → github.com

Generic form:
  asb secret add <scope> <name> --host <h> [--port <n>] [--header <h>]
                                 [--scheme bearer|basic] [--username <u>]
  asb secret add <scope> <name> --service <profile service>`,
		Args: cobra.ArbitraryArgs,
	}
	f := add.Flags()
	f.String("host", "", "target host pattern the binding injects on")
	f.Int("port", 0, "target port (default: any)")
	f.String("header", "", "header to inject (default: Authorization)")
	f.String("scheme", "", "bearer (default) | basic")
	f.String("username", "", "username for basic auth")
	f.String("service", "", "resolve host:port from the sandbox profile's hostServices")
	add.RunE = runVerb(verbSecretAdd)
	list := &cobra.Command{
		Use:   "list [<scope>]",
		Short: "list secrets + bindings (metadata only; values never print)",
		Args:  cobra.MaximumNArgs(1),
	}
	list.Flags().Bool("json", false, "machine-readable output")
	list.RunE = runVerb(verbSecretList)
	rm := &cobra.Command{
		Use:   "remove <scope> <name>",
		Short: "remove a secret",
		Args:  cobra.ExactArgs(2),
	}
	rm.RunE = runVerb(verbSecretRemove)
	c.AddCommand(add, list, rm)
	return gateFree(c)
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
